package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	dg "github.com/bwmarrin/discordgo"
)

func (g *discordGateway) pref(ctx context.Context, user, key string) (string, error) {
	var v string
	scope := g.app.notifications.scope
	err := g.app.db.QueryRowContext(ctx, "SELECT value FROM discord_preferences WHERE scope=? AND recipient=? AND setting=?", scope, fmt.Sprintf("%x", sha256.Sum256([]byte(scope+user))), key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}
func (g *discordGateway) savePref(ctx context.Context, user, key, value string) error {
	scope := g.app.notifications.scope
	_, err := g.app.db.ExecContext(ctx, "INSERT OR REPLACE INTO discord_preferences(scope,recipient,setting,value) VALUES(?,?,?,?)", scope, fmt.Sprintf("%x", sha256.Sum256([]byte(scope+user))), key, value)
	return err
}

var discordKinds = []string{"available", "review", "scan", "queue", "verified", "failed", "crash", "heartbeat", "tps", "mspt", "empty", "restart", "lifecycle", "countdown", "memory", "latency", "disk", "exceptions", "daily", "weekly", "players", "first", "whitelist", "database"}

func (g *discordAction) preferences(ctx context.Context, user, action, arg string) botReply {
	failure := note("Could not update Discord preferences.")
	switch action {
	case "alerts-pause", "alerts-resume":
		until := int64(0)
		if action == "alerts-pause" {
			if arg == "" {
				arg = "1h"
			}
			if !slices.Contains([]string{"15m", "1h", "8h", "24h"}, arg) {
				return note("Unknown pause duration.")
			}
			d, _ := time.ParseDuration(arg)
			until = time.Now().Add(d).Unix()
		}
		if g.savePref(ctx, user, "pause", strconv.FormatInt(until, 10)) != nil {
			return failure
		}
		if g.alert != nil && action == "alerts-pause" && arg == "15m" {
			r := g.handledNote("Discord alerts snoozed for 15 minutes.")
			r.buttons = []dg.Button{button("Resume", "alerts-resume", "", dg.PrimaryButton)}
			return r
		}
	case "ack":
		if g.savePref(ctx, user, "ack", arg) != nil {
			return failure
		}
		return g.handledNote("Acknowledged for your Discord account. Monitoring continues.")
	case "remind":
		return g.reminder(ctx, user, arg)
	case "mute":
		if !slices.Contains(discordKinds, arg) {
			return note("Unknown alert type.")
		}
		value, err := g.pref(ctx, user, arg)
		if err != nil {
			return failure
		}
		if value == "off" {
			value = ""
		} else {
			value = "off"
		}
		if g.savePref(ctx, user, arg, value) != nil {
			return failure
		}
	}
	pause, err := g.pref(ctx, user, "pause")
	if err != nil {
		return failure
	}
	until, _ := strconv.ParseInt(pause, 10, 64)
	r := botReply{title: "Your Discord alerts", body: "These controls filter DMs to your Discord ID. Choose subscriptions in the dashboard. Muted alerts are discarded."}
	if until > time.Now().Unix() {
		r.body += "\nPaused until <t:" + pause + ":f>."
		r.buttons = []dg.Button{button("Resume", "alerts-resume", "", dg.PrimaryButton)}
	} else {
		r.buttons = []dg.Button{button("Pause 1h", "alerts-pause", "1h", dg.SecondaryButton)}
	}
	for _, kind := range discordKinds {
		value, err := g.pref(ctx, user, kind)
		if err != nil {
			return failure
		}
		b := button("Mute "+kind, "mute", kind, dg.SecondaryButton)
		if value == "off" {
			b.Label = "Unmute " + kind
			b.Style = dg.SuccessButton
		}
		r.buttons = append(r.buttons, b)
	}
	return r
}

// A Discord user can filter existing deliveries to their own ID, but cannot
// subscribe to another account's events or see its dashboard identity.
func (g *discordAction) reminder(ctx context.Context, user, id string) botReply {
	u, ok := g.findUpdate(ctx, id)
	if !ok {
		return note("This release is no longer available.")
	}
	n := g.app.notifications
	owner := g.linkedOwner(ctx, user)
	if owner == "" {
		return note("Subscriptions unavailable.")
	}
	kind := "available"
	if u.Status == "review" {
		kind = "review"
	}
	c, _, err := n.load(ctx, owner, "discord_dm")
	if err == nil && c.To == user && slices.Contains(c.Events, kind) {
		_, err = g.app.db.ExecContext(ctx, `INSERT OR REPLACE INTO notification_queue(scope,owner,channel,event_id,body,due) VALUES(?,?,'discord_dm',?,?,?)`, n.scope, owner, "reminder:"+id, discordClip("Reminder · "+u.Name+" "+u.Release.Version, 240), time.Now().Add(24*time.Hour).Unix())
		if err == nil {
			return g.handledNote("Reminder set for 24 hours from now if the update is still available.")
		}
	}
	return note("Enable this release alert for your Discord user ID in Notifications first.")
}

func acknowledgeButton(event string) dg.Button {
	return button("Acknowledge", "ack", discordClip(event, 84), dg.SecondaryButton)
}

func (g *discordGateway) prepareAlert(ctx context.Context, owner string, c *notificationConfig, body string) (bool, error) {
	kind, id, _ := strings.Cut(c.eventID, ":")
	card := botReply{title: "PaperMCDash", body: g.app.notifications.name + "\n" + body}
	c.card = &card
	var update pluginUpdate
	if kind == "available" || kind == "review" || kind == "reminder" {
		var ok bool
		update, ok = g.findUpdate(ctx, id)
		if !ok && kind == "reminder" {
			return true, nil
		}
		if kind == "reminder" {
			kind = "available"
			if update.Status == "review" {
				kind = "review"
			}
		}
	}
	pause, err := g.pref(ctx, c.To, "pause")
	if err != nil {
		return false, err
	}
	until, _ := strconv.ParseInt(pause, 10, 64)
	// Paper shares the existing update mute control (Discord caps a message at 25 buttons).
	preference := kind
	if kind == "paper" {
		preference = "available"
	}
	value, err := g.pref(ctx, c.To, preference)
	if err != nil {
		return false, err
	}
	if value == "off" || until > time.Now().Unix() {
		return true, nil
	}
	linked, admin := g.ownerAccess(owner, c.To)
	if !linked || g.linkedOwner(ctx, c.To) != owner {
		// A manual recipient or expired dashboard session gets dismissal only.
		// Keep internal event IDs out of buttons sent to unlinked recipients.
		if allowed, _ := g.idAccess(c.To); allowed {
			card.buttons = []dg.Button{acknowledgeButton("notification")}
		}
		return false, nil
	}
	switch kind {
	case "whitelist":
		card.title = "Whitelist denial"
	case "paper":
		card.title = "Paper update"
	case "available", "review":
		card.title = "Updates"
		if update.Release != nil {
			card.buttons = releaseButtons(update, admin)
		}
	case "mspt", "tps", "crash":
		card.title = map[string]string{"mspt": "High MSPT", "tps": "Low TPS", "crash": "Server crash"}[kind]
		if strings.Contains(body, "recovered") {
			card.title = "Recovered"
		}
		card.buttons = append(card.buttons, button("Last profile", "profile", "latest", dg.PrimaryButton))
		if admin {
			card.buttons = append(card.buttons, button("Recent errors", "logs-errors", "", dg.SecondaryButton))
			if kind == "crash" {
				card.buttons = append(card.buttons, button("View crash report", "report", "", dg.SecondaryButton))
			}
		}
	}
	card.buttons = append(card.buttons, acknowledgeButton(c.eventID), button("Snooze 15m", "alerts-pause", "15m", dg.SecondaryButton))
	return false, nil
}

func (g *discordGateway) statusLoop(ctx context.Context, s *dg.Session) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := g.publishStatus(ctx, s); err != nil && ctx.Err() == nil {
			log.Print("Discord status message unavailable. Check channel ID, guild and bot permissions.")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (g *discordGateway) publishStatus(ctx context.Context, s *dg.Session) error {
	opt := dg.WithContext(ctx)
	ch, err := s.Channel(g.channel, opt)
	if err != nil {
		return err
	}
	if ch.GuildID != g.guild {
		return errors.New("status channel outside configured guild")
	}
	report, _ := g.app.console.currentHealth()
	view := healthView(report, "status")
	embeds, _ := view.render()
	embeds[0].Title = discordClip(g.app.notifications.name+" · "+view.title, 250)
	embeds[0].Footer = &dg.MessageEmbedFooter{Text: "Updates once per minute · Check the timestamp"}
	id, err := g.pref(ctx, "status", g.channel)
	if err != nil {
		return err
	}
	if id != "" {
		_, err = s.ChannelMessageEditComplex(&dg.MessageEdit{ID: id, Channel: g.channel, Embeds: &embeds, AllowedMentions: &dg.MessageAllowedMentions{}}, opt)
		var rest *dg.RESTError
		if !errors.As(err, &rest) || rest.Message == nil || rest.Message.Code != 10008 {
			return err
		}
	}
	msg, err := s.ChannelMessageSendComplex(g.channel, &dg.MessageSend{Embeds: embeds, AllowedMentions: &dg.MessageAllowedMentions{}}, opt)
	if err != nil {
		return err
	}
	return g.savePref(ctx, "status", g.channel, msg.ID)
}
