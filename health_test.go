package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Crosis47/PaperMCDash/internal/control"
)

func TestSQLSourceFiltering(t *testing.T) {
	s := pluginTraffic{
		Sockets: map[string][4]int64{"Plan · SQL": {}, "Other · SQL": {}, "Web · HTTP": {}},
		SQLSources: map[string][]string{
			"Plan · SQL": {"loader", "pool"}, "Other · SQL": {"private worker"},
			"Web · HTTP": {"loader"}, "Absent · SQL": {"package"},
		},
	}
	s.filterSQLSources()
	if len(s.SQLSources) != 1 || len(s.SQLSources["Plan · SQL"]) != 2 {
		t.Fatal(s.SQLSources)
	}
}

func TestBedrockPing(t *testing.T) {
	r, err := parseHealth([]byte(`{"schema":1,"maxHeap":500,"samples":[{"time":` + fmt.Sprint(time.Now().UnixMilli()) + `,"online":2,"ping":42}],
		"players":[{"name":"Bedrock","pingSource":"geyser","ping":42},{"name":"Missing","pingSource":"bedrock","ping":0,"excluded":"unavailable"}]}`))
	if err != nil || r.Players == nil || (*r.Players)[0].PingSource != "geyser" || (*r.Players)[1].Excluded != "unavailable" {
		t.Fatalf("unexpected ping report: %+v %v", r.Players, err)
	}
}

func TestBandwidthHistory(t *testing.T) {
	r, err := parseHealth([]byte(`{"schema":1,"maxHeap":500,"samples":[
		{"time":1},{"time":2,"network":{"rxBps":1200,"txBps":0}},
		{"time":3,"network":{"rxBps":0,"txBps":-1}}]}`))
	if err != nil || r.Samples[0].Network != nil || r.Samples[1].Network == nil ||
		*r.Samples[1].Network != (networkRate{1200, 0}) || r.Samples[2].Network != nil {
		t.Fatalf("bandwidth samples: %+v %v", r.Samples, err)
	}
}

func TestPlanHistory(t *testing.T) {
	const now = 500000
	for _, tc := range []struct {
		stamp           int64
		count           int
		sample, average bool
	}{{now - 60000, 58, true, true}, {now, 2, true, false}, {now - 180001, 58, false, false}, {now + 1, 58, false, false}} {
		s := &planSample{Time: tc.stamp, planMetrics: planMetrics{Players: 10, Entities: 740, Chunks: 523, TPS: 17},
			Average: &planAverage{Samples: tc.count, planMetrics: planMetrics{Players: 4, Entities: 300, Chunks: 240, TPS: 20}}}
		data, err := json.Marshal(healthReport{Schema: 1, MaxHeap: 500, Plan: s, Samples: []healthPoint{{Time: now, TPS: 19}}})
		if err != nil {
			t.Fatal(err)
		}
		r, err := parseHealth(data)
		if err != nil || (r.Plan != nil) != tc.sample || (r.Plan != nil && r.Plan.Average != nil) != tc.average {
			t.Fatalf("%+v: %+v %v", tc, r.Plan, err)
		}
		if !tc.average {
			continue
		}
		var h notificationHealth
		var alert string
		r.Live = true
		for i := int64(0); i <= 15000; i += 5000 {
			r.Samples = []healthPoint{{Time: now + i, TPS: 16, MSPT: 60}}
			h.observe(r, func(kind, body string) { alert = body })
		}
		for _, want := range []string{"740 entities", "523 loaded chunks", "Prior hour avg (58 samples)", "20.00 TPS"} {
			if !strings.Contains(alert, want) {
				t.Fatalf("missing %q in %s", want, alert)
			}
		}
	}
}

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
		console.health(rec, httptest.NewRequest("GET", "/api/health", nil), false)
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
