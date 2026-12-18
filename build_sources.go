package main

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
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

func (c *sourceCatalog) jenkinsRelease(ctx context.Context, source Source, plugin Plugin) (*Release, string, error) {
	link, err := url.Parse(source.URL)
	if err != nil {
		return nil, "", err
	}
	if !publicSourceURL(link) {
		return nil, "", nil
	}
	var build struct {
		Number    int64  `json:"number"`
		Result    string `json:"result"`
		Timestamp int64  `json:"timestamp"`
		Artifacts []struct {
			Name string `json:"fileName"`
			Path string `json:"relativePath"`
		} `json:"artifacts"`
	}
	query := url.Values{"tree": {"number,result,timestamp,artifacts[fileName,relativePath]"}}
	endpoint := "/" + source.Project + "/lastSuccessfulBuild/api/json?" + query.Encode()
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
	var exact, options, jars []string
	for _, asset := range build.Artifacts {
		if !isPluginAsset(asset.Name, "") || path.Base(asset.Path) != asset.Name {
			continue
		}
		escaped := jenkinsArtifactPath(asset.Path)
		if escaped == "" {
			continue
		}
		jars = append(jars, escaped)
		stem := asset.Name[:len(asset.Name)-4]
		artifactName, _, _ := strings.Cut(stem, "-")
		artifactKey := normalizedName(artifactName)
		if artifactKey == "" || (normalizedName(stem) != pluginName && artifactKey != pluginName && artifactKey != installedName) {
			continue
		}
		options = append(options, escaped)
		if strings.EqualFold(asset.Name, plugin.Filename) {
			exact = append(exact, escaped)
		}
	}
	// Jobs can publish multiple platform variants. A unique filename picks
	// the artifact to check, but only its digest identifies the installed build.
	if len(exact) == 1 {
		options = exact
	}
	// A renamed, single artifact can prove an exact match without making
	// the unrelated filename eligible for direct staging.
	if len(options) == 0 && len(jars) == 1 && c.matchesJenkinsArtifact(ctx, release.URL+"artifact/"+jars[0], plugin) {
		release.Artifact, _ = url.PathUnescape(path.Base(jars[0]))
		return release, "current", nil
	}
	if len(options) == 1 {
		artifact := release.URL + "artifact/" + options[0]
		if allowedArtifactURL("Jenkins", link) {
			release.Download = artifact
		} else {
			release.DownloadNote = "Open the Jenkins build and upload the JAR for review."
		}
		release.Artifact, _ = url.PathUnescape(path.Base(options[0]))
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
