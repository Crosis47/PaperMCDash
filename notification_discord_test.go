package main

import (
	"context"
	"errors"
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

func TestDiscordDMFailureDetails(t *testing.T) {
	for _, tc := range []struct {
		step           string
		status         int
		response, hint string
	}{
		{"open DM", 401, `{"code":0,"message":"private"}`, "bot token"},
		{"open DM", 400, `{"code":10013}`, "Copy User ID"},
		{"open DM", 403, "<html>private</html>", "network"},
		{"send message", 403, `{"code":50007,"message":"private"}`, "DM privacy"},
		{"send message", 403, `{"code":50278}`, "no server in common"},
		{"send message", 429, `{"message":"private"}`, "rate limiting"},
	} {
		client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
			if !strings.HasPrefix(r.Header.Get("User-Agent"), "DiscordBot (https://github.com/Crosis47/PaperMCDash, ") || r.Header.Get("Authorization") != "Bot private" {
				t.Fatal("incorrect Discord headers")
			}
			if tc.step == "send message" && r.URL.Path == "/api/v10/users/@me/channels" {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":"234567890123456789"}`))}, nil
			}
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.response))}, nil
		})}
		err := sendDiscordDM(t.Context(), client, "Bot private", "123456789012345678", "private")
		msg := discordDeliveryMessage(err)
		if !strings.Contains(msg, tc.hint) || !strings.Contains(msg, tc.step) || strings.Contains(msg, "private") {
			t.Fatal(msg)
		}
	}
	if strings.Contains(discordDeliveryMessage(errors.New("private")), "private") {
		t.Fatal("raw error leaked")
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
	n.send = func(context.Context, notificationConfig, string) error {
		return discordRejection("send message", 403, 50007)
	}
	if !strings.Contains(call("b", "POST", api+"/test", settings, 502), "50007") {
		t.Fatal("missing test diagnostic")
	}
	n.emit(t.Context(), "mspt", "third", "test")
	if err := n.flush(t.Context()); err != nil || !strings.Contains(call("a", "GET", api, "", 200), "50007") {
		t.Fatal("missing delivery diagnostic", err)
	}
	call("a", "DELETE", api, settings, 200)
	if strings.Contains(call("a", "GET", api, "", 200), id) {
		t.Fatal("destination still present")
	}
}
