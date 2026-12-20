package main

import (
	"context"
	"encoding/json"
	"github.com/coder/websocket"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLivePageAccessAndIsolation(t *testing.T) {
	auth := &oidcAuth{config: oidcConfig{sessionCookie: "session"}, sessions: map[string]oidcSession{
		"viewer": {role: oidcViewer, renewedAt: time.Now()}, "admin": {role: oidcAdmin, renewedAt: time.Now()},
	}}
	app := &dashboard{oidc: auth, console: &paperConsole{pluginsDir: t.TempDir()}, notifications: &notifier{maria: &mariaMonitor{}}}
	server := httptest.NewServer(app.routes(""))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	connect := func(page, role, origin string, allowed bool) *websocket.Conn {
		t.Helper()
		headers := http.Header{"Origin": {origin}, "Cookie": {"session=" + role}}
		ws, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/api/live?page="+page, &websocket.DialOptions{HTTPHeader: headers})
		if !allowed {
			if err == nil || res == nil || res.StatusCode != 403 {
				t.Fatalf("access %s %s: %v", page, role, err)
			}
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ws.CloseNow() })
		_, data, err := ws.Read(ctx)
		if err != nil || string(data) != `{"event":"ready"}` {
			t.Fatalf("ready %s %v", data, err)
		}
		return ws
	}
	for _, page := range []string{"console", "errors", "logs", "history", "repositories", "files", "unknown"} {
		connect(page, "viewer", server.URL, false)
	}
	connect("plugins", "viewer", "", false)
	connect("plugins", "admin", "https://wrong.example", false)
	plugins := connect("plugins", "viewer", server.URL, true)
	database := connect("database", "viewer", server.URL, true)
	app.live.publish("schemas")
	app.live.publish("credentials")
	app.live.publish("inventory")
	app.notifications.maria.latest.Store(&mariaReport{State: "Healthy", Connections: 27})
	app.live.publish("database")
	_, data, err := plugins.Read(ctx)
	if err != nil || string(data) != `{"event":"inventory"}` {
		t.Fatalf("inventory %s %v", data, err)
	}
	_, data, err = database.Read(ctx)
	if err != nil || !strings.Contains(string(data), `"Connections":27`) {
		t.Fatalf("database %s %v", data, err)
	}
	auth.mu.Lock()
	delete(auth.sessions, "viewer")
	auth.mu.Unlock()
	app.live.publish("inventory")
	if _, _, err := plugins.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("expired session %v", err)
	}
}

func TestLiveBusAndFolder(t *testing.T) {
	var events liveBus
	client, leave := events.subscribe([]string{"settings:mine", "inventory"})
	defer leave()
	events.publish("settings:other")
	if len(client.wake) != 0 {
		t.Fatal("cross-account update")
	}
	for i := 0; i < 100; i++ {
		events.publish("inventory")
		events.publish("settings:mine")
	}
	changes := events.take(client)
	if len(changes) != 2 || !changes["settings"] || !changes["inventory"] {
		t.Fatal(changes)
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	watch := watchDirectory(root, ".")
	ctx := t.Context()
	if watch(ctx).(map[string]any)["reset"] != true || watch(ctx) != nil {
		t.Fatal("initial folder snapshot")
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yml"), []byte("private data"), 0600); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(watch(ctx))
	if !strings.Contains(string(data), "config.yml") || strings.Contains(string(data), "private data") {
		t.Fatal(string(data))
	}
	if err := os.Remove(filepath.Join(dir, "config.yml")); err != nil {
		t.Fatal(err)
	}
	if removed := watch(ctx).(map[string]any)["removed"].([]string); len(removed) != 1 || removed[0] != "config.yml" {
		t.Fatal(removed)
	}
}

func TestLiveLogDeltas(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "latest.log")
	console := paperConsole{logPath: path, crashDir: filepath.Join(dir, "crash-reports")}
	logs, issues := console.watchLogs("logs"), console.watchLogs("errors")
	ctx := t.Context()
	const first = "[10:00:00] [Server thread/ERROR]: [Demo] Task #1 failed\n"
	const second = "[10:00:01] [Server thread/ERROR]: [Demo] Task #2 failed\n"
	write := func(text string) {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(first)
	if logs(ctx).(map[string]any)["text"] != first || logs(ctx) != nil {
		t.Fatal("log snapshot")
	}
	if issues(ctx).(map[string]any)["groups"].([]*errorGroup)[0].Count != 1 {
		t.Fatal("error snapshot")
	}
	write(first + second[:10])
	if logs(ctx) != nil || issues(ctx) != nil {
		t.Fatal("partial line exposed")
	}
	write(first + second)
	if logs(ctx).(map[string]any)["text"] != second {
		t.Fatal("expected only new line")
	}
	group := issues(ctx).(map[string]any)["groups"].([]*errorGroup)[0]
	if group.Count != 2 || group.Last != "10:00:01" {
		t.Fatal(group)
	}
	write(first + second + "Caused by: java.io.IOException: test\n")
	delta := issues(ctx).(map[string]any)
	if len(delta["groups"].([]*errorGroup)) != 2 {
		t.Fatal("continuation did not split causes")
	}
	write(second)
	if logs(ctx).(map[string]any)["reset"] != true || issues(ctx).(map[string]any)["reset"] != true {
		t.Fatal("truncation")
	}
	if err := os.Mkdir(console.crashDir, 0700); err != nil {
		t.Fatal(err)
	}
	if issues(ctx).(map[string]any)["crashes"] != true {
		t.Fatal("crash report directory")
	}
}
