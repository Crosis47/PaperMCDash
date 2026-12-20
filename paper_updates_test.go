package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const paperPayload = "new server jar"

func paperFixture(id int, channel, body string) string {
	a := paperArtifact{"26.3", id, fmt.Sprintf("%x", sha256.Sum256([]byte(body))), int64(len(body))}
	return fmt.Sprintf(`{"id":%d,"channel":%q,"commits":[{"message":"change %d"}],"downloads":{"server:default":{"name":%q,"size":%d,"url":%q,"checksums":{"sha256":%q}}}}`, id, channel, id, a.name(), len(body), a.url(), a.SHA256)
}

func paperTestApp(t *testing.T) (*dashboard, *string, *string) {
	t.Helper()
	app := notificationDashboard(t)
	plugins := app.state.Directory
	app.console = &paperConsole{pluginsDir: plugins}
	app.delivery = &updateDelivery{}
	app.state.Minecraft = "26.3"
	p, err := newPaperUpdater(t.TempDir(), plugins, "stage", filepath.Join(plugins, "server.jar"))
	if err != nil {
		t.Fatal(err)
	}
	app.paper = p
	if err = os.WriteFile(p.jar, []byte("installed"), 0600); err != nil {
		t.Fatal(err)
	}
	list := "[" + strings.Join([]string{paperFixture(11, "STABLE", "installed"), paperFixture(14, "BETA", "beta"), paperFixture(13, "STABLE", paperPayload), paperFixture(12, "ALPHA", "alpha")}, ",") + "]"
	payload := paperPayload
	p.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		if !strings.Contains(r.UserAgent(), "https://github.com/Crosis47/PaperMCDash") || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected headers %v", r.Header)
		}
		var body string
		switch {
		case r.URL.String() == "https://fill.papermc.io/v3/projects/paper/versions/26.3/builds":
			body = list
		case r.URL.Host == "fill-data.papermc.io" && strings.HasSuffix(r.URL.Path, "/paper-26.3-13.jar"):
			body = payload
		default:
			t.Errorf("unexpected URL %v", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	p.status = p.inspect(t.Context(), app.paperIdentity())
	if !p.status.available() {
		t.Fatalf("missing update %+v", p.status)
	}
	return app, &list, &payload
}

func TestPaperComparison(t *testing.T) {
	app, list, _ := paperTestApp(t)
	p := app.paper
	s := p.status
	if s.Current != 11 || s.Source != "Server JAR" || s.Latest.Build != 13 || len(s.Changes) != 2 || s.Changes[0].ID != 13 || s.Changes[1].Commits[0].Message != "change 12" || s.Changes[0].Downloads != nil {
		t.Fatalf("%+v", s)
	}
	p.jar = ""
	for _, b := range []int{0, 13, 14} {
		if got := p.inspect(t.Context(), paperIdentity{mc: "26.3", build: b}); got.available() || len(got.Changes) != 1 {
			t.Fatalf("build %d: %+v", b, got)
		}
	}
	for _, bad := range []string{"[]", "[" + paperFixture(14, "BETA", "beta") + "]", strings.ReplaceAll(*list, "fill-data.papermc.io", "other.invalid"), "invalid"} {
		*list = bad
		if got := p.inspect(t.Context(), paperIdentity{mc: "26.3", build: 11}); got.Problem == "" || got.available() {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestPaperCompanionBuild(t *testing.T) {
	app, _, _ := paperTestApp(t)
	app.state.Minecraft = "1.21.11"
	folder := filepath.Join(app.state.Directory, "PaperMCDash")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	for _, build := range []int{12, 0} {
		raw := fmt.Sprintf(`{"minecraft":"26.3","paperBuild":%d,"schema":1,"maxHeap":100,"samples":[{"time":%d}]}`, build, time.Now().UnixMilli())
		if err := os.WriteFile(filepath.Join(folder, "health.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		got := app.paper.inspect(t.Context(), app.paperIdentity())
		if got.Minecraft != "26.3" || got.Current != build || got.available() != (build == 12) {
			t.Fatalf("build %d: %+v", build, got)
		}
	}
}

func TestSidebarInstalledPaper(t *testing.T) {
	app, _, _ := paperTestApp(t)
	app.state.Minecraft = "1.21.11"
	sub, leave := app.live.subscribe([]string{"sidebar", "inventory"})
	defer leave()
	check := func(build int, changed bool) {
		t.Helper()
		events := app.live.take(sub)
		if events["sidebar"] != changed || events["inventory"] != changed {
			t.Fatalf("unexpected build events %v", events)
		}
		for _, path := range []string{"/api/inventory", "/api/inventory?view=sidebar"} {
			var data snapshot
			body := paperCall(t, app, "b", "GET", path, 200)
			if err := json.Unmarshal([]byte(body), &data); err != nil || data.Minecraft != "1.21.11" {
				t.Fatalf("configured version lost: %s", body)
			}
			if build == 0 && data.Paper != nil || build > 0 && (data.Paper == nil || *data.Paper != (installedPaper{"26.3", build})) {
				t.Fatalf("unexpected installed build: %s", body)
			}
		}
	}
	app.recordPaper(t.Context(), app.paper.status)
	check(11, true) // Newest stable is #13, but the installed JAR is #11.
	app.setInstalledPaper("26.3", 11)
	check(11, false)
	app.setInstalledPaper("26.3", 13)
	check(13, true)
	app.setInstalledPaper("26.3", 0)
	check(0, true)
}

func paperCall(t *testing.T, app *dashboard, user, method, path string, expected int) string {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	r.AddCookie(&http.Cookie{Name: "session", Value: user})
	w := httptest.NewRecorder()
	app.routes("").ServeHTTP(w, r)
	if w.Code != expected {
		t.Fatalf("%s %s: got %d want %d: %s", user, method, w.Code, expected, w.Body)
	}
	return w.Body.String()
}

func TestPaperStage(t *testing.T) {
	app, _, payload := paperTestApp(t)
	p := app.paper
	app.recordPaper(t.Context(), p.status)
	path := "/api/paper/stage?current=11&sha256=" + p.status.Latest.SHA256
	paperCall(t, app, "b", "POST", path, 403)
	paperCall(t, app, "a", "POST", path+"0", 409)
	p.notifyOnly = true
	paperCall(t, app, "a", "POST", path, 403)
	p.notifyOnly = false
	for _, invalid := range []string{"short", paperPayload + "!", strings.ToUpper(paperPayload)} {
		*payload = invalid
		paperCall(t, app, "a", "POST", path, 502)
		entries, err := os.ReadDir(p.directory)
		if err != nil || len(entries) > 0 {
			t.Fatalf("partial stage: %v %v", entries, err)
		}
	}
	*payload = paperPayload
	paperCall(t, app, "a", "POST", path, 201)
	if app.state.Paper == nil || app.state.Paper.Build != 11 {
		t.Fatal("staging changed the installed build in the sidebar")
	}
	paperCall(t, app, "a", "POST", path, 409)
	paperCall(t, app, "b", "GET", path, 403)
	paperCall(t, app, "b", "DELETE", path, 403)
	if view := paperCall(t, app, "b", "GET", "/api/paper", 200); strings.Contains(view, "stagePath") || strings.Contains(view, "canManage") || !strings.Contains(view, "change 13") {
		t.Fatal(view)
	}
	if data := paperCall(t, app, "a", "GET", path, 200); data != paperPayload {
		t.Fatal(data)
	}
	if active, err := os.ReadFile(p.jar); err != nil || string(active) != "installed" {
		t.Fatal("changed active server")
	}
	if _, err := os.Stat(filepath.Join(app.state.Directory, "update")); !os.IsNotExist(err) {
		t.Fatal("wrote plugin queue")
	}
	file := filepath.Join(p.directory, p.status.Latest.stagedName())
	if err := os.WriteFile(file, []byte("corrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	paperCall(t, app, "a", "GET", path, 409)
	paperCall(t, app, "a", "DELETE", path+"0", 409)
	paperCall(t, app, "a", "DELETE", path, 200)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("staged file remains")
	}
}

func TestPaperStageRechecksFeed(t *testing.T) {
	app, list, _ := paperTestApp(t)
	path := "/api/paper/stage?current=11&sha256=" + app.paper.status.Latest.SHA256
	*list = "[" + paperFixture(11, "STABLE", "installed") + "," + paperFixture(15, "STABLE", "different") + "]"
	paperCall(t, app, "a", "POST", path, 409)
	if app.paper.snapshot().Latest.Build != 15 {
		t.Fatal("changed build was not surfaced")
	}
}

func TestPaperStageDuringExternalUpgrade(t *testing.T) {
	app, _, _ := paperTestApp(t)
	p := app.paper
	transport := p.client.Transport
	p.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "fill-data.papermc.io" {
			if err := os.WriteFile(p.jar, []byte(paperPayload), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return transport.RoundTrip(r)
	})
	paperCall(t, app, "a", "POST", "/api/paper/stage?current=11&sha256="+p.status.Latest.SHA256, 409)
	if staged, err := p.staged(); err != nil || staged != nil {
		t.Fatalf("unexpected staging result %v %v", staged, err)
	}
	if got := p.inspect(t.Context(), app.paperIdentity()); got.Current != 13 || got.available() {
		t.Fatalf("external installation missed: %+v", got)
	}
}

func TestPaperAlerts(t *testing.T) {
	app, _, _ := paperTestApp(t)
	ctx := t.Context()
	n := app.notifications
	if err := n.save(ctx, "owner", notificationConfig{Channel: "discord", Webhook: testHook, Events: []string{"paper"}}, false); err != nil {
		t.Fatal(err)
	}
	sends := 0
	n.send = func(_ context.Context, _ notificationConfig, body string) error {
		if !strings.Contains(body, "Paper 26.3") || !strings.Contains(body, "#13") {
			t.Error(body)
		}
		sends++
		return nil
	}
	for range 2 {
		sub, stop := app.live.subscribe([]string{"paper"})
		app.recordPaper(ctx, app.paper.inspect(ctx, app.paperIdentity()))
		select {
		case <-sub.wake:
		default:
			t.Fatal("no live event")
		}
		stop()
		if err := n.flush(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if sends != 1 {
		t.Fatalf("%d alerts", sends)
	}
}
