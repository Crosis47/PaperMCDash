package main

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var (
	resourceID    = regexp.MustCompile(`(?:^|\.)([1-9][0-9]{0,14})$`)
	sourceSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
)

func projectSource(input string) (Source, bool) {
	link, err := url.Parse(strings.TrimSpace(input))
	if err != nil || (link.Scheme != "https" && link.Scheme != "http") || link.User != nil || link.Port() != "" || link.Opaque != "" {
		return Source{}, false
	}
	parts := strings.Split(strings.Trim(link.Path, "/"), "/")
	host := strings.ToLower(link.Hostname())
	if host == "geysermc.org" || host == "www.geysermc.org" {
		if parts[0] == "download" && geyserProject(link.Query().Get("project")) {
			return geyserSource(link.Query().Get("project")), true
		}
	}
	switch host {
	case "luckperms.net", "www.luckperms.net":
		if parts[0] == "" || parts[0] == "download" {
			return Source{Provider: "LuckPerms", Project: "luckperms", URL: "https://luckperms.net/download"}, true
		}
	case "modrepo.de", "dev.modrepo.de":
		if len(parts) >= 2 && parts[0] == "minecraft" && parts[1] == "voicechat" {
			return Source{Provider: "ModRepo", Project: "Simple Voice Chat", URL: "https://modrepo.de/minecraft/voicechat/downloads"}, true
		}
	}
	if len(parts) < 2 || !sourceSegment.MatchString(parts[0]) || !sourceSegment.MatchString(parts[1]) {
		return Source{}, false
	}
	if slices.Contains(releaseDownloadHosts["Jenkins"], host) {
		if job := jenkinsJob(parts); job != "" {
			return Source{Provider: "Jenkins", Project: job, URL: "https://" + host + "/" + job + "/"}, true
		}
	}
	switch host {
	case "repo.maven.apache.org", "repo1.maven.org", "repo.essentialsx.net":
		base := mavenCentralAPI
		if host == "repo.essentialsx.net" {
			base = essentialsMavenAPI
		}
		if project := mavenProject(parts, base); project != "" {
			return Source{Provider: "Maven", Project: project, URL: base + "/" + mavenPath(project) + "/"}, true
		}
	case "voxel.shop", "www.voxel.shop", "polymart.org", "www.polymart.org":
		if slices.Contains([]string{"product", "resource", "r"}, parts[0]) {
			if match := resourceID.FindStringSubmatch(parts[1]); match != nil {
				return newSource("Voxel", match[1], "https://voxel.shop/product/"), true
			}
		}
	case "resources.guizhanss.com":
		if parts[0] == "plugin" {
			return newSource("Guizhan Resources", parts[1], "https://resources.guizhanss.com/plugin/"), true
		}
	case "blob.build":
		if len(parts) >= 3 && (parts[0] == "dl" || parts[0] == "project") && sourceSegment.MatchString(parts[2]) {
			return newSource("Blob Builds", parts[1]+"/"+parts[2], "https://blob.build/project/"), true
		}
	case "builtbybit.com", "www.builtbybit.com", "mc-market.org", "www.mc-market.org":
		if parts[0] == "resources" && resourceID.MatchString(parts[1]) {
			return newSource("BuiltByBit", parts[1], "https://builtbybit.com/resources/"), true
		}
	case "minebbs.com", "www.minebbs.com", "craftbbs.com":
		if parts[0] == "resources" && resourceID.MatchString(parts[1]) {
			provider, base := "MineBBS", "https://www.minebbs.com/resources/"
			if host == "craftbbs.com" {
				provider, base = "HiMCBBS", "https://craftbbs.com/resources/"
			}
			return newSource(provider, parts[1], base), true
		}
	case "mcmodels.net", "www.mcmodels.net":
		if parts[0] == "products" && resourceID.MatchString(parts[1]) {
			project := parts[1]
			if len(parts) >= 3 && sourceSegment.MatchString(parts[2]) {
				project += "/" + parts[2]
			}
			return newSource("MCModels", project, "https://mcmodels.net/products/"), true
		}
	case "modrinth.com", "www.modrinth.com":
		if parts[0] == "plugin" || parts[0] == "mod" || parts[0] == "project" {
			return modrinthSource(parts[1]), true
		}
	case "hangar.papermc.io":
		return newSource("Hangar", parts[0]+"/"+parts[1], "https://hangar.papermc.io/"), true
	case "github.com", "www.github.com", "codeberg.org", "www.codeberg.org", "gitlab.com", "www.gitlab.com":
		provider, base := "GitHub", "https://github.com/"
		repoParts := parts[:2]
		if strings.HasSuffix(host, "codeberg.org") {
			provider, base = "Codeberg", "https://codeberg.org/"
		} else if strings.HasSuffix(host, "gitlab.com") {
			provider, base = "GitLab", "https://gitlab.com/"
			repoParts = parts
			if i := slices.Index(parts, "-"); i >= 0 {
				repoParts = parts[:i]
			}
		}
		if len(repoParts) < 2 {
			return Source{}, false
		}
		repoParts[len(repoParts)-1] = strings.TrimSuffix(repoParts[len(repoParts)-1], ".git")
		for _, segment := range repoParts {
			if !sourceSegment.MatchString(segment) {
				return Source{}, false
			}
		}
		return newSource(provider, strings.Join(repoParts, "/"), base), true
	case "spigotmc.org", "www.spigotmc.org":
		if parts[0] == "resources" {
			if match := resourceID.FindStringSubmatch(parts[1]); match != nil {
				return newSource("SpigotMC", match[1], "https://www.spigotmc.org/resources/"), true
			}
		}
	case "dev.bukkit.org", "dev.curseforge.com":
		if slices.Contains([]string{"projects", "bukkit-plugins", "server-mods"}, parts[0]) {
			return bukkitSource(parts[1]), true
		}
	case "www.curseforge.com", "curseforge.com", "legacy.curseforge.com":
		if len(parts) >= 3 && parts[0] == "minecraft" && sourceSegment.MatchString(parts[2]) &&
			slices.Contains([]string{"bukkit-plugins", "mc-mods"}, parts[1]) {
			return newSource("CurseForge", parts[1]+"/"+strings.ToLower(parts[2]), "https://www.curseforge.com/minecraft/"), true
		}
	case "download.geysermc.org":
		if len(parts) >= 3 && parts[0] == "v2" && parts[1] == "projects" && geyserProject(parts[2]) {
			return geyserSource(parts[2]), true
		}
	}
	return Source{}, false
}

func jenkinsJob(parts []string) string {
	var end int
	for end+1 < len(parts) && parts[end] == "job" && sourceSegment.MatchString(parts[end+1]) {
		end += 2
	}
	return strings.Join(parts[:end], "/")
}

func mavenProject(parts []string, base string) string {
	if len(parts) < 3 || !strings.HasSuffix(base, "/"+parts[0]) {
		return ""
	}
	parts = parts[1:]
	if parts[len(parts)-1] == "maven-metadata.xml" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) < 2 {
		return ""
	}
	for _, segment := range parts {
		if !sourceSegment.MatchString(segment) || strings.Contains(segment, "..") {
			return ""
		}
	}
	return strings.Join(parts[:len(parts)-1], ".") + ":" + parts[len(parts)-1]
}

func newSource(provider, project, base string) Source {
	return Source{Provider: provider, Project: project, URL: base + project}
}

func confirmedProjectSource(input string) (Source, bool) {
	if source, ok := projectSource(input); ok {
		return source, true
	}
	if source, ok := customSource(input, false); ok {
		return source, true
	}
	link, err := url.Parse(strings.TrimSpace(input))
	if err != nil || len(input) > 500 || link.Scheme != "https" || link.User != nil ||
		link.Port() != "" || link.Opaque != "" || !strings.Contains(link.Hostname(), ".") {
		return Source{}, false
	}
	link.Host = strings.ToLower(link.Host)
	return Source{Provider: "Publisher website", Project: link.Host, URL: link.String()}, true
}

func modrinthSource(project string) Source {
	return newSource("Modrinth", project, "https://modrinth.com/project/")
}

func bukkitSource(slug string) Source {
	return newSource("BukkitDev", strings.ToLower(slug), "https://dev.bukkit.org/projects/")
}

func geyserProject(project string) bool { return project == "floodgate" || project == "geyser" }

func geyserSource(project string) Source {
	return newSource("GeyserMC", project, "https://geysermc.org/download/?project=")
}

func geyserHint(plugin Plugin) string {
	name := normalizedName(plugin.Name)
	switch {
	case name == "floodgate" && plugin.Main == "org.geysermc.floodgate.SpigotPlugin":
		return "floodgate"
	case (name == "geyser" || name == "geyserspigot") && plugin.Main == "org.geysermc.geyser.platform.spigot.GeyserSpigotPlugin":
		return "geyser"
	default:
		return ""
	}
}

func suggestedSources(plugin Plugin) []Source {
	var sources []Source
	for _, hint := range []struct{ url, evidence string }{
		{plugin.Website, "Plugin descriptor website"},
		{plugin.DevURL, "Plugin descriptor dev-url"},
		{plugin.Manifest["implementation-url"], "JAR manifest implementation URL"},
		{strings.TrimPrefix(plugin.Manifest["scm-url"], "scm:git:"), "JAR manifest source URL"},
	} {
		if source, ok := projectSource(hint.url); ok {
			source.Evidence = hint.evidence
			sources = appendSuggestion(sources, source)
		}
	}
	if project := geyserHint(plugin); project != "" {
		source := geyserSource(project)
		source.Evidence = "Plugin name and Spigot entry point match GeyserMC's project"
		sources = appendSuggestion(sources, source)
	}
	if normalizedName(plugin.Name) == "extracontexts" && plugin.Main == "me.lucko.extracontexts.ExtraContextsPlugin" {
		source, _ := projectSource("https://ci.lucko.me/job/extracontexts/")
		source.Evidence = "ExtraContexts name and Java entry point match Luck's Jenkins job"
		sources = appendSuggestion(sources, source)
	}
	if normalizedName(plugin.Name) == "mcmmo" && plugin.Main == "com.gmail.nossr50.mcMMO" {
		source := sourceFromResource(64348)
		source.Evidence = "mcMMO name and Java entry point match the official SpigotMC project"
		sources = appendSuggestion(sources, source)
	}
	return sources
}

func appendSuggestion(sources []Source, source Source) []Source {
	if slices.ContainsFunc(sources, func(existing Source) bool { return strings.EqualFold(existing.URL, source.URL) }) {
		return sources
	}
	return append(sources, source)
}

func trackedSource(plugin Plugin) *Source {
	if plugin.Choice != nil {
		return plugin.Choice
	}
	if plugin.Match != nil {
		return &plugin.Match.Source
	}
	return nil
}

func normalizedName(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, value)
}

func sourceFromResource(id int64) Source {
	return newSource("SpigotMC", strconv.FormatInt(id, 10), "https://www.spigotmc.org/resources/")
}
