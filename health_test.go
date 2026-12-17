package main

import (
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Crosis47/PaperMCDash/internal/control"
)

func TestCompanionProfile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "PaperMCDash"), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	p := &tickProfile{Start: now - 8000, End: now, Samples: 310, Top: []profileEntry{{Plugin: "TickProbe", Hits: 305, Method: "TickProbe.simulateWork", MethodHits: 305}}}
	report := healthReport{Schema: 1, MaxHeap: 1000, Profile: p, Samples: []healthPoint{{Time: now, TPS: 16, MSPT: 78}}}
	check := func(want bool) {
		t.Helper()
		body, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, "PaperMCDash", "health.json"), body, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := readHealth(dir)
		if err != nil || !got.Live || (got.Profile != nil) != want {
			t.Fatalf("health=%+v err=%v", got, err)
		}
	}
	check(true)
	p.Top[0].Hits = 311
	check(false)
	p.Top[0].Hits = 305
	p.Top[0].Method = "bad\nmethod"
	check(false)
	report.Profile = nil
	check(false)
}

func TestCompanionHealth(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "PaperMCDash")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	console := &paperConsole{pluginsDir: dir, terminalSocket: filepath.Join(dir, "t")}
	report := healthReport{Schema: 1, MaxHeap: 1000, RestartReady: true, Samples: []healthPoint{{Time: time.Now().UnixMilli(), TPS: 20, Heap: 100}}}
	save := func() {
		t.Helper()
		data, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "health.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(code int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		console.health(rec, httptest.NewRequest("GET", "/api/health", nil))
		if rec.Code != code {
			t.Fatalf("unexpected HTTP %d: %s", rec.Code, rec.Body)
		}
		return strings.TrimSpace(rec.Body.String())
	}
	action := func(name string, auth bool, code int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/console/server", strings.NewReader(`{"action":"`+name+`"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		console.serverControl(auth)(rec, req)
		if rec.Code != code {
			t.Fatalf("%s: HTTP %d: %s", name, rec.Code, rec.Body)
		}
	}
	if read(200) != "null" {
		t.Fatal("missing companion should be optional")
	}
	save()
	if got := read(200); !strings.Contains(got, `"live":true`) || !strings.Contains(got, `"ping":null`) {
		t.Fatal(got)
	}
	action("wait-empty", false, 403)
	action("cancel-empty", true, 409)
	report.RestartReady = false
	save()
	action("wait-empty", true, 409)
	report.RestartReady = true
	report.Live = true
	report.Samples[0].Time = time.Now().Add(-time.Minute).UnixMilli()
	save()
	if got := read(200); !strings.Contains(got, `"live":false`) {
		t.Fatal(got)
	}
	action("wait-empty", true, 409)
	report.Samples = nil
	save()
	read(503)
	report.Samples = []healthPoint{{Time: time.Now().UnixMilli(), TPS: 19, Online: 1}}
	save()
	socket, err := net.Listen("unix", console.terminalSocket+".control")
	if err != nil {
		t.Skipf("Unix socket unavailable: %v", err)
	}
	defer socket.Close()
	for _, name := range []string{"wait-empty", "cancel-empty"} {
		report.Pending = name == "cancel-empty"
		save()
		go func() {
			conn, err := socket.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			var req control.Request
			if json.NewDecoder(conn).Decode(&req) != nil || req.Action != name {
				return
			}
			json.NewEncoder(conn).Encode(control.Status{State: "running", CanRestart: true, EmptyRestart: true})
		}()
		action(name, true, 200)
	}
}
