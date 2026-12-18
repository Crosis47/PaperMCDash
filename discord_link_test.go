package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dg "github.com/bwmarrin/discordgo"
)

func TestDiscordBasicLink(t *testing.T) {
	a := gatewayFixture(t).app
	a.oidc = nil
	a.notifications = newNotifier(a, false)
	if _, err := newDiscordGateway(a); err == nil {
		t.Fatal("gateway accepted anonymous access")
	}
	t.Setenv("PPU_DISCORD_ADMIN_IDS", "")
	t.Setenv("PPU_DISCORD_VIEWER_IDS", "")
	a.notifications = newNotifier(a, true)
	g, err := newDiscordGateway(a)
	if err != nil {
		t.Fatal(err)
	}
	a.notifications.gateway = g
	h := a.routes("password")
	post := func(data string, status int) linkState {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/discord/link", strings.NewReader(data))
		r.SetBasicAuth("admin", "password")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatal(w.Code, w.Body)
		}
		var state linkState
		if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	ctx := t.Context()
	c := notificationConfig{Channel: "discord_dm", To: testViewer, Events: []string{"available"}}
	if err := a.notifications.save(ctx, "admin", c, false); err != nil {
		t.Fatal(err)
	}
	code := post(`{"action":"start"}`, 200).Code
	g.claimCode(ctx, testAdmin, "sample", code)
	confirm := `{"action":"confirm","id":"` + testAdmin + `"}`
	post(confirm, 409)
	if err := a.notifications.save(ctx, "admin", c, true); err != nil {
		t.Fatal(err)
	}
	post(confirm, 200)
	if ok, admin := g.linkAccess(ctx, testAdmin); !ok || !admin {
		t.Fatal("basic account denied")
	}
	g.viewers = []string{testAdmin}
	if ok, admin := g.linkAccess(ctx, testAdmin); !ok || admin {
		t.Fatal("viewer limit ignored")
	}
}

func TestDiscordLink(t *testing.T) {
	g := gatewayFixture(t)
	ctx := t.Context()
	if _, err := g.app.db.Exec("DELETE FROM discord_links"); err != nil {
		t.Fatal(err)
	}
	g.admins, g.viewers = nil, nil
	h := g.app.routes("")
	call := func(session, method, path, data string, status int) linkState {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(data))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "session", Value: session})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s got %d %s", session, path, w.Code, w.Body)
		}
		var state linkState
		if status == 200 && path == "/api/discord/link" {
			if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
				t.Fatal(err)
			}
		}
		return state
	}
	link := func(session, action, id string, status int) linkState {
		t.Helper()
		method := "POST"
		if action == "" {
			method = "GET"
		}
		body, _ := json.Marshal(map[string]string{"action": action, "id": id})
		return call(session, method, "/api/discord/link", string(body), status)
	}
	link("", "", "", 401)
	code := link("a", "start", "", 200).Code
	if code == "" || link("again", "", "", 200).Code != "" || !link("b", "", "", 200).Expires.IsZero() {
		t.Fatal("challenge visibility")
	}
	s, _ := dg.New("Bot fake")
	var replies string
	s.Client = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		data, _ := io.ReadAll(r.Body)
		replies += string(data)
		return fakeDiscordResponse("{}"), nil
	})}
	g.interact(ctx, s, &dg.Interaction{ID: "1", AppID: "42", Token: "fake", Type: dg.InteractionApplicationCommand, GuildID: g.guild, Member: &dg.Member{User: &dg.User{ID: testAdmin, Username: "example"}}, Data: dg.ApplicationCommandInteractionData{Name: "link", Options: []*dg.ApplicationCommandInteractionDataOption{{Type: dg.ApplicationCommandOptionString, Name: "code", Value: code}}}})
	if !strings.Contains(replies, `"flags":64`) || strings.Contains(replies, code) || !strings.Contains(replies, "Return to Notifications") {
		t.Fatal(replies)
	}
	if ok, _ := g.linkAccess(ctx, testAdmin); ok {
		t.Fatal("premature grant")
	}
	g.claimCode(ctx, testViewer, "intruder", code)
	if who := link("again", "", "", 200).Candidate; who == nil || who.Name != "example" || who.ID != testAdmin {
		t.Fatal(who)
	}
	link("b", "confirm", testAdmin, 409)
	link("a", "confirm", testViewer, 409)
	if state := link("a", "confirm", testAdmin, 200); state.Access != "Administrator" || state.Linked == nil {
		t.Fatal(state)
	}
	link("again", "confirm", testAdmin, 409)
	if ok, admin := g.linkAccess(ctx, testAdmin); !ok || !admin {
		t.Fatal("missing admin")
	}
	owner := g.linkedOwner(ctx, testAdmin)
	var encrypted string
	if err := g.app.db.QueryRow("SELECT identity FROM discord_links WHERE owner=?", owner).Scan(&encrypted); err != nil || strings.Contains(encrypted, "example") || strings.Contains(encrypted, testAdmin) {
		t.Fatal("identity storage", err)
	}
	code = link("b", "start", "", 200).Code
	g.claimCode(ctx, testAdmin, "example", code)
	if link("b", "", "", 200).Candidate != nil {
		t.Fatal("duplicate link")
	}
	g.claimCode(ctx, testViewer, "viewer", code)
	g.admins = []string{testAdmin, testViewer}
	if state := link("b", "confirm", testViewer, 200); state.Access != "Viewer" {
		t.Fatal(state)
	}
	if ok, admin := g.linkAccess(ctx, testViewer); !ok || admin {
		t.Fatal("viewer escalation")
	}
	call("a", "PUT", "/api/notifications", `{"channel":"discord_dm","events":["crash"],"to":"`+testViewer+`"}`, 400)
	call("a", "PUT", "/api/notifications", `{"channel":"discord_dm","events":["crash"]}`, 200)
	n := g.app.notifications
	if c, _, err := n.load(ctx, owner, "discord_dm"); err != nil || c.To != testAdmin {
		t.Fatal(c, err)
	}
	n.emit(ctx, "crash", "1", "crash")
	g.pending = map[string]discordConfirmation{"one": {user: testAdmin}}
	link("a", "unlink", testAdmin, 200)
	if ok, _ := g.linkAccess(ctx, testAdmin); ok || len(g.pending) != 0 {
		t.Fatal("access retained")
	}
	for _, table := range []string{"notification_queue", "notification_settings"} {
		var count int
		if err := g.app.db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE owner=?", owner).Scan(&count); err != nil || count != 0 {
			t.Fatal(table, count, err)
		}
	}
	delete(n.auth.sessions, "b")
	if ok, _ := g.linkAccess(ctx, testViewer); ok || g.linkedOwner(ctx, testViewer) == "" {
		t.Fatal("signed out")
	}
	for _, action := range []string{"cancel", "expire"} {
		code = link("a", "start", "", 200).Code
		if action == "cancel" {
			link("a", "cancel", "", 200)
		} else {
			c := g.challenges[owner]
			c.expires = time.Now().Add(-time.Second)
			g.challenges[owner] = c
		}
		g.claimCode(ctx, testAdmin, "example", code)
		link("a", "confirm", testAdmin, 409)
	}
}
