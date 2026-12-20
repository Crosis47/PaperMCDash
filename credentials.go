package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const maxCredentialLength = 4096

type credentialProvider struct {
	id, name, kind, environment string
	base, header, prefix        string
	creationURL                 string
	withoutCredential           string
	withCredential              string
}

var credentialProviders = []credentialProvider{
	{
		id: "modrinth", name: "Modrinth", kind: "Access token", environment: "PPU_MODRINTH_TOKEN", base: modrinthAPI, header: "Authorization",
		creationURL:       "https://modrinth.com/settings/pats",
		withoutCredential: "Search public projects, match JARs by hash, and check for compatible releases.",
		withCredential:    "Check versions for private projects the token can read.",
	},
	{
		id: "hangar", name: "Hangar", kind: "API key", environment: "PPU_HANGAR_API_KEY", base: hangarAPI,
		creationURL:       "https://hangar.papermc.io/auth/settings/api-keys",
		withoutCredential: "Find public Paper projects, match published JAR checksums, and check for compatible releases.",
		withCredential:    "Check Paper versions the key has permission to see, including nonpublic versions.",
	},
	{
		id: "github", name: "GitHub", kind: "Access token", environment: "PPU_GITHUB_TOKEN", base: githubAPI, header: "Authorization", prefix: "Bearer ",
		creationURL:       "https://github.com/settings/tokens",
		withoutCredential: "Find public repositories from plugin metadata, check releases and match JAR digests when GitHub provides them.",
		withCredential:    "Raise the standard REST limit from 60 to 5,000 requests per hour and check linked private repositories the token can read.",
	},
	{
		id: "gitlab", name: "GitLab.com", kind: "Access token", environment: "PPU_GITLAB_TOKEN", base: gitLabAPI, header: "PRIVATE-TOKEN",
		creationURL:       "https://gitlab.com/-/user_settings/personal_access_tokens",
		withoutCredential: "Suggest public repositories and preview releases with JARs.",
		withCredential:    "Check linked private repositories with a read_api token and use authenticated rate limits for public lookups.",
	},
	{
		id: "codeberg", name: "Codeberg", kind: "Access token", environment: "PPU_CODEBERG_TOKEN", base: codebergAPI, header: "Authorization", prefix: "token ",
		creationURL:       "https://codeberg.org/user/settings/applications",
		withoutCredential: "Match public repositories by plugin name and author and preview their releases with JARs.",
		withCredential:    "Match repositories and check releases the token can read, including private repositories.",
	},
	{
		id: "curseforge", name: "CurseForge", kind: "API key", environment: "PPU_CURSEFORGE_API_KEY", base: curseForgeAPI, header: "x-api-key",
		creationURL:       "https://console.curseforge.com/#/api-keys",
		withoutCredential: "Find Bukkit projects and preview their releases through the legacy BukkitDev API.",
		withCredential:    "Search the current CurseForge catalog for Bukkit plugins, check their Minecraft version metadata, and preview releases for linked Minecraft Mods listings.",
	},
}

type credentialValues map[string]string

type providerAuthorization struct {
	base, header, value string
}

func (values credentialValues) authorization(base string) providerAuthorization {
	for _, provider := range credentialProviders {
		if provider.base == base && provider.header != "" && values[provider.id] != "" {
			return providerAuthorization{base, provider.header, provider.prefix + values[provider.id]}
		}
	}
	return providerAuthorization{}
}

func validCredential(secret string) bool {
	if len(secret) == 0 || len(secret) > maxCredentialLength {
		return false
	}
	for _, char := range secret {
		if char < '!' || char > '~' {
			return false
		}
	}
	return true
}

type credentialStore struct {
	live        *liveBus
	db          *sql.DB
	keyPath     string
	environment credentialValues
	mu          sync.Mutex
}

func newCredentialStore(db *sql.DB, directory string) *credentialStore {
	environment := make(credentialValues)
	for _, provider := range credentialProviders {
		if secret := strings.TrimSpace(os.Getenv(provider.environment)); validCredential(secret) {
			environment[provider.id] = secret
		}
	}
	return &credentialStore{db: db, keyPath: filepath.Join(directory, "provider-credentials.key"), environment: environment}
}

type credentialStatus struct {
	Endpoint          string `json:"endpoint"`
	ID                string `json:"id"`
	Name              string `json:"name"`
	Kind              string `json:"kind"`
	Environment       string `json:"environment"`
	CreationURL       string `json:"creationUrl"`
	State             string `json:"state"`
	WithoutCredential string `json:"withoutCredential"`
	WithCredential    string `json:"withCredential"`
}

func (store *credentialStore) records(ctx context.Context) (map[string][]byte, error) {
	rows, err := store.db.QueryContext(ctx, `SELECT provider, secret FROM provider_credentials`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make(map[string][]byte)
	for rows.Next() {
		var id string
		var secret []byte
		if err := rows.Scan(&id, &secret); err != nil {
			return nil, err
		}
		records[id] = secret
	}
	return records, rows.Err()
}

func (store *credentialStore) statuses(ctx context.Context) ([]credentialStatus, error) {
	records, err := store.records(ctx)
	if err != nil {
		return nil, err
	}
	statuses := make([]credentialStatus, 0, len(credentialProviders))
	for _, provider := range credentialProviders {
		state := "missing"
		if _, saved := records[provider.id]; saved {
			state = "saved"
		} else if store.environment[provider.id] != "" {
			state = "environment"
		}
		statuses = append(statuses, credentialStatus{
			ID: provider.id, Name: provider.name, Kind: provider.kind, Environment: provider.environment, State: state,
			Endpoint: provider.base, CreationURL: provider.creationURL, WithoutCredential: provider.withoutCredential, WithCredential: provider.withCredential,
		})
	}
	return statuses, nil
}

func (store *credentialStore) active(ctx context.Context) (credentialValues, error) {
	values := maps.Clone(store.environment)
	records, err := store.records(ctx)
	if err != nil || len(records) == 0 {
		return values, err
	}
	protector, err := store.protector(ctx, false)
	if err != nil {
		return values, err
	}
	var decodeError error
	for _, provider := range credentialProviders {
		ciphertext, saved := records[provider.id]
		if !saved {
			continue
		}
		secret, err := protector.Open(nil, nil, ciphertext, []byte(provider.id))
		if err != nil || !validCredential(string(secret)) {
			decodeError = errors.New("could not decrypt a saved source credential")
			continue
		}
		values[provider.id] = string(secret)
	}
	return values, decodeError
}

func (store *credentialStore) save(ctx context.Context, id, secret string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if secret == "" {
		_, err := store.db.ExecContext(ctx, `DELETE FROM provider_credentials WHERE provider = ?`, id)
		return err
	}
	protector, err := store.protector(ctx, true)
	if err != nil {
		return err
	}
	ciphertext := protector.Seal(nil, nil, []byte(secret), []byte(id))
	_, err = store.db.ExecContext(ctx, `INSERT INTO provider_credentials (provider, secret) VALUES (?, ?)
		ON CONFLICT(provider) DO UPDATE SET secret = excluded.secret`, id, ciphertext)
	return err
}

func (store *credentialStore) protector(ctx context.Context, create bool) (cipher.AEAD, error) {
	file, err := os.Open(store.keyPath)
	if errors.Is(err, os.ErrNotExist) && create {
		var count int
		if err := store.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM provider_credentials) + (SELECT count(*) FROM notification_settings) + (SELECT count(*) FROM discord_links) + (SELECT count(*) FROM assistant_settings)`).Scan(&count); err != nil {
			return nil, err
		}
		if count != 0 {
			return nil, errors.New("saved source credentials are missing their local encryption key")
		}
		if err := store.createKey(); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		file, err = os.Open(store.keyPath)
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	key, err := io.ReadAll(io.LimitReader(file, 33))
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("invalid local credential encryption key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (store *credentialStore) createKey() error {
	key := make([]byte, 32)
	rand.Read(key)
	file, err := os.CreateTemp(filepath.Dir(store.keyPath), ".credential-key-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(key)
	syncErr := file.Sync()
	if err := errors.Join(writeErr, syncErr, file.Close()); err != nil {
		return err
	}
	// Publish the finished key without replacing one created by another process.
	return os.Link(file.Name(), store.keyPath)
}
