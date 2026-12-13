package main

import (
	"context"
	"encoding/xml"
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
	switch link.Host {
	case "ci.ender.zone", "ci.codemc.io", "ci.athion.net":
	default:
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
	if err := c.get(ctx, source.Provider, "https://"+link.Host, endpoint, &build); err != nil {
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
	var options []string
	for _, asset := range build.Artifacts {
		if !isPluginAsset(asset.Name, "") || path.Base(asset.Path) != asset.Name {
			continue
		}
		stem := asset.Name[:len(asset.Name)-4]
		artifactName, _, _ := strings.Cut(stem, "-")
		artifactKey := normalizedName(artifactName)
		if artifactKey == "" || (normalizedName(stem) != pluginName && artifactKey != pluginName && artifactKey != installedName) {
			continue
		}
		if escaped := jenkinsArtifactPath(asset.Path); escaped != "" {
			options = append(options, escaped)
		}
	}
	if len(options) == 1 {
		release.Download = release.URL + "artifact/" + options[0]
		release.Artifact, _ = url.PathUnescape(path.Base(options[0]))
	}
	return release, "build-channel", nil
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
