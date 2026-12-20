package main

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

var releaseDownloadHosts = map[string][]string{
	"Modrinth":          {"cdn.modrinth.com"},
	"GitHub":            {"github.com", "api.github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com", "github-releases.githubusercontent.com"},
	"Hangar":            {"hangar.papermc.io", "hangarcdn.papermc.io"},
	"SpigotMC":          {"api.spiget.org", "cdn.spiget.org", "www.spigotmc.org", "spigotmc.org"},
	"BukkitDev":         {"dev.bukkit.org", "media.forgecdn.net", "edge.forgecdn.net", "mediafilez.forgecdn.net"},
	"CurseForge":        {"dev.bukkit.org", "media.forgecdn.net", "edge.forgecdn.net", "mediafilez.forgecdn.net"},
	"GitLab":            {"gitlab.com", "storage.googleapis.com"},
	"Codeberg":          {"codeberg.org"},
	"GeyserMC":          {"download.geysermc.org"},
	"LuckPerms":         {"download.luckperms.net"},
	"Guizhan Resources": {"resources.guizhanss.com"},
	"Blob Builds":       {"blob.build"},
	"Jenkins":           {"ci.ender.zone", "ci.codemc.io", "ci.athion.net", "ci.lucko.me"},
	"Maven":             {"repo.maven.apache.org", "repo.essentialsx.net"},
}

type repositoryDownload struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	SHA256      string `json:"sha256,omitempty"`
	githubAsset string
}

func newRepositoryDownload(name, link, checksum, githubAsset string) repositoryDownload {
	id := sha256.Sum256([]byte(name + "\x00" + link + "\x00" + checksum))
	return repositoryDownload{ID: hex.EncodeToString(id[:]), Name: name, URL: link, SHA256: checksum, githubAsset: githubAsset}
}

func (artifact repositoryDownload) apply(release *Release) {
	release.Artifact, release.Download, release.SHA256 = artifact.Name, artifact.URL, artifact.SHA256
	release.githubAsset = artifact.githubAsset
	release.Artifacts = nil
}

func allowedArtifactURL(provider string, target *url.URL) bool {
	return target != nil && target.Scheme == "https" && target.User == nil &&
		slices.Contains(releaseDownloadHosts[provider], target.Host)
}

func artifactURL(provider, value string) bool {
	target, err := url.Parse(value)
	return err == nil && allowedArtifactURL(provider, target)
}

func canDownloadUpdate(release *Release) bool {
	return release != nil && !release.Premium && validUpdateFilename(release.Artifact) &&
		(artifactURL(release.Provider, release.Download) || release.Provider == "Jenkins" && release.publicJenkins ||
			release.Provider == "GitHub" && artifactURL("GitHub", release.githubAsset))
}

func (app *dashboard) downloadUpdate(ctx context.Context, release *Release, auth providerAuthorization) (io.ReadCloser, error) {
	client := &http.Client{
		Timeout: 90 * time.Second,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 || !allowedArtifactURL(release.Provider, r.URL) {
				return errors.New("artifact download redirected outside the supported provider")
			}
			if r.URL.Host != "api.github.com" || !strings.HasPrefix(r.URL.Path, "/repositories/") {
				r.Header.Del("Authorization")
			}
			return nil
		},
	}
	endpoint := release.Download
	if release.Provider == "GitHub" && release.githubAsset != "" && (auth.value != "" || endpoint == "") {
		endpoint = release.githubAsset
	}
	target, err := url.Parse(endpoint)
	if err == nil && release.Provider == "Jenkins" && release.publicJenkins && publicSourceURL(target) && app.catalog != nil {
		// Apply the custom source IP and redirect checks to every hop, including
		// a fresh DNS resolution between scanning and staging.
		client = app.catalog.publicClient
	} else if err != nil || !allowedArtifactURL(release.Provider, target) {
		return nil, errors.New("this release has no supported direct download")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", appName)
	if release.Provider == "GitHub" && endpoint == release.githubAsset && req.URL.Host == "api.github.com" {
		req.Header.Set("Accept", "application/octet-stream")
		if auth.base == githubAPI {
			req.Header.Set(auth.header, auth.value)
		}
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not fetch the JAR from %s", release.Provider)
	}
	if response.StatusCode != http.StatusOK || response.ContentLength > maxJarBytes ||
		strings.HasPrefix(response.Header.Get("Content-Type"), "text/html") {
		response.Body.Close()
		return nil, fmt.Errorf("%s did not return a downloadable JAR (HTTP %d). Open the release page for access details", release.Provider, response.StatusCode)
	}
	return response.Body, nil
}

func validArtifactDigest(value string, size int) bool {
	digest, err := hex.DecodeString(value)
	return err == nil && len(digest) == size
}

func verifyPublishedDigests(ctx context.Context, path string, release *Release, jar Plugin) (bool, error) {
	if release == nil {
		return false, nil
	}
	for _, check := range []struct{ name, published, actual string }{
		{"SHA-256", release.SHA256, jar.SHA256},
		{"SHA-512", release.SHA512, jar.SHA512},
	} {
		if check.published != "" && !strings.EqualFold(check.published, check.actual) {
			return false, fmt.Errorf("the JAR does not match the published %s checksum", check.name)
		}
	}
	if release.SHA1 != "" || release.MD5 != "" {
		file, err := os.Open(path)
		if err != nil {
			return false, err
		}
		defer file.Close()
		sha1sum, md5sum := sha1.New(), md5.New()
		if _, err := io.Copy(io.MultiWriter(sha1sum, md5sum), contextReader{ctx, file}); err != nil {
			return false, err
		}
		if release.SHA1 != "" && !strings.EqualFold(release.SHA1, hex.EncodeToString(sha1sum.Sum(nil))) {
			return false, errors.New("the JAR does not match the published SHA-1 checksum")
		}
		if release.MD5 != "" && !strings.EqualFold(release.MD5, hex.EncodeToString(md5sum.Sum(nil))) {
			return false, errors.New("the JAR does not match the published MD5 checksum")
		}
	}
	return release.SHA256 != "" || release.SHA512 != "" || release.SHA1 != "" || release.MD5 != "", nil
}
