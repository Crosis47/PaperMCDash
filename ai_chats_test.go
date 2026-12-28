package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSavedAIChats(t *testing.T) {
	app := aiFixture(t)
	app.oidc = &oidcAuth{config: oidcConfig{sessionCookie: "test", issuer: "https://login.example"}, sessions: map[string]oidcSession{
		"alice":  {subject: "user-a", role: oidcAdmin, renewedAt: time.Now()},
		"bob":    {subject: "user-b", role: oidcAdmin, renewedAt: time.Now()},
		"viewer": {subject: "user-c", role: oidcViewer, renewedAt: time.Now()},
	}}
	app.notifications = newNotifier(app, false)
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	cfg := aiConfig{Endpoint: "https://example.com/v1/responses", Format: "responses", Model: "m"}
	if err := app.assistant.save(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	cfg = app.assistant.cfg
	call := func(user, method, id string, body any, status int) string {
		t.Helper()
		data, _ := json.Marshal(body)
		req := httptest.NewRequest(method, "/api/ai/chats?id="+id, bytes.NewReader(data))
		req.AddCookie(&http.Cookie{Name: "test", Value: user})
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		app.assistant.handle(w, req)
		if w.Code != status {
			t.Fatalf("%s %s got %d: %s", user, method, w.Code, w.Body.String())
		}
		return strings.TrimSpace(w.Body.String())
	}
	call("viewer", "GET", "", nil, 403)
	if call("alice", "GET", "", nil, 200) != "[]" {
		t.Fatal("history should start empty")
	}
	input := map[string]any{"revision": cfg.Revision, "title": "Sensitive name", "days": 7, "turns": []chatTurn{{Question: "Why lag?\npassword: hidden", Answer: "Sensitive reply", Suggestion: "Sensitive proposed fact", Model: "m"}}}
	input["images"] = []string{"not allowed"}
	call("alice", "PUT", "", input, 400)
	delete(input, "images")
	var info chatInfo
	if err := json.Unmarshal([]byte(call("alice", "PUT", "", input, 200)), &info); err != nil || info.ID == "" || info.Version != 1 || info.Expires-info.Updated != 7*86400 {
		t.Fatal(info, err)
	}
	var title, body []byte
	if err := app.db.QueryRow("SELECT title,transcript FROM assistant_chats").Scan(&title, &body); err != nil || bytes.Contains(title, []byte("Sensitive")) || bytes.Contains(body, []byte("Sensitive")) || bytes.Contains(body, []byte("Why lag")) {
		t.Fatal("unencrypted chat", err)
	}
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	got := call("alice", "GET", info.ID, nil, 200)
	if !strings.Contains(got, "Sensitive proposed fact") || !strings.Contains(got, "Sensitive reply") || strings.Contains(got, "hidden") || !strings.Contains(got, "[redacted]") {
		t.Fatal(got)
	}
	if call("bob", "GET", "", nil, 200) != "[]" {
		t.Fatal("cross-owner list")
	}
	call("bob", "GET", info.ID, nil, 409)
	input["id"] = info.ID
	input["version"] = info.Version
	input["title"] = "Renamed"
	input["days"] = 90
	input["turns"] = []chatTurn{{Question: "follow up", Answer: "Second"}}
	call("bob", "PUT", "", input, 409)
	call("bob", "DELETE", "", input, 409)
	call("alice", "PUT", "", input, 200)
	call("alice", "PUT", "", input, 409)
	call("alice", "DELETE", "", input, 409)
	got = call("alice", "GET", info.ID, nil, 200)
	if !strings.Contains(got, "Renamed") || !strings.Contains(got, "Second") || !strings.Contains(got, "Sensitive reply") || !strings.Contains(got, `"days":90`) {
		t.Fatal(got)
	}
	input["version"] = 2
	call("alice", "DELETE", "", input, 200)
	call("alice", "PUT", "", input, 409)
	delete(input, "id")
	delete(input, "version")
	call("alice", "PUT", "", input, 200)
	if _, err := app.db.Exec("UPDATE assistant_chats SET expires=1"); err != nil {
		t.Fatal(err)
	}
	if call("alice", "GET", "", nil, 200) != "[]" {
		t.Fatal("expired chat visible")
	}
	call("bob", "PUT", "", input, 200)
	if err := app.purgeExpiredChats(t.Context()); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := app.db.QueryRow("SELECT count(*) FROM assistant_chats").Scan(&remaining); err != nil || remaining != 1 || call("bob", "GET", "", nil, 200) == "[]" {
		t.Fatal("cleanup must remove only expired chats", err)
	}

	if err := app.assistant.save(t.Context(), cfg, true); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := app.db.QueryRow("SELECT count(*) FROM assistant_chats").Scan(&count); err != nil || count != 0 {
		t.Fatal("provider removal retained chats", err)
	}
}

func TestAIResumeContext(t *testing.T) {
	a := aiFixture(t).assistant
	q := aiQuestion{Messages: []aiMessage{{"user", "old"}, {"assistant", strings.Repeat("a", 60000)}, {"user", "recent"}, {"assistant", strings.Repeat("b", 60000)}, {"user", "now"}}}
	got, err := a.prepare(httptest.NewRequest("POST", "/api/ai/ask", nil), q, &aiTurnInfo{})
	if err != nil || len(got) != 3 || got[0].Content != "recent" {
		t.Fatal("did not trim oldest pair", err)
	}
}
