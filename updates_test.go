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
