package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestPlayerListAccess(t *testing.T) {
	auth := &oidcAuth{config: oidcConfig{sessionCookie: "session"}, sessions: map[string]oidcSession{
		"viewer": {role: oidcViewer, renewedAt: time.Now()},
		"admin":  {role: oidcAdmin, renewedAt: time.Now()},
	}}
	console := &paperConsole{pluginsDir: t.TempDir()}
	console.feed.received = time.Now()
	console.feed.direct = healthReport{Live: true, Direct: true, Schema: 1, MaxHeap: 100,
		Samples: []healthPoint{{Time: time.Now().UnixMilli(), Online: 2}},
		PluginTraffic: &pluginTraffic{IntervalMS: 1000, Owners: map[string]string{"private:channel": "TestPlugin"},
			Sockets: map[string][4]int64{"TestPlugin · SQL": {1, 2, 3, 4}}, SQLSources: map[string][]string{"TestPlugin · SQL": {"pool"}}},
		Players: &[]playerPing{{Name: "Alice", Ping: 82, Traffic: &playerTraffic{Edition: "Java protocol", IntervalMS: 1000, Sent: 123, Channels: map[string][4]int64{"private:channel": {0, 123, 0, 123}}}}, {Name: "Bob", Ping: 4, Excluded: "lan"}}}
	app := &dashboard{oidc: auth, console: console}
	server := httptest.NewServer(app.routes(""))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, role := range []string{"viewer", "admin"} {
		headers := http.Header{"Cookie": {"session=" + role}, "Origin": {server.URL}}
		for _, path := range []string{"/network", "/network.js"} {
			req := httptest.NewRequest("GET", path, nil)
			req.Header = headers.Clone()
			w := httptest.NewRecorder()
			server.Config.Handler.ServeHTTP(w, req)
			if w.Code != 200 || (path == "/network" && strings.Contains(w.Body.String(), `id="net-details"`) != (role == "admin")) {
				t.Fatalf("%s %s network access: %d", role, path, w.Code)
			}
		}
		check := func(body string) {
			t.Helper()
			if !strings.Contains(body, `"online":2`) {
				t.Fatal(body)
			}
			for _, field := range []string{`"players"`, "Alice", "Bob", `"ping":82`, `"excluded":"lan"`, `"traffic"`, "private:channel", "TestPlugin", `"pluginTraffic"`, `"sqlSources"`} {
				if strings.Contains(body, field) != (role == "admin") {
					t.Fatalf("%s: %s", role, body)
				}
			}
		}
		req := httptest.NewRequest("GET", "/api/health", nil)
		req.Header = headers.Clone()
		w := httptest.NewRecorder()
		server.Config.Handler.ServeHTTP(w, req)
		check(w.Body.String())
		for _, path := range []string{"/api/health/live", "/api/live?page=dashboard", "/api/live?page=network"} {
			ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+path, &websocket.DialOptions{HTTPHeader: headers})
			if err != nil {
				t.Fatal(err)
			}
			if path != "/api/health/live" {
				if _, ready, err := ws.Read(ctx); err != nil || string(ready) != `{"event":"ready"}` {
					t.Fatalf("%s: %s %v", path, ready, err)
				}
			}
			_, body, err := ws.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			check(string(body))
			ws.CloseNow()
		}
	}
}

func TestCompanionPush(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "PaperMCDash")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("k", 72)
	if err := os.WriteFile(filepath.Join(folder, "live.key"), []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	console := &paperConsole{pluginsDir: dir}
	app := &dashboard{console: console}
	server := httptest.NewServer(app.routes("secret"))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	endpoint := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/health/push"
	connect := func(token, origin string, want int) *websocket.Conn {
		t.Helper()
		headers := http.Header{}
		headers.Set("X-PaperMCDash-Key", token)
		if origin != "" {
			headers.Set("Origin", origin)
		}
		ws, res, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPHeader: headers})
		if res == nil || res.StatusCode != want || (want == 101) != (err == nil) {
			t.Fatalf("expected %d, response=%v err=%v", want, res, err)
		}
		return ws
	}
	connect(strings.Repeat("z", 72), "", 403)
	connect(key, server.URL, 403)
	ws := connect(key, "", 101)
	defer ws.CloseNow()
	r := healthReport{Schema: 1, MaxHeap: 1000, Samples: []healthPoint{{Time: time.Now().UnixMilli(), TPS: 20, Online: 1}},
		Stats: &tickStats{Instant: 19.8, TPS5: 19.9, ExcludeLAN: true, Windows: []tickWindow{{Seconds: 5, Count: 100}, {Seconds: 10, Count: 200}, {Seconds: 60, Count: 1200}}}}
	push := func(want string) {
		t.Helper()
		r.Samples[0].Time = time.Now().UnixMilli()
		data, _ := json.Marshal(r)
		if err := ws.Write(ctx, websocket.MessageText, data); err != nil {
			t.Fatal(err)
		}
		_, mode, err := ws.Read(ctx)
		if err != nil || string(mode) != want {
			t.Fatalf("mode %s expected %s err=%v", mode, want, err)
		}
	}
	r.Players = &[]playerPing{{Name: "LocalPlayer", Ping: 5, Excluded: "lan"}}
	push("idle")
	ch, unsubscribe := console.feed.subscribe(dir)
	defer unsubscribe()
	<-ch
	time.Sleep(110 * time.Millisecond)
	push("live")
	select {
	case data := <-ch:
		if strings.Contains(string(data.public), "LocalPlayer") || !strings.Contains(string(data.admin), "LocalPlayer") {
			t.Fatal("roster was not restricted to admin stream")
		}
		if !strings.Contains(string(data.public), `"direct":true`) {
			t.Fatal(string(data.public))
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	got, err := console.currentHealth()
	if err != nil || got.Stats == nil || got.Stats.Instant != 19.8 || got.Samples[0].Ping != nil || !got.Stats.ExcludeLAN {
		t.Fatalf("%+v %v", got, err)
	}
	r.Stats = nil
	data, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(folder, "health.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	console.feed.mu.Lock()
	console.feed.received = time.Now().Add(-3 * time.Second)
	console.feed.mu.Unlock()
	if fallback, err := console.currentHealth(); err != nil || fallback.Direct || !fallback.Live {
		t.Fatalf("file fallback: %+v %v", fallback, err)
	}
}

func TestRollingTickStats(t *testing.T) {
	p := healthPoint{Time: 5000, Online: 2}
	s := tickStats{Instant: 19, TPS5: 19.2, TPS5m: 19.9, TPS15m: 20, ExcludeLAN: true, PingPlayers: 1,
		Windows: []tickWindow{{5, 97, 6, 2, 54}, {10, 190, 4, 1, 54}, {60, 1180, 3, 1, 80}},
		Ticks:   []tickReading{{99, 4950, 54}, {100, 5000, 3}}}
	if !s.valid(p) {
		t.Fatal("valid timing data rejected")
	}
	s.Consistency = &tickConsistency{P95: 7, P99: 17, OverBudget: 5, LongestRun: 2}
	if !s.valid(p) || s.Consistency == nil {
		t.Fatal("valid consistency data rejected")
	}
	s.Consistency.LongestRun = 6
	if !s.valid(p) || s.Consistency != nil {
		t.Fatal("invalid streak should only discard consistency data")
	}
	s.Ticks[1].Number = 99
	if s.valid(p) {
		t.Fatal("duplicate tick")
	}
	s.Ticks[1].Number = 100
	s.PingPlayers = 3
	if s.valid(p) {
		t.Fatal("ping sample exceeds total players")
	}
	s.PingPlayers = 1
	s.Windows[1].Max = 2
	if s.valid(p) {
		t.Fatal("average above maximum")
	}
}

func TestLiveHealthStream(t *testing.T) {
	dir := t.TempDir()
	app := &dashboard{console: &paperConsole{pluginsDir: dir}}
	server := httptest.NewServer(app.routes("secret"))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/health/live"
	connect := func(origin string, authenticated bool, expected int) *websocket.Conn {
		t.Helper()
		req, _ := http.NewRequest("GET", server.URL, nil)
		if authenticated {
			req.SetBasicAuth("admin", "secret")
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		ws, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: req.Header})
		if res == nil || res.StatusCode != expected || (expected == 101) != (err == nil) {
			t.Fatalf("expected %d, got %v, %v", expected, res, err)
		}
		if ws != nil {
			t.Cleanup(func() { ws.CloseNow() })
		}
		return ws
	}
	connect(server.URL, false, 401)
	connect("", true, 403)
	connect("https://unrelated.example", true, 403)
	first := connect(server.URL, true, 101)
	second := connect(server.URL, true, 101)
	check := func(want string) {
		t.Helper()
		for _, ws := range []*websocket.Conn{first, second} {
			kind, data, err := ws.Read(ctx)
			if err != nil || kind != websocket.MessageText || !strings.Contains(string(data), want) {
				t.Fatalf("expected %q, got %s, err=%v", want, data, err)
			}
		}
	}
	check("null")
	folder := filepath.Join(dir, "PaperMCDash")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "health.json")
	report := healthReport{Schema: 1, MaxHeap: 1024, Samples: []healthPoint{{Time: time.Now().UnixMilli(), TPS: 20, Online: 2}}}
	write := func() {
		t.Helper()
		data, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	check(`"online":2`)
	report.Samples[0].Online = 0
	report.Samples[0].Time = time.Now().Add(-14 * time.Second).UnixMilli()
	write()
	check(`"live":true`)
	check(`"live":false`)
	report.Schema = 0
	write()
	check(`"error"`)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("null")
}
