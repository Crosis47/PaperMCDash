package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	mavenCentralAPI    = "https://repo.maven.apache.org/maven2"
	essentialsMavenAPI = "https://repo.essentialsx.net/releases"
)

type mavenMetadata struct {
	XMLName    xml.Name `xml:"metadata" json:"-"`
	Group      string   `xml:"groupId"`
	Artifact   string   `xml:"artifactId"`
	Versioning struct {
		Release string `xml:"release"`
	} `xml:"versioning"`
}

func mavenPath(project string) string {
	group, artifact, _ := strings.Cut(project, ":")
	return strings.ReplaceAll(group, ".", "/") + "/" + artifact
}

func (c *sourceCatalog) mavenRelease(ctx context.Context, source Source) (*Release, error) {
	base := mavenCentralAPI
	if strings.HasPrefix(source.URL, essentialsMavenAPI+"/") {
		base = essentialsMavenAPI
	}
	var metadata mavenMetadata
	endpoint := "/" + mavenPath(source.Project) + "/maven-metadata.xml"
	if err := c.get(ctx, source.Provider, base, endpoint, &metadata); err != nil {
		return nil, err
	}
	version := metadata.Versioning.Release
	if metadata.Group+":"+metadata.Artifact != source.Project || !sourceSegment.MatchString(version) ||
		strings.HasSuffix(strings.ToUpper(version), "-SNAPSHOT") {
		return nil, nil
	}
	directory := source.URL + version + "/"
	name := metadata.Artifact + "-" + version + ".jar"
	return &Release{Version: version, URL: directory, Artifact: name, Download: directory + name}, nil
}

type jenkinsBuild struct {
	Number    int64  `json:"number"`
	Result    string `json:"result"`
	Timestamp int64  `json:"timestamp"`
	Artifacts []struct {
		Name string `json:"fileName"`
		Path string `json:"relativePath"`
	} `json:"artifacts"`
}

func jenkinsBuildEndpoint(source Source) string {
	query := url.Values{"tree": {"number,result,timestamp,artifacts[fileName,relativePath]"}}
	return "/" + source.Project + "/lastSuccessfulBuild/api/json?" + query.Encode()
}

func validJenkinsJar(relative string) bool {
	return isPluginAsset(path.Base(relative), "") && jenkinsArtifactPath(relative) != "" &&
		!strings.ContainsAny(relative, ":?#*%") && strings.IndexFunc(relative, unicode.IsControl) == -1
}

func (build jenkinsBuild) jars() []string {
	var jars []string
	for _, asset := range build.Artifacts {
		if path.Base(asset.Path) == asset.Name && validJenkinsJar(asset.Path) {
			jars = append(jars, asset.Path)
		}
	}
	return jars
}

// An explicit preview reads public build metadata only, without changing the
// saved choice or touching the active scan's provider caches.
func (app *dashboard) listJenkinsJars(w http.ResponseWriter, r *http.Request) {
	if app.catalog == nil || app.state.Offline {
		writeError(w, http.StatusServiceUnavailable, "Jenkins checks are offline. Enter the filename manually.")
		return
	}
	var input struct{ URL string }
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if media != "application/json" || decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "Expected a Jenkins job URL.")
		return
	}
	source, ok := confirmedProjectSource(input.URL)
	link, err := url.Parse(source.URL)
	if !ok || source.Provider != "Jenkins" || err != nil || !publicSourceURL(link) {
		writeError(w, http.StatusBadRequest, "Enter a public HTTPS Jenkins job URL.")
		return
	}
	var build jenkinsBuild
	endpoint := "https://" + link.Host + jenkinsBuildEndpoint(source)
	if err := requestProvider(r.Context(), app.catalog.publicClient, http.MethodGet, endpoint, providerAuthorization{}, nil, &build); err != nil ||
		build.Number <= 0 || build.Result != "SUCCESS" || build.Timestamp <= 0 {
		writeError(w, http.StatusBadGateway, "Could not read the latest successful build. Check the job URL or enter the filename manually.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"number": build.Number, "jars": build.jars()})
}

func (c *sourceCatalog) jenkinsRelease(ctx context.Context, listing *SourceListing, plugin Plugin) (*Release, string, error) {
	source := listing.Source
	link, err := url.Parse(source.URL)
	if err != nil || !publicSourceURL(link) {
		return nil, "", err
	}
	var build jenkinsBuild
	endpoint := jenkinsBuildEndpoint(source)
	if allowedArtifactURL("Jenkins", link) {
		err = c.get(ctx, source.Provider, "https://"+link.Host, endpoint, &build)
	} else {
		err = requestProvider(ctx, c.publicClient, http.MethodGet, "https://"+link.Host+endpoint, providerAuthorization{}, nil, &build)
	}
	if err != nil {
		return nil, "", err
	}
	if build.Number <= 0 || build.Result != "SUCCESS" || build.Timestamp <= 0 {
		return nil, "", nil
	}
	number := strconv.FormatInt(build.Number, 10)
	release := &Release{Version: "Build #" + number, Published: time.UnixMilli(build.Timestamp), URL: source.URL + number + "/"}
	pluginName := normalizedName(plugin.Name)
	installedFile, _, _ := strings.Cut(strings.TrimSuffix(plugin.Filename, path.Ext(plugin.Filename)), "-")
	installedName := normalizedName(installedFile)
	listing.JenkinsJars = build.jars()
	var exact, options []string
	for _, relative := range listing.JenkinsJars {
		name := path.Base(relative)
		if source.JenkinsJar != "" {
			// Only a path returned by this build may become a download URL.
			if source.JenkinsJar == relative || source.JenkinsJar == name {
				options = append(options, relative)
			}
			continue
		}
		stem := name[:len(name)-4]
		artifactName, _, _ := strings.Cut(stem, "-")
		artifactKey := normalizedName(artifactName)
		if artifactKey == "" || (normalizedName(stem) != pluginName && artifactKey != pluginName && artifactKey != installedName) {
			continue
		}
		options = append(options, relative)
		if strings.EqualFold(name, plugin.Filename) {
			exact = append(exact, relative)
		}
	}
	if source.JenkinsJar != "" && len(options) != 1 {
		reason := "Selected JAR missing from this build"
		if len(options) > 1 {
			reason = "Multiple JARs match the selected filename"
		}
		listing.LookupIssue = &lookupIssue{Provider: "Jenkins", Reason: reason,
			Guidance: "Check the artifact path under Track a source. No other JAR will be used."}
		return release, "jenkins-jar-unavailable", nil
	}
	// Jobs can publish multiple platform variants. A unique filename picks
	// the artifact to check, but only its digest identifies the installed build.
	if len(exact) == 1 {
		options = exact
	}
	// A renamed, single artifact can prove an exact match without making
	// the unrelated filename eligible for direct staging.
	if len(options) == 0 && len(listing.JenkinsJars) == 1 && c.matchesJenkinsArtifact(ctx, release.URL+"artifact/"+jenkinsArtifactPath(listing.JenkinsJars[0]), plugin) {
		release.Artifact = path.Base(listing.JenkinsJars[0])
		return release, "current", nil
	}
	if len(options) == 1 {
		artifact := release.URL + "artifact/" + jenkinsArtifactPath(options[0])
		release.publicJenkins = source.JenkinsJar != "" && !allowedArtifactURL("Jenkins", link)
		if release.publicJenkins || allowedArtifactURL("Jenkins", link) {
			release.Download = artifact
		} else {
			release.DownloadNote = "Select a Jenkins JAR in Plugin details and save the source to download it directly."
		}
		release.Artifact = path.Base(options[0])
		if c.matchesJenkinsArtifact(ctx, artifact, plugin) {
			return release, "current", nil
		}
	}
	return release, "build-channel", nil
}

// Snapshot descriptors can stay identical across builds. Compare only a single
// pinned artifact and keep the digest, never the JAR, between checks.
func (c *sourceCatalog) matchesJenkinsArtifact(ctx context.Context, endpoint string, plugin Plugin) bool {
	if plugin.SHA256 == "" || plugin.Size <= 0 || plugin.Size > 32<<20 {
		return false
	}
	c.mu.Lock()
	cached, ok := c.jenkinsHashes[endpoint]
	c.mu.Unlock()
	if ok && time.Now().Before(cached.expires) {
		return strings.EqualFold(cached.value, plugin.SHA256)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil || !publicSourceURL(req.URL) {
		return false
	}
	req.Header.Set("User-Agent", appName)
	client := c.publicClient
	if allowedArtifactURL("Jenkins", req.URL) {
		client = c.client
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > 0 && resp.ContentLength != plugin.Size {
		return false
	}
	reader := &io.LimitedReader{R: resp.Body, N: plugin.Size + 1}
	digest, err := fileSHA256(ctx, reader)
	if err != nil || reader.N != 1 {
		return false
	}
	c.mu.Lock()
	c.jenkinsHashes[endpoint] = cacheEntry[string]{digest, time.Now().Add(24 * time.Hour)}
	c.mu.Unlock()
	return strings.EqualFold(digest, plugin.SHA256)
}

func jenkinsArtifactPath(relative string) string {
	if len(relative) > 500 || strings.Contains(relative, "\\") {
		return ""
	}
	parts := strings.Split(relative, "/")
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return ""
		}
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}
