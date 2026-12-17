package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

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
