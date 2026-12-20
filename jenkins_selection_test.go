package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const protocolJob = "ci.dmulloy2.net/job/ProtocolLib/"
const protocolBuild = `{"number":780,"timestamp":1797777643378,"result":"SUCCESS","artifacts":[
	{"fileName":"ProtocolLib-Spigot.jar","relativePath":"build/libs/ProtocolLib-Spigot.jar"},
	{"fileName":"ProtocolLib.jar","relativePath":"build/libs/ProtocolLib.jar"},
	{"fileName":"ProtocolLib-sources.jar","relativePath":"build/libs/ProtocolLib-sources.jar"},
	{"fileName":"ProtocolLib.jar","relativePath":"../ProtocolLib.jar"},
	{"fileName":"ProtocolLib.jar","relativePath":"other.jar"}]}`

func TestJenkinsSelectedVariant(t *testing.T) {
	ctx := t.Context()
	const api = protocolJob + "lastSuccessfulBuild/api/json"
	fixtures := map[string]string{api: protocolBuild}
	c := fakeCatalog(t, "", fixtures)
	c.publicClient.Transport = c.client.Transport
	source, _ := confirmedProjectSource("https://" + protocolJob)
	p := Plugin{Name: "ProtocolLib", Key: "protocol", Filename: "ProtocolLib.jar", Choice: &source, Version: "5.5.0-SNAPSHOT"}
	check := func(jar string, available bool) string {
		t.Helper()
		source.JenkinsJar = jar
		p.Sources = sourceListings(p, nil, nil)
		c.checkRelease(ctx, p, &p.Sources[0], "")
		got := p.Sources[0]
		offers := availableUpdates([]Plugin{p})
		if !available {
			if got.LookupIssue == nil || got.Release.Download != "" || got.Match != nil || len(offers) != 0 {
				t.Fatalf("unsafe fallback for %q: %+v", jar, got)
			}
			return ""
		}
		if len(offers) != 1 || offers[0].Status != "review" || !canDownloadUpdate(got.Release) || !strings.HasSuffix(got.Release.Download, "/"+jar) {
			t.Fatalf("%q: %+v, offers %+v", jar, got.Release, offers)
		}
		return offers[0].ID
	}
	paper := check("ProtocolLib.jar", true)
	if check("build/libs/ProtocolLib-Spigot.jar", true) == paper {
		t.Fatal("variants share skip and confirmation IDs")
	}
	check("missing.jar", false)
	check("ProtocolLib-sources.jar", false)
	fixtures[api] = strings.Replace(protocolBuild, "780,", "781,", 1)
	if check("ProtocolLib.jar", true) == paper || !strings.Contains(p.Sources[0].Release.Download, "/781/artifact/") {
		t.Fatal("did not follow the next successful build")
	}
	fixtures[api] = strings.ReplaceAll(strings.Replace(protocolBuild, "build/libs/ProtocolLib-Spigot", "spigot/ProtocolLib-Spigot", 1), "ProtocolLib-Spigot", "ProtocolLib")
	check("ProtocolLib.jar", false)
	check("spigot/ProtocolLib.jar", true)
	p.Size = 5
	p.SHA256, _ = fileSHA256(ctx, strings.NewReader("paper"))
	fixtures[protocolJob+"780/artifact/build/libs/ProtocolLib.jar"] = "paper"
	source.JenkinsJar = "build/libs/ProtocolLib.jar"
	p.Filename = "ProtocolLib-Spigot.jar"
	p.Sources = sourceListings(p, nil, nil)
	c.checkRelease(ctx, p, &p.Sources[0], "")
	if got := p.Sources[0]; got.ReleaseState != "current" || got.Match == nil || got.Match.Asset != "ProtocolLib.jar" {
		t.Fatalf("selected digest not used: %+v", got)
	}
}

func TestJenkinsSelectionMigration(t *testing.T) {
	ctx, data := t.Context(), t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(data, "inventory.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE source_choices (server_path TEXT, plugin_key TEXT, provider TEXT, project TEXT, url TEXT,
		PRIMARY KEY (server_path, plugin_key));
		INSERT INTO source_choices VALUES ('server','plugin','Jenkins','job/ProtocolLib','https://ci.dmulloy2.net/job/ProtocolLib/')`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"", "build/libs/ProtocolLib.jar", ""} {
		db, err = openStore(ctx, data)
		if err != nil {
			t.Fatal(err)
		}
		choices, err := sourceChoices(ctx, db, "server")
		source := choices["plugin"]
		if err != nil || source.Provider != "Jenkins" || source.JenkinsJar != want {
			t.Fatal(choices, err)
		}
		source.JenkinsJar = "build/libs/ProtocolLib.jar"
		if want != "" {
			source.JenkinsJar = ""
		}
		if err := saveChoice(ctx, db, "server", "plugin", &source); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
}

func TestJenkinsDashboardQueue(t *testing.T) {
	ctx, plugins, data := t.Context(), t.TempDir(), t.TempDir()
	descriptor := "name: ProtocolLib\nversion: 5.5.0-SNAPSHOT\nmain: example.Main\n"
	original := jarBytes(t, map[string]string{"plugin.yml": descriptor})
	paper := jarBytes(t, map[string]string{"paper-plugin.yml": descriptor, "build": "780"})
	writeFile(t, plugins, "ProtocolLib.jar", original)
	db, err := openStore(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d, err := newUpdateDelivery(db, plugins, data, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	const target = protocolJob + "780/artifact/build/libs/ProtocolLib.jar"
	fixtures := map[string]string{protocolJob + "lastSuccessfulBuild/api/json": protocolBuild, target: string(paper)}
	c := fakeCatalog(t, "", fixtures)
	c.publicClient.Transport = c.client.Transport
	app := &dashboard{db: db, delivery: d, catalog: c, ctx: ctx, state: snapshot{Directory: plugins}}
	app.scan()
	handler := app.routes("")
	request := func(method, path, body string, status int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:49000"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Queue-For-Restart", "true")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		app.worker.Wait()
		if w.Code != status {
			t.Fatalf("%s returned %d: %s", path, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	var preview struct{ Jars []string }
	result := request("POST", "/api/source/jenkins", `{"url":"https://`+protocolJob+`"}`, 200)
	if err := json.Unmarshal(result, &preview); err != nil || !slices.Equal(preview.Jars, []string{"build/libs/ProtocolLib-Spigot.jar", "build/libs/ProtocolLib.jar"}) {
		t.Fatal(string(result), err)
	}
	request("POST", "/api/source/jenkins", `{"url":"https://127.0.0.1/job/test/"}`, 400)
	save := func(url, jar string, status int) {
		body, _ := json.Marshal(map[string]string{"key": app.state.Plugins[0].Key, "kind": "project", "url": url, "jenkinsJar": jar})
		request("PUT", "/api/source", string(body), status)
	}
	for _, bad := range []string{"../Example.jar", "/root.jar", "bad.jar?foo", "x/../Example.jar", "a-sources.jar", "a-dev.jar", "https://example.org/a.jar", "a\nb.jar", "a\\b.jar"} {
		save("https://"+protocolJob, bad, 400)
	}
	save("https://github.com/example/example", "Example.jar", 400)
	save("https://"+protocolJob, "build/libs/ProtocolLib.jar", 200)
	p := &app.state.Plugins[0]
	if p.Choice == nil || p.Choice.JenkinsJar != "build/libs/ProtocolLib.jar" {
		t.Fatal(p.Choice)
	}
	c.checkRelease(ctx, *p, &p.Sources[0], "")
	var offers []pluginUpdate
	if err := json.Unmarshal(request("GET", "/api/updates", "", 200), &offers); err != nil || len(offers) != 1 || !offers[0].CanDownload {
		t.Fatal(offers, err)
	}
	stage := "/api/updates/" + offers[0].ID + "/stage"
	fixtures[target] = "not a JAR"
	request("POST", stage, "", 422)
	fixtures[target] = string(paper)
	var attempt updateAttempt
	if err := json.Unmarshal(request("POST", stage, "", 201), &attempt); err != nil || !attempt.NeedsReview || attempt.Status != "staged" {
		t.Fatal(attempt, err)
	}
	queue := "/api/update-history/" + attempt.ID + "/queue"
	request("POST", queue, `{}`, 409)
	request("POST", queue, `{"approveReview":true}`, 200)
	for dir, want := range map[string][]byte{plugins: original, d.updateDir: paper} {
		if got, err := os.ReadFile(filepath.Join(dir, "ProtocolLib.jar")); err != nil || !bytes.Equal(got, want) {
			t.Fatal(dir, err)
		}
	}
	save("https://"+protocolJob, "ProtocolLib-Spigot.jar", 200)
	request("POST", stage, "", 404)
}
