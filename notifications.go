package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type notificationConfig struct {
	PlayerFilter string `json:"playerFilter,omitempty"`
	eventID      string
	card         *botReply
	Channel      string   `json:"channel"`
	Events       []string `json:"events"`
	Webhook      string   `json:"webhook,omitempty"`
	Secret       string   `json:"secret,omitempty"`
	// Transport settings never enter the API or per-user storage. This also
	// ignores legacy server settings when reading existing subscriptions.
	Host, Username, Password, From string `json:"-"`
	Port                           int    `json:"-"`
	To                             string `json:"to,omitempty"`
}

type notifier struct {
	assistant              bool
	live                   *liveBus
	maria                  *mariaMonitor
	gateway                *discordGateway
	discordToken           string
	sms                    *smsGateway
	smtp                   *notificationConfig
	console                *paperConsole
	store                  *credentialStore
	auth                   *oidcAuth
	basic                  bool
	scope, directory, name string
	send                   func(context.Context, notificationConfig, string) error
	mu                     sync.Mutex
	lastTest               map[string]time.Time
	scanFailed             bool
}

func smtpFromEnv() *notificationConfig {
	c := notificationConfig{Channel: "smtp", Host: strings.TrimSpace(os.Getenv("PPU_SMTP_HOST")),
		Username: os.Getenv("PPU_SMTP_USERNAME"), Password: os.Getenv("PPU_SMTP_PASSWORD"),
		From: strings.TrimSpace(os.Getenv("PPU_SMTP_FROM"))}
	if c.Host == "" && c.From == "" && c.Username == "" && c.Password == "" {
		return nil
	}
	c.Port, _ = strconv.Atoi(envOr("PPU_SMTP_PORT", "587"))
	if err := c.validateSMTP(); err != nil {
		log.Printf("Email notifications disabled. Check PPU_SMTP_* settings. %v", err)
		return nil
	}
	return &c
}

func newNotifier(app *dashboard, basic bool) *notifier {
	realm := "local"
	if basic {
		realm = "basic"
	}
	if app.oidc != nil {
		realm = "oidc:" + app.oidc.config.issuer + "\x00" + app.oidc.config.client
	}
	return &notifier{live: &app.live, store: app.credentials, auth: app.oidc, basic: basic, directory: app.state.Directory, console: app.console,
		scope: fmt.Sprintf("%x", sha256.Sum256([]byte(realm+"\x00"+app.state.Directory))), name: app.branding.displayName(),
		discordToken: strings.TrimSpace(os.Getenv("PPU_DISCORD_BOT_TOKEN")),
		smtp:         smtpFromEnv(), sms: smsFromEnv(), send: sendNotification, lastTest: make(map[string]time.Time)}
}

func (n *notifier) enabled(channel string) bool {
	switch channel {
	case "discord", "telegram", "ntfy":
		return true
	case "discord_dm":
		return n.discordToken != ""
	case "smtp":
		return n.smtp != nil
	case "sms":
		return n.sms != nil
	}
	return false
}

func (n *notifier) identity(r *http.Request) (string, bool) {
	if n.auth == nil {
		if n.basic || localCredentialRequest(r) {
			return "admin", true
		}
		return "", false
	}
	a := n.auth
	cookie, err := r.Cookie(a.config.sessionCookie)
	if err != nil {
		return "", false
	}
	a.mu.Lock()
	s := a.sessions[cookie.Value]
	a.mu.Unlock()
	if s.subject == "" || time.Since(s.renewedAt) >= sessionCookieLifetime {
		return "", false
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s.subject))), s.role == oidcAdmin
}

func (n *notifier) load(ctx context.Context, owner, channel string) (notificationConfig, string, error) {
	var c notificationConfig
	var raw []byte
	var result string
	err := n.store.db.QueryRowContext(ctx, "SELECT config,last_result FROM notification_settings WHERE scope=? AND owner=? AND channel=?", n.scope, owner, channel).Scan(&raw, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return notificationConfig{Channel: channel}, "", nil
	}
	if err != nil {
		return c, "", err
	}
	aead, err := n.store.protector(ctx, false)
	if err != nil {
		return c, "", err
	}
	data, err := aead.Open(nil, nil, raw, []byte(n.scope+":"+owner+":"+channel))
	if err != nil {
		return c, "", err
	}
	err = json.Unmarshal(data, &c)
	return c, result, err
}

func (n *notifier) save(ctx context.Context, owner string, c notificationConfig, remove bool) error {
	store := n.store
	store.mu.Lock()
	defer store.mu.Unlock()
	var encrypted []byte
	if !remove {
		aead, err := store.protector(ctx, true)
		if err != nil {
			return err
		}
		plain, err := json.Marshal(c)
		if err != nil {
			return err
		}
		encrypted = aead.Seal(nil, nil, plain, []byte(n.scope+":"+owner+":"+c.Channel))
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM notification_queue WHERE scope=? AND owner=? AND channel=? AND (tries<3 OR ?)", n.scope, owner, c.Channel, remove); err != nil {
		return err
	}
	if remove {
		_, err = tx.ExecContext(ctx, "DELETE FROM notification_settings WHERE scope=? AND owner=? AND channel=?", n.scope, owner, c.Channel)
	} else {
		_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO notification_settings(scope,owner,channel,events,config) VALUES(?,?,?,?,?)", n.scope, owner, c.Channel, ","+strings.Join(c.Events, ",")+",", encrypted)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	n.live.publish("settings:" + owner)
	return nil
}

func (n *notifier) handle(w http.ResponseWriter, r *http.Request) {
	owner, admin := n.identity(r)
	if owner == "" {
		writeError(w, 403, "Sign in or use the dashboard locally to manage notifications.")
		return
	}
	ctx := r.Context()
	fail := func() {
		writeError(w, 500, "Could not access notification settings. Check the dashboard data directory and encryption key.")
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		configs := map[string]any{}
		configs["mariaEnabled"] = n.maria != nil
		if n.gateway != nil {
			configs["gatewayConnected"] = n.gateway.connected.Load()
		}
		if n.console != nil && n.console.logPath != "" {
			if f, _ := openCrashLog(n.console.logPath); f != nil {
				f.Close()
				configs["crashLogAvailable"] = true
			}
		}
		for _, channel := range []string{"discord", "discord_dm", "smtp", "telegram", "ntfy", "sms"} {
			if !n.enabled(channel) {
				continue
			}
			c, result, err := n.load(ctx, owner, channel)
			if err != nil {
				fail()
				return
			}
			saved := c.Webhook != "" || c.To != "" || c.Secret != ""
			c.Webhook, c.Secret = "", ""
			configs[channel] = map[string]any{"config": c, "saved": saved, "result": result}
		}
		writeJSON(w, 200, configs)
		return
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var c notificationConfig
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	d.DisallowUnknownFields()
	if media != "application/json" || d.Decode(&c) != nil || d.Decode(new(any)) != io.EOF || !n.enabled(c.Channel) {
		writeError(w, 400, "Invalid notification settings.")
		return
	}
	remove := r.Method == "DELETE"
	if n.gateway != nil && c.Channel == "discord_dm" && !remove {
		if r.Method == "PUT" {
			n.gateway.linkMu.Lock()
			defer n.gateway.linkMu.Unlock()
		}
		who, err := n.gateway.linkedIdentity(ctx, owner)
		if err != nil {
			fail()
			return
		}
		if who != nil {
			if strings.TrimSpace(c.To) != "" && strings.TrimSpace(c.To) != who.ID {
				writeError(w, 400, "Unlink Discord before changing your recipient.")
				return
			}
			c.To = who.ID
		}
	}
	if !remove {
		c.To = strings.TrimSpace(c.To)
		if c.Channel != "discord" {
			c.Webhook = ""
		}
		if c.Channel != "telegram" && c.Channel != "ntfy" {
			c.Secret = ""
		}
		if c.Channel == "discord" || c.Channel == "ntfy" {
			c.To = ""
		}
		if c.Channel == "discord" && c.Webhook == "" || (c.Channel == "telegram" || c.Channel == "ntfy") && c.Secret == "" {
			prev, _, err := n.load(ctx, owner, c.Channel)
			if err != nil {
				fail()
				return
			}
			c.Webhook, c.Secret = prev.Webhook, prev.Secret
		}
		if c.Channel == "sms" && !n.sms.allowed[c.To] {
			writeError(w, 400, "Enter an approved SMS number with country code.")
			return
		}
		if len(c.PlayerFilter) > 512 {
			writeError(w, 400, "Player filter is limited to 512 bytes.")
			return
		}
		events := []string{"available", "paper", "review", "scan", "heartbeat", "crash", "tps", "mspt", "empty", "restart", "lifecycle", "countdown", "memory", "latency", "disk", "exceptions", "daily", "weekly", "database"}
		if admin {
			events = append(events, "queue", "verified", "failed", "players", "first", "whitelist")
			if n.assistant {
				events = append(events, "investigation")
			}
		}
		for _, event := range c.Events {
			if !slices.Contains(events, event) {
				writeError(w, 400, "Unknown or unavailable event.")
				return
			}
		}
		if err := c.validate(); err != nil {
			writeError(w, 400, err.Error())
			return
		}
	}
	if r.Method == "POST" {
		n.mu.Lock()
		key := owner + c.Channel
		recent := time.Since(n.lastTest[key]) < 30*time.Second
		if !recent {
			n.lastTest[key] = time.Now()
		}
		n.mu.Unlock()
		if recent {
			writeError(w, 429, "Wait 30 seconds between tests.")
			return
		}
		if err := n.deliver(ctx, c, "Test notification. Your connection is working."); err != nil {
			if c.Channel == "discord_dm" {
				writeError(w, 502, discordDeliveryMessage(err))
				return
			}
			writeError(w, 502, "Delivery failed. Check the destination, credentials and TLS settings.")
			return
		}
	} else if n.save(ctx, owner, c, remove) != nil {
		fail()
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (n *notifier) deliver(ctx context.Context, c notificationConfig, body string) error {
	if c.Channel == "discord_dm" {
		if !n.enabled(c.Channel) {
			return errors.New("Discord bot disabled")
		}
		c.Password = n.discordToken
		if n.gateway != nil && c.card == nil {
			test := note(n.name + "\n" + body)
			if linked, _ := n.gateway.linkAccess(ctx, c.To); linked {
				test.buttons = append(test.buttons, button("Server status", "status", "", 1), button("Alert settings", "alerts-settings", "", 2))
			}
			if allowed, _ := n.gateway.idAccess(c.To); allowed {
				test.buttons = append(test.buttons, acknowledgeButton("test"))
			}
			c.card = &test
		}
	}
	if c.Channel == "sms" {
		if n.sms == nil || !n.sms.allowed[c.To] {
			return errors.New("SMS destination unavailable")
		}
		c.Host, c.Username, c.Password = n.sms.endpoint, n.sms.username, n.sms.password
	}
	if c.Channel == "smtp" {
		if n.smtp == nil {
			return errors.New("email notifications disabled")
		}
		c.Host, c.Port, c.Username, c.Password, c.From = n.smtp.Host, n.smtp.Port, n.smtp.Username, n.smtp.Password, n.smtp.From
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return n.send(ctx, c, n.name+"\n"+body)
}
