package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAIIncidentSignals(t *testing.T) {
	app := aiFixture(t)
	var d aiDetectors
	defer d.log.close()
	now := time.Now()
	h := healthReport{Live: true, MaxHeap: 100, Samples: []healthPoint{{Heap: 90, TPS: 20}}}
	for i, heap := range []int64{90, 95, 98, 91, 50, 50, 50, 94, 92, 90} {
		h.Samples[0].Time = now.Add(time.Duration(i) * 5 * time.Second).UnixMilli()
		h.Samples[0].Heap = heap
		if d.memory.health(h, true) != (i == 2 || i == 9) || d.memory.health(h, true) {
			t.Fatalf("memory check %d", i)
		}
	}
	app.notifications.maria = &mariaMonitor{}
	for i := 0; i < 4; i++ {
		at := now.Add(time.Duration(i) * 15 * time.Second)
		app.notifications.maria.latest.Store(&mariaReport{Checked: at, Connections: 90, Limit: 100, Issues: []string{"private"}})
		if reason, _ := d.detect(app, aiConfig{}, at); reason != "" {
			t.Fatal("disabled detector")
		}
		reason, ev := d.detect(app, aiConfig{Database: true}, at)
		data, _ := json.Marshal(ev)
		if (reason == databaseIncident) != (i == 2) || bytes.Contains(data, []byte("private")) {
			t.Fatalf("database check %d: %s", i, data)
		}
		if reason, _ := d.detect(app, aiConfig{Database: true}, at); reason != "" {
			t.Fatal("duplicate sample")
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "latest.log")
	app.console = &paperConsole{pluginsDir: dir, logPath: path}
	cfg := aiConfig{LogIncidents: true}
	appendLines := func(lines string, want string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.WriteString(lines); err != nil {
			t.Fatal(err)
		}
		f.Close()
		reason, ev := d.detect(app, cfg, now)
		data, _ := json.Marshal(ev)
		if reason != want || bytes.Contains(data, []byte("private")) || bytes.Contains(data, []byte("ExamplePlugin")) {
			t.Fatalf("got %q %s", reason, data)
		}
	}
	appendLines(crashLine+"\n", "")
	appendLines(strings.Repeat("[19:01:01] [Server thread/ERROR]: [private] private details\n", 3), pluginIncident)
	appendLines(crashLine+"\n", crashIncident)
	appendLines(crashLine+"\n"+recoveredLine+"\n", "")
	appendLines("[19:01:02] [Server thread/ERROR]: Failed to start the minecraft server\n", "Server startup failed")
}

func TestAIHistoryLifecycle(t *testing.T) {
	app := aiFixture(t)
	ctx := t.Context()
	a := app.assistant
	cfg := aiConfig{Endpoint: "https://example.org/v1/responses", Format: "responses", Model: "example", Memory: true}
	if err := a.save(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	key, err := app.credentials.protector(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	legacy := map[string]any{"time": time.Now().UTC(), "evidence": "{}", "answer": "legacy findings"}
	if _, err = app.db.Exec("UPDATE assistant_settings SET report=?", a.seal(key, "report", legacy)); err != nil {
		t.Fatal(err)
	}
	if err = app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	a = app.assistant
	id := a.latest.ID
	if id == "" || a.latest.Incident != performanceIncident || len(a.reports) != 1 {
		t.Fatal("legacy report missing")
	}
	routes := app.routes("test")
	change := func(id string, resolved bool, code int) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"id": id, "resolved": resolved})
		r := httptest.NewRequest(http.MethodPut, "/api/ai/investigations", bytes.NewReader(body))
		r.SetBasicAuth("admin", "test")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
	change("missing", true, 409)
	change(id, true, 200)
	var raw []byte
	if err := app.db.QueryRow("SELECT report FROM assistant_settings").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	plain, err := key.Open(nil, nil, raw, a.aad("report"))
	var oldReader struct{ Answer string }
	if err != nil || json.Unmarshal(plain, &oldReader) != nil || oldReader.Answer != "legacy findings" {
		t.Fatal("previous release cannot read the latest investigation")
	}
	if a.latest.Resolved == nil || a.latest.Followup == "" {
		t.Fatal("missing resolution snapshot")
	}
	if err = app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	a = app.assistant
	routes = app.routes("test")
	if a.latest.Resolved == nil || a.latest.Answer != "legacy findings" {
		t.Fatal("history lost on restart")
	}
	change(id, false, 200)
	if a.latest.Resolved != nil || a.latest.Followup != "" {
		t.Fatal("reopen failed")
	}
	if err = a.save(ctx, a.cfg, true); err != nil {
		t.Fatal(err)
	}
	if err = app.loadAssistant(); err != nil || len(app.assistant.reports) > 0 {
		t.Fatal("history retained after removal")
	}
}

func TestInvestigationKeepsSafePartialAnswer(t *testing.T) {
	app := aiFixture(t)
	a := app.assistant
	ctx := t.Context()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `data: {"type":"response.output_text.delta","delta":"Start "}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"type":"response.output_text.delta","delta":"tail secretkey sec"}`)
		fmt.Fprintln(w)
	}))
	defer provider.Close()
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", provider.URL)
	if err := a.save(ctx, aiConfig{Format: "responses", Endpoint: provider.URL, Key: "secretkey", Model: "mock", Memory: true}, false); err != nil {
		t.Fatal(err)
	}
	a.investigate(ctx, a.cfg, time.Now(), memoryIncident, nil)
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	report := app.assistant.latest
	if !report.Failed || !strings.Contains(report.Answer, "without a completion event") || !strings.HasSuffix(report.Answer, "**Incomplete answer**\n\nStart tail [redacted]") {
		t.Fatalf("unexpected saved report: %q", report.Answer)
	}
}

func TestInvestigationLimitAndFailedRequest(t *testing.T) {
	app := aiFixture(t)
	a := app.assistant
	ctx := t.Context()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "sensitive upstream details", http.StatusServiceUnavailable)
	}))
	defer provider.Close()
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", provider.URL)
	if err := a.save(ctx, aiConfig{Format: "chat", Endpoint: provider.URL, Model: "mock", Memory: true}, false); err != nil {
		t.Fatal(err)
	}
	for i := range reportLimit {
		a.reports = append(a.reports, aiReport{ID: fmt.Sprint(i), Incident: memoryIncident, Evidence: "{}", Answer: "prior"})
	}
	now := time.Now()
	a.investigate(ctx, a.cfg, now, memoryIncident, map[string]any{"live": true})
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	a = app.assistant
	if len(a.reports) != reportLimit || !a.latest.Failed || a.reports[1].ID != "0" || a.reports[reportLimit-1].ID != fmt.Sprint(reportLimit-2) || strings.Contains(a.latest.Answer, "sensitive") {
		t.Fatal("failed request did not preserve bounded, safe history")
	}
	a.investigate(ctx, a.cfg, now.Add(59*time.Minute), memoryIncident, nil)
	if a.lastAttempt != now.Unix() {
		t.Fatal("failure did not reserve the shared cooldown")
	}
}

func TestAITrendProjection(t *testing.T) {
	h := healthReport{Live: true, Players: &[]playerPing{{Name: "private"}}, Samples: []healthPoint{
		{Time: 1000, TPS: 1}, {Time: 120001, TPS: 18, MSPT: 42, Online: 5}, {Time: 121001, TPS: 17, MSPT: 56, Online: 3},
	}}
	data, _ := json.Marshal(healthTrend(h))
	for _, field := range []string{`"samples":2`, `"minTPS":17`, `"maxMSPT":56`, `"peakOnline":5`} {
		if !strings.Contains(string(data), field) || bytes.Contains(data, []byte("private")) {
			t.Fatal(string(data))
		}
	}
}
