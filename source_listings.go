package main

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

func sourceID(source Source, modrinthIDs map[string]string) string {
	if slices.Contains([]string{"Publisher website", "Jenkins", "Maven", "Direct JAR"}, source.Provider) {
		return source.Provider + ":" + source.URL
	}
	project := strings.ToLower(source.Project)
	if source.Provider == "Modrinth" && modrinthIDs[project] != "" {
		project = strings.ToLower(modrinthIDs[project])
	}
	return source.Provider + ":" + project
}

func sourceListings(plugin Plugin, mirror *Match, modrinthIDs map[string]string) []SourceListing {
	var listings []SourceListing
	positions := make(map[string]int)
	add := func(source Source) *SourceListing {
		key := sourceID(source, modrinthIDs)
		if position, exists := positions[key]; exists {
			return &listings[position]
		}
		if source.Provider == "Modrinth" {
			if id := modrinthIDs[strings.ToLower(source.Project)]; id != "" {
				source.Project, source.URL = id, modrinthSource(id).URL
			}
		}
		positions[key] = len(listings)
		listings = append(listings, SourceListing{Source: source})
		return &listings[len(listings)-1]
	}
	if plugin.Choice != nil && plugin.Choice.Provider != "Local" {
		listing := add(*plugin.Choice)
		listing.Confirmed = true
	}
	for _, match := range []*Match{plugin.Match, mirror} {
		if match != nil {
			add(match.Source).Match = match
		}
	}
	for _, source := range plugin.Suggestions {
		listing := add(source)
		if listing.Evidence == "" {
			listing.Evidence = source.Evidence
		}
	}
	markTracked(listings, trackedSource(plugin), modrinthIDs)
	return listings
}

func markTracked(listings []SourceListing, tracked *Source, modrinthIDs map[string]string) {
	for i := range listings {
		listings[i].Tracked = tracked != nil && sourceID(listings[i].Source, modrinthIDs) == sourceID(*tracked, modrinthIDs)
	}
}

type pluginDiscovery struct {
	mirror      *Match
	modrinthIDs map[string]string
}

func canDiscover(plugin *Plugin) bool {
	return plugin.Key != "" && !plugin.Duplicate && (plugin.Choice == nil || plugin.Choice.Provider != "Local")
}

func (c *sourceCatalog) discoverPlugin(ctx context.Context, plugin *Plugin) pluginDiscovery {
	if !canDiscover(plugin) {
		return pluginDiscovery{}
	}
	mirror := plugin.Match
	if mirror == nil || plugin.Choice == nil || plugin.Choice.Provider == "GeyserMC" {
		c.identifyGeyser(ctx, plugin)
	}
	c.discover(ctx, plugin, mirror)
	return pluginDiscovery{mirror, c.modrinthLinks(ctx, plugin, mirror)}
}

func (c *sourceCatalog) checkPlugin(ctx context.Context, plugin *Plugin, discovery pluginDiscovery, minecraft string) {
	modrinthIDs := discovery.modrinthIDs
	plugin.Sources = sourceListings(*plugin, discovery.mirror, modrinthIDs)
	if !canDiscover(plugin) {
		return
	}
	for i := range plugin.Sources {
		listing := &plugin.Sources[i]
		c.checkRelease(ctx, *plugin, listing, minecraft)
		if listing.Release != nil && (listing.ReleaseState == "comparison-unknown" || listing.ReleaseState == "newer-release" || listing.ReleaseState == "compatibility-unknown") {
			installed := listing.installedVersion(plugin.Version)
			switch {
			case sameVersion(plugin.Name, installed, listing.Release.Version):
				listing.ReleaseState = "same-version"
			case compareReleaseVersion(plugin.Name, installed, listing.Release.Version) > 0:
				listing.ReleaseState = "installed-newer"
			}
		}
		if plugin.Match == nil && listing.Match != nil {
			plugin.Match = listing.Match
		}
	}
	markTracked(plugin.Sources, trackedSource(*plugin), modrinthIDs)
	slices.SortStableFunc(plugin.Sources, func(a, b SourceListing) int { return sourceRank(a) - sourceRank(b) })
	for _, listing := range plugin.Sources {
		if listing.Tracked {
			plugin.ReleaseState = listing.ReleaseState
			if !slices.Contains([]string{"no-release", "version-required", "prerelease-only"}, listing.ReleaseState) {
				plugin.Release = listing.Release
			}
			break
		}
	}
}

func sourceRank(listing SourceListing) int {
	switch {
	case listing.Tracked:
		return 0
	case listing.Match != nil:
		return 1
	case strings.Contains(listing.Evidence, "matches the plugin name"):
		return 3
	default:
		return 2
	}
}

func (c *sourceCatalog) modrinthLinks(ctx context.Context, plugin *Plugin, mirror *Match) map[string]string {
	var known []Source
	if plugin.Choice != nil && plugin.Choice.Provider == "Modrinth" {
		known = append(known, *plugin.Choice)
	}
	if mirror != nil && mirror.Source.Provider == "Modrinth" {
		known = append(known, mirror.Source)
	}
	for _, source := range plugin.Suggestions {
		if source.Provider == "Modrinth" {
			known = append(known, source)
		}
	}
	if len(known) == 0 {
		return nil
	}
	ids := make([]string, 0, len(known))
	for _, source := range known {
		if !slices.Contains(ids, source.Project) {
			ids = append(ids, source.Project)
		}
	}
	slices.Sort(ids)
	encoded, _ := json.Marshal(ids)
	query := url.Values{"ids": {string(encoded)}}
	var projects []struct {
		ID     string `json:"id"`
		Slug   string `json:"slug"`
		Source string `json:"source_url"`
		Issues string `json:"issues_url"`
	}
	if err := c.get(ctx, "Modrinth", modrinthAPI, "/projects?"+query.Encode(), &projects); err != nil {
		return nil
	}
	aliases := make(map[string]string)
	for _, project := range projects {
		if !sourceSegment.MatchString(project.ID) || !sourceSegment.MatchString(project.Slug) ||
			(!slices.Contains(ids, project.ID) && !slices.ContainsFunc(ids, func(id string) bool { return strings.EqualFold(id, project.Slug) })) {
			continue
		}
		aliases[strings.ToLower(project.ID)] = project.ID
		aliases[strings.ToLower(project.Slug)] = project.ID
		for _, link := range []string{project.Source, project.Issues} {
			if source, ok := projectSource(link); ok && source.Provider != "Modrinth" {
				addEvidence(plugin, source, "Linked by the Modrinth project")
			}
		}
	}
	return aliases
}
