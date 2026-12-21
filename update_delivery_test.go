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

func TestPremiumSpigotUpload(t *testing.T) {
	ctx := t.Context()
	dir, data := t.TempDir(), t.TempDir()
	db, err := openStore(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d, err := newUpdateDelivery(db, dir, data, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	jar := func(name, version string) []byte {
		return jarBytes(t, map[string]string{"plugin.yml": strings.NewReplacer("Example", name, "1.12", version).Replace(bukkitFixture)})
	}
	original, replacement := jar("Example", "1.12"), jar("Example", "2.0")
	writeFile(t, dir, "custom.jar", original)
	plugins, err := scanPlugins(ctx, dir)
	if err != nil || len(plugins) != 1 {
		t.Fatalf("scan: %v %+v", err, plugins)
	}
	catalog := fakeCatalog(t, "", map[string]string{
		"api.spiget.org/v2/resources/25/versions/latest": `{"id":10,"name":"v2.0","releaseDate":1760000000}`,
		"api.spiget.org/v2/resources/25":                 `{"id":25,"premium":true,"version":{"id":10},"file":{"type":".jar"}}`,
	})
	listing := SourceListing{Source: sourceFromResource(25), Tracked: true}
	catalog.checkRelease(ctx, plugins[0], &listing, "26.3")
	plugins[0].Sources = []SourceListing{listing}
	now := time.Now()
	app := &dashboard{ctx: ctx, db: db, delivery: d, state: snapshot{Directory: dir, Plugins: plugins, ScannedAt: &now}}
	handler := app.routes("")
	rows, _ := app.updateCandidates()
	if len(rows) != 1 || !rows[0].Release.Premium {
		t.Fatalf("missing premium offer: %+v", rows)
	}
	post := func(path, kind string, body []byte, want int) []byte {
		t.Helper()
		req := httptest.NewRequest("POST", "http://localhost"+path, bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:49999"
		req.Header.Set("Content-Type", kind)
		req.Header.Set("X-Queue-For-Restart", "true")
		req.Header.Set("X-Artifact-Filename", "Purchased.jar")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s returned %d: %s", path, rec.Code, rec.Body)
		}
		return rec.Body.Bytes()
	}
	path := "/api/updates/" + rows[0].ID + "/stage"
	const mime = "application/java-archive"
	post(path, "", nil, 400)
	post(path, mime, jar("Different", "2.0"), 422)
	post(path, mime, jar("Example", "1.13"), 422)
	post(path, mime, []byte("not a jar"), 422)
	var attempt updateAttempt
	if err := json.Unmarshal(post(path, mime, replacement, 201), &attempt); err != nil || !attempt.NeedsReview || attempt.Status != "staged" || attempt.PublishedChecksum {
		t.Fatalf("expected review: %+v %v", attempt, err)
	}
	queue := "/api/update-history/" + attempt.ID + "/queue"
	post(queue, "application/json", []byte("{}"), 409)
	if _, err := os.Stat(attempt.Destination); !os.IsNotExist(err) {
		t.Fatal("queued without approval")
	}
	post(queue, "application/json", []byte(`{"approveReview":true}`), 200)
	for path, want := range map[string][]byte{filepath.Join(dir, "custom.jar"): original, filepath.Join(d.backupsDir, attempt.ID+".jar"): original, attempt.Destination: replacement} {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("unexpected bytes at %s: %v", path, err)
		}
	}
}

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
	app := &dashboard{ctx: t.Context(), db: db, delivery: delivery, state: snapshot{Directory: plugins, Plugins: inventory}}
	defer app.worker.Wait()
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
	// Cancel a second staged copy without affecting the first.
	stageAnother := func() updateAttempt {
		t.Helper()
		var other updateAttempt
		response := call(stagePath, "application/java-archive", replacement, http.StatusCreated)
		if err := json.Unmarshal(response.Body.Bytes(), &other); err != nil {
			t.Fatal(err)
		}
		return other
	}
	assertMissing := func(path string) {
		t.Helper()
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed: %v", path, err)
		}
	}
	cancel := func(other updateAttempt, status int) {
		t.Helper()
		call("/api/update-history/"+other.ID+"/unstage", "", nil, status)
		if status != http.StatusOK {
			return
		}
		got, err := delivery.attempt(t.Context(), other.ID)
		if err != nil || got.Status != "unstaged" {
			t.Fatalf("unstage: %+v %v", got, err)
		}
		assertMissing(filepath.Join(delivery.stagingDir, other.ID+".jar"))
	}
	other := stageAnother()
	cancel(other, http.StatusOK)
	cancel(other, http.StatusConflict)
	call("/api/update-history/"+other.ID+"/queue", "application/json", approved, http.StatusConflict)
	assertBytes(filepath.Join(delivery.stagingDir, attempt.ID+".jar"), replacement)

	other = stageAnother()
	call("/api/update-history/"+other.ID+"/queue", "application/json", approved, http.StatusOK)
	writeFile(t, updateDir, filename, original)
	cancel(other, http.StatusConflict)
	assertBytes(other.Destination, original)
	writeFile(t, updateDir, filename, replacement)
	cancel(other, http.StatusOK)
	assertMissing(other.Destination)
	assertBytes(filepath.Join(delivery.backupsDir, other.ID+".jar"), original)
	assertBytes(filepath.Join(plugins, filename), original)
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
	cancel(attempt, http.StatusConflict)
	if err := app.refreshAttempts(t.Context()); err != nil {
		t.Fatal(err)
	}
	applied, err := delivery.attempt(t.Context(), attempt.ID)
	if err != nil || applied.Status != "installed-unconfirmed" {
		t.Fatalf("post-restart outcome: %+v, %v", applied, err)
	}
	cancel(applied, http.StatusConflict)
	rollbackPath := "/api/update-history/" + attempt.ID + "/rollback"
	var rollback updateAttempt
	if err := json.Unmarshal(call(rollbackPath, "", nil, http.StatusOK).Body.Bytes(), &rollback); err != nil {
		t.Fatal(err)
	}
	cancel(rollback, http.StatusOK)
	// A manual correction must survive dismissal. Rollback still requires
	// the installed JAR to match the tracked replacement byte for byte.
	app.worker.Wait()
	writeFile(t, plugins, filename, original)
	call("/api/update-history/"+attempt.ID+"/dismiss", "", nil, http.StatusOK)
	assertBytes(filepath.Join(plugins, filename), original)
	call(rollbackPath, "", nil, http.StatusConflict)
	writeFile(t, plugins, filename, replacement)
	assertMissing(attempt.Destination)
	assertBytes(filepath.Join(delivery.backupsDir, attempt.ID+".jar"), original)
	call(rollbackPath, "", nil, http.StatusOK)
	assertBytes(attempt.Destination, original)
	assertBytes(filepath.Join(plugins, filename), replacement)
	app.worker.Wait()
	if app.state.Plugins[0].SHA256 != applied.ReplacementHash {
		t.Fatal("inventory did not refresh after installation without startup logs")
	}
	writeFile(t, plugins, filename, original)
	if err := os.Remove(attempt.Destination); err != nil {
		t.Fatal(err)
	}
	if err := app.refreshAttempts(t.Context()); err != nil {
		t.Fatal(err)
	}
	app.worker.Wait()
	if app.state.Plugins[0].SHA256 != applied.OriginalHash {
		t.Fatal("inventory did not refresh after rollback")
	}
}

func TestVerifiedUpdateLeavesEligibleListDuringScan(t *testing.T) {
	ctx := t.Context()
	dir, data := t.TempDir(), t.TempDir()
	db, err := openStore(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	delivery, err := newUpdateDelivery(db, dir, data, "", filepath.Join(data, "latest.log"), false)
	if err != nil {
		t.Fatal(err)
	}
	const filename = "VoidGen-2.3.9.jar"
	install := func(version string) Plugin {
		t.Helper()
		writeFile(t, dir, filename, jarBytes(t, map[string]string{
			"plugin.yml": "name: VoidGen\nmain: test.VoidGen\nversion: " + version + "\n",
		}))
		plugin, err := inspectUpdateFile(ctx, dir, filename)
		if err != nil {
			t.Fatal(err)
		}
		return plugin
	}
	old := install("2.3.9")
	old.Choice = &Source{Provider: "Modrinth", Project: "VoidGen"}
	old.Sources = []SourceListing{{Source: *old.Choice, Tracked: true,
		Release: &Release{Version: "2.4.0"}, ReleaseState: "newer-release"}}
	other := old
	other.Name, other.Key, other.Filename = "Other", "other", "other.jar"
	snapshotBefore := []Plugin{old, other}
	app := dashboard{ctx: ctx, db: db, delivery: delivery, state: snapshot{
		Directory: dir, Plugins: snapshotBefore, Scanning: true,
	}}
	if rows, _ := app.updateCandidates(); len(rows) != 2 {
		t.Fatalf("expected two initial offers, got %+v", rows)
	}
	installed := install("2.4.0")
	queued := time.Now().Add(-time.Minute)
	attempt := updateAttempt{ID: "voidgen", Plugin: old.Name, Filename: filename, Status: "queued",
		Created: queued, QueuedAt: &queued, Destination: filepath.Join(delivery.updateDir, filename),
		OriginalHash: old.SHA256, ReplacementHash: installed.SHA256,
		OriginalVersion: old.Version, ReplacementVersion: installed.Version}
	if err := delivery.save(ctx, attempt); err != nil {
		t.Fatal(err)
	}
	writeFile(t, data, "latest.log", []byte("Initializing plugins...\nEnabling VoidGen v2.4.0\n[Server thread/INFO]: Done (3s)! For help\n"))
	if err := app.refreshAttempts(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := delivery.attempt(ctx, attempt.ID); err != nil || got.Status != "verified" || got.VerifiedAt == nil {
		t.Fatalf("history: %+v, %v", got, err)
	}
	if rows, _ := app.updateCandidates(); len(rows) != 1 || rows[0].Name != "Other" {
		t.Fatalf("expected only the unrelated offer, got %+v", rows)
	}
	got := app.state.Plugins[0]
	if !app.pending || got.Version != "2.4.0" || got.SHA256 != installed.SHA256 || got.Choice != old.Choice || snapshotBefore[0].Version != "2.3.9" {
		t.Fatalf("incorrect inventory refresh: %+v, pending=%v", got, app.pending)
	}
	app.pending = false
	if err := app.refreshAttempts(ctx); err != nil || app.pending {
		t.Fatalf("unchanged history triggered another scan: %v", err)
	}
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
