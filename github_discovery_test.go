package main

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestGitHubDiscoveryJarMetadata(t *testing.T) {
	data := jarBytes(t, map[string]string{
		"plugin.yml":           "name: Example\nversion: 1.0\nmain: io.github.Dev.Example\nauthors: [First, Alice]\nwebsite: https://github.com/Publisher\n",
		"META-INF/MANIFEST.MF": "Implementation-Title: RealName\r\nImplementation-Vendor: Vendor\r\n",
		"META-INF/maven/com.github.Builder/example/pom.properties": "",
		"META-INF/maven/com.github.Other/library/pom.properties":   "",
	})
	var p Plugin
	if err := inspectJarMetadata(bytes.NewReader(data), int64(len(data)), &p); err != nil {
		t.Fatal(err)
	}
	weak := githubRepository{FullName: "Someone/Example", Language: "Java", Topics: []string{"paper-plugin"}}
	for repo, reason := range map[string]string{
		"alice/Example": "plugin author", "Publisher/Example": "linked GitHub profile",
		"Dev/Example": "main class", "Builder/Example": "Maven group", "Vendor/RealName": "manifest vendor",
	} {
		plugin := p
		suggestGitHub(&plugin, []githubRepository{weak, {FullName: repo}})
		if len(plugin.Suggestions) != 1 || plugin.Suggestions[0].Project != repo || !strings.Contains(plugin.Suggestions[0].Evidence, reason) {
			t.Errorf("%s: %+v", repo, plugin.Suggestions)
		}
	}
	suggestGitHub(&p, []githubRepository{{FullName: "Other/Example"}, {FullName: "Alice/Example-Addon"}, {FullName: "Alice/Example", Fork: true}, {FullName: "Alice/Example", Archived: true}, {FullName: "Alice/Example", Private: true}, {FullName: "Alice/Example", Disabled: true}, {FullName: "Alice/../Example"}})
	if len(p.Suggestions) != 0 {
		t.Fatal(p.Suggestions)
	}
	suggestGitHub(&p, []githubRepository{weak, weak})
	if len(p.Suggestions) != 1 || !strings.Contains(p.Suggestions[0].Evidence, "Author unverified") {
		t.Fatal(p.Suggestions)
	}
}

func TestGitHubRejectsAmbiguousProjects(t *testing.T) {
	for _, repos := range [][]githubRepository{
		{{FullName: "A/Example"}, {FullName: "B/Example"}},
		{{FullName: "Org/Example", Language: "Java"}, {FullName: "Else/Example", Language: "Kotlin", Description: "Minecraft plugin"}},
		{{FullName: "Other/Example", Language: "Java"}},
	} {
		p := Plugin{Name: "Example", Authors: []string{"A", "B"}}
		suggestGitHub(&p, repos)
		if len(p.Suggestions) != 0 {
			t.Fatal(p.Suggestions)
		}
	}
}

func TestGitHubDiscoveryBatchesAndIsolatesLimits(t *testing.T) {
	c := newSourceCatalog()
	c.configureCredentials(credentialValues{"github": "test"})
	c.beginScan()
	calls := 0
	c.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "api.github.com" || r.Header.Get("Authorization") != "Bearer test" {
			t.Fatalf("unexpected authorization for %s", r.URL)
		}
		if r.URL.Path == "/search/repositories" {
			if got := r.URL.Query().Get("q"); got != "alpha OR beta in:name is:public fork:false" {
				t.Fatal(got)
			}
			return &http.Response{StatusCode: 403, Header: http.Header{"X-Ratelimit-Remaining": {"0"}}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}
		if r.URL.Path != "/repos/Owner/Linked/releases" {
			t.Fatal(r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	})
	ps := []Plugin{
		{Key: "beta", Name: "Beta"}, {Key: "alpha", Name: "Alpha", Authors: []string{"Some Author"}},
		{Key: "dup", Name: "Duplicate", Duplicate: true}, {Name: "Incomplete"},
		{Key: "local", Name: "Local", Choice: &Source{Provider: "Local"}},
		{Key: "linked", Name: "Linked", Suggestions: []Source{{Provider: "GitHub", Project: "Owner/Linked"}}},
	}
	c.discoverGitHub(t.Context(), ps)
	c.discoverGitHub(t.Context(), ps)
	var releases []any
	if err := c.get(t.Context(), "GitHub", githubAPI, "/repos/Owner/Linked/releases", &releases); err != nil || calls != 2 {
		t.Fatalf("calls %d, release error %v", calls, err)
	}
}
