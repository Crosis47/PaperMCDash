package main

import (
	"context"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	voxelAPI         = "https://api.voxel.shop/v1"
	guizhanAPI       = "https://resources.guizhanss.com/api/v1"
	blobAPI          = "https://blob.build/api"
	luckPermsAPI     = "https://metadata.luckperms.net/data"
	spigotVersionAPI = "https://api.spigotmc.org/legacy"
)

func (c *sourceCatalog) discoverVoxel(ctx context.Context, plugin *Plugin, normalized string) {
	query := url.Values{"query": {plugin.Name}, "limit": {"5"}, "stringify": {"0"}}
	var result struct {
		Response struct {
			Success bool `json:"success"`
			Result  []struct {
				ID       int64  `json:"id"`
				Title    string `json:"title"`
				Software string `json:"supportedServerSoftware"`
			} `json:"result"`
		} `json:"response"`
	}
	if c.get(ctx, "Voxel", voxelAPI, "/search?"+query.Encode(), &result) != nil || !result.Response.Success {
		return
	}
	for _, item := range result.Response.Result {
		id := strconv.FormatInt(item.ID, 10)
		loaders := strings.FieldsFunc(strings.ToLower(item.Software), func(r rune) bool { return !unicode.IsLetter(r) })
		if isPaperLoader(loaders) && resourceID.MatchString(id) && normalizedName(item.Title) == normalized {
			addEvidence(plugin, newSource("Voxel", id, "https://voxel.shop/product/"), "Voxel resource title matches the plugin name")
		}
	}
}

func (c *sourceCatalog) voxelRelease(ctx context.Context, source Source) (*Release, string, error) {
	var result struct {
		Response struct {
			Success bool `json:"success"`
			Updates []struct {
				ID       int64  `json:"id"`
				Version  string `json:"version"`
				UnixTime int64  `json:"time"`
				Snapshot bool   `json:"snapshot"`
				Beta     bool   `json:"beta"`
			} `json:"updates"`
		} `json:"response"`
	}
	query := url.Values{"resource_id": {source.Project}, "limit": {"25"}, "stringify": {"0"}}
	if err := c.get(ctx, source.Provider, voxelAPI, "/getResourceUpdates?"+query.Encode(), &result); err != nil {
		return nil, "", err
	}
	if !result.Response.Success {
		return nil, "", nil
	}
	var stable, preview *Release
	for _, version := range result.Response.Updates {
		if version.ID <= 0 || version.Version == "" || version.UnixTime <= 0 {
			continue
		}
		release := &Release{
			Version: version.Version, Published: time.Unix(version.UnixTime, 0),
			URL: "https://voxel.shop/r/" + source.Project + "/updates?update=" + strconv.FormatInt(version.ID, 10),
		}
		target := &stable
		if version.Beta || version.Snapshot {
			target = &preview
		}
		if *target == nil || release.Published.After((*target).Published) {
			*target = release
		}
	}
	if stable == nil && preview != nil {
		return preview, "prerelease-only", nil
	}
	return stable, "compatibility-unknown", nil
}

func (c *sourceCatalog) discoverGuizhan(ctx context.Context, plugin *Plugin, normalized string) {
	query := url.Values{"q": {plugin.Name}, "page_size": {"10"}, "filters": {`[["type = plugin"]]`}}
	var result struct {
		Data []struct {
			Name      string   `json:"name"`
			Slug      string   `json:"slug"`
			Type      string   `json:"type"`
			Platforms []string `json:"platforms"`
		} `json:"data"`
	}
	if c.get(ctx, "Guizhan Resources", guizhanAPI, "/projects?"+query.Encode(), &result) != nil {
		return
	}
	for _, project := range result.Data {
		if project.Type == "plugin" && isPaperLoader(project.Platforms) && sourceSegment.MatchString(project.Slug) &&
			(normalizedName(project.Name) == normalized || normalizedName(project.Slug) == normalized) {
			addEvidence(plugin, newSource("Guizhan Resources", project.Slug, "https://resources.guizhanss.com/plugin/"),
				"Guizhan Resources project name or slug matches the plugin name")
		}
	}
}

type guizhanVersion struct {
	ID        string    `json:"id"`
	Version   string    `json:"version"`
	Created   time.Time `json:"created_at"`
	Minecraft []string  `json:"minecraft_versions"`
	Platforms []string  `json:"platforms"`
	Channel   struct {
		Slug string `json:"slug"`
	} `json:"channel"`
}

func (c *sourceCatalog) guizhanRelease(ctx context.Context, source Source, plugin Plugin, minecraft string) (*Release, *Release, *Match, string, error) {
	endpoint := "/projects/" + source.Project + "/versions"
	var versions struct {
		Data []guizhanVersion `json:"data"`
	}
	if err := c.get(ctx, source.Provider, guizhanAPI, endpoint+"?page_size=15", &versions); err != nil {
		return nil, nil, nil, "", err
	}
	slices.SortStableFunc(versions.Data, func(a, b guizhanVersion) int { return b.Created.Compare(a.Created) })
	var match *Match
	var best, latest *Release
	var bestID string
	var bestPriority int
	state := "no-release"
	for _, version := range versions.Data {
		if !sourceSegment.MatchString(version.ID) || version.Version == "" || version.Created.IsZero() || !isPaperLoader(version.Platforms) {
			continue
		}
		stable := slices.Contains([]string{"release", "stable"}, strings.ToLower(version.Channel.Slug))
		compatibility := minecraftCompatibility(version.Minecraft, minecraft)
		priority, status := 1, "prerelease-only"
		switch {
		case stable && compatibility == "compatible":
			priority, status = 4, "comparison-unknown"
		case stable && minecraft == "":
			priority, status = 3, "version-required"
		case stable && compatibility == "unknown":
			priority, status = 3, "compatibility-unknown"
		case stable:
			priority, status = 2, "no-release"
		}
		if priority <= bestPriority && (!stable || latest != nil) &&
			(match != nil || (plugin.SHA256 == "" && plugin.SHA512 == "")) {
			continue
		}
		metadataPath := endpoint + "/" + version.ID
		var detail struct {
			Data struct {
				Files []struct {
					ID       string `json:"id"`
					Name     string `json:"name"`
					Size     int64  `json:"size"`
					Primary  bool   `json:"is_primary"`
					Checksum struct {
						SHA256 string `json:"sha256"`
						SHA512 string `json:"sha512"`
					} `json:"checksum"`
				} `json:"files"`
			} `json:"data"`
		}
		if err := c.get(ctx, source.Provider, guizhanAPI, metadataPath, &detail); err != nil {
			return best, latest, match, state, err
		}
		var candidate *Release
		for _, file := range detail.Data.Files {
			if !sourceSegment.MatchString(file.ID) || !isPluginAsset(file.Name, "") {
				continue
			}
			digest := ""
			switch {
			case plugin.SHA512 != "" && strings.EqualFold(file.Checksum.SHA512, plugin.SHA512):
				digest = "SHA-512"
			case plugin.SHA256 != "" && strings.EqualFold(file.Checksum.SHA256, plugin.SHA256):
				digest = "SHA-256"
			}
			if match == nil && digest != "" {
				match = &Match{Source: source, ID: version.ID, Version: version.Version, Asset: file.Name, Digest: digest, Date: version.Created}
			}
			if candidate == nil {
				candidate = &Release{Version: version.Version, Published: version.Created, URL: source.URL, Compatibility: compatibility}
			}
			if file.Primary && file.Size > 0 {
				candidate.Download = guizhanAPI + metadataPath + "/download/" + file.ID
				candidate.Artifact, candidate.SHA256, candidate.SHA512 = file.Name, file.Checksum.SHA256, file.Checksum.SHA512
			}
		}
		if candidate == nil {
			continue
		}
		if stable && latest == nil {
			latest = candidate
		}
		if priority > bestPriority {
			best, bestID, bestPriority, state = candidate, version.ID, priority, status
		}
	}
	if best != nil && match != nil {
		switch {
		case match.ID == bestID:
			state = "current"
		case state == "comparison-unknown" && best.Published.After(match.Date):
			state = "newer-release"
		case state == "comparison-unknown":
			state = "installed-newer"
		}
	}
	return best, latest, match, state, nil
}

func (c *sourceCatalog) blobRelease(ctx context.Context, source Source, plugin Plugin) (*Release, *Match, string, error) {
	project, channel, _ := strings.Cut(source.Project, "/")
	var result struct {
		Success bool `json:"success"`
		Data    struct {
			Project  string `json:"projectName"`
			Channel  string `json:"releaseChannel"`
			Build    int64  `json:"buildId"`
			Checksum string `json:"checksum"`
		} `json:"data"`
	}
	if err := c.get(ctx, source.Provider, blobAPI, "/builds/"+source.Project+"/latest", &result); err != nil {
		return nil, nil, "", err
	}
	build := result.Data
	if !result.Success || !strings.EqualFold(build.Project, project) || !strings.EqualFold(build.Channel, channel) || build.Build <= 0 {
		return nil, nil, "", nil
	}
	number := strconv.FormatInt(build.Build, 10)
	release := &Release{Version: build.Channel + " #" + number, URL: source.URL, Download: "https://blob.build/dl/" + source.Project + "/" + number,
		Artifact: project + ".jar", SHA256: build.Checksum}
	var match *Match
	if plugin.SHA256 != "" && strings.EqualFold(plugin.SHA256, build.Checksum) {
		match = &Match{Source: source, Version: release.Version, Asset: project + ".jar", Digest: "SHA-256"}
	}
	return release, match, "build-channel", nil
}

func (c *sourceCatalog) luckPermsRelease(ctx context.Context, source Source) (*Release, error) {
	var version struct {
		Version   string `json:"version"`
		Timestamp int64  `json:"versionTimestamp"`
	}
	if err := c.get(ctx, source.Provider, luckPermsAPI, "/version", &version); err != nil || version.Version == "" || version.Timestamp <= 0 {
		return nil, err
	}
	var files struct {
		Downloads map[string]string `json:"downloads"`
	}
	release := &Release{Version: version.Version, Published: time.UnixMilli(version.Timestamp), URL: source.URL}
	if c.get(ctx, source.Provider, luckPermsAPI, "/downloads", &files) == nil {
		file, err := url.Parse(files.Downloads["bukkit"])
		if err == nil && file.Scheme == "https" && file.Host == "download.luckperms.net" && file.User == nil &&
			path.Base(file.Path) == "LuckPerms-Bukkit-"+version.Version+".jar" {
			release.Download = file.String()
			release.Artifact = path.Base(file.Path)
		}
	}
	return release, nil
}

func validSpigotVersion(value string) bool {
	return value != "" && len(value) <= 100 && !strings.ContainsAny(value, "<>\r\n") &&
		strings.ContainsFunc(value, unicode.IsDigit) && !strings.Contains(strings.ToLower(value), "invalid resource")
}
