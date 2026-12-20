package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func TestMariaFailure(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&net.DNSError{Name: "secret"}, "DNS"},
		{&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, "refused"},
		{context.DeadlineExceeded, "timed out"},
		{&tls.CertificateVerificationError{Err: errors.New("secret")}, "TLS"},
		{&mysql.MySQLError{Number: 1045, Message: "secret"}, "Access denied"},
		{errMariaStatus, "incomplete"},
		{errors.New("secret"), "failed"},
	} {
		state, hint := mariaFailure(tc.err)
		if !strings.Contains(state, tc.want) || strings.Contains(state+hint, "secret") {
			t.Fatal(state, hint)
		}
	}
}

func TestMariaPartial(t *testing.T) {
	var h mariaHealth
	for i := range 4 {
		at := time.Now().Add(time.Duration(i) * 15 * time.Second)
		s := mariaSample{at: at, limit: 100, values: map[string]int64{"THREADS_CONNECTED": 3, "UPTIME": int64(i * 15), "QUESTIONS": int64(i * 30)}}
		r := h.observe(s, at, nil, func(msg string) { t.Fatal(msg) })
		if r.State != "Partial" || r.Connections != 3 || r.HasBuffer || r.HasLocks || (i > 0 && r.QPS < 1.99) {
			t.Fatal(r)
		}
	}
}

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
			"INNODB_BUFFER_POOL_READS": i, "INNODB_BUFFER_POOL_READ_REQUESTS": i * 100,
		}}, at.Add(-time.Millisecond), nil, emit)
	}
	if r := sample(0, 90); r.Window != 0 || r.BufferUsed != 75 {
		t.Fatal(r)
	}
	if r := sample(15, 91); r.QPS != 4 || r.Slow != 1 || !r.HasReads || r.Reads != 15 || r.Requests != 1500 || len(alerts) != 0 {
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

func TestMariaHistory(t *testing.T) {
	g := gatewayFixture(t)
	n := g.app.notifications
	n.maria = &mariaMonitor{instance: "one"}
	h := g.app.routes("")
	now := time.Now().UTC().Truncate(time.Millisecond)
	for _, age := range []time.Duration{25 * time.Hour, time.Minute, 0} {
		if err := n.recordMaria(t.Context(), mariaReport{Checked: now.Add(-age), State: "Healthy"}); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := g.app.db.QueryRow("SELECT count(*) FROM maria_history").Scan(&count); err != nil || count != 2 {
		t.Fatal(err, count)
	}
	get := func(path string, code int, session string) string {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: session})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatal(path, w.Code)
		}
		return w.Body.String()
	}
	const api = "/api/mariadb/history"
	get(api, 401, "")
	get(api+"?since=bad", 400, "b")
	if !strings.Contains(get("/database", 200, "b"), "db-charts") || !strings.Contains(get("/", 200, "a"), "nav-database") {
		t.Fatal("missing database view")
	}
	if strings.Count(get(api, 200, "b"), "Healthy") != 2 || strings.Count(get(api+"?since="+strconv.FormatInt(now.Add(-time.Minute).UnixMilli(), 10), 200, "a"), "Healthy") != 1 {
		t.Fatal("bad history window")
	}
	n.maria.instance = "two"
	if strings.TrimSpace(get(api, 200, "b")) != "[]" {
		t.Fatal("mixed instances")
	}
}

func TestMariaDashboard(t *testing.T) {
	g := gatewayFixture(t).action(nil)
	n := g.app.notifications
	n.maria = &mariaMonitor{}
	n.maria.latest.Store(&mariaReport{State: "Healthy", Checked: time.Now(), Limit: 150, Connections: 25})
	h := g.app.routes("")
	for path, part := range map[string]string{"/": "nav-database", "/database": "maria-metrics", "/api/mariadb": `"Connections":25`, "/api/notifications": `"mariaEnabled":true`} {
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: "b"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), part) || (path == "/" && strings.Contains(w.Body.String(), "maria-metrics")) {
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
