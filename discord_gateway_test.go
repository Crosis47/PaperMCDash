package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	dg "github.com/bwmarrin/discordgo"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	testAdmin  = "100000000000000001"
	testViewer = "100000000000000002"
	testGuild  = "100000000000000003"
)

func gatewayFixture(t *testing.T) *discordGateway {
	t.Helper()
	t.Setenv("PPU_DISCORD_BOT_TOKEN", "fake")
	t.Setenv("PPU_DISCORD_GATEWAY_ENABLED", "true")
	t.Setenv("PPU_DISCORD_ADMIN_IDS", testAdmin)
	t.Setenv("PPU_DISCORD_VIEWER_IDS", testViewer)
	t.Setenv("PPU_DISCORD_GUILD_ID", testGuild)
	t.Setenv("PPU_DISCORD_ROLE_IDS", "")
	t.Setenv("PPU_DISCORD_STATUS_CHANNEL_ID", "")
	a := notificationDashboard(t)
	a.console = &paperConsole{pluginsDir: a.state.Directory, logPath: filepath.Join(a.state.Directory, "latest.log")}
	a.state.Plugins = []Plugin{{Key: "example", Filename: "Example.jar", Name: "Example", Version: "1.0", Sources: []SourceListing{{
		Source: Source{Provider: "Modrinth", Project: "example"}, Tracked: true, Release: &Release{Version: "2.0", Provider: "Modrinth", Artifact: "Example.jar", Download: "https://cdn.modrinth.com/data/example/versions/foo/Example.jar"}, ReleaseState: "newer-release",
	}}}}
	g, err := newDiscordGateway(a)
	if err != nil {
		t.Fatal(err)
	}
	a.notifications.gateway = g
	for name, id := range map[string]string{"alice": testAdmin, "bob": testViewer} {
		if err := g.saveLink(t.Context(), fmt.Sprintf("%x", sha256.Sum256([]byte(name))), discordIdentity{ID: id, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func TestGatewayPermissionsAndConfirmation(t *testing.T) {
	g := gatewayFixture(t).action(nil)
	ctx := t.Context()
	if ok, _ := g.allowed("stranger", nil); ok {
		t.Fatal("unknown user allowed")
	}
	g.roles = []string{"staff"}
	if ok, _ := g.allowed(testAdmin, nil); ok {
		t.Fatal("missing role allowed")
	}
	if ok, admin := g.allowed(testViewer, g.roles); !ok || admin {
		t.Fatal("viewer permission")
	}
	if ok, admin := g.allowed(testAdmin, g.roles); !ok || !admin {
		t.Fatal("admin permission")
	}
	for _, cmd := range []string{"stop", "kick", "restart-now", "stage", "logs-errors", "confirm", "report", "broadcast", "fwhitelist-add", "fwhitelist-remove"} {
		if r := g.dispatch(ctx, testViewer, false, cmd, ""); !strings.Contains(r.body, "requires") {
			t.Fatal(cmd, r)
		}
	}
	for _, action := range []string{"fwhitelist-add", "fwhitelist-remove"} {
		if r := g.dispatch(ctx, testAdmin, true, action, "@a"); len(r.buttons) != 0 {
			t.Fatal(r)
		}
		const target = "Example Player#1234"
		r := g.dispatch(ctx, testAdmin, true, action, target)
		if len(r.buttons) != 2 || !strings.Contains(r.body, target) {
			t.Fatal(r)
		}
		c, ok := g.take(testAdmin, strings.TrimPrefix(r.buttons[0].CustomID, "pm:confirm:"))
		if !ok || c.action != action || serverRequest(c.action, c.arg).Reason != target {
			t.Fatal(c)
		}
	}
	updates, _ := g.currentUpdates(ctx)
	key := updates[0].ID
	r := g.dispatch(ctx, testAdmin, true, "skip", key)
	if len(r.buttons) != 2 {
		t.Fatal(r)
	}
	token := strings.TrimPrefix(r.buttons[0].CustomID, "pm:confirm:")
	if _, ok := g.take("other", token); ok {
		t.Fatal("confirmation stolen")
	}
	if _, ok := g.findUpdate(ctx, key); !ok {
		t.Fatal("skipped before confirmation")
	}
	r = g.dispatch(ctx, testAdmin, true, "confirm", token)
	if !strings.Contains(r.body, "Skipped") {
		t.Fatal(r)
	}
	if _, ok := g.findUpdate(ctx, key); ok {
		t.Fatal("skip ignored")
	}
	if _, ok := g.take(testAdmin, token); ok {
		t.Fatal("confirmation replayed")
	}
	g.pending[token] = discordConfirmation{user: testAdmin, until: time.Now().Add(-time.Second)}
	if _, ok := g.take(testAdmin, token); ok {
		t.Fatal("expired confirmation accepted")
	}
	if err := os.WriteFile(g.app.console.logPath, []byte("[Server thread/ERROR]: token=private\n[Server thread/ERROR]: visible\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := g.dispatch(ctx, testAdmin, true, "logs-errors", ""); !strings.Contains(r.body, "visible") || strings.Contains(r.body, "private") {
		t.Fatal(r)
	}
}

func TestGatewayAlertControls(t *testing.T) {
	g := gatewayFixture(t).action(nil)
	n := g.app.notifications
	ctx := t.Context()
	c := notificationConfig{Channel: "discord_dm", To: testAdmin, Events: []string{"crash", "available"}}
	if err := n.save(ctx, g.linkedOwner(ctx, testAdmin), c, false); err != nil {
		t.Fatal(err)
	}
	var sent []botReply
	n.send = func(_ context.Context, c notificationConfig, _ string) error {
		sent = append(sent, *c.card)
		return nil
	}
	checkMenu := func(menu botReply, action string) {
		t.Helper()
		_, rows := menu.render()
		if len(rows) > 5 || len(menu.buttons) == 0 || menu.buttons[0].Label != action ||
			!slices.ContainsFunc(menu.buttons, func(b dg.Button) bool { return b.CustomID == "pm:mute:whitelist" }) {
			t.Fatalf("invalid alert menu for %s", action)
		}
	}
	checkMenu(g.preferences(ctx, testAdmin, "alerts-pause", "1h"), "Resume")
	n.emit(ctx, "crash", "one", "Server crash")
	if err := n.flush(ctx); err != nil || len(sent) != 0 {
		t.Fatal(err, sent)
	}
	checkMenu(g.preferences(ctx, testAdmin, "alerts-resume", ""), "Pause 1h")
	g.preferences(ctx, testViewer, "mute", "crash")
	n.emit(ctx, "crash", "two", "Server crash")
	if err := n.flush(ctx); err != nil || len(sent) != 1 || len(sent[0].buttons) != 5 {
		t.Fatal(err, sent)
	}
	n.scan(ctx, g.app.state.Plugins, false)
	if err := n.flush(ctx); err != nil || len(sent) != 2 {
		t.Fatal(err, sent)
	}
	if !slices.ContainsFunc(sent[1].buttons, func(b dg.Button) bool { return b.Label == "Stage update" }) {
		t.Fatal(sent[1])
	}
	updates, _ := g.currentUpdates(ctx)
	id := updates[0].ID
	if r := g.reminder(ctx, testViewer, id); strings.Contains(r.body, "Reminder set") {
		t.Fatal("wrong recipient")
	}
	if r := g.reminder(ctx, testAdmin, id); !strings.Contains(r.body, "Reminder set") {
		t.Fatal(r)
	}
	if err := n.flush(ctx); err != nil || len(sent) != 2 {
		t.Fatal("premature reminder")
	}
	if _, err := n.store.db.Exec("UPDATE notification_queue SET due=0 WHERE event_id LIKE 'reminder:%'"); err != nil {
		t.Fatal(err)
	}
	if err := n.flush(ctx); err != nil || len(sent) != 3 {
		t.Fatal(err, sent)
	}
	_, rows := g.preferences(ctx, testViewer, "alerts-settings", "").render()
	if len(rows) > 5 {
		t.Fatal("Discord component limit exceeded")
	}
}

func fakeDiscordResponse(data string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(data))}
}

func TestGatewayChannelStatus(t *testing.T) {
	g := gatewayFixture(t)
	g.channel = "100000000000000004"
	s, _ := dg.New("Bot fake")
	var methods []string
	s.Client = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			return fakeDiscordResponse(`{"guild_id":"` + testGuild + `"}`), nil
		}
		methods = append(methods, r.Method)
		if r.Method == "PATCH" && !strings.HasSuffix(r.URL.Path, "/123") {
			t.Error("wrong message")
		}
		return fakeDiscordResponse(`{"id":"123"}`), nil
	})}
	for range 2 {
		if err := g.publishStatus(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(methods, []string{"POST", "PATCH"}) {
		t.Fatal(methods)
	}
}

func TestGatewayWebSocket(t *testing.T) {
	g := gatewayFixture(t)
	g.app.console.feed.received = time.Now()
	g.app.console.feed.direct = healthReport{Live: true, Capacity: 50, Samples: []healthPoint{{Time: time.Now().UnixMilli(), Online: 12, TPS: 20}}}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	registered := make(chan string, len(gatewayCommands()))
	answer := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		send := func(data string) {
			if err := conn.Write(ctx, websocket.MessageText, []byte(data)); err != nil {
				t.Error(err)
			}
		}
		send(`{"op":10,"d":{"heartbeat_interval":60000}}`)
		var identify struct {
			Op int
			D  struct {
				Token    string
				Intents  int
				Presence struct{ Status string }
			}
		}
		if err := wsjson.Read(ctx, conn, &identify); err != nil || identify.Op != 2 || identify.D.Token != "Bot fake" || identify.D.Intents != 0 || identify.D.Presence.Status != "invisible" {
			t.Error("invalid identify", err)
			return
		}
		send(`{"op":0,"s":1,"t":"READY","d":{"session_id":"test","user":{"id":"42","bot":true}}}`)
		var presence struct {
			Op int
			D  struct {
				Status     string
				Activities []struct {
					Name string
					Type int
				}
			}
		}
		for {
			_, data, err := conn.Read(ctx)
			var frame struct{ Op int }
			if err != nil || json.Unmarshal(data, &frame) != nil {
				t.Error("missing presence", err)
				return
			}
			if frame.Op == 1 {
				send(`{"op":11,"d":null}`)
				continue
			}
			if err := json.Unmarshal(data, &presence); err != nil || presence.Op != 3 || presence.D.Status != "online" || len(presence.D.Activities) != 1 || presence.D.Activities[0].Name != "Minecraft • 12/50 players" {
				t.Errorf("wrong initial presence: %+v %v", presence, err)
				return
			}
			break
		}
		for range gatewayCommands() {
			select {
			case <-registered:
			case <-ctx.Done():
				return
			}
		}
		send(fmt.Sprintf(`{"op":0,"s":2,"t":"INTERACTION_CREATE","d":{"id":"99","application_id":"42","type":2,"token":"test","guild_id":"%s","member":{"user":{"id":"%s"}},"data":{"name":"plugin","type":1,"options":[{"type":3,"name":"name","value":"Example"}]}}}`, testGuild, testViewer))
		for {
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	s, _ := dg.New("Bot fake")
	s.Client = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/gateway"):
			return fakeDiscordResponse(`{"url":"` + strings.Replace(server.URL, "http", "ws", 1) + `"}`), nil
		case strings.HasSuffix(r.URL.Path, "/guilds/"+testGuild+"/commands"):
			var cmd dg.ApplicationCommand
			if json.NewDecoder(r.Body).Decode(&cmd) != nil || cmd.Name == "" {
				t.Error("invalid command")
			}
			registered <- cmd.Name
		case strings.Contains(r.URL.Path, "/callback"):
			data, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(data), `"flags":64`) {
				t.Error("public reply", string(data))
			}
		case r.Method == "PATCH":
			data, _ := io.ReadAll(r.Body)
			answer <- string(data)
		default:
			t.Error("unexpected Discord endpoint", r.Method, r.URL.Path)
		}
		return fakeDiscordResponse("{}"), nil
	})}
	done := make(chan struct{})
	go func() { defer close(done); g.serve(ctx, s) }()
	select {
	case body := <-answer:
		if !strings.Contains(body, "Installed 1.0") {
			t.Error(body)
		}
	case <-ctx.Done():
		t.Error("missing interaction reply")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Error("Gateway did not shut down")
	}
}
