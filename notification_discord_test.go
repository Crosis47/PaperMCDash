package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDiscordDMTransport(t *testing.T) {
	const recipient = "123456789012345678"
	for _, tc := range []struct {
		status   int
		response string
		success  bool
	}{
		{200, `{"id":"234567890123456789"}`, true},
		{200, `{"id":"../malformed"}`, false},
		{403, "{}", false},
		{302, "{}", false},
	} {
		count := 0
		client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
			count++
			if r.Method != "POST" || r.URL.Host != "discord.com" || r.URL.Scheme != "https" || r.Header.Get("Authorization") != "Bot test-token" {
				t.Fatal("unexpected Discord request")
			}
			b, _ := io.ReadAll(r.Body)
			if count == 1 {
				if r.URL.Path != "/api/v10/users/@me/channels" || string(b) != `{"recipient_id":"123456789012345678"}` {
					t.Fatal(r.URL, string(b))
				}
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": {"https://example.org"}}, Body: io.NopCloser(strings.NewReader(tc.response))}, nil
			}
			if r.URL.Path != "/api/v10/channels/234567890123456789/messages" || !strings.Contains(string(b), `"allowed_mentions":{"parse":[]}`) || !strings.Contains(string(b), `"content":"@everyone"`) {
				t.Fatal(r.URL, string(b))
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		})}
		err := sendDiscordDM(t.Context(), client, "test-token", recipient, "@everyone")
		if (err == nil) != tc.success || tc.success && count != 2 || !tc.success && count != 1 {
			t.Fatal(count, err)
		}
	}
}

func TestDiscordDMSubscriptions(t *testing.T) {
	const token = "server-only-token"
	const id = "123456789012345678"
	const settings = `{"channel":"discord_dm","to":"123456789012345678","events":["mspt"]}`
	t.Setenv("PPU_DISCORD_BOT_TOKEN", "")
	app := notificationDashboard(t)
	n := app.notifications
	handler := app.routes("")
	call := func(owner, method, path, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: "session", Value: owner})
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want || strings.Contains(w.Body.String(), token) {
			t.Fatalf("unexpected response to %s %s (%d)", method, path, w.Code)
		}
		return w.Body.String()
	}
	const api = "/api/notifications"
	if strings.Contains(call("a", "GET", "/notifications", "", 200), "notify-discord_dm") || strings.Contains(call("a", "GET", api, "", 200), "discord_dm") {
		t.Fatal("bot enabled without token")
	}
	call("a", "PUT", api, settings, 400)
	t.Setenv("PPU_DISCORD_BOT_TOKEN", token)
	app.notifications = newNotifier(app, false)
	n = app.notifications
	handler = app.routes("")
	if !strings.Contains(call("a", "GET", "/notifications", "", 200), "notify-discord_dm") {
		t.Fatal("missing bot form")
	}
	call("a", "PUT", api, strings.Replace(settings, id, "username", 1), 400)
	call("a", "PUT", api, settings, 200)
	if !strings.Contains(call("a", "GET", api, "", 200), id) || strings.Contains(call("b", "GET", api, "", 200), id) {
		t.Fatal("incorrect DM ownership")
	}
	count := 0
	n.send = func(_ context.Context, c notificationConfig, _ string) error {
		if c.Channel != "discord_dm" || c.To != id || c.Password != token {
			t.Fatal("wrong bot or destination")
		}
		count++
		return nil
	}
	call("a", "POST", api+"/test", settings, 200)
	n.emit(t.Context(), "mspt", "first", "test")
	n.discordToken = ""
	n.emit(t.Context(), "mspt", "second", "disabled")
	if err := n.flush(t.Context()); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	n.discordToken = token
	if err := n.flush(t.Context()); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	call("a", "DELETE", api, settings, 200)
	if strings.Contains(call("a", "GET", api, "", 200), id) {
		t.Fatal("destination still present")
	}
}
