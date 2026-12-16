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
