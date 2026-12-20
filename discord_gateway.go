package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	dg "github.com/bwmarrin/discordgo"
)

type discordGateway struct {
	linkMu                  sync.Mutex
	challenges              map[string]discordChallenge
	connected               atomic.Bool
	crashed                 atomic.Bool
	app                     *dashboard
	guild, channel, reports string
	admins, viewers, roles  []string
	mu                      sync.Mutex
	pending                 map[string]discordConfirmation
}

type discordConfirmation struct {
	user, action, arg string
	until             time.Time
	alert             *discordAlert
}

// A confirmation comes from a different message. Keep the original DM address
// with the single-use token, never in a button argument supplied by a client.
type discordAlert struct {
	channel, message string
	ackID            string
}

type discordAction struct {
	*discordGateway
	alert   *discordAlert
	handled bool
}

func (g *discordGateway) action(i *dg.Interaction) *discordAction {
	a := &discordAction{discordGateway: g}
	if i == nil || i.Type != dg.InteractionMessageComponent || i.GuildID != "" {
		return a
	}
	m := i.Message
	if m == nil || m.Author == nil || !m.Author.Bot || m.Author.ID != i.AppID ||
		m.GuildID != "" || m.WebhookID != "" || m.Flags&dg.MessageFlagsEphemeral != 0 ||
		m.ChannelID != i.ChannelID || !validDiscordID(m.ChannelID) || !validDiscordID(m.ID) {
		return a
	}
	// Only notification cards have Acknowledge, including cards sent before an upgrade.
	for _, component := range m.Components {
		row, ok := component.(*dg.ActionsRow)
		if !ok {
			continue
		}
		for _, child := range row.Components {
			if b, ok := child.(*dg.Button); ok && strings.HasPrefix(b.CustomID, "pm:ack:") {
				a.alert = &discordAlert{channel: m.ChannelID, message: m.ID, ackID: b.CustomID}
				return a
			}
		}
	}
	return a
}

func (a *discordAction) handledNote(text string) botReply {
	a.handled = true
	return note(text)
}

func (a *discordAction) dismiss(ctx context.Context, s *dg.Session) {
	if !a.handled || a.alert == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	opt := dg.WithContext(ctx)
	err := s.ChannelMessageDelete(a.alert.channel, a.alert.message, opt)
	var rest *dg.RESTError
	if err == nil || (errors.As(err, &rest) && rest.Message != nil && rest.Message.Code == dg.ErrCodeUnknownMessage) {
		return
	}
	// If deletion is unavailable, remove the alert details and stale action buttons.
	edit := dg.NewMessageEdit(a.alert.channel, a.alert.message).SetContent("✓ Alert handled.")
	edit.Components = &[]dg.MessageComponent{}
	edit.Embeds = &[]*dg.MessageEmbed{}
	edit.AllowedMentions = &dg.MessageAllowedMentions{}
	if _, err := s.ChannelMessageEditComplex(edit, opt); err != nil {
		log.Print("Could not dismiss handled Discord alert")
	}
}

func newDiscordGateway(app *dashboard) (*discordGateway, error) {
	enabled := envOr("PPU_DISCORD_GATEWAY_ENABLED", "false")
	if strings.EqualFold(enabled, "false") {
		return nil, nil
	}
	g := &discordGateway{app: app, guild: os.Getenv("PPU_DISCORD_GUILD_ID"), channel: os.Getenv("PPU_DISCORD_STATUS_CHANNEL_ID"), reports: os.Getenv("PPU_CRASH_REPORT_DIR"), pending: make(map[string]discordConfirmation)}
	if !strings.EqualFold(enabled, "true") || app.notifications.discordToken == "" || !validDiscordID(g.guild) || (g.channel != "" && !validDiscordID(g.channel)) {
		return nil, errors.New("check Discord Gateway enable flag, bot token, guild ID and optional status channel ID")
	}
	for key, dst := range map[string]*[]string{"PPU_DISCORD_ADMIN_IDS": &g.admins, "PPU_DISCORD_VIEWER_IDS": &g.viewers, "PPU_DISCORD_ROLE_IDS": &g.roles} {
		if os.Getenv(key) == "" {
			continue
		}
		for _, id := range strings.Split(os.Getenv(key), ",") {
			id = strings.TrimSpace(id)
			if !validDiscordID(id) {
				return nil, errors.New("invalid Discord ID in " + key)
			}
			*dst = append(*dst, id)
		}
	}
	if !app.notifications.basic && app.oidc == nil {
		return nil, errors.New("Discord account linking requires dashboard authentication")
	}
	return g, nil
}

func (g *discordGateway) allowed(user string, roles []string) (bool, bool) {
	if len(g.roles) > 0 && !slices.ContainsFunc(roles, func(id string) bool { return slices.Contains(g.roles, id) }) {
		return false, false
	}
	return g.idAccess(user)
}

func (g *discordGateway) idAccess(user string) (bool, bool) {
	admin := slices.Contains(g.admins, user)
	if !validDiscordID(user) || len(g.admins)+len(g.viewers) > 0 && !admin && !slices.Contains(g.viewers, user) {
		return false, false
	}
	return true, admin || len(g.admins)+len(g.viewers) == 0
}

func gatewayCommands() []*dg.ApplicationCommand {
	type option = dg.ApplicationCommandOption
	str := func(name, desc string, required bool, values ...string) *option {
		o := &option{Name: name, Description: desc, Required: required, Type: dg.ApplicationCommandOptionString}
		for _, v := range values {
			o.Choices = append(o.Choices, &dg.ApplicationCommandOptionChoice{Name: v, Value: v})
		}
		return o
	}
	sub := func(name, desc string, args ...*option) *option {
		return &option{Name: name, Description: desc, Type: dg.ApplicationCommandOptionSubCommand, Options: args}
	}
	player := str("player", "Exact Minecraft player name", true)
	bedrock := str("player", "Xbox Gamertag including spaces and # suffix, or Floodgate UUID. Omit quotes.", true)
	return []*dg.ApplicationCommand{
		{Name: "link", Description: "Verify the one-time code from dashboard Notifications", Options: []*option{str("code", "Private five-minute code", true)}},
		{Name: "status", Description: "Show Paper health and pending restart"},
		{Name: "database", Description: "Show shared MariaDB health and query activity"},
		{Name: "players", Description: "List players and their pings"},
		{Name: "performance", Description: "Show rolling TPS, MSPT, CPU and memory"},
		{Name: "tps", Description: "Show tick performance"},
		{Name: "profile", Description: "Show the latest profile or start a capture", Options: []*option{str("duration", "Capture time or latest result", false, "latest", "8s", "30s")}},
		{Name: "updates", Description: "Browse plugin updates"},
		{Name: "pending", Description: "List staged and queued plugins"},
		{Name: "plugin", Description: "Show plugin details", Options: []*option{str("name", "Installed plugin name", true)}},
		{Name: "logs", Description: "Read recent Paper logs", Options: []*option{sub("errors", "Show recent errors"), sub("search", "Find recent lines", str("text", "Text to find", true))}},
		{Name: "restart", Description: "Manage server restarts", Options: []*option{sub("now", "Request a one-second UltimateAutoRestart countdown"), sub("empty", "Wait for 30 empty seconds"), sub("cancel", "Cancel a pending restart")}},
		{Name: "stop", Description: "Stop Paper"},
		{Name: "kick", Description: "Kick a player", Options: []*option{player}},
		{Name: "whitelist", Description: "Manage the whitelist", Options: []*option{sub("add", "Add a player", player)}},
		{Name: "fwhitelist", Description: "Manage the Floodgate whitelist", Options: []*option{
			sub("add", "Whitelist a Bedrock player", bedrock),
			sub("remove", "Remove a Bedrock player from the whitelist", bedrock),
		}},
		{Name: "broadcast", Description: "Broadcast a plain message to players", Options: []*option{str("message", "Message without selectors", true)}},
		{Name: "alerts", Description: "Manage your Discord DM alerts", Options: []*option{sub("pause", "Pause DMs", str("duration", "How long", false, "15m", "1h", "8h", "24h")), sub("resume", "Resume DMs"), sub("settings", "Show alert controls")}},
	}
}

func (g *discordGateway) run(ctx context.Context) {
	token := g.app.notifications.discordToken
	if prefix, raw, ok := strings.Cut(token, " "); ok && strings.EqualFold(prefix, "Bot") {
		token = strings.TrimSpace(raw)
	}
	s, err := dg.New("Bot " + token)
	if err != nil {
		log.Print("Discord Gateway setup failed")
		return
	}
	s.Client = &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	g.serve(ctx, s)
}

func (g *discordGateway) serve(ctx context.Context, s *dg.Session) {
	defer g.setConnected(false)
	s.Identify.Intents = 0
	s.Identify.Presence.Status = "invisible"
	s.StateEnabled = false
	s.LogLevel = -1 // Never log raw Discord requests or interaction tokens.
	s.ShouldReconnectOnError = false
	disconnected := make(chan struct{}, 1)
	ready := make(chan string, 1)
	s.AddHandler(func(_ *dg.Session, r *dg.Ready) {
		select {
		case ready <- r.User.ID:
		default:
		}
	})
	s.AddHandler(func(_ *dg.Session, _ *dg.Disconnect) {
		select {
		case disconnected <- struct{}{}:
		default:
		}
	})
	var work sync.WaitGroup
	var guard sync.Mutex
	closing := false
	defer func() { guard.Lock(); closing = true; guard.Unlock(); work.Wait() }()
	s.AddHandler(func(s *dg.Session, i *dg.InteractionCreate) {
		guard.Lock()
		defer guard.Unlock()
		if !closing && ctx.Err() == nil {
			work.Go(func() { g.interact(ctx, s, i.Interaction) })
		}
	})
	var registered bool
	var applicationID string
	var statusStarted bool
	retry := time.NewTicker(5 * time.Minute)
	defer retry.Stop()
	for ctx.Err() == nil {
		if s.Open() == nil {
			presenceCtx, stopPresence := context.WithCancel(ctx)
			work.Go(func() { g.presenceLoop(presenceCtx, s) })
			g.setConnected(registered)
			log.Print("Discord Gateway connected")
			online := true
			for online {
				select {
				case <-ctx.Done():
					stopPresence()
					s.Close()
					return
				case <-disconnected:
					g.setConnected(false)
					online = false
				case <-retry.C:
					if !registered && applicationID != "" {
						select {
						case ready <- applicationID:
						default:
						}
					}
				case appID := <-ready:
					applicationID = appID
					if !registered {
						registered = true
						for _, cmd := range gatewayCommands() {
							if _, err := s.ApplicationCommandCreate(appID, g.guild, cmd, dg.WithContext(ctx)); err != nil {
								log.Printf("Discord command registration failed for /%s. Check guild and applications.commands access.", cmd.Name)
								registered = false
								break
							}
						}
					}
					g.setConnected(registered)
					if !statusStarted && g.channel != "" {
						statusStarted = true
						work.Go(func() { g.statusLoop(ctx, s) })
					}
				}
			}
			stopPresence()
		}
		log.Print("Discord Gateway unavailable. Retrying in 30 seconds.")
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

func (g *discordAction) confirm(user, action, arg, description string) botReply {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for k, v := range g.pending {
		if now.After(v.until) {
			delete(g.pending, k)
		}
	}
	key := rand.Text()
	g.pending[key] = discordConfirmation{user: user, action: action, arg: arg, until: now.Add(time.Minute), alert: g.alert}
	return botReply{"Confirm action", description + "\nOnly you can confirm within 60 seconds.", []dg.Button{button("Confirm", "confirm", key, dg.DangerButton), button("Cancel", "discard", key, dg.SecondaryButton)}}
}

func (g *discordGateway) take(user, key string) (discordConfirmation, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, ok := g.pending[key]
	if !ok || c.user != user || time.Now().After(c.until) {
		return discordConfirmation{}, false
	}
	delete(g.pending, key)
	return c, true
}

func (g *discordGateway) interact(ctx context.Context, s *dg.Session, i *dg.Interaction) {
	if i.GuildID != "" && i.GuildID != g.guild {
		return
	}
	var user, action, arg string
	var roles []string
	if i.GuildID == g.guild && i.Member != nil && i.Member.User != nil {
		user = i.Member.User.ID
		roles = i.Member.Roles
	} else if i.GuildID == "" && i.User != nil {
		user = i.User.ID
	} else {
		return
	}
	switch d := i.Data.(type) {
	case dg.ApplicationCommandInteractionData:
		if i.GuildID == "" {
			return
		}
		action = d.Name
		options := d.Options
		if len(options) > 0 && options[0].Type == dg.ApplicationCommandOptionSubCommand {
			action += "-" + options[0].Name
			options = options[0].Options
		}
		if len(options) > 0 {
			arg, _ = options[0].Value.(string)
		}
	case dg.MessageComponentInteractionData:
		if !strings.HasPrefix(d.CustomID, "pm:") {
			return
		}
		action, arg, _ = strings.Cut(strings.TrimPrefix(d.CustomID, "pm:"), ":")
	default:
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if s.InteractionRespond(i, &dg.InteractionResponse{Type: dg.InteractionResponseDeferredChannelMessageWithSource, Data: &dg.InteractionResponseData{Flags: dg.MessageFlagsEphemeral}}, dg.WithContext(ctx)) != nil {
		return
	}
	var reply = note("Access denied. Check your Discord ID and server roles with the dashboard administrator.")
	request := g.action(i)
	if i.GuildID == "" {
		if member, err := s.GuildMember(g.guild, user, dg.WithContext(ctx)); err == nil {
			roles = member.Roles
		} else {
			user = ""
		}
	}
	if ok, _ := g.allowed(user, roles); ok {
		if action == "link" && i.GuildID == g.guild && i.Type == dg.InteractionApplicationCommand {
			reply = g.claimCode(ctx, user, i.Member.User.Username, arg)
		} else if action == "ack" {
			// DM recipients can dismiss only the bot alert carrying this button.
			// No linked dashboard session or command dispatch is needed.
			if request.alert != nil && request.alert.ackID == "pm:ack:"+arg {
				reply = request.preferences(ctx, user, action, arg)
			}
		} else if linked, admin := g.linkAccess(ctx, user); linked {
			reply = request.dispatch(ctx, user, admin, action, arg)
		} else {
			reply = note("Sign in to the dashboard and open Notifications → Discord direct messages to link your account or renew access.")
		}
	}
	embeds, rows := reply.render()
	_, err := s.InteractionResponseEdit(i, &dg.WebhookEdit{Embeds: &embeds, Components: &rows, AllowedMentions: &dg.MessageAllowedMentions{}}, dg.WithContext(ctx))
	if err != nil {
		log.Print("Discord interaction response failed")
	}
	request.dismiss(ctx, s)
}

func (g *discordGateway) setConnected(active bool) {
	if g.connected.Swap(active) != active && g.app != nil {
		g.app.live.publish("gateway")
	}
}
