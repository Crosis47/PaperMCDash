package main

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type spigotHit struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Author struct {
		ID int64 `json:"id"`
	} `json:"author"`
	Links map[string]string `json:"links"`
}

var spigotDecoration = regexp.MustCompile(`(?i)\[(?:official|premium|free|paper|spigot|bukkit|folia|v?\d[\d. x+\-]*)\]`)
var spigotSubtitle = regexp.MustCompile(`\s+[–—:-]\s+|\s*[|•»➜]\s*`)
var spigotAddon = regexp.MustCompile(`(?i)\b(?:add[ -]?on|expansion|extension|hook|fork|bridge|integration|module|placeholders?|unofficial)\b`)

// Match a complete project name, never a substring such as "mcMMO" in
// "mcMMO Rewards". A subtitle requires independent publisher evidence.
func spigotTitleRank(title, name string) int {
	if normalizedName(title) == name {
		return 3
	}
	if spigotAddon.MatchString(title) {
		return 0
	}
	clean := spigotDecoration.ReplaceAllString(title, " ")
	if normalizedName(clean) == name {
		return 2
	}
	if parts := spigotSubtitle.Split(clean, 2); len(parts) == 2 && normalizedName(parts[0]) == name {
		return 1
	}
	return 0
}

// Compare project URLs locally. Never fetch links supplied in search results.
func spigotProjectLink(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return ""
	}
	host := strings.TrimPrefix(strings.ToLower(u.Host), "www.")
	return host + strings.TrimRight(u.EscapedPath(), "/")
}

func (hit spigotHit) matchesWebsite(plugin Plugin) bool {
	for _, raw := range []string{plugin.Website, plugin.DevURL, plugin.Manifest["implementation-url"]} {
		link := spigotProjectLink(raw)
		if link == "" {
			continue
		}
		for field, target := range hit.Links {
			// A bare domain in an arbitrary description link is too weak.
			if field != "additionalInformation" && !strings.Contains(link, "/") {
				continue
			}
			if spigotProjectLink(target) == link {
				return true
			}
		}
	}
	return false
}

func (c *sourceCatalog) discoverSpigot(ctx context.Context, plugin *Plugin, name string) {
	query := url.Values{"size": {"100"}, "field": {"name"}, "fields": {"id,name,author,links"}}
	path := "/search/resources/" + url.PathEscape(strings.TrimSpace(plugin.Name)) + "?" + query.Encode()
	var hits []spigotHit
	if c.get(ctx, "SpigotMC", spigetAPI, path, &hits) != nil {
		return
	}
	type candidate struct {
		id, author int64
		score      int
		evidence   string
	}
	var candidates []candidate
	for _, hit := range hits {
		rank := spigotTitleRank(hit.Name, name)
		if hit.ID <= 0 || rank == 0 {
			continue
		}
		item := candidate{id: hit.ID, author: hit.Author.ID, score: rank, evidence: "SpigotMC title matches the plugin name: " + hit.Name}
		if hit.matchesWebsite(*plugin) {
			item.score += 8
			item.evidence += " · Project website matches"
		}
		candidates = append(candidates, item)
	}
	// Bound extra provider requests even when the search is ambiguous.
	byScore := func(a, b candidate) int { return b.score - a.score }
	slices.SortStableFunc(candidates, byScore)
	budget := 3
	for i := range candidates {
		item := &candidates[i]
		// An unambiguous name already qualifies without an author lookup.
		if len(candidates) == 1 && item.score >= 2 {
			break
		}
		if budget == 0 || item.author <= 0 || len(plugin.Authors) == 0 && plugin.Main == "" {
			continue
		}
		budget--
		var author struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		}
		if c.get(ctx, "SpigotMC", spigetAPI, "/authors/"+strconv.FormatInt(item.author, 10), &author) != nil || author.ID != item.author || author.Name == "" {
			continue
		}
		if slices.ContainsFunc(plugin.Authors, func(s string) bool { return strings.EqualFold(strings.TrimSpace(s), author.Name) }) {
			item.score += 4
			item.evidence += " · Author matches " + author.Name
		} else if publisherPackage(plugin.Main, author.Name) {
			item.score += 2
			item.evidence += " · Publisher matches Java package"
		}
	}
	slices.SortStableFunc(candidates, byScore)
	for i, item := range candidates {
		if i >= 3 || item.score < 2 || item.score < candidates[0].score {
			break
		}
		addEvidence(plugin, sourceFromResource(item.id), item.evidence)
	}
}

func publisherPackage(main, author string) bool {
	// Ignore the class name and generic package components such as "com".
	parts := strings.Split(main, ".")
	return len(author) >= 4 && len(parts) >= 3 && slices.ContainsFunc(parts[1:len(parts)-1], func(part string) bool {
		return strings.EqualFold(part, author)
	})
}
