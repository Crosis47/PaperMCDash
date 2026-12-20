package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const bukkitFixture = `name: Example
version: 1.12
main: example.Main
website: https://github.com/fixture/Example/issues
authors: [Test Author]
depend: [Vault]
commands:
  example:
    description: Example
`

func TestInventoryKeepsEvidenceAndFlagsDuplicates(t *testing.T) {
	directory := t.TempDir()
	jar := jarBytes(t, map[string]string{
		"plugin.yml":           bukkitFixture,
		"META-INF/MANIFEST.MF": "Manifest-Version: 1.0\r\nImplementation-Version: build-\r\n 19\r\n\r\n",
	})
	writeFile(t, directory, "arbitrary-name.JAR", jar)
	writeFile(t, directory, "second.jar", jar)
	writeFile(t, directory, "broken.jar", []byte("not a JAR"))
	writeFile(t, directory, "paper.jar", jarBytes(t, map[string]string{
		"plugin.yml": bukkitFixture,
		"paper-plugin.yml": `name: NativePaper
version: 26.3
main: example.NativeMain
api-version: 26.3
dependencies:
  server:
    Required:
      load: BEFORE
    Optional:
      required: false
`,
	}))
	staging := filepath.Join(directory, "update")
	if err := os.Mkdir(staging, 0700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, staging, "staged.jar", jar)
	plugins, err := scanPlugins(context.Background(), directory)
	if err != nil || len(plugins) != 4 {
		t.Fatalf("scan returned %d entries, error %v", len(plugins), err)
	}
	byFile := make(map[string]Plugin)
	for _, plugin := range plugins {
		byFile[plugin.Filename] = plugin
	}
	first, second := byFile["arbitrary-name.JAR"], byFile["second.jar"]
	if first.Version != "1.12" || !first.Duplicate || !second.Duplicate || first.Key == "" || first.Key != second.Key || len(first.SHA512) != 128 || first.SHA512 != second.SHA512 {
		t.Fatalf("unexpected duplicate or artifact metadata: %+v and %+v", first, second)
	}
	if first.Manifest["implementation-version"] != "build-19" || strings.Join(first.Commands, ",") != "example" || strings.Join(first.Required, ",") != "Vault" {
		t.Fatalf("unexpected Bukkit metadata: %+v", first)
	}
	native := byFile["paper.jar"]
	if native.Descriptor != "paper-plugin.yml" || native.Name != "NativePaper" || native.APIVersion != "26.3" || strings.Join(native.Required, ",") != "Required" || strings.Join(native.Optional, ",") != "Optional" {
		t.Fatalf("unexpected Paper metadata: %+v", native)
	}
	if broken := byFile["broken.jar"]; broken.Key != "" || len(broken.Issues) == 0 {
		t.Fatalf("unreadable JAR lost its inventory issue: %+v", broken)
	}
}

func TestModrinthRequiresMatchingHashesAndPublishedCompatibility(t *testing.T) {
	old := modrinthVersion{ID: "old", Project: "Project123", Version: "1.0", Loaders: []string{"fabric"}, Minecraft: []string{"1.21.11"}, Status: "listed", Channel: "release", Date: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	jar := modrinthFile{Name: "example-paper.jar"}
	jar.Hashes.SHA512 = strings.Repeat("a", 128)
	old.Files = []modrinthFile{jar}
	sameArtifact := old
	sameArtifact.ID, sameArtifact.Loaders, sameArtifact.Date = "oldPaper", []string{"paper"}, old.Date.Add(time.Minute)
	compatible := old
	compatible.ID, compatible.Version, compatible.Date = "compatible", "1.1", old.Date.Add(time.Hour)
	compatible.Loaders = []string{"paper"}
	newJar := jar
	newJar.Hashes.SHA512 = strings.Repeat("c", 128)
	compatible.Files = []modrinthFile{newJar}
	preview, wrongPlatform, wrongGame := compatible, compatible, compatible
	preview.Channel, wrongPlatform.Loaders, wrongGame.Minecraft = "beta", []string{"velocity"}, []string{"26.3"}
	preview.Date, wrongPlatform.Date, wrongGame.Date = old.Date.Add(2*time.Hour), old.Date.Add(3*time.Hour), old.Date.Add(4*time.Hour)
	otherHash := strings.Repeat("b", 128)
	modrinthMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version_files":
			var body struct {
				Algorithm string
				Hashes    []string
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Algorithm != "sha512" || len(body.Hashes) != 2 || r.Method != http.MethodPost {
				t.Error("bad batch hash request")
			}
			_ = json.NewEncoder(w).Encode(map[string]modrinthVersion{jar.Hashes.SHA512: old, otherHash: old})
		default:
			http.NotFound(w, r)
		}
	}))
	defer modrinthMock.Close()
	client := newModrinth()
	client.baseURL = modrinthMock.URL
	plugins := []Plugin{{Key: "a", SHA512: jar.Hashes.SHA512}, {Key: "b", SHA512: otherHash}}
	if err := client.identify(context.Background(), plugins); err != nil {
		t.Fatal(err)
	}
	release, status := chooseRelease([]modrinthVersion{wrongGame, wrongPlatform, preview, compatible, sameArtifact, old}, plugins[0].Match, "1.21.11")
	if plugins[0].Match == nil || status != "newer-release" || release == nil || release.Version != "1.1" || plugins[1].Match != nil {
		t.Fatalf("unexpected release results: %+v", plugins)
	}
	if _, status := chooseRelease([]modrinthVersion{compatible}, nil, "1.21.11"); status != "comparison-unknown" {
		t.Fatalf("unverified installed artifact was treated as comparable: %s", status)
	}
	if _, status := chooseRelease([]modrinthVersion{sameArtifact}, plugins[0].Match, "1.21.11"); status != "current" {
		t.Fatalf("identical artifact in a different listing suggested an upgrade: %s", status)
	}
}

func TestModrinthKeepsInstalledPaperVariant(t *testing.T) {
	paperFile := modrinthFile{Name: "bluemap-5.29-paper.jar"}
	paperFile.Hashes.SHA512 = strings.Repeat("a", 128)
	spigotFile := modrinthFile{Name: "bluemap-5.29-spigot.jar"}
	spigotFile.Hashes.SHA512 = strings.Repeat("b", 128)
	date := time.Date(2026, 10, 10, 17, 42, 34, 0, time.UTC)
	paper := modrinthVersion{ID: "paper", Project: "BlueMap", Version: "5.29-paper", Date: date, Channel: "release", Status: "listed", Loaders: []string{"paper"}, Minecraft: []string{"26.3"}, Files: []modrinthFile{paperFile}}
	spigot := paper
	spigot.ID, spigot.Version, spigot.Date, spigot.Loaders, spigot.Files = "spigot", "5.29-spigot", date.Add(9*time.Second), []string{"spigot"}, []modrinthFile{spigotFile}
	installed := &Match{Source: modrinthSource(paper.Project), Version: paper.Version, ID: paper.ID, Date: paper.Date, SHA512: paperFile.Hashes.SHA512, Loaders: paper.Loaders}
	if release, status := chooseRelease([]modrinthVersion{spigot, paper}, installed, "26.3"); status != "current" || release == nil || release.Version != paper.Version {
		t.Fatalf("replaced installed Paper artifact with same-version Spigot variant: %+v (%s)", release, status)
	}
	paperUpdate := paper
	paperUpdate.ID, paperUpdate.Version, paperUpdate.Date = "paperUpdated", "5.30-paper", date.Add(time.Hour)
	newFile := modrinthFile{Name: "bluemap-5.30-paper.jar"}
	newFile.Hashes.SHA512 = strings.Repeat("c", 128)
	paperUpdate.Files = []modrinthFile{newFile}
	if release, status := chooseRelease([]modrinthVersion{spigot, paper, paperUpdate}, installed, "26.3"); status != "newer-release" || release == nil || release.Version != paperUpdate.Version {
		t.Fatalf("a newer Paper build should still qualify: %+v (%s)", release, status)
	}
}

func TestSidebarInventoryTracksCompletedScans(t *testing.T) {
	db, err := openStore(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir := t.TempDir()
	app := &dashboard{db: db, ctx: t.Context(), state: snapshot{Directory: dir, Offline: true, Minecraft: "26.3"}}
	handler := app.routes("")
	client, leave := app.live.subscribe([]string{"sidebar"})
	defer leave()
	check := func(scanned bool, count int, changed bool) {
		t.Helper()
		if got := app.live.take(client)["sidebar"]; got != changed {
			t.Errorf("sidebar notification = %v, want %v", got, changed)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/inventory?view=sidebar", nil))
		var data map[string]any
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &data) != nil || len(data) != 3 ||
			data["minecraft"] != "26.3" || (data["scannedAt"] != nil) != scanned || data["pluginCount"] != float64(count) {
			t.Fatalf("unexpected sidebar data: %s", rec.Body)
		}
	}
	check(false, 0, false)
	app.scan()
	check(true, 0, true)
	writeFile(t, dir, "example.jar", jarBytes(t, map[string]string{"plugin.yml": bukkitFixture}))
	app.scan()
	check(true, 1, true)
	app.scan()
	check(true, 1, false)
}

func TestSourceChoicesPersistAcrossScansAndStayScoped(t *testing.T) {
	ctx := context.Background()
	directory, data := t.TempDir(), t.TempDir()
	jar := jarBytes(t, map[string]string{"plugin.yml": bukkitFixture})
	writeFile(t, directory, "plugin.jar", jar)
	db, err := openStore(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	app := &dashboard{db: db, ctx: ctx, state: snapshot{Directory: directory, Offline: true}}
	app.startScan()
	app.worker.Wait()
	plugin := app.state.Plugins[0]
	if len(plugin.Suggestions) != 1 || plugin.Choice != nil {
		t.Fatalf("embedded link must remain a suggestion: %+v", plugin)
	}
	router := app.routes("")
	for _, origin := range []string{"https://other.example", ""} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPut, "/api/source", strings.NewReader(`{"key":"`+plugin.Key+`","kind":"local"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		router.ServeHTTP(w, r)
		if (origin != "" && w.Code != http.StatusForbidden) || (origin == "" && w.Code != http.StatusOK) {
			t.Fatalf("unexpected save response for origin %q: %d %s", origin, w.Code, w.Body.String())
		}
	}
	app.worker.Wait()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = openStore(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app.db = db
	app.startScan()
	app.worker.Wait()
	if choice := app.state.Plugins[0].Choice; choice == nil || choice.Provider != "Local" {
		t.Fatalf("saved setting did not survive database reopen: %+v", choice)
	}
	if choices, err := sourceChoices(ctx, db, t.TempDir()); err != nil || len(choices) != 0 {
		t.Fatalf("saved settings leaked into another directory: %v (%v)", choices, err)
	}
}

func jarBytes(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	for name, body := range entries {
		file, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func writeFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
		t.Fatal(err)
	}
}
