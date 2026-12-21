package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type updateDelivery struct {
	notify                                                 func(context.Context, updateAttempt)
	db                                                     *sql.DB
	pluginsDir, updateDir, stagingDir, backupsDir, logPath string
	authenticated                                          bool
	mu                                                     sync.Mutex
}

type updateAttempt struct {
	ID                 string     `json:"id"`
	Plugin             string     `json:"plugin"`
	Filename           string     `json:"filename"`
	Artifact           string     `json:"artifact"`
	Release            *Release   `json:"release,omitempty"`
	OriginalVersion    string     `json:"originalVersion"`
	ReplacementVersion string     `json:"replacementVersion"`
	OriginalHash       string     `json:"originalHash"`
	ReplacementHash    string     `json:"replacementHash"`
	PublishedChecksum  bool       `json:"publishedChecksum"`
	NeedsReview        bool       `json:"needsReview,omitempty"`
	RollbackOf         string     `json:"rollbackOf,omitempty"`
	Destination        string     `json:"destination"`
	Status             string     `json:"status"`
	Created            time.Time  `json:"created"`
	QueuedAt           *time.Time `json:"queuedAt,omitempty"`
	VerifiedAt         *time.Time `json:"verifiedAt,omitempty"`
	ObservedAt         *time.Time `json:"observedAt,omitempty"`
	DismissedAt        *time.Time `json:"dismissedAt,omitempty"`
	DismissedFrom      string     `json:"dismissedFrom,omitempty"`
	LogBaseline        string     `json:"logBaseline,omitempty"`
	LogArchives        []string   `json:"logArchivesAtQueue,omitempty"`
	Startup            string     `json:"startup,omitempty"`
	Evidence           []string   `json:"evidence,omitempty"`
}

func newUpdateDelivery(db *sql.DB, plugins, data, updateDir, logPath string, authenticated bool) (*updateDelivery, error) {
	if updateDir == "" {
		updateDir = filepath.Join(plugins, "update")
	}
	updateDir, err := filepath.Abs(updateDir)
	if err != nil {
		return nil, err
	}
	if filepath.Clean(plugins) == updateDir {
		return nil, errors.New("the Paper update directory must differ from the plugins directory")
	}
	delivery := &updateDelivery{
		db: db, pluginsDir: plugins, updateDir: updateDir, logPath: logPath, authenticated: authenticated,
		stagingDir: filepath.Join(data, "staging"), backupsDir: filepath.Join(data, "backups"),
	}
	for _, dir := range []string{delivery.stagingDir, delivery.backupsDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	return delivery, nil
}

func (d *updateDelivery) allowed(r *http.Request) bool {
	return d.authenticated || localCredentialRequest(r)
}

func validUpdateFilename(name string) bool {
	return filepath.IsLocal(name) && !strings.ContainsAny(name, "/\\:") && strings.HasSuffix(name, ".jar")
}

func inspectUpdateFile(ctx context.Context, directory, name string) (Plugin, error) {
	plugin := Plugin{Filename: name}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return plugin, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return plugin, err
	}
	if !info.Mode().IsRegular() {
		return plugin, errors.New("the JAR must be a regular file")
	}
	err = inspectJar(ctx, root, &plugin)
	return plugin, err
}

func storeUpdateFile(dir, pattern string, source io.Reader) (string, error) {
	file, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(file, io.LimitReader(source, maxJarBytes+1))
	if err == nil && n > maxJarBytes {
		err = errors.New("JAR exceeds the 512 MiB limit")
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err = errors.Join(err, closeErr); err != nil {
		os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func (d *updateDelivery) save(ctx context.Context, attempt updateAttempt) error {
	record, err := json.Marshal(attempt)
	if err != nil {
		return err
	}
	_, err = d.db.ExecContext(ctx, `INSERT INTO update_attempts (server_path, id, plugin, status, created, record)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (server_path, id) DO UPDATE SET status = excluded.status, record = excluded.record`,
		d.pluginsDir, attempt.ID, attempt.Plugin, attempt.Status, attempt.Created.UnixNano(), record)
	if err == nil && d.notify != nil {
		d.notify(ctx, attempt)
	}
	return err
}

func (d *updateDelivery) attempt(ctx context.Context, id string) (updateAttempt, error) {
	var attempt updateAttempt
	var record []byte
	err := d.db.QueryRowContext(ctx, "SELECT record FROM update_attempts WHERE server_path = ? AND id = ?", d.pluginsDir, id).Scan(&record)
	if err == nil {
		err = json.Unmarshal(record, &attempt)
	}
	return attempt, err
}

func (d *updateDelivery) attempts(ctx context.Context, clause string, args ...any) ([]updateAttempt, error) {
	query := "SELECT record FROM update_attempts WHERE server_path = ? " + clause
	rows, err := d.db.QueryContext(ctx, query, append([]any{d.pluginsDir}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]updateAttempt, 0)
	for rows.Next() {
		var record []byte
		var attempt updateAttempt
		if err := rows.Scan(&record); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(record, &attempt); err != nil {
			return nil, err
		}
		result = append(result, attempt)
	}
	return result, rows.Err()
}

func (d *updateDelivery) stage(ctx context.Context, update pluginUpdate, artifact string, source io.Reader) (updateAttempt, error) {
	installed, err := inspectUpdateFile(ctx, d.pluginsDir, update.Filename)
	if err != nil || installed.SHA256 != update.plugin.SHA256 {
		return updateAttempt{}, errors.New("the installed JAR changed since the scan. Scan again before staging")
	}
	id := rand.Text()
	path, err := storeUpdateFile(d.stagingDir, id+"-*.part", source)
	if err != nil {
		return updateAttempt{}, err
	}
	defer os.Remove(path)
	replacement, err := inspectUpdateFile(ctx, d.stagingDir, filepath.Base(path))
	if err != nil {
		return updateAttempt{}, fmt.Errorf("invalid replacement JAR: %w", err)
	}
	publishedChecksum, err := verifyPublishedDigests(ctx, path, update.Release, replacement)
	if err != nil {
		return updateAttempt{}, err
	}
	if replacement.Name != installed.Name {
		return updateAttempt{}, fmt.Errorf("the JAR declares plugin %q, expected %q", replacement.Name, installed.Name)
	}
	if replacement.SHA256 == installed.SHA256 {
		return updateAttempt{}, errors.New("this JAR is already installed")
	}
	if update.Release != nil && update.Release.Provider == "SpigotMC" && (update.Release.Download != "" || update.Release.Premium) {
		if !sameVersion(replacement.Name, replacement.Version, update.Release.Version) {
			return updateAttempt{}, fmt.Errorf("the SpigotMC download declares version %q, expected %q. Review the current upstream file", replacement.Version, update.Release.Version)
		}
	}
	approvedArtifact := update.Release != nil && !update.Release.Premium && update.Release.Compatibility == "compatible" &&
		artifact == update.Release.Artifact && (update.Release.SHA256 != "" || update.Release.SHA512 != "")
	attempt := updateAttempt{
		ID: id, Plugin: installed.Name, Filename: installed.Filename, Artifact: artifact,
		Release: update.Release, OriginalVersion: installed.Version, ReplacementVersion: replacement.Version,
		OriginalHash: installed.SHA256, ReplacementHash: replacement.SHA256, PublishedChecksum: publishedChecksum,
		NeedsReview: update.Status != "newer-release" || !approvedArtifact,
		Destination: filepath.Join(d.updateDir, update.Filename), Status: "staged", Created: time.Now(),
	}
	final := filepath.Join(d.stagingDir, id+".jar")
	if err := os.Rename(path, final); err != nil {
		return updateAttempt{}, err
	}
	if err := d.save(ctx, attempt); err != nil {
		os.Remove(final)
		return updateAttempt{}, err
	}
	return attempt, nil
}

func fileSHA256(ctx context.Context, r io.Reader) (string, error) {
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(contextReader{ctx, r}, maxJarBytes+1))
	if n > maxJarBytes {
		return "", errors.New("JAR exceeds the 512 MiB limit")
	}
	return hex.EncodeToString(hash.Sum(nil)), err
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buffer)
}

func updateFileHash(ctx context.Context, path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("expected a regular JAR")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return fileSHA256(ctx, file)
}

func anotherPluginJar(directory string, attempt updateAttempt, queued bool) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if queued && strings.EqualFold(name, attempt.Filename) {
			return errors.New("a file already occupies the destination in the Paper update directory")
		}
		if !queued && (name == attempt.Filename || !strings.HasSuffix(name, ".jar")) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("a symlink in the plugin or update directory prevents checking for conflicting JARs")
		}
		if !entry.Type().IsRegular() {
			continue
		}
		var plugin Plugin
		file, err := os.Open(filepath.Join(directory, name))
		if err != nil {
			return err
		}
		info, err := file.Stat()
		if err == nil && info.Size() <= maxJarBytes {
			_ = inspectJarMetadata(file, info.Size(), &plugin)
		}
		file.Close()
		if err != nil {
			return err
		}
		if plugin.Name == attempt.Plugin {
			return fmt.Errorf("%s already contains another JAR for %s", directory, attempt.Plugin)
		}
	}
	return nil
}

func (d *updateDelivery) queue(ctx context.Context, attempt updateAttempt, replacement string) (updateAttempt, error) {
	installedPath := filepath.Join(d.pluginsDir, attempt.Filename)
	if attempt.Destination != filepath.Join(d.updateDir, attempt.Filename) {
		return attempt, errors.New("the Paper update directory changed. Review a new attempt")
	}
	installedHash, err := updateFileHash(ctx, installedPath)
	if err != nil || installedHash != attempt.OriginalHash {
		return attempt, errors.New("the installed JAR changed since this attempt was prepared")
	}
	if err := os.MkdirAll(d.updateDir, 0755); err != nil {
		return attempt, errors.New("could not create the Paper update directory. Check its path and write permissions")
	}
	pluginsInfo, err := os.Stat(d.pluginsDir)
	if err != nil {
		return attempt, err
	}
	updateInfo, err := os.Stat(d.updateDir)
	if err != nil {
		return attempt, err
	}
	if os.SameFile(pluginsInfo, updateInfo) {
		return attempt, errors.New("the Paper update directory resolves to the plugins directory")
	}
	if err := anotherPluginJar(d.pluginsDir, attempt, false); err != nil {
		return attempt, err
	}
	if err := anotherPluginJar(d.updateDir, attempt, true); err != nil {
		return attempt, err
	}
	if err := d.backup(ctx, installedPath, attempt); err != nil {
		return attempt, err
	}
	// Paper inspects files even if they lack a .jar extension. Keep the
	// temporary copy one level below the directory Paper searches.
	work, err := os.MkdirTemp(d.updateDir, ".papermcdash-")
	if err != nil {
		return attempt, errors.New("could not write to the Paper update directory")
	}
	defer os.Remove(work)
	file, err := os.Open(replacement)
	if err != nil {
		return attempt, errors.New("the stored replacement JAR could not be opened")
	}
	defer file.Close()
	path, err := storeUpdateFile(work, "replacement-*", contextReader{ctx, file})
	if err != nil {
		return attempt, err
	}
	defer os.Remove(path)
	if hash, err := updateFileHash(ctx, path); err != nil || hash != attempt.ReplacementHash {
		return attempt, errors.New("the stored replacement JAR failed its SHA-256 check")
	}
	// The Paper process may run as a different user from the updater.
	if err := os.Chmod(path, 0644); err != nil {
		return attempt, err
	}
	if hash, err := updateFileHash(ctx, installedPath); err != nil || hash != attempt.OriginalHash {
		return attempt, errors.New("the installed JAR changed while preparing the queue")
	}
	baseline, logErr := readStartupLog(d.logPath)
	archives, archivesErr := paperLogArchives(d.logPath)
	if logErr != nil && !errors.Is(logErr, os.ErrNotExist) || archivesErr != nil && !errors.Is(archivesErr, os.ErrNotExist) {
		baseline.id = "unavailable"
	}
	now := time.Now()
	attempt.LogBaseline, attempt.Startup, attempt.Evidence = baseline.id, "", nil
	attempt.LogArchives = archives
	attempt.Status, attempt.QueuedAt = "publishing", &now
	if err := d.save(ctx, attempt); err != nil {
		return attempt, errors.New("could not reserve this update. Check for an active attempt for the same plugin")
	}
	// Linking publishes complete bytes and fails if the destination exists.
	// Paper may consume the file immediately after publication.
	if err := os.Link(path, attempt.Destination); err != nil {
		attempt.Status, attempt.QueuedAt = "publication-interrupted", nil
		saveErr := d.save(context.WithoutCancel(ctx), attempt)
		return attempt, errors.Join(errors.New("could not publish the replacement. Check for a conflicting file, write permissions or hard-link support"), saveErr)
	}
	attempt.Status = "queued"
	if err := d.save(context.WithoutCancel(ctx), attempt); err != nil {
		return attempt, errors.New("the replacement was published. Reload update history before retrying")
	}
	return attempt, nil
}

// Caller holds d.mu across loading the attempt and withdrawing it.
func (d *updateDelivery) unstage(ctx context.Context, attempt *updateAttempt) error {
	queued := attempt.Status == "queued"
	if !queued && attempt.Status != "staged" && attempt.Status != "publication-interrupted" {
		return errors.New("only staged or queued updates can be unstaged")
	}
	if !validUpdateFilename(attempt.Filename) || !validUpdateFilename(attempt.ID+".jar") {
		return errors.New("invalid update file name")
	}
	staged := filepath.Join(d.stagingDir, attempt.ID+".jar")
	path := staged
	if queued {
		path = filepath.Join(d.updateDir, attempt.Filename)
		if path != attempt.Destination {
			return errors.New("the Paper update directory changed since this update was queued")
		}
		if hash, err := updateFileHash(ctx, filepath.Join(d.pluginsDir, attempt.Filename)); err != nil || hash != attempt.OriginalHash {
			return errors.New("the installed JAR changed. Paper may already have applied this update")
		}
	} else if attempt.RollbackOf != "" {
		// An interrupted rollback references a backup, never a staged copy.
		path = ""
	}
	var held string
	if path != "" {
		hash, err := updateFileHash(ctx, path)
		if !queued && errors.Is(err, os.ErrNotExist) {
			path = ""
		} else if err != nil || hash != attempt.ReplacementHash {
			return errors.New("the replacement JAR is missing or changed. Refresh update history before retrying")
		}
	}
	if path != "" {
		// Withdraw atomically from Paper's search path, then check the bytes
		// we actually moved in case another process replaced the file.
		dir, err := os.MkdirTemp(filepath.Dir(path), ".papermcdash-")
		if err != nil {
			return errors.New("could not create a temporary directory to unstage the JAR")
		}
		defer os.Remove(dir)
		held = filepath.Join(dir, "withdrawn")
		if err := os.Rename(path, held); err != nil {
			return errors.New("could not withdraw the JAR. Paper may already be restarting")
		}
		defer func() {
			if held != "" {
				_ = os.Remove(held)
			}
		}()
	}
	restore := func(reason string) error {
		// Never overwrite another file that appeared during withdrawal.
		if held != "" && os.Link(held, path) != nil {
			saved := held
			held = ""
			return fmt.Errorf("%s. Could not restore the JAR. Preserved it at %s", reason, saved)
		}
		return errors.New(reason)
	}
	if held != "" {
		if hash, err := updateFileHash(ctx, held); err != nil || hash != attempt.ReplacementHash {
			return restore("the replacement changed while unstaging")
		}
	}
	attempt.Status = "unstaged"
	if err := d.save(context.WithoutCancel(ctx), *attempt); err != nil {
		return restore("could not save the unstaged update")
	}
	if queued && attempt.RollbackOf == "" {
		if hash, err := updateFileHash(context.WithoutCancel(ctx), staged); err == nil && hash == attempt.ReplacementHash {
			_ = os.Remove(staged)
		}
	}
	return nil
}

func (d *updateDelivery) backup(ctx context.Context, installedPath string, attempt updateAttempt) error {
	final := filepath.Join(d.backupsDir, attempt.ID+".jar")
	if existing, err := updateFileHash(ctx, final); err == nil && existing == attempt.OriginalHash {
		return nil
	}
	file, err := os.Open(installedPath)
	if err != nil {
		return err
	}
	defer file.Close()
	path, err := storeUpdateFile(d.backupsDir, attempt.ID+"-*.part", contextReader{ctx, file})
	if err != nil {
		return err
	}
	defer os.Remove(path)
	if hash, err := updateFileHash(ctx, path); err != nil || hash != attempt.OriginalHash {
		return errors.New("the original JAR changed before its backup could be verified")
	}
	return os.Rename(path, final)
}
