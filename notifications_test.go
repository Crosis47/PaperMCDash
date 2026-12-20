package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"
)

const testHook = "https://discord.com/api/webhooks/123456/testsecret"

func notificationDashboard(t *testing.T) *dashboard {
	t.Helper()
	dir := t.TempDir()
	db, err := openStore(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	auth := &oidcAuth{config: oidcConfig{issuer: "issuer", sessionCookie: "session"}, sessions: map[string]oidcSession{
		"a":     {subject: "alice", renewedAt: time.Now(), role: oidcAdmin},
		"again": {subject: "alice", renewedAt: time.Now(), role: oidcAdmin},
		"b":     {subject: "bob", renewedAt: time.Now(), role: oidcViewer},
	}}
	app := &dashboard{db: db, oidc: auth, credentials: newCredentialStore(db, dir), state: snapshot{Directory: dir}}
	app.notifications = newNotifier(app, false)
	return app
}

func TestNotificationAccounts(t *testing.T) {
	t.Setenv("PPU_SMTP_HOST", "smtp.example.org")
	t.Setenv("PPU_SMTP_PORT", "465")
	t.Setenv("PPU_SMTP_FROM", "a@example.org")
	t.Setenv("PPU_SMTP_USERNAME", "user")
	t.Setenv("PPU_SMTP_PASSWORD", "topsecret")
	app := notificationDashboard(t)
	n := app.notifications
	handler := app.routes("")
	call := func(session, method string, c notificationConfig, status int) string {
		t.Helper()
		body, _ := json.Marshal(c)
		path := "/api/notifications"
		if method == "POST" {
			path += "/test"
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.AddCookie(&http.Cookie{Name: "session", Value: session})
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s got %d: %s", session, method, w.Code, w.Body)
		}
		return w.Body.String()
	}
	empty := notificationConfig{}
	call("", "GET", empty, 401)
	smtp := notificationConfig{Channel: "smtp", To: "b@example.org", Events: []string{"verified"}}
	call("a", "PUT", smtp, 200)
	call("b", "PUT", smtp, 400)
	denials := notificationConfig{Channel: "discord", Webhook: testHook, Events: []string{"whitelist"}}
	call("b", "PUT", denials, 400)
	call("a", "PUT", denials, 200)
	discord := notificationConfig{Channel: "discord", Webhook: testHook, Events: []string{"empty"}}
	call("b", "PUT", discord, 200)
	if got := call("b", "GET", empty, 200); strings.Contains(got, "secret") || strings.Contains(got, "example.org") || !strings.Contains(got, "empty") {
		t.Fatal(got)
	}
	if got := call("again", "GET", empty, 200); strings.Contains(got, "secret") || strings.Contains(got, "smtp.example.org") || strings.Contains(got, "a@example.org") || !strings.Contains(got, "b@example.org") || strings.Contains(got, "empty") {
		t.Fatal(got)
	}
	var count int
	if err := app.db.QueryRow("SELECT count(*) FROM notification_settings WHERE instr(config,'secret')>0 OR instr(config,'example.org')>0").Scan(&count); err != nil || count != 0 {
		t.Fatal("plaintext in settings", err)
	}
	call("a", "POST", notificationConfig{Channel: "smtp", To: "invalid"}, 400)
	var calls int
	n.send = func(_ context.Context, c notificationConfig, _ string) error {
		calls++
		if c.Password != "topsecret" || c.Host != "smtp.example.org" || c.Port != 465 || c.From != "a@example.org" || c.To != smtp.To || c.Username != "user" {
			t.Fatal("missing environment transport or user recipient")
		}
		return nil
	}
	call("a", "POST", smtp, 200)
	call("again", "POST", smtp, 429)
	if calls != 1 {
		t.Fatal(calls)
	}
	call("b", "DELETE", discord, 200)
	if strings.Contains(call("b", "GET", empty, 200), "empty") {
		t.Fatal("not removed")
	}
}

func TestSMTPEnvironment(t *testing.T) {
	for _, key := range []string{"HOST", "FROM", "USERNAME", "PASSWORD", "PORT"} {
		t.Setenv("PPU_SMTP_"+key, "")
	}
	app := notificationDashboard(t)
	n := app.notifications
	ctx := t.Context()
	c := notificationConfig{Channel: "smtp", To: "recipient@example.org", Events: []string{"available"}}
	if err := n.save(ctx, "owner", c, false); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: "session", Value: "a"})
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		app.routes("").ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	const endpoint = "/api/notifications"
	if strings.Contains(request("GET", "/notifications", "", 200), "notify-smtp") || strings.Contains(request("GET", endpoint, "", 200), "smtp") {
		t.Fatal("unconfigured SMTP visible")
	}
	request("PUT", endpoint, `{"channel":"smtp","to":"me@example.org"}`, 400)
	request("POST", endpoint+"/test", `{"channel":"smtp","to":"me@example.org"}`, 400)
	n.emit(ctx, "available", "disabled", "should not queue")
	t.Setenv("PPU_SMTP_HOST", "smtp.example.org")
	if smtpFromEnv() != nil {
		t.Fatal("missing sender accepted")
	}
	t.Setenv("PPU_SMTP_FROM", "sender@example.org")
	t.Setenv("PPU_SMTP_USERNAME", "username")
	if smtpFromEnv() != nil {
		t.Fatal("missing password accepted")
	}
	t.Setenv("PPU_SMTP_USERNAME", "")
	t.Setenv("PPU_SMTP_PORT", "bad")
	if smtpFromEnv() != nil {
		t.Fatal("invalid port accepted")
	}
	t.Setenv("PPU_SMTP_PORT", "")
	n.smtp = smtpFromEnv()
	if n.smtp == nil || n.smtp.Port != 587 {
		t.Fatal("expected default STARTTLS port")
	}
	request("PUT", endpoint, `{"channel":"smtp","to":"me@example.org","host":"other.example.org"}`, 400)
	if !strings.Contains(request("GET", "/notifications", "", 200), "notify-smtp") {
		t.Fatal("SMTP hidden")
	}
	n.emit(ctx, "available", "enabled", "queued")
	calls := 0
	n.send = func(_ context.Context, got notificationConfig, body string) error {
		calls++
		if got.Host != "smtp.example.org" || got.To != c.To || strings.Contains(body, "should not queue") {
			t.Fatal("unexpected queued email")
		}
		return nil
	}
	n.smtp = nil
	if err := n.flush(ctx); err != nil || calls != 0 {
		t.Fatal("disabled SMTP delivered", err)
	}
	n.smtp = smtpFromEnv()
	if err := n.flush(ctx); err != nil || calls != 1 {
		t.Fatal("enabled SMTP failed", err)
	}
}

func TestNotificationQueue(t *testing.T) {
	app := notificationDashboard(t)
	n := app.notifications
	ctx := t.Context()
	c := notificationConfig{Channel: "discord", Webhook: testHook, Events: []string{"available", "verified", "failed"}}
	if err := n.save(ctx, "owner", c, false); err != nil {
		t.Fatal(err)
	}
	p := Plugin{Name: "Example", Version: "1.0", Key: "example", Sources: []SourceListing{{Tracked: true, ReleaseState: "newer-release", Release: &Release{Version: "2.0"}}}}
	n.scan(ctx, []Plugin{p}, false)
	n.scan(ctx, []Plugin{p}, false)
	a := updateAttempt{ID: "attempt", Plugin: "Test", Status: "queued"}
	n.attempt(ctx, a)
	a.Status = "verified"
	n.attempt(ctx, a)
	var calls int
	n.send = func(_ context.Context, config notificationConfig, body string) error {
		calls++
		if config.Webhook != testHook || strings.Count(body, "Example") != 1 || !strings.Contains(body, "Installed and enabled") || strings.Contains(body, "Queued") {
			t.Fatal(body)
		}
		if calls == 1 {
			return errors.New("test failure")
		}
		return nil
	}
	flush := func() {
		t.Helper()
		if err := n.flush(ctx); err != nil {
			t.Fatal(err)
		}
	}
	flush()
	flush()
	if calls != 1 {
		t.Fatal("unexpected retry")
	}
	if _, err := app.db.Exec("UPDATE notification_queue SET due=0"); err != nil {
		t.Fatal(err)
	}
	flush()
	n.scan(ctx, []Plugin{p}, false)
	n.attempt(ctx, a)
	flush()
	if calls != 2 {
		t.Fatal("unexpected delivery count", calls)
	}
}

func TestHealthAlerts(t *testing.T) {
	var got []string
	var state notificationHealth
	emit := func(kind, msg string) { got = append(got, kind) }
	state.observe(healthReport{}, emit)
	for i := 1; i <= 6; i++ {
		p := healthPoint{Time: int64(i), TPS: 17}
		if i == 1 {
			p.Online = 1
		}
		if i >= 4 {
			p.TPS = 20
		}
		r := healthReport{Samples: []healthPoint{p}, Live: true, Pending: i >= 4}
		state.observe(r, emit)
		state.observe(r, emit)
	}
	state.observe(healthReport{}, emit)
	state.observe(healthReport{}, emit)
	state.observe(healthReport{Live: true, Samples: []healthPoint{{Time: 10, TPS: 20}}}, emit)
	if !slices.Equal(got, []string{"empty", "tps", "restart", "tps", "heartbeat", "heartbeat"}) {
		t.Fatal(got)
	}
}

func TestTickIncidentDetails(t *testing.T) {
	var state notificationHealth
	var events []string
	emit := func(kind, msg string) { events = append(events, kind+" "+msg) }
	ping := 46.0
	r := healthReport{Live: true, Capacity: 50, MaxHeap: 8 << 30, Uptime: 3600}
	check := func(at int64, tps, mspt float64) {
		r.Samples = append(r.Samples, healthPoint{Time: at * 1000, TPS: tps, MSPT: mspt, Online: 6, Ping: &ping, Heap: 6 << 30})
		state.observe(r, emit)
		state.observe(r, emit)
	}
	check(5, 18, 50)
	check(10, 16, 57)
	r.Samples = append(r.Samples, healthPoint{Time: 12000, TPS: 13.2, MSPT: 83})
	check(15, 15, 60)
	if len(events) != 1 {
		t.Fatal(events)
	}
	for _, want := range []string{"mspt High MSPT", "for 10s", "15.00 TPS", "60.00 MSPT", "Worst 13.20 TPS · 83.00 MSPT", "6/50 players", "46 ms avg ping", "Heap 6.0/8.0 GiB (75%)", "Uptime 1h0m0s", "10.00 ms over"} {
		if !strings.Contains(events[0], want) {
			t.Errorf("missing %q in %s", want, events[0])
		}
	}
	check(20, 17, 42)
	check(25, 17, 42)
	check(30, 17, 42)
	if len(events) != 3 || !strings.Contains(events[1], "tps Low TPS") || !strings.Contains(events[1], "within budget") || !strings.Contains(events[2], "MSPT recovered after 15s") {
		t.Fatal(events)
	}
	check(35, 18, 41)
	check(40, 20, 40)
	check(45, 20, 38)
	if len(events) != 4 || !strings.Contains(events[3], "TPS recovered after 25s") || !strings.Contains(events[3], "Worst 13.20 TPS") {
		t.Fatal(events)
	}
}

func TestTickProfileOverlap(t *testing.T) {
	for _, tc := range []struct {
		start, end int64
		want       bool
	}{{11000, 19000, true}, {1000, 9000, false}} {
		var state notificationHealth
		r := healthReport{Live: true, Profile: &tickProfile{Start: tc.start, End: tc.end, Samples: 100,
			Top: []profileEntry{{Plugin: "Example", Hits: 70, Method: "Task.tick", MethodHits: 60}}}}
		var alerts []string
		for i := int64(10); i <= 35; i += 5 {
			p := healthPoint{Time: i * 1000, TPS: 20, MSPT: 61}
			if i >= 25 {
				p.MSPT = 30
			}
			r.Samples = append(r.Samples, p)
			state.observe(r, func(kind, body string) { alerts = append(alerts, body) })
		}
		if len(alerts) != 2 {
			t.Fatal(alerts)
		}
		for _, body := range alerts {
			if strings.Contains(body, "Example 70.0%") != tc.want || strings.Contains(body, "Task.tick (60 hits)") != tc.want {
				t.Fatal(body)
			}
		}
	}
}

func TestTickSubscriptionsAndStaleSamples(t *testing.T) {
	app := notificationDashboard(t)
	n, ctx := app.notifications, t.Context()
	if err := n.save(ctx, "owner", notificationConfig{Channel: "discord", Webhook: testHook, Events: []string{"mspt"}}, false); err != nil {
		t.Fatal(err)
	}
	var state notificationHealth
	emit := func(kind, msg string) { n.emit(ctx, kind, kind, msg) }
	for i := 1; i <= 6; i++ {
		state.observe(healthReport{Live: i != 3, MaxHeap: 2 << 30, Samples: []healthPoint{{Time: int64(i) * 5000, TPS: 14, MSPT: 58}}}, emit)
		if i == 5 {
			var count int
			if err := app.db.QueryRow("SELECT count(*) FROM notification_queue").Scan(&count); err != nil || count != 0 {
				t.Fatal("stale samples counted", err, count)
			}
		}
	}
	var body string
	n.send = func(_ context.Context, _ notificationConfig, b string) error { body = b; return nil }
	if err := n.flush(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "High MSPT") || strings.Contains(body, "Low TPS") || strings.Contains(body, "avg ping") || !strings.Contains(body, "8.00 ms over") {
		t.Fatal(body)
	}
}

func TestNotificationTransport(t *testing.T) {
	client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.String() != testHook+"?wait=true" || !strings.Contains(string(body), `"allowed_mentions":{"parse":[]}`) || !strings.Contains(string(body), "@everyone") {
			t.Errorf("unexpected webhook payload %s", body)
		}
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	})}
	if err := sendDiscord(t.Context(), client, testHook, "@everyone"); err != nil {
		t.Fatal(err)
	}
	for _, hook := range []string{"https://discord.com.evil.org/api/webhooks/1/test", testHook + "?redirect=1", "http://discord.com/api/webhooks/1/test"} {
		if (notificationConfig{Channel: "discord", Webhook: hook}).validate() == nil {
			t.Fatal("bad webhook accepted")
		}
	}
	for _, port := range []int{465, 587} {
		t.Run(fmt.Sprint(port), func(t *testing.T) {
			fixture := httptest.NewTLSServer(nil)
			defer fixture.Close()
			pool := x509.NewCertPool()
			pool.AddCert(fixture.Certificate())
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			received := make(chan string, 1)
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(4 * time.Second))
				if port == 465 {
					conn = tls.Server(conn, fixture.TLS)
				}
				tp := textproto.NewConn(conn)
				tp.PrintfLine("220 ready")
				for {
					line, err := tp.ReadLine()
					if err != nil {
						return
					}
					switch {
					case strings.HasPrefix(line, "EHLO"):
						tp.PrintfLine("250-test")
						tp.PrintfLine("250-STARTTLS")
						tp.PrintfLine("250 AUTH PLAIN")
					case line == "STARTTLS":
						tp.PrintfLine("220 continue")
						tp = textproto.NewConn(tls.Server(conn, fixture.TLS))
					case strings.HasPrefix(line, "AUTH PLAIN"):
						tp.PrintfLine("235 authenticated")
					case line == "DATA":
						tp.PrintfLine("354 continue")
						data, _ := io.ReadAll(tp.DotReader())
						received <- string(data)
						tp.PrintfLine("250 received")
					case line == "QUIT":
						tp.PrintfLine("221 bye")
						return
					default:
						tp.PrintfLine("250 ok")
					}
				}
			}()
			conn, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(4 * time.Second))
			c := notificationConfig{Host: "example.com", Port: port, Username: "user", Password: "secret", From: "x@example.org", To: "y@example.org"}
			if err := sendMail(conn, c, "Test message", &tls.Config{ServerName: "example.com", RootCAs: pool}); err != nil {
				t.Fatal(err)
			}
			if body := <-received; !strings.Contains(body, "Test message") || !strings.Contains(body, "To: y@example.org") {
				t.Fatal(body)
			}
		})
	}
}
