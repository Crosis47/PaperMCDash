package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExactGitHubReleaseOverridesStaleDescriptor(t *testing.T) {
	hash := strings.Repeat("a", 64)
	const project = "Seblax/trashcan-plugin"
	source := Source{Provider: "GitHub", Project: project, URL: "https://github.com/" + project}
	check := func(newHash string) Plugin {
		older := `{"tag_name":"1.2.3v","published_at":"2026-01-01T00:00:00Z","assets":[{"name":"trashcan-1.2.3.jar","digest":"sha256:` + hash + `","browser_download_url":"https://github.com/Seblax/trashcan-plugin/releases/download/1.2.3v/trashcan-1.2.3.jar"}]}`
		if newHash != "" {
			older = `{"tag_name":"1.2.4","published_at":"2026-02-01T00:00:00Z","assets":[{"name":"trashcan-1.2.4.jar","digest":"sha256:` + newHash + `"}]},` + older
		}
		catalog := fakeCatalog(t, "", map[string]string{"api.github.com/repos/" + project + "/releases": "[" + older + "]"})
		p := Plugin{Key: "trashcan", Name: "trashcan", Filename: "trashcan-1.2.3.jar", Version: "1.2.2", SHA256: hash, Choice: &source}
		catalog.checkPlugin(t.Context(), &p, pluginDiscovery{}, "26.3")
		return p
	}
	for _, tc := range []struct{ hash, want string }{{"", "1.2.3v"}, {hash, "1.2.4"}} {
		p := check(tc.hash)
		if p.Version != "1.2.2" || p.ReleaseState != "current" || p.Sources[0].installedVersion(p.Version) != tc.want || len(availableUpdates([]Plugin{p})) != 0 {
			t.Fatalf("identical file should be current under %s: %+v", tc.want, p)
		}
	}
	p := check(strings.Repeat("b", 64))
	got := availableUpdates([]Plugin{p})
	if len(got) != 1 || got[0].Current != "1.2.3v" || got[0].Release.Version != "1.2.4" {
		t.Fatalf("a different newer file must still be offered: %+v", got)
	}
}

func TestExactFileExcludesFinalUpdateCandidate(t *testing.T) {
	p := Plugin{Key: "example", Version: "1.0", SHA256: strings.Repeat("a", 64), SHA512: strings.Repeat("b", 128)}
	for _, r := range []*Release{
		{Version: "2.0", SHA256: strings.ToUpper(p.SHA256)},
		{Version: "2.0", SHA512: p.SHA512},
		{Version: "2.0", Artifacts: []repositoryDownload{{Name: "example.jar", SHA256: p.SHA256}}},
	} {
		for _, listing := range []SourceListing{
			{Tracked: true, Release: r, ReleaseState: "newer-release"},
			{Tracked: true, Release: r, ReleaseState: "compatibility-unknown"},
			{Tracked: true, Release: &Release{Version: "1.0"}, LatestRelease: r, ReleaseState: "current"},
		} {
			p.Sources = []SourceListing{listing}
			if got := availableUpdates([]Plugin{p}); len(got) != 0 {
				t.Fatalf("identical file offered: %+v", got)
			}
		}
	}
}

func TestExactModrinthFileWithoutCompatibilityTarget(t *testing.T) {
	source := modrinthSource("example")
	catalog := fakeCatalog(t, "", map[string]string{
		"api.modrinth.com/v2/project/example/version": `[{"id":"installed","project_id":"example","version_number":"2.0","date_published":"2025-01-02T00:00:00Z","version_type":"release","status":"listed","loaders":["paper"],"files":[{"filename":"example.jar"}]}]`,
	})
	p := Plugin{Key: "example", Version: "1.0", Match: &Match{Source: source, ID: "installed", Version: "2.0"}}
	catalog.checkPlugin(t.Context(), &p, pluginDiscovery{}, "")
	if p.ReleaseState != "current" || len(availableUpdates([]Plugin{p})) != 0 {
		t.Fatalf("verified version should be current even without a download link: %+v", p)
	}
}

func TestAvailableUpdatesRespectsTrackedSourceAndCompatibility(t *testing.T) {
	source := Source{Provider: "Modrinth", Project: "demo"}
	compatible := &Release{Version: "2.0", Compatibility: "compatible"}
	newest := &Release{Version: "3.0", Compatibility: "not-listed"}
	plugin := Plugin{Key: "example", Version: "1.0", Sources: []SourceListing{
		{Source: source, Release: compatible, LatestRelease: newest, ReleaseState: "newer-release"},
	}}
	if got := availableUpdates([]Plugin{plugin}); len(got) != 0 {
		t.Fatalf("suggestion appeared in update list: %+v", got)
	}
	plugin.Sources[0].Tracked = true
	got := availableUpdates([]Plugin{plugin})
	if len(got) != 1 || got[0].Release != compatible || got[0].Latest != newest || got[0].Status != "newer-release" {
		t.Fatalf("expected the compatible update and newest published release: %+v", got)
	}
	plugin.Sources[0].Release = newest
	plugin.Sources[0].LatestRelease = nil
	plugin.Sources[0].ReleaseState = "no-release"
	review := availableUpdates([]Plugin{plugin})
	if len(review) != 1 || review[0].Release != newest || review[0].Status != "review" || review[0].ID == got[0].ID {
		t.Fatalf("expected a separate release to review: %+v", review)
	}
}

func TestPluginReleaseTitles(t *testing.T) {
	for _, tc := range []struct{ name, installed, release, want string }{
		{"mcMMO", "2.3.003", "2.3.002", ""},
		{"mcMMO", "2.3.003", "2.3.3", ""},
		{"mcMMO", "2.3.010", "v2.3.009", ""},
		{"mcMMO", "2.3.009", "2.3.010", "Patch"},
		{"mcMMO", "2.3.003", "mcMMO v2.4.000", "Minor"},
		{"mcMMO", "2.3.003-SNAPSHOT", "v2.3.002", ""},
		{"MyCommand", "5.7.5", "MyCommand v5.7.5", ""},
		{"MyCommand", "5.7.5", " mycommand - V5.7.005 ", ""},
		{"MyCommand", "5.7.5", "MyCommand v5.7.4", ""},
		{"MyCommand", "5.7.5", "MyCommand v5.7.6", "Patch"},
		{"MyCommand", "5.7.5", "MyCommand v6.0.0", "Major"},
		{"MyCommand", "5.7.5", "Other v5.7.5", "review"},
		{"MyCommand", "5.7.5", "MyCommandPlus v5.7.5", "review"},
		{"MyCommand", "5.7.5", "MyCommand v5.7.5 for MC 1.21", "review"},
		{"MyCommand", "5.7.5+build1", "MyCommand v5.7.5+build2", "review"},
		{"MyCommand", "v12", "12", ""},
	} {
		t.Run(tc.name+"_"+tc.release, func(t *testing.T) {
			source := SourceListing{Tracked: true, Release: &Release{Version: tc.release}, ReleaseState: "compatibility-unknown"}
			p := Plugin{Name: tc.name, Key: tc.name, Version: tc.installed, Sources: []SourceListing{source}}
			rows := availableUpdates([]Plugin{p})
			if tc.want == "" {
				if len(rows) != 0 {
					t.Fatalf("unexpected update %s → %s", tc.installed, tc.release)
				}
				return
			}
			if len(rows) != 1 || rows[0].Release.Version != tc.release || rows[0].Status != "review" || (tc.want == "review" && rows[0].Change != "") || (tc.want != "review" && rows[0].Change != tc.want) {
				t.Fatalf("wanted %s for %s → %s, got %+v", tc.want, tc.installed, tc.release, rows)
			}
		})
	}
}

func TestGitHubVersionTags(t *testing.T) {
	for _, tc := range []struct{ name, installed, tag, latest, want string }{
		{"BlueMapDeathMarkers", "1.4", "v1.4", "", ""},
		{"BlueMapPlayerControl", "1.6", "v1.6", "", ""},
		{"RustBeds", "1.12.1-SNAPSHOT", "v1.12.0", "", ""},
		{"SmartPack", "2.2.0", "v2.2.0", "", ""},
		{"Reverse", " V2.2.0 ", "2.2.0", "", ""},
		{"Patch", "1.4", "v1.4.1", "", "v1.4.1"},
		{"Stable", "1.12.1-SNAPSHOT", "v1.12.1", "", "v1.12.1"},
		{"Alternate", "1.4", "v1.4", "v1.5", "v1.5"},
		{"Custom", "vanilla", "anilla", "", "anilla"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := SourceListing{Source: Source{Provider: "GitHub", Project: tc.name}, Tracked: true,
				Release: &Release{Version: tc.tag}, ReleaseState: "compatibility-unknown"}
			if tc.latest != "" {
				source.LatestRelease = &Release{Version: tc.latest}
			}
			rows := availableUpdates([]Plugin{{Key: tc.name, Version: tc.installed, Sources: []SourceListing{source}}})
			if tc.want == "" {
				if len(rows) > 0 {
					t.Fatalf("unexpected offer %s → %s", tc.installed, rows[0].Release.Version)
				}
			} else if len(rows) != 1 || rows[0].Release.Version != tc.want {
				t.Fatalf("expected tag %s, got %+v", tc.want, rows)
			}
		})
	}
}

func TestSnapshotUpdateComparison(t *testing.T) {
	for _, test := range []struct{ installed, release, latest, state, want string }{
		{"1.12.1-SNAPSHOT", "1.12.0", "", "comparison-unknown", ""},
		{"1.12.1-snapshot", "v1.12.0", "", "newer-release", ""},
		{"1.12.1-SNAPSHOT", "1.12.1", "", "comparison-unknown", "1.12.1"},
		{"1.12.1-SNAPSHOT", "1.12.2", "", "newer-release", "1.12.2"},
		{"1.12.10-SNAPSHOT", "1.12.9", "", "no-release", ""},
		{"1.12.1-SNAPSHOT", "1.12.0", "1.13.0", "comparison-unknown", "1.13.0"},
		{"1.12.1-SNAPSHOT", "1.12.0", "1.11.0", "current", ""},
		{"custom-build", "1.12.0", "", "comparison-unknown", "1.12.0"},
	} {
		source := SourceListing{Source: Source{Provider: "Modrinth", Project: "rustbeds"}, Tracked: true,
			Release: &Release{Version: test.release}, ReleaseState: test.state}
		if test.latest != "" {
			source.LatestRelease = &Release{Version: test.latest}
		}
		rows := availableUpdates([]Plugin{{Key: "rustbeds", Version: test.installed, Sources: []SourceListing{source}}})
		if test.want == "" {
			if len(rows) != 0 {
				t.Errorf("%+v offered a downgrade", test)
			}
		} else if len(rows) != 1 || rows[0].Release.Version != test.want || test.latest != "" && rows[0].Status != "review" {
			t.Errorf("%+v got %+v", test, rows)
		}
	}
}

func TestSkipAndRestoreUpdate(t *testing.T) {
	db, err := openStore(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := &dashboard{db: db, state: snapshot{Directory: "server-a", Plugins: []Plugin{
		{Key: "example", Version: "1.0", Sources: []SourceListing{{
			Source: Source{Provider: "Modrinth", Project: "example"}, Tracked: true,
			Release: &Release{Version: "2.0"}, ReleaseState: "newer-release",
		}}},
	}}}
	handler := app.routes("")
	call := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: HTTP %d: %s", method, path, rec.Code, rec.Body.String())
		}
		return rec
	}
	listed := func() pluginUpdate {
		t.Helper()
		var updates []pluginUpdate
		if err := json.Unmarshal(call("GET", "/api/updates").Body.Bytes(), &updates); err != nil || len(updates) != 1 {
			t.Fatalf("expected one update, got %v: %v", updates, err)
		}
		return updates[0]
	}
	path := "/api/updates/" + listed().ID + "/skip"
	call("PUT", path)
	if !listed().Skipped {
		t.Fatal("skipped update not saved")
	}
	app.state.Directory = "server-b"
	if listed().Skipped {
		t.Fatal("skip applied to a different server")
	}
	app.state.Directory = "server-a"
	call("DELETE", path)
	if listed().Skipped {
		t.Fatal("update still skipped after restoring")
	}
}
