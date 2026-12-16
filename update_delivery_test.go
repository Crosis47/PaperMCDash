package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestManualUpdateQueueAndRollback(t *testing.T) {
	plugins, data, updateDir := t.TempDir(), t.TempDir(), t.TempDir()
	const filename = "renamed.jar"
	original := jarBytes(t, map[string]string{"plugin.yml": bukkitFixture})
	replacement := jarBytes(t, map[string]string{"paper-plugin.yml": strings.Replace(bukkitFixture, "1.12", "2.0", 1)})
	writeFile(t, plugins, filename, original)
	inventory, err := scanPlugins(t.Context(), plugins)
	if err != nil || len(inventory) != 1 {
		t.Fatalf("scan: %v, %+v", err, inventory)
	}
	db, err := openStore(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	delivery, err := newUpdateDelivery(db, plugins, data, updateDir, "", false)
	if err != nil {
		t.Fatal(err)
	}
	app := &dashboard{db: db, delivery: delivery, state: snapshot{Directory: plugins, Plugins: inventory}}
	checksumRelease := &Release{SHA512: strings.Repeat("0", 128)}
	withChecksum := pluginUpdate{plugin: inventory[0], Filename: filename, Release: checksumRelease}
	if _, err := delivery.stage(t.Context(), withChecksum, "publisher.jar", bytes.NewReader(replacement)); err == nil || !strings.Contains(err.Error(), "published SHA-512") {
		t.Fatalf("staging accepted a checksum mismatch: %v", err)
	}
	handler := app.routes("")
	call := func(path, contentType string, body []byte, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:49152"
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("X-Artifact-Filename", "publisher.jar")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s returned HTTP %d, wanted %d: %s", path, rec.Code, status, rec.Body)
		}
		return rec
	}
	assertBytes := func(path string, want []byte) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s: unexpected bytes or read error: %v", path, err)
		}
	}
	stagePath := "/api/plugins/" + inventory[0].Key + "/stage"
	wrongPlugin := jarBytes(t, map[string]string{"plugin.yml": strings.Replace(bukkitFixture, "Example", "Different", 1)})
	call(stagePath, "application/java-archive", wrongPlugin, http.StatusUnprocessableEntity)
	staged := call(stagePath, "application/java-archive", replacement, http.StatusCreated)
	var attempt updateAttempt
	if err := json.Unmarshal(staged.Body.Bytes(), &attempt); err != nil || !attempt.NeedsReview || attempt.PublishedChecksum {
		t.Fatalf("manual stage: %+v, %v", attempt, err)
	}
	if _, err := os.Stat(attempt.Destination); !os.IsNotExist(err) {
		t.Fatalf("staging touched the update directory: %v", err)
	}
	queuePath := "/api/update-history/" + attempt.ID + "/queue"
	approved := []byte(`{"approveReview":true}`)
	call(queuePath, "application/json", []byte("{}"), http.StatusConflict)
	conflict := filepath.Join(updateDir, "another-name")
	writeFile(t, updateDir, "another-name", replacement)
	call(queuePath, "application/json", approved, http.StatusConflict)
	assertBytes(conflict, replacement)
	if err := os.Remove(conflict); err != nil {
		t.Fatal(err)
	}
	call(queuePath, "application/json", approved, http.StatusOK)
	assertBytes(filepath.Join(plugins, filename), original)
	assertBytes(filepath.Join(data, "backups", attempt.ID+".jar"), original)
	assertBytes(attempt.Destination, replacement)
	call(queuePath, "application/json", approved, http.StatusConflict)

	// Simulate Paper consuming the staged JAR. Missing logs must leave
	// startup unconfirmed while keeping the byte-verified rollback available.
	writeFile(t, plugins, filename, replacement)
	if err := os.Remove(attempt.Destination); err != nil {
		t.Fatal(err)
	}
	if err := delivery.refreshAttempts(t.Context()); err != nil {
		t.Fatal(err)
	}
	applied, err := delivery.attempt(t.Context(), attempt.ID)
	if err != nil || applied.Status != "installed-unconfirmed" {
		t.Fatalf("post-restart outcome: %+v, %v", applied, err)
	}
	call("/api/update-history/"+attempt.ID+"/rollback", "", nil, http.StatusOK)
	assertBytes(attempt.Destination, original)
	assertBytes(filepath.Join(plugins, filename), replacement)
}

func TestStageForRestart(t *testing.T) {
	plugins, data, queue := t.TempDir(), t.TempDir(), t.TempDir()
	original := jarBytes(t, map[string]string{"plugin.yml": bukkitFixture})
	replacement := jarBytes(t, map[string]string{"plugin.yml": strings.Replace(bukkitFixture, "1.12", "2.0", 1)})
	writeFile(t, plugins, "installed.jar", original)
	inventory, err := scanPlugins(t.Context(), plugins)
	if err != nil || len(inventory) != 1 {
		t.Fatalf("scan: %v, %+v", err, inventory)
	}
	db, err := openStore(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	delivery, err := newUpdateDelivery(db, plugins, data, queue, "", false)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := fileSHA256(t.Context(), bytes.NewReader(replacement))
	if err != nil {
		t.Fatal(err)
	}
	release := &Release{Version: "2.0", Artifact: "new.jar", Compatibility: "compatible", SHA256: hash}
	inventory[0].Sources = []SourceListing{{
		Source: Source{Provider: "Modrinth", Project: "demo"}, Tracked: true,
		Release: release, ReleaseState: "newer-release",
	}}
	app := &dashboard{db: db, delivery: delivery, state: snapshot{Directory: plugins, Plugins: inventory}}
	handler := app.routes("")
	path := "/api/updates/" + availableUpdates(inventory)[0].ID + "/stage"
	stage := func(auto bool, status int) updateAttempt {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, bytes.NewReader(replacement))
		req.RemoteAddr = "127.0.0.1:49152"
		req.Header.Set("Content-Type", "application/java-archive")
		req.Header.Set("X-Artifact-Filename", "new.jar")
		if auto {
			req.Header.Set("X-Queue-For-Restart", "true")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("stage: HTTP %d, wanted %d: %s", rec.Code, status, rec.Body)
		}
		var attempt updateAttempt
		if err := json.Unmarshal(rec.Body.Bytes(), &attempt); err != nil {
			t.Fatal(err)
		}
		return attempt
	}
	if got := stage(false, http.StatusCreated); got.Status != "staged" || got.NeedsReview {
		t.Fatalf("legacy stage: %+v", got)
	}
	release.SHA256 = ""
	if got := stage(true, http.StatusCreated); got.Status != "staged" || !got.NeedsReview {
		t.Fatalf("missing checksum must require approval: %+v", got)
	}
	release.SHA256 = hash
	queued := stage(true, http.StatusOK)
	if queued.Status != "queued" || queued.QueuedAt == nil {
		t.Fatalf("expected automatic queue: %+v", queued)
	}
	stage(true, http.StatusConflict)
	for path, want := range map[string][]byte{
		filepath.Join(plugins, "installed.jar"):          original,
		filepath.Join(data, "backups", queued.ID+".jar"): original,
		filepath.Join(queue, "installed.jar"):            replacement,
	} {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("unexpected bytes at %s: %v", path, err)
		}
	}
}

func TestFirstStartupEvidenceSurvivesLogRotation(t *testing.T) {
	dir := t.TempDir()
	delivery := updateDelivery{logPath: filepath.Join(dir, "latest.log")}
	now := time.Now().Add(-time.Minute)
	attempt := updateAttempt{
		Plugin: "Example", ReplacementVersion: "2.0", Filename: "renamed.jar",
		Status: "installed-unconfirmed", QueuedAt: &now,
	}
	previous := startupLog{id: "old", lines: []string{"Initializing plugins..."}, modified: time.Now()}
	attempt.LogBaseline = previous.id
	if got := delivery.reconcile(t.Context(), attempt, previous, nil); got.Status != "installed-unconfirmed" || got.Startup != "" {
		t.Fatalf("pre-queue log was accepted: %+v", got)
	}
	var archive bytes.Buffer
	compressed := gzip.NewWriter(&archive)
	log := "Initializing plugins...\nEnabling Example v2.0\nError occurred while enabling Example v2.0\n"
	if _, err := compressed.Write([]byte(log)); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "2026-12-12-9.log.gz", archive.Bytes())
	current := startupLog{id: "new", lines: []string{"Initializing plugins...", "Enabling Example v2.0", "/INFO]: Done (1s)! For help"}, modified: time.Now()}
	archives, err := paperLogArchives(delivery.logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := delivery.reconcile(t.Context(), attempt, current, archives)
	if got.Status != "startup-failed" || len(got.Evidence) != 2 || got.Startup == current.id {
		t.Fatalf("expected the first startup's enable failure: %+v", got)
	}
}
