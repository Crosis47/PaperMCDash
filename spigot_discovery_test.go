package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestSpigotOfficialHintRequiresMcMMOIdentity(t *testing.T) {
	for _, p := range []Plugin{
		{Name: "CustomMCMMOAnvils", Main: "com.gmail.nossr50.mcMMO"},
		{Name: "mcMMO", Main: "example.Addon"},
	} {
		if sources := suggestedSources(p); len(sources) != 0 {
			t.Errorf("unexpected match for %s: %+v", p.Name, sources)
		}
	}
	p := Plugin{Name: "mcMMO", Main: "com.gmail.nossr50.mcMMO"}
	p.Suggestions = suggestedSources(p)
	rows := sourceListings(p, nil, nil)
	if len(rows) != 1 || rows[0].Project != "64348" || rows[0].Tracked || rows[0].Confirmed || rows[0].Match != nil {
		t.Fatalf("expected an unconfirmed official suggestion: %+v", rows)
	}
	choice := Source{Provider: "GitHub", Project: "mcMMO-Dev/mcMMO"}
	p.Choice = &choice
	rows = sourceListings(p, nil, nil)
	if len(rows) != 2 || !rows[0].Tracked || rows[1].Tracked {
		t.Fatalf("changed tracked source: %+v", rows)
	}
}

func TestSpigotDiscoveryBeyondFirstPage(t *testing.T) {
	c := fakeCatalog(t, "", map[string]string{
		"api.spiget.org/v2/search/resources/mcMMO": "[" + strings.Repeat(`{"id":1,"name":"mcMMO Rewards"},`, 29) +
			`{"id":64348,"name":"[Official] mcMMO - Original Author Returns!","author":{"id":480136},"links":{"additionalInformation":"https://mcmmo.org"}},
			{"id":2,"name":"mcMMO - Web Stats"},
			{"id":3,"name":"mcMMO | Add-on","links":{"additionalInformation":"https://mcmmo.org"}},
			{"id":4,"name":"mcMMO"}]`,
		"api.spiget.org/v2/authors/480136": `{"id":480136,"name":"nossr50"}`,
	})
	c.beginScan()
	transport := c.client.Transport
	c.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/search/") && r.URL.Query().Get("size") != "100" {
			t.Errorf("small search window: %s", r.URL)
		}
		return transport.RoundTrip(r)
	})
	p := Plugin{Name: "mcMMO", Authors: []string{"Nossr50"}, Website: "https://www.mcmmo.org/"}
	c.discoverSpigot(t.Context(), &p, "mcmmo")
	if len(p.Suggestions) != 1 || p.Suggestions[0].Project != "64348" || !strings.Contains(p.Suggestions[0].Evidence, "website") || !strings.Contains(p.Suggestions[0].Evidence, "nossr50") {
		t.Fatalf("wrong ranked suggestions: %+v", p.Suggestions)
	}
}

func TestSpigotSubtitleNeedsPublisherEvidence(t *testing.T) {
	c := fakeCatalog(t, "", map[string]string{
		"api.spiget.org/v2/search/resources/Example": `[{"id":10,"name":"[1.21+] Example | A server tool","author":{"id":12},"links":{"additionalInformation":"https://example.org/tool"}}]`,
		"api.spiget.org/v2/authors/12":               `{"id":12,"name":"Publisher"}`,
	})
	c.beginScan()
	for _, tc := range []struct {
		plugin Plugin
		want   int
	}{
		{Plugin{}, 0},
		{Plugin{Authors: []string{"Publisher"}}, 1},
		{Plugin{Main: "com.publisher.example.Main"}, 1},
		{Plugin{Website: "http://www.example.org/tool/"}, 1},
		{Plugin{Website: "https://example.org/other", Main: "com.other.Publisher"}, 0},
	} {
		p := tc.plugin
		p.Name = "Example"
		c.discoverSpigot(t.Context(), &p, "example")
		if len(p.Suggestions) != tc.want {
			t.Errorf("unexpected suggestions for %+v", p)
		}
	}
}

func TestSpigotAmbiguousNamesStaySuggestions(t *testing.T) {
	c := fakeCatalog(t, "", map[string]string{
		"api.spiget.org/v2/search/resources/Example": `[{"id":10,"name":"Example"},{"id":11,"name":"EXAMPLE"},{"id":12,"name":"ExampleRewards"}]`,
	})
	c.beginScan()
	p := Plugin{Name: "Example"}
	c.discoverSpigot(t.Context(), &p, "example")
	listings := sourceListings(p, nil, nil)
	if len(listings) != 2 || listings[0].Project != "10" || listings[1].Project != "11" || listings[0].Tracked || listings[1].Tracked {
		t.Fatalf("expected both tied results to remain suggestions: %+v", listings)
	}
}
