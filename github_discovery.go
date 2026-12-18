package main

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

type githubRepository struct {
	FullName    string   `json:"full_name"`
	Language    string   `json:"language"`
	Description string   `json:"description"`
	Topics      []string `json:"topics"`
	Fork        bool     `json:"fork"`
	Private     bool     `json:"private"`
	Disabled    bool     `json:"disabled"`
	Archived    bool     `json:"archived"`
}

var minecraftProject = regexp.MustCompile(`(?i)\b(minecraft|bukkit|spigot|papermc|paper-plugin|folia|craftbukkit)\b`)

func githubOwnerEvidence(p *Plugin, owner string) string {
	key := normalizedName(owner)
	if key == "" {
		return ""
	}
	for _, author := range p.Authors {
		if normalizedName(author) == key {
			return "plugin author"
		}
	}
	if normalizedName(p.Manifest["implementation-vendor"]) == key {
		return "manifest vendor"
	}
	for _, link := range []string{p.Website, p.DevURL} {
		u, err := url.Parse(link)
		if err == nil && strings.EqualFold(u.Hostname(), "github.com") && strings.EqualFold(strings.Trim(u.Path, "/"), owner) {
			return "linked GitHub profile"
		}
	}
	if githubPackageOwner(p.Main, key) {
		return "GitHub package in the main class"
	}
	for _, coord := range p.Maven {
		group, artifact, ok := strings.Cut(coord, ":")
		if ok && normalizedName(artifact) == normalizedName(p.Name) && githubPackageOwner(group, key) {
			return "plugin Maven group"
		}
	}
	return ""
}

func githubPackageOwner(pkg, owner string) bool {
	parts := strings.Split(pkg, ".")
	return len(parts) >= 3 && (parts[0] == "io" || parts[0] == "com") && parts[1] == "github" && normalizedName(parts[2]) == owner
}

func suggestGitHub(p *Plugin, repos []githubRepository) {
	var best Source
	rank := 0
	ambiguous := false
	pluginName := normalizedName(p.Name)
	title := normalizedName(p.Manifest["implementation-title"])
	var jvmProject string
	var competingProject bool
	for _, repo := range repos {
		if repo.Fork || repo.Private || repo.Disabled || repo.Archived {
			continue
		}
		owner, project, ok := strings.Cut(repo.FullName, "/")
		if !ok || !sourceSegment.MatchString(owner) || !sourceSegment.MatchString(project) {
			continue
		}
		name := normalizedName(project)
		if name == "" || (name != pluginName && name != title) {
			continue
		}
		score := 1
		evidence := "GitHub project name matches the plugin name"
		if name != pluginName {
			evidence = "GitHub project name matches the JAR manifest title"
		}
		if reason := githubOwnerEvidence(p, owner); reason != "" {
			score = 2
			evidence += " and the owner matches the " + reason
		} else {
			if name != pluginName || !slices.Contains([]string{"Java", "Kotlin", "Scala"}, repo.Language) {
				continue
			}
			// A competing project may omit Minecraft from its description.
			if jvmProject != "" && !strings.EqualFold(jvmProject, repo.FullName) {
				competingProject = true
			}
			jvmProject = repo.FullName
			if !minecraftProject.MatchString(repo.Description + " " + strings.Join(repo.Topics, " ")) {
				continue
			}
			evidence += " and mentions Minecraft or its server software. Author unverified."
		}
		if score == rank && !strings.EqualFold(best.Project, repo.FullName) {
			ambiguous = true
		}
		if score <= rank {
			continue
		}
		rank, ambiguous = score, false
		best = newSource("GitHub", repo.FullName, "https://github.com/")
		best.Evidence = evidence
	}
	if rank > 0 && !ambiguous && (rank > 1 || !competingProject) {
		p.Suggestions = appendSuggestion(p.Suggestions, best)
	}
}

// Search public repository names in batches. Keep author names, package paths,
// and all other evidence local. Never change a user's chosen source.
func (c *sourceCatalog) discoverGitHub(ctx context.Context, plugins []Plugin) {
	var terms []string
	targets := map[string][]*Plugin{}
	for i := range plugins {
		p := &plugins[i]
		if !canDiscover(p) || hasSuggestion(*p, "GitHub") {
			continue
		}
		for _, raw := range []string{p.Name, p.Manifest["implementation-title"]} {
			term := strings.TrimSpace(raw)
			if !sourceSegment.MatchString(term) {
				term = normalizedName(term)
			}
			if len(normalizedName(term)) < 3 || len(term) > 80 || !sourceSegment.MatchString(term) || strings.Contains(term, "..") {
				continue
			}
			term = strings.ToLower(term)
			if targets[term] == nil {
				terms = append(terms, term)
			}
			if !slices.Contains(targets[term], p) {
				targets[term] = append(targets[term], p)
			}
		}
	}
	slices.Sort(terms)
	candidates := map[*Plugin][]githubRepository{}
	for len(terms) > 0 {
		var batch []string
		size := 0
		for len(terms) > 0 && len(batch) < 6 && size+len(terms[0]) <= 215 {
			batch = append(batch, terms[0])
			size += len(terms[0]) + 6
			terms = terms[1:]
		}
		q := url.Values{"q": {strings.Join(batch, " OR ") + " in:name is:public fork:false"}, "per_page": {"100"}}
		var result struct {
			Items []githubRepository `json:"items"`
		}
		if err := c.get(ctx, "GitHub", githubAPI, "/search/repositories?"+q.Encode(), &result); err != nil {
			if ctx.Err() != nil {
				break
			}
			continue
		}
		seen := map[*Plugin]bool{}
		for _, term := range batch {
			for _, p := range targets[term] {
				if seen[p] {
					continue
				}
				seen[p] = true
				candidates[p] = append(candidates[p], result.Items...)
			}
		}
	}
	for p, repos := range candidates {
		suggestGitHub(p, repos)
	}
}
