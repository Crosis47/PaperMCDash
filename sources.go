package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const providerCacheTTL = 15 * time.Minute

const modrinthAPI = "https://api.modrinth.com/v2"

type Source struct {
	Provider   string `json:"provider"`
	Project    string `json:"project,omitempty"`
	URL        string `json:"url,omitempty"`
	JenkinsJar string `json:"jenkinsJar,omitempty"`
	Evidence   string `json:"evidence,omitempty"`
}

type Match struct {
	Source  Source    `json:"source"`
	Version string    `json:"version"`
	Asset   string    `json:"asset"`
	Digest  string    `json:"digest,omitempty"`
	ID      string    `json:"-"`
	Date    time.Time `json:"-"`
	SHA512  string    `json:"-"`
	Loaders []string  `json:"-"`
}

type Release struct {
	Version       string               `json:"version"`
	Provider      string               `json:"provider"`
	Published     time.Time            `json:"published"`
	URL           string               `json:"url"`
	NotesURL      string               `json:"notesUrl,omitempty"`
	Download      string               `json:"download,omitempty"`
	Artifact      string               `json:"artifact,omitempty"`
	SHA256        string               `json:"sha256,omitempty"`
	SHA512        string               `json:"sha512,omitempty"`
	SHA1          string               `json:"sha1,omitempty"`
	MD5           string               `json:"md5,omitempty"`
	DownloadNote  string               `json:"downloadNote,omitempty"`
	Premium       bool                 `json:"premium,omitempty"`
	Artifacts     []repositoryDownload `json:"artifacts,omitempty"`
	githubAsset   string
	publicJenkins bool   // Only set for an explicitly selected artifact found in public job metadata.
	Compatibility string `json:"compatibility"`
}

type SourceListing struct {
	Source
	JenkinsJars   []string     `json:"jenkinsJars,omitempty"`
	Match         *Match       `json:"match,omitempty"`
	Release       *Release     `json:"release,omitempty"`
	LatestRelease *Release     `json:"latestRelease,omitempty"`
	ReleaseState  string       `json:"releaseState,omitempty"`
	Tracked       bool         `json:"tracked,omitempty"`
	Confirmed     bool         `json:"confirmed,omitempty"`
	LookupIssue   *lookupIssue `json:"lookupIssue,omitempty"`
}

// Compare the actual offered files, not just a project match. An older
// release of the same project may also have a verified installed JAR.
func (r *Release) installedArtifact(p Plugin) (name, digest string) {
	if r == nil {
		return "", ""
	}
	if p.SHA512 != "" && strings.EqualFold(r.SHA512, p.SHA512) {
		return r.Artifact, "SHA-512"
	}
	if p.SHA256 != "" {
		if strings.EqualFold(r.SHA256, p.SHA256) {
			return r.Artifact, "SHA-256"
		}
		for _, file := range r.Artifacts {
			if strings.EqualFold(file.SHA256, p.SHA256) {
				return file.Name, "SHA-256"
			}
		}
	}
	return "", ""
}

func (s SourceListing) installedVersion(descriptor string) string {
	if s.ReleaseState == "current" && s.Release != nil && s.Release.Version != "" {
		return s.Release.Version
	}
	if s.Match != nil && s.Match.Version != "" {
		return s.Match.Version
	}
	return descriptor
}

func minecraftCompatibility(versions []string, target string) string {
	switch {
	case target == "" || len(versions) == 0:
		return "unknown"
	case slices.Contains(versions, target):
		return "compatible"
	default:
		return "not-listed"
	}
}

func releaseCompatibilityState(release *Release, target string) string {
	switch {
	case release == nil || release.Compatibility == "not-listed":
		return "no-release"
	case target == "":
		return "version-required"
	default:
		return "compatibility-unknown"
	}
}

type modrinthVersion struct {
	ID        string         `json:"id"`
	Project   string         `json:"project_id"`
	Version   string         `json:"version_number"`
	Date      time.Time      `json:"date_published"`
	Channel   string         `json:"version_type"`
	Status    string         `json:"status"`
	Loaders   []string       `json:"loaders"`
	Minecraft []string       `json:"game_versions"`
	Files     []modrinthFile `json:"files"`
}

type modrinthFile struct {
	Name    string `json:"filename"`
	Type    string `json:"file_type"`
	URL     string `json:"url"`
	Primary bool   `json:"primary"`
	Hashes  struct {
		SHA512 string `json:"sha512"`
	} `json:"hashes"`
}

type cacheEntry[T any] struct {
	value   T
	expires time.Time
}

// The scan runner serializes calls to the provider and its caches.
type modrinth struct {
	client  *http.Client
	baseURL string
	auth    providerAuthorization
	matches map[string]cacheEntry[*Match]
}

func newModrinth() *modrinth {
	return &modrinth{
		client:  newProviderClient(),
		baseURL: modrinthAPI, matches: make(map[string]cacheEntry[*Match]),
	}
}

func (m *modrinth) request(ctx context.Context, method, path string, data any, result any) error {
	return requestProvider(ctx, m.client, method, m.baseURL+path, m.auth, data, result)
}

func (m *modrinth) configureAuthorization(auth providerAuthorization) {
	if m.auth != auth {
		m.auth = auth
		clear(m.matches)
	}
}

func newProviderClient() *http.Client {
	return &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func requestProvider(ctx context.Context, client *http.Client, method, endpoint string, auth providerAuthorization, data any, result any) error {
	var body io.Reader
	if data != nil {
		encoded, err := json.Marshal(data)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", appName+"/0.1 (standalone Paper plugin inventory)")
	request.Header.Set("Accept", "application/json")
	if strings.HasPrefix(endpoint, githubAPI+"/") {
		request.Header.Set("Accept", "application/vnd.github+json")
	}
	if auth.header != "" && strings.HasPrefix(endpoint, auth.base+"/") {
		request.Header.Set(auth.header, auth.value)
	}
	if data != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		status := providerStatus(response.StatusCode)
		github := strings.HasPrefix(endpoint, githubAPI+"/")
		gitlab := strings.HasPrefix(endpoint, gitLabAPI+"/")
		if status == http.StatusTooManyRequests || status == http.StatusForbidden &&
			((github || gitlab) && response.Header.Get("Retry-After") != "" ||
				github && response.Header.Get("X-RateLimit-Remaining") == "0" ||
				gitlab && response.Header.Get("RateLimit-Remaining") == "0") {
			return providerRateLimit{status: status, retryAt: rateLimitRetryAt(endpoint, response.Header, time.Now())}
		}
		if gitlab && status == http.StatusForbidden {
			return gitLabForbiddenResponse(request, response)
		}
		return status
	}
	if value, ok := result.(*string); ok {
		content, err := io.ReadAll(io.LimitReader(response.Body, 512))
		if err == nil && len(content) < 512 {
			*value = strings.TrimSpace(string(content))
			return nil
		}
		return errors.New("could not read provider version")
	}
	if metadata, ok := result.(*mavenMetadata); ok {
		return xml.NewDecoder(io.LimitReader(response.Body, 128<<10)).Decode(metadata)
	}
	return json.NewDecoder(io.LimitReader(response.Body, 16<<20)).Decode(result)
}

func (m *modrinth) identify(ctx context.Context, plugins []Plugin) error {
	now := time.Now()
	for hash, cached := range m.matches {
		if !now.Before(cached.expires) {
			delete(m.matches, hash)
		}
	}
	var missing []string
	seen := make(map[string]bool)
	for _, plugin := range plugins {
		if _, cached := m.matches[plugin.SHA512]; !cached && plugin.SHA512 != "" && !seen[plugin.SHA512] {
			missing = append(missing, plugin.SHA512)
			seen[plugin.SHA512] = true
		}
	}
	var lookupError error
	for batch := range slices.Chunk(missing, 100) {
		versions := make(map[string]modrinthVersion)
		payload := map[string]any{"algorithm": "sha512", "hashes": batch}
		if err := m.request(ctx, http.MethodPost, "/version_files", payload, &versions); err != nil {
			lookupError = err
			break
		}
		for _, hash := range batch {
			var match *Match
			if version := versions[hash]; validVersion(version) {
				for _, file := range version.Files {
					if strings.EqualFold(hash, file.Hashes.SHA512) && isPluginAsset(file.Name, file.Type) {
						match = &Match{Source: modrinthSource(version.Project), Version: version.Version, Asset: file.Name, ID: version.ID, Date: version.Date, SHA512: hash, Loaders: version.Loaders}
						break
					}
				}
			}
			m.matches[hash] = cacheEntry[*Match]{value: match, expires: now.Add(providerCacheTTL)}
		}
	}
	for i := range plugins {
		plugins[i].Match = m.matches[plugins[i].SHA512].value
	}
	return lookupError
}

type providerStatus int

func (status providerStatus) Error() string {
	return fmt.Sprintf("provider returned HTTP %d", status)
}

func isProviderUnavailable(err error) bool {
	status, isStatus := err.(providerStatus)
	return !isStatus || status == http.StatusTooManyRequests || status >= 500
}

func chooseRelease(versions []modrinthVersion, match *Match, minecraft string) (*Release, string) {
	selected := selectModrinthVersion(versions, match, minecraft, true)
	if selected.ID == "" {
		return nil, "no-release"
	}
	release := modrinthReleaseLink(selected)
	switch {
	case match == nil || match.Source.Provider != "Modrinth" || match.Source.Project != selected.Project:
		return release, "comparison-unknown"
	case match.ID == selected.ID || hasModrinthArtifact(selected, match.SHA512):
		return release, "current"
	case match.Version == selected.Version:
		return release, "comparison-unknown"
	case selected.Date.After(match.Date):
		return release, "newer-release"
	default:
		return release, "installed-newer"
	}
}

func selectModrinthVersion(versions []modrinthVersion, match *Match, minecraft string, stableOnly bool) modrinthVersion {
	var selected modrinthVersion
	installedPaperVariant := match != nil && match.Source.Provider == "Modrinth" && slices.Contains(match.Loaders, "paper") &&
		!slices.Contains(match.Loaders, "spigot") && !slices.Contains(match.Loaders, "bukkit")
	for _, version := range versions {
		if !validVersion(version) || version.Status != "listed" || (stableOnly && version.Channel != "release") || !isPaperLoader(version.Loaders) ||
			(minecraft != "" && !slices.Contains(version.Minecraft, minecraft)) {
			continue
		}
		if !slices.ContainsFunc(version.Files, func(file modrinthFile) bool { return isPluginAsset(file.Name, file.Type) }) {
			continue
		}
		if installedPaperVariant && match.Source.Project == version.Project && !slices.Contains(version.Loaders, "paper") &&
			!hasModrinthArtifact(version, match.SHA512) {
			continue
		}
		if version.Date.After(selected.Date) {
			selected = version
		}
	}
	return selected
}

func modrinthReleaseLink(version modrinthVersion) *Release {
	versionURL := modrinthSource(version.Project).URL + "/version/" + version.ID
	release := &Release{Version: version.Version, Provider: "Modrinth", Published: version.Date, URL: versionURL, NotesURL: versionURL}
	var jars, primary []modrinthFile
	for _, file := range version.Files {
		if !isPluginAsset(file.Name, file.Type) {
			continue
		}
		jars = append(jars, file)
		if file.Primary {
			primary = append(primary, file)
		}
	}
	if len(primary) == 1 {
		jars = primary
	}
	if len(jars) == 1 {
		if download, err := url.Parse(jars[0].URL); err == nil && download.Scheme == "https" && download.Host == "cdn.modrinth.com" && download.User == nil {
			release.Download = download.String()
			release.Artifact = jars[0].Name
			release.SHA512 = jars[0].Hashes.SHA512
		}
	}
	return release
}

func hasModrinthArtifact(version modrinthVersion, hash string) bool {
	return hash != "" && slices.ContainsFunc(version.Files, func(file modrinthFile) bool {
		return strings.EqualFold(hash, file.Hashes.SHA512) && isPluginAsset(file.Name, file.Type)
	})
}

func validVersion(version modrinthVersion) bool {
	return sourceSegment.MatchString(version.ID) && sourceSegment.MatchString(version.Project) && version.Version != "" && !version.Date.IsZero()
}

func isPluginAsset(filename, fileType string) bool {
	name := strings.ToLower(filename)
	return (fileType == "" || fileType == "unknown") && strings.HasSuffix(name, ".jar") &&
		!strings.HasSuffix(name, "-sources.jar") && !strings.HasSuffix(name, "-javadoc.jar") && !strings.HasSuffix(name, "-dev.jar")
}

func isPaperLoader(loaders []string) bool {
	return slices.Contains(loaders, "paper") || slices.Contains(loaders, "spigot") || slices.Contains(loaders, "bukkit")
}
