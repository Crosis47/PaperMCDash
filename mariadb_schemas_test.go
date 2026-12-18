package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSchemaMetrics(t *testing.T) {
	g := gatewayFixture(t)
	n := g.app.notifications
	n.maria = &mariaMonitor{instance: "one"}
	var tracker schemaSampler
	now := time.Now()
	record := func(at time.Time, uptime, reads int64) *schemaStats {
		s := schemaSnapshot{Checked: at, Databases: map[string]*schemaStats{"game": {Data: 123}}}
		tracker.apply(s, uptime, map[string]ioTotals{"game": {reads, reads * 2}})
		if err := n.saveSchemas(t.Context(), s); err != nil {
			t.Fatal(err)
		}
		n.maria.schemas.Store(&s)
		return s.Databases["game"]
	}
	record(now.Add(-25*time.Hour), 10, 3)
	if record(now.Add(-time.Minute), 100, 10).Reads != nil {
		t.Fatal("gap")
	}
	if s := record(now, 160, 70); s.Reads == nil || *s.Reads != 1 || *s.Writes != 2 {
		t.Fatal(s)
	}
	h := g.app.routes("")
	get := func(user, path string, code int) string {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: user})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatal(path, w.Code)
		}
		return w.Body.String()
	}
	const api = "/api/mariadb/schemas"
	get("b", api, 403)
	get("b", api+"?name=game", 403)
	get("a", api+"?name=other", 404)
	if strings.Contains(get("b", "/database", 200), "schema-panel") || !strings.Contains(get("a", api, 200), "game") {
		t.Fatal("visibility")
	}
	if body := get("a", api+"?name=game", 200); strings.Count(body, "Data") != 2 || !strings.Contains(body, `"Reads":1`) {
		t.Fatal(body)
	}
	if record(now.Add(time.Minute), 220, 2).Reads != nil || record(now.Add(time.Minute*2), 1, 120).Reads != nil {
		t.Fatal("counter reset")
	}
}
func TestSchemaLive(t *testing.T) {
	if os.Getenv("PPU_TEST_SCHEMA") == "" {
		t.Skip("optional isolated test schema")
	}
	m := mariaFromEnv()
	if m == nil {
		t.Fatal("missing env")
	}
	defer m.db.Close()
	s := m.schemaSnapshot(t.Context(), &schemaSampler{}, mariaReport{Checked: time.Now()})
	st := s.Databases[os.Getenv("PPU_TEST_SCHEMA")]
	if st == nil || st.Tables != 1 || st.Data == 0 {
		t.Fatal(s.Notice)
	}
	t.Log(st, s.Notice)
}
