package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	dg "github.com/bwmarrin/discordgo"
)

const (
	dmChannel = "100000000000000011"
	dmMessage = "100000000000000012"
	dmBot     = "100000000000000013"
)

// Exercise DiscordGo's component decoding and HTTP requests without contacting Discord.
type dmFixture struct {
	*discordGateway
	session *dg.Session
	card    *dg.Message
	writes  []string
	failure int
}

func newDMFixture(t *testing.T, g *discordGateway) *dmFixture {
	t.Helper()
	ctx := t.Context()
	updates, err := g.currentUpdates(ctx)
	if err != nil || len(updates) != 1 {
		t.Fatal(updates, err)
	}
	owner := g.linkedOwner(ctx, testAdmin)
	c := notificationConfig{Channel: "discord_dm", To: testAdmin, Events: []string{"available"}, eventID: "available:" + updates[0].ID}
	if err := g.app.notifications.save(ctx, owner, c, false); err != nil {
		t.Fatal(err)
	}
	if muted, err := g.prepareAlert(ctx, owner, &c, "Example update"); muted || err != nil {
		t.Fatal(muted, err)
	}
	s, _ := dg.New("Bot fake")
	return &dmFixture{discordGateway: g, session: s, card: dmCard(t, c.card)}
}

func dmCard(t *testing.T, card *botReply) *dg.Message {
	t.Helper()
	_, rows := card.render()
	data, err := json.Marshal(map[string]any{"components": rows, "id": dmMessage, "channel_id": dmChannel,
		"author": map[string]any{"bot": true, "id": dmBot}})
	if err != nil {
		t.Fatal(err)
	}
	var msg dg.Message
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatal(err)
	}
	return &msg
}

func (f *dmFixture) press(t *testing.T, msg *dg.Message, action string, want ...string) *dg.Message {
	t.Helper()
	var id string
	for _, component := range msg.Components {
		for _, child := range component.(*dg.ActionsRow).Components {
			if b := child.(*dg.Button); strings.HasPrefix(b.CustomID, "pm:"+action+":") {
				id = b.CustomID
			}
		}
	}
	if id == "" {
		t.Fatalf("missing %s button", action)
	}
	f.writes = nil
	reply := &dg.Message{ID: "100000000000000014", ChannelID: dmChannel, Flags: dg.MessageFlagsEphemeral}
	f.session.Client = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/callback"):
			return fakeDiscordResponse("{}"), nil
		case strings.HasSuffix(r.URL.Path, "/guilds/"+testGuild+"/members/"+testAdmin):
			return fakeDiscordResponse(`{"roles":[]}`), nil
		case strings.HasSuffix(r.URL.Path, "/messages/@original"):
			if err := json.NewDecoder(r.Body).Decode(reply); err != nil {
				t.Fatal(err)
			}
			return fakeDiscordResponse("{}"), nil
		case strings.HasSuffix(r.URL.Path, "/channels/"+dmChannel+"/messages/"+dmMessage):
			f.writes = append(f.writes, r.Method)
			if r.Method == "DELETE" && f.failure != 0 {
				res := fakeDiscordResponse(fmt.Sprintf(`{"code":%d,"message":"test"}`, f.failure))
				res.StatusCode = 403
				if f.failure == 10008 {
					res.StatusCode = 404
				}
				return res, nil
			}
			if r.Method == "PATCH" {
				data, _ := io.ReadAll(r.Body)
				for _, part := range []string{`"components":[]`, `"embeds":[]`, "Alert handled"} {
					if !strings.Contains(string(data), part) {
						t.Fatal("incomplete fallback", string(data))
					}
				}
			}
			return fakeDiscordResponse("{}"), nil
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
			return nil, nil
		}
	})}
	f.interact(t.Context(), f.session, &dg.Interaction{AppID: dmBot, ID: "99", Token: "test",
		Type: dg.InteractionMessageComponent, ChannelID: dmChannel, Message: msg,
		User: &dg.User{ID: testAdmin}, Data: dg.MessageComponentInteractionData{CustomID: id, ComponentType: dg.ButtonComponent}})
	if len(reply.Embeds) == 0 || !slices.Equal(f.writes, want) {
		t.Fatalf("%s: writes %v, want %v, reply %+v", action, f.writes, want, reply.Embeds)
	}
	return reply
}

func TestAcknowledgeNotificationDMsWithoutSession(t *testing.T) {
	ctx := t.Context()
	f := newDMFixture(t, gatewayFixture(t))
	n := f.app.notifications
	owner := f.linkedOwner(ctx, testAdmin)
	c := notificationConfig{Channel: "discord_dm", To: testAdmin, Events: []string{"heartbeat", "exceptions", "whitelist"}}
	var delivered *botReply
	n.send = func(_ context.Context, got notificationConfig, _ string) error {
		delivered = got.card
		return nil
	}
	check := func() {
		t.Helper()
		if delivered == nil || len(delivered.buttons) != 1 || delivered.buttons[0].Label != "Acknowledge" {
			t.Fatalf("expected only Acknowledge, got %+v", delivered)
		}
		f.press(t, dmCard(t, delivered), "ack", "DELETE")
		delivered = nil
	}
	// A restart clears dashboard sessions but retains the alert subscription.
	n.auth.sessions = map[string]oidcSession{}
	f.press(t, f.card, "ack", "DELETE")
	f.press(t, f.card, "skip")
	if err := n.save(ctx, owner, c, false); err != nil {
		t.Fatal(err)
	}
	for i, kind := range []string{"heartbeat", "heartbeat", "exceptions", "whitelist"} {
		n.emit(ctx, kind, fmt.Sprint(i), "Test alert")
		if err := n.flush(ctx); err != nil {
			t.Fatal(err)
		}
		check()
	}
	if err := f.unlink(ctx, owner, testAdmin); err != nil {
		t.Fatal(err)
	}
	if err := n.deliver(ctx, c, "Test notification."); err != nil {
		t.Fatal(err)
	}
	check()
	if err := n.save(ctx, owner, c, false); err != nil {
		t.Fatal(err)
	}
	n.emit(ctx, "heartbeat", "manual", "Heartbeat restored.")
	if err := n.flush(ctx); err != nil {
		t.Fatal(err)
	}
	check()
	f.roles = []string{"staff"}
	f.press(t, f.card, "ack")
}

func TestDiscordDismissAlert(t *testing.T) {
	f := newDMFixture(t, gatewayFixture(t))
	f.press(t, f.card, "remind", "DELETE")
	snoozed := f.press(t, f.card, "alerts-pause", "DELETE")
	f.press(t, snoozed, "alerts-resume")
	f.press(t, f.card, "ack", "DELETE")
	if ack, err := f.pref(t.Context(), testAdmin, "ack"); err != nil || !strings.HasPrefix(ack, "available:") {
		t.Fatal(ack, err)
	}
	f.failure = 50013
	f.press(t, f.card, "ack", "DELETE", "PATCH")
	f.failure = 10008
	f.press(t, f.card, "ack", "DELETE")
	f.roles = []string{"staff"}
	f.press(t, f.card, "ack")
}

func TestDiscordDismissOnlyOwnAlertDMs(t *testing.T) {
	f := newDMFixture(t, gatewayFixture(t))
	i := &dg.Interaction{AppID: dmBot, Type: dg.InteractionMessageComponent, ChannelID: dmChannel, Message: f.card}
	if f.action(i).alert == nil {
		t.Fatal("missing DM target")
	}
	for name, change := range map[string]func(*dg.Interaction){
		"guild":     func(i *dg.Interaction) { i.GuildID = testGuild },
		"other bot": func(i *dg.Interaction) { i.AppID = testViewer },
		"channel":   func(i *dg.Interaction) { i.ChannelID = testGuild },
		"private":   func(i *dg.Interaction) { i.Message.Flags = dg.MessageFlagsEphemeral },
		"webhook":   func(i *dg.Interaction) { i.Message.WebhookID = testViewer },
		"settings":  func(i *dg.Interaction) { i.Message.Components = nil },
		"command":   func(i *dg.Interaction) { i.Message = nil },
	} {
		event, message := *i, *i.Message
		event.Message = &message
		change(&event)
		if f.action(&event).alert != nil {
			t.Errorf("%s was incorrectly marked for cleanup", name)
		}
	}
	ctx := t.Context()
	c := notificationConfig{Channel: "discord_dm", To: testAdmin, eventID: "crash:one"}
	if muted, err := f.prepareAlert(ctx, f.linkedOwner(ctx, testAdmin), &c, "Server crash"); muted || err != nil {
		t.Fatal(muted, err)
	}
	crash := dmCard(t, c.card)
	for _, action := range []string{"profile", "logs-errors", "report"} {
		f.press(t, crash, action)
	}
	f.press(t, crash, "ack", "DELETE")
}

func TestDiscordDismissAfterConfirmation(t *testing.T) {
	f := newDMFixture(t, gatewayFixture(t))
	cancel := f.press(t, f.card, "skip")
	f.press(t, cancel, "discard")
	f.press(t, cancel, "confirm")
	stale := f.press(t, f.card, "stage")
	f.press(t, f.press(t, f.card, "skip"), "confirm", "DELETE")
	f.press(t, stale, "confirm")
	f.press(t, f.card, "remind")
}

func TestDiscordDismissStage(t *testing.T) {
	g := gatewayFixture(t)
	dir := g.app.state.Directory
	writeFile(t, dir, "Example.jar", jarBytes(t, map[string]string{"plugin.yml": bukkitFixture}))
	plugins, err := scanPlugins(t.Context(), dir)
	if err != nil || len(plugins) != 1 {
		t.Fatal(err)
	}
	plugins[0].Sources = g.app.state.Plugins[0].Sources
	g.app.state.Plugins = plugins
	g.app.delivery, err = newUpdateDelivery(g.app.db, dir, t.TempDir(), "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	jar := jarBytes(t, map[string]string{"plugin.yml": strings.Replace(bukkitFixture, "1.12", "2.0", 1)})
	release := plugins[0].Sources[0].Release
	release.Compatibility = "compatible"
	release.SHA256 = fmt.Sprintf("%x", sha256.Sum256(jar))
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	body := "bad jar"
	http.DefaultTransport = testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != release.Download {
			t.Fatal(r.URL)
		}
		return fakeDiscordResponse(body), nil
	})
	f := newDMFixture(t, g)
	f.press(t, f.press(t, f.card, "stage"), "confirm")
	body = string(jar)
	reply := f.press(t, f.press(t, f.card, "stage"), "confirm", "DELETE")
	if !strings.Contains(reply.Embeds[0].Description, "queued") {
		t.Fatal(reply.Embeds[0].Description)
	}
}
