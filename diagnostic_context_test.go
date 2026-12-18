package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDiagnosticContext(t *testing.T) {
	a := gatewayFixture(t).app
	a.notifications.maria = &mariaMonitor{}
	dir := t.TempDir()
	t.Setenv("PPU_REPORT_SERVER_DIR", dir)
	plugin := filepath.Join(a.state.Directory, "LuckPerms")
	if err := os.MkdirAll(plugin, 0700); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{
		filepath.Join(dir, "server.properties"): "view-distance=12\nrcon.password=secret\nmax-players=secret",
		filepath.Join(plugin, "config.yml"):     "data:\n  password: secret\n  pool-settings:\n    maximum-pool-size: 8\n",
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	h := a.routes("")
	for session, status := range map[string]int{"a": 200, "b": 403, "": 401} {
		r := httptest.NewRequest("GET", "/api/mariadb/report-context", nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: session})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != status || strings.Contains(body, "secret") || strings.Contains(body, "Download") || strings.Contains(body, "Example") != (status == 200) {
			t.Fatalf("%q %d %s", session, w.Code, body)
		}
		if status == 200 && (!strings.Contains(body, "maximum-pool-size\":\"8") || !strings.Contains(body, "view-distance\":\"12")) {
			t.Fatal(body)
		}
	}
}

func TestDiagnosticTickEvidence(t *testing.T) {
	b := analysisBucket{Time: 100000, Last: 160000}
	h := healthReport{Players: &[]playerPing{{Name: "secret"}}, Samples: []healthPoint{{Time: 160000, TPS: 19, MSPT: 46}}, Plan: &planSample{Time: 155000, planMetrics: planMetrics{Entities: 100}}, Profile: &tickProfile{End: 159000, Samples: 10, Top: []profileEntry{{Plugin: "Example", Hits: 4, Method: "secret"}}}}
	b.addMinecraft(h)
	b.addMinecraft(h)
	data, err := json.Marshal(b)
	if err != nil || strings.Contains(string(data), "secret") || len(b.Profiles) != 1 || b.Profiles[0].Hits["Example"] != 4 || b.Minecraft.PlanCount != 2 || b.Minecraft.MaxMSPT != 46 {
		t.Fatal(string(data), err)
	}
}

func TestDiagnosticSQLTiming(t *testing.T) {
	name := os.Getenv("PPU_TEST_DIGEST_SCHEMA")
	if name == "" {
		t.Skip("requires a test database with recorded statements")
	}
	m := mariaFromEnv()
	defer m.db.Close()
	n := &notifier{maria: m}
	s := analysisSample{at: time.Now(), uptime: 100, config: map[string]string{"PERFORMANCE_SCHEMA": "ON"}}
	m.schemas.Store(&schemaSnapshot{Checked: s.at, Databases: map[string]*schemaStats{name: {}}})
	tracker := analysisTracker{previous: analysisSample{at: s.at.Add(-time.Minute), uptime: 40, config: s.config}, lastTimings: map[string]schemaTiming{name: {}}}
	n.addSchemaTimes(t.Context(), &tracker, s)
	if tracker.bucket.SQLBySchema[name].Statements == 0 || len(tracker.bucket.SQLBySchema) != 1 {
		t.Fatal(tracker.bucket.SQLBySchema)
	}
}
