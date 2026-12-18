package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMariaHealth(t *testing.T) {
	var h mariaHealth
	var alerts []string
	emit := func(s string) { alerts = append(alerts, s) }
	start := time.Now()
	sample := func(i int64, connections int64) mariaReport {
		at := start.Add(time.Duration(i) * time.Second)
		return h.observe(mariaSample{at: at, limit: 100, values: map[string]int64{
			"UPTIME": i + 100, "QUESTIONS": i * 4, "INNODB_BUFFER_POOL_PAGES_TOTAL": 100, "INNODB_BUFFER_POOL_PAGES_FREE": 25,
			"THREADS_CONNECTED": connections, "SLOW_QUERIES": i / 15,
		}}, at.Add(-time.Millisecond), nil, emit)
	}
	if r := sample(0, 90); r.Window != 0 || r.BufferUsed != 75 {
		t.Fatal(r)
	}
	if r := sample(15, 91); r.QPS != 4 || r.Slow != 1 || len(alerts) != 0 {
		t.Fatal(r, alerts)
	}
	sample(30, 95)
	sample(45, 98)
	sample(60, 20)
	if len(alerts) != 2 || !strings.Contains(alerts[1], "recovered") {
		t.Fatal(alerts)
	}
	for range 4 {
		h.observe(mariaSample{}, start, errors.New("secret"), emit)
	}
	if r := sample(135, 5); r.Window != 0 || len(alerts) != 4 || strings.Contains(strings.Join(alerts, " "), "secret") {
		t.Fatal(r, alerts)
	}
	h.prev.values["UPTIME"] = 10000
	if r := sample(150, 5); r.Window != 0 || !strings.Contains(alerts[len(alerts)-1], "restart") {
		t.Fatal(r, alerts)
	}
}

func TestMariaDashboard(t *testing.T) {
	g := gatewayFixture(t)
	n := g.app.notifications
	n.maria = &mariaMonitor{}
	n.maria.latest.Store(&mariaReport{State: "Healthy", Checked: time.Now(), Limit: 150, Connections: 25})
	h := g.app.routes("")
	for path, part := range map[string]string{"/": "maria-metrics", "/api/mariadb": `"Connections":25`, "/api/notifications": `"mariaEnabled":true`} {
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: "b"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), part) {
			t.Fatal(path, w.Code)
		}
	}
	ctx := t.Context()
	if !strings.Contains(g.dispatch(ctx, testAdmin, true, "database", "").body, "25/150") || strings.Contains(g.dispatch(ctx, testViewer, false, "database", "").body, "25/150") {
		t.Fatal("database permissions")
	}
	c := notificationConfig{Channel: "discord_dm", To: testAdmin, Events: []string{"database", "tps"}}
	if err := n.save(ctx, "owner", c, false); err != nil {
		t.Fatal(err)
	}
	n.emit(ctx, "database", "db", "MariaDB unavailable")
	n.emit(ctx, "tps", "lag", strings.Repeat("a", 680))
	var count int
	if err := g.app.db.QueryRow("SELECT count(*) FROM notification_queue WHERE body LIKE '%MariaDB%' AND length(body)<=650").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestMariaLive(t *testing.T) {
	if os.Getenv("PPU_TEST_MARIADB") != "1" {
		t.Skip("requires an isolated MariaDB instance")
	}
	m := mariaFromEnv()
	if m == nil {
		t.Fatal("missing connection settings")
	}
	defer m.db.Close()
	for range 2 {
		s, err := m.read(t.Context())
		if err != nil || s.limit < 1 || s.values["THREADS_CONNECTED"] < 1 {
			t.Fatal(s, err)
		}
		t.Log(s.values)
	}
}
