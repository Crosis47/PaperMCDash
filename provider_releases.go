package main

import (
	"context"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (c *sourceCatalog) checkRelease(ctx context.Context, plugin Plugin, listing *SourceListing, minecraft string) {
	source := listing.Source
	var release, latest *Release
	var err error
	state := "compatibility-unknown"
	switch source.Provider {
	case "Voxel":
		release, state, err = c.voxelRelease(ctx, source)
	case "Guizhan Resources":
		release, latest, listing.Match, state, err = c.guizhanRelease(ctx, source, plugin, minecraft)
	case "LuckPerms":
		release, err = c.luckPermsRelease(ctx, source)
	case "Jenkins", "Maven":
		if !listing.Confirmed {
			listing.ReleaseState = "listing-only"
			return
		}
		if source.Provider == "Jenkins" {
			release, state, err = c.jenkinsRelease(ctx, source, plugin)
		} else {
			release, err = c.mavenRelease(ctx, source)
		}
	case "Blob Builds":
		release, listing.Match, state, err = c.blobRelease(ctx, source, plugin)
	case "Publisher website", "ModRepo", "BuiltByBit", "MineBBS", "HiMCBBS", "MCModels":
		listing.ReleaseState = "listing-only"
		return
	case "Modrinth":
		release, latest, state, err = c.modrinthRelease(ctx, source, listing.Match, minecraft)
	case "Hangar":
		release, latest, listing.Match, state, err = c.hangarRelease(ctx, source, plugin.SHA256, minecraft)
	case "GitHub":
		release, listing.Match, err = c.githubRelease(ctx, source, plugin.SHA256)
		if release != nil && listing.Match != nil && release.Version == listing.Match.Version {
			state = "current"
		}
	case "SpigotMC":
		var version struct {
			Name string `json:"name"`
			Date int64  `json:"releaseDate"`
		}
		err = c.get(ctx, "SpigotMC", spigetAPI, "/resources/"+source.Project+"/versions/latest", &version)
		if version.Date > 0 && version.Name != "" {
			release = &Release{Version: version.Name, Published: time.Unix(version.Date, 0), URL: source.URL + "/updates"}
		}
		if release == nil {
			var label string
			err = c.get(ctx, "SpigotMC", spigotVersionAPI, "/update.php?resource="+source.Project, &label)
			if validSpigotVersion(label) {
				release = &Release{Version: label, URL: source.URL + "/updates"}
			}
		}
	case "BukkitDev":
		release, err = c.bukkitRelease(ctx, source, source.Project)
	case "CurseForge":
		category, slug, _ := strings.Cut(source.Project, "/")
		if c.credentials["curseforge"] != "" {
			release, latest, state, err = c.curseRelease(ctx, source, slug, minecraft)
			if release == nil && category == "bukkit-plugins" {
				release, err = c.bukkitRelease(ctx, source, slug)
				state = "compatibility-unknown"
			}
		} else if category == "bukkit-plugins" {
			release, err = c.bukkitRelease(ctx, source, slug)
		} else {
			listing.ReleaseState = "api-key-required"
			return
		}
	case "GitLab", "Codeberg":
		release, err = c.repositoryRelease(ctx, source)
	case "GeyserMC":
		if project := geyserHint(plugin); project != source.Project {
			return
		}
		var build geyserBuild
		build, err = c.geyserBuild(ctx, source.Project, "latest", "latest")
		file := build.Files["spigot"]
		if build.Project == source.Project && build.Number > 0 && file.Name != "" {
			release = &Release{Version: numericBuild(build.Version, build.Number), Published: build.Date, URL: source.URL}
			if plugin.SHA256 != "" && strings.EqualFold(file.SHA256, plugin.SHA256) {
				state = "current"
				listing.Match = &Match{Source: source, Version: release.Version, Asset: file.Name, Digest: "SHA-256", Date: build.Date}
			}
		}
	default:
		return
	}
	switch {
	case err != nil:
		listing.ReleaseState = "check-failed"
	case release == nil && state == "no-release":
		listing.ReleaseState = state
	case release == nil:
		listing.ReleaseState = "no-published-release"
	default:
		release.Provider = source.Provider
		if release.Compatibility == "" {
			release.Compatibility = "unknown"
		}
		listing.Release, listing.ReleaseState = release, state
		if latest != nil && latest.Published.After(release.Published) &&
			(latest.Version != release.Version || latest.URL != release.URL) {
			latest.Provider = source.Provider
			listing.LatestRelease = latest
		}
	}
}

func (c *sourceCatalog) modrinthRelease(ctx context.Context, source Source, match *Match, minecraft string) (*Release, *Release, string, error) {
	path := "/project/" + url.PathEscape(source.Project) + "/version?"
	query := url.Values{"include_changelog": {"false"}, "loaders": {`["paper","spigot","bukkit"]`}}
	var versions []modrinthVersion
	if err := c.get(ctx, "Modrinth", modrinthAPI, path+query.Encode(), &versions); err != nil {
		return nil, nil, "", err
	}
	var latest *Release
	if candidate := selectModrinthVersion(versions, match, "", true); candidate.ID != "" {
		latest = modrinthReleaseLink(candidate)
		latest.Compatibility = minecraftCompatibility(candidate.Minecraft, minecraft)
	}
	if minecraft != "" {
		if release, state := chooseRelease(versions, match, minecraft); release != nil {
			release.Compatibility = "compatible"
			return release, latest, state, nil
		}
		if preview := selectModrinthVersion(versions, match, minecraft, false); preview.ID != "" {
			release := modrinthReleaseLink(preview)
			release.Compatibility = "compatible"
			return release, latest, "prerelease-only", nil
		}
	}
	if latest == nil {
		if preview := selectModrinthVersion(versions, match, "", false); preview.ID != "" {
			release := modrinthReleaseLink(preview)
			release.Compatibility = minecraftCompatibility(preview.Minecraft, minecraft)
			return release, nil, "prerelease-only", nil
		}
	}
	return latest, nil, releaseCompatibilityState(latest, minecraft), nil
}

func (c *sourceCatalog) hangarRelease(ctx context.Context, source Source, sha256, minecraft string) (*Release, *Release, *Match, string, error) {
	owner, slug, _ := strings.Cut(source.Project, "/")
	endpoint := "/projects/" + url.PathEscape(slug)
	var project hangarProject
	if err := c.get(ctx, "Hangar", hangarAPI, endpoint, &project); err != nil {
		return nil, nil, nil, "", err
	}
	if !strings.EqualFold(project.Namespace.Owner, owner) || !strings.EqualFold(project.Namespace.Slug, slug) {
		return nil, nil, nil, "no-release", nil
	}
	var versions struct {
		Result []struct {
			Name      string    `json:"name"`
			Published time.Time `json:"createdAt"`
			Channel   struct {
				Name string `json:"name"`
			} `json:"channel"`
			Platforms map[string][]string `json:"platformDependencies"`
			Downloads map[string]struct {
				File struct {
					Name   string `json:"name"`
					SHA256 string `json:"sha256Hash"`
				} `json:"fileInfo"`
				External string `json:"externalUrl"`
			} `json:"downloads"`
		} `json:"result"`
	}
	if err := c.get(ctx, "Hangar", hangarAPI, endpoint+"/versions?limit=25&platform=PAPER", &versions); err != nil {
		return nil, nil, nil, "", err
	}
	var latest, compatible *Release
	var match *Match
	for _, version := range versions.Result {
		artifact, exists := version.Downloads["PAPER"]
		if !exists || version.Name == "" || version.Published.IsZero() || (!isPluginAsset(artifact.File.Name, "") && artifact.External == "") {
			continue
		}
		if sha256 != "" && strings.EqualFold(sha256, artifact.File.SHA256) {
			match = &Match{Source: source, Version: version.Name, Asset: artifact.File.Name, Digest: "SHA-256", Date: version.Published}
		}
		if !slices.Contains([]string{"release", "stable", "default"}, strings.ToLower(version.Channel.Name)) {
			continue
		}
		release := &Release{Version: version.Name, Published: version.Published, URL: source.URL + "/versions/" + url.PathEscape(version.Name)}
		release.Compatibility = minecraftCompatibility(version.Platforms["PAPER"], minecraft)
		if latest == nil || release.Published.After(latest.Published) {
			latest = release
		}
		if release.Compatibility == "compatible" && (compatible == nil || release.Published.After(compatible.Published)) {
			compatible = release
		}
	}
	if compatible != nil {
		status := "comparison-unknown"
		if match != nil {
			switch {
			case match.Version == compatible.Version:
				status = "current"
			case compatible.Published.After(match.Date):
				status = "newer-release"
			default:
				status = "installed-newer"
			}
		}
		return compatible, latest, match, status, nil
	}
	return latest, nil, match, releaseCompatibilityState(latest, minecraft), nil
}

func (c *sourceCatalog) githubRelease(ctx context.Context, source Source, sha256 string) (*Release, *Match, error) {
	var releases []struct {
		Tag        string    `json:"tag_name"`
		Published  time.Time `json:"published_at"`
		Draft      bool      `json:"draft"`
		Prerelease bool      `json:"prerelease"`
		Assets     []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	if err := c.get(ctx, "GitHub", githubAPI, "/repos/"+source.Project+"/releases?per_page=20", &releases); err != nil {
		return nil, nil, err
	}
	var latest *Release
	var match *Match
	for _, version := range releases {
		if version.Draft || version.Tag == "" || version.Published.IsZero() {
			continue
		}
		for _, artifact := range version.Assets {
			if !isPluginAsset(artifact.Name, "") {
				continue
			}
			if sha256 != "" && strings.EqualFold(artifact.Digest, "sha256:"+sha256) {
				match = &Match{Source: source, Version: version.Tag, Asset: artifact.Name, Digest: "SHA-256", Date: version.Published}
			}
			if !version.Prerelease && (latest == nil || version.Published.After(latest.Published)) {
				latest = &Release{Version: version.Tag, Published: version.Published, URL: source.URL + "/releases/tag/" + url.PathEscape(version.Tag)}
			}
		}
	}
	return latest, match, nil
}

func (c *sourceCatalog) bukkitRelease(ctx context.Context, source Source, slug string) (*Release, error) {
	projects, err := c.bukkitProjects(ctx, slug)
	if err != nil {
		return nil, err
	}
	var id int64
	for _, project := range projects {
		if strings.EqualFold(project.Slug, slug) {
			id = project.ID
			break
		}
	}
	if id <= 0 {
		return nil, nil
	}
	var files []struct {
		Name     string `json:"name"`
		FileName string `json:"fileName"`
		Date     string `json:"dateReleased"`
		Channel  string `json:"releaseType"`
	}
	if err := c.get(ctx, "BukkitDev", bukkitAPI, "/files?projectIds="+strconv.FormatInt(id, 10), &files); err != nil {
		return nil, err
	}
	var latest *Release
	for _, file := range files {
		if file.Channel != "release" || !isPluginAsset(file.FileName, "") {
			continue
		}
		value, ok := strings.CutPrefix(file.Date, "/Date(")
		if !ok {
			continue
		}
		value = strings.TrimSuffix(value, ")/")
		milliseconds, err := strconv.ParseInt(value, 10, 64)
		if err != nil || milliseconds <= 0 {
			continue
		}
		date := time.UnixMilli(milliseconds)
		if latest == nil || date.After(latest.Published) {
			latest = &Release{Version: file.Name, Published: date, URL: source.URL + "/files"}
		}
	}
	return latest, nil
}

func (c *sourceCatalog) curseRelease(ctx context.Context, source Source, slug, minecraft string) (*Release, *Release, string, error) {
	projects, err := c.curseProjects(ctx, url.Values{"slug": {slug}})
	if err != nil {
		return nil, nil, "", err
	}
	var id int64
	for _, project := range projects {
		if actual, ok := projectSource(project.Links.Website); ok && actual.Provider == "CurseForge" && actual.Project == source.Project {
			id = project.ID
			break
		}
	}
	if id <= 0 {
		return nil, nil, "", nil
	}
	var files struct {
		Data []struct {
			ID           int64     `json:"id"`
			Name         string    `json:"displayName"`
			FileName     string    `json:"fileName"`
			Date         time.Time `json:"fileDate"`
			Channel      int       `json:"releaseType"`
			Available    bool      `json:"isAvailable"`
			GameVersions []string  `json:"gameVersions"`
		} `json:"data"`
	}
	query := url.Values{"pageSize": {"50"}}
	path := "/mods/" + strconv.FormatInt(id, 10) + "/files?" + query.Encode()
	if err := c.get(ctx, "CurseForge", curseForgeAPI, path, &files); err != nil {
		return nil, nil, "", err
	}
	var latest, compatible *Release
	for _, file := range files.Data {
		if file.ID <= 0 || !file.Available || file.Channel != 1 || !isPluginAsset(file.FileName, "") || file.Date.IsZero() {
			continue
		}
		release := &Release{Version: file.Name, Published: file.Date, URL: source.URL + "/files/" + strconv.FormatInt(file.ID, 10)}
		release.Compatibility = "unknown"
		if strings.HasPrefix(source.Project, "bukkit-plugins/") {
			release.Compatibility = minecraftCompatibility(file.GameVersions, minecraft)
		}
		if latest == nil || release.Published.After(latest.Published) {
			latest = release
		}
		if release.Compatibility == "compatible" && (compatible == nil || release.Published.After(compatible.Published)) {
			compatible = release
		}
	}
	if compatible != nil {
		return compatible, latest, "comparison-unknown", nil
	}
	return latest, nil, releaseCompatibilityState(latest, minecraft), nil
}

type repositoryAsset struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	DirectURL string `json:"direct_asset_url"`
}

func jarAsset(asset repositoryAsset) bool {
	if isPluginAsset(asset.Name, "") {
		return true
	}
	for _, value := range []string{asset.DirectURL, asset.URL} {
		if link, err := url.Parse(value); err == nil && isPluginAsset(path.Base(link.Path), "") {
			return true
		}
	}
	return false
}

func (c *sourceCatalog) repositoryRelease(ctx context.Context, source Source) (*Release, error) {
	var latest *Release
	if source.Provider == "GitLab" {
		var releases []struct {
			Tag    string    `json:"tag_name"`
			Date   time.Time `json:"released_at"`
			Assets struct {
				Links []repositoryAsset `json:"links"`
			} `json:"assets"`
		}
		path := "/projects/" + url.PathEscape(source.Project) + "/releases?per_page=20"
		if err := c.get(ctx, "GitLab", gitLabAPI, path, &releases); err != nil {
			return nil, err
		}
		for _, version := range releases {
			if version.Tag != "" && !version.Date.IsZero() && !version.Date.After(time.Now()) &&
				(latest == nil || version.Date.After(latest.Published)) && slices.ContainsFunc(version.Assets.Links, jarAsset) {
				latest = &Release{Version: version.Tag, Published: version.Date, URL: source.URL + "/-/releases/" + url.PathEscape(version.Tag)}
			}
		}
	} else {
		var releases []struct {
			Tag        string            `json:"tag_name"`
			Date       time.Time         `json:"published_at"`
			Draft      bool              `json:"draft"`
			Prerelease bool              `json:"prerelease"`
			Assets     []repositoryAsset `json:"assets"`
		}
		if err := c.get(ctx, "Codeberg", codebergAPI, "/repos/"+source.Project+"/releases?limit=20", &releases); err != nil {
			return nil, err
		}
		for _, version := range releases {
			if version.Tag != "" && !version.Date.IsZero() && !version.Draft && !version.Prerelease &&
				(latest == nil || version.Date.After(latest.Published)) && slices.ContainsFunc(version.Assets, jarAsset) {
				latest = &Release{Version: version.Tag, Published: version.Date, URL: source.URL + "/releases/tag/" + url.PathEscape(version.Tag)}
			}
		}
	}
	return latest, nil
}
