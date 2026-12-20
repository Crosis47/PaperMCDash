package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"path/filepath"
	"strings"
	"time"

	"github.com/Crosis47/PaperMCDash/internal/control"
)

func (g *discordAction) dispatch(ctx context.Context, user string, admin bool, action, arg string) botReply {
	a := g.app
	switch action {
	case "status", "performance", "tps":
		r, _ := a.console.currentHealth()
		return healthView(r, action)
	case "updates", "update", "plugin":
		return g.inventory(ctx, action, arg, admin)
	case "alerts-settings", "alerts-pause", "alerts-resume", "remind", "ack", "mute":
		return g.preferences(ctx, user, action, arg)
	case "profile":
		if arg == "" || arg == "latest" {
			r, _ := a.console.currentHealth()
			return healthView(r, action)
		}
	}
	if !admin {
		return note("This action requires a linked dashboard administrator account with Discord admin access.")
	}
	switch action {
	case "database":
		return note(a.notifications.maria.summary())
	case "players":
		r, _ := a.console.currentHealth()
		return healthView(r, action)
	case "pending":
		return g.inventory(ctx, action, arg, admin)
	case "logs-errors", "logs-search", "report":
		log.Printf("Discord admin %s requested %s", user, action)
		return g.diagnostics(action, arg)
	case "confirm", "discard":
		c, ok := g.take(user, arg)
		if !ok {
			return note("This confirmation expired or was already used.")
		}
		if action == "discard" {
			return note("Cancelled.")
		}
		log.Printf("Discord admin %s confirmed %s", user, c.action)
		if c.action == "stage" || c.action == "skip" {
			g.alert = c.alert
			return g.applyUpdate(ctx, c.action, c.arg)
		}
		return g.control(ctx, c.action, c.arg)
	case "stage", "skip":
		if u, ok := g.findUpdate(ctx, arg); ok {
			label := "Skip this version for everyone"
			if action == "stage" {
				if !discordStageable(u) {
					return note("This release requires dashboard review or a manual JAR.")
				}
				label = "Stage and queue for restart if verification passes"
			}
			return g.confirm(user, action, arg+":"+updateFingerprint(u), fmt.Sprintf("%s · %s %s → %s (%s)", label, u.Name, u.Current, u.Release.Version, u.Release.Provider))
		}
		return note("This release is no longer eligible.")
	case "profile":
		if arg != "8s" && arg != "30s" {
			return note("Choose 8s or 30s.")
		}
		return g.confirm(user, action, arg, "Sample the Paper main thread for "+arg+"?")
	case "restart-now":
		return g.confirm(user, action, "", "Restart Paper in one second using UltimateAutoRestart? All players will disconnect.")
	case "restart-empty":
		return g.confirm(user, action, "", "Restart after 30 consecutive empty seconds?")
	case "restart-cancel":
		r, _ := a.console.currentHealth()
		if r.Live && r.Pending {
			return g.confirm(user, "cancel-empty", "", "Cancel the companion’s empty-server restart?")
		}
		return g.confirm(user, "cancel-uar", "", "Send uar stop to stop the UltimateAutoRestart interval? This does not cancel companion restarts.")
	case "stop":
		return g.confirm(user, action, "", "Stop Paper and disconnect all players? A supervisor may restart the server.")
	case "kick", "whitelist-add", "fwhitelist-add", "fwhitelist-remove", "broadcast":
		if err := serverRequest(action, arg).Validate(); err != nil {
			return note(err.Error())
		}
		return g.confirm(user, action, arg, action+"\n"+codeBlock(arg))
	}
	return note("Unknown command.")
}

func serverRequest(action, arg string) control.Request {
	switch action {
	case "restart-now":
		return control.Request{Action: "restart", Interval: "1"}
	case "restart-empty":
		return control.Request{Action: "wait-empty"}
	case "profile":
		if arg == "30s" {
			return control.Request{Action: "profile-long"}
		}
		return control.Request{Action: "profile"}
	case "whitelist-add":
		action = "whitelist"
	case "kick", "broadcast", "fwhitelist-add", "fwhitelist-remove":
	default:
		return control.Request{Action: action}
	}
	return control.Request{Action: action, Reason: arg}
}

func (g *discordGateway) control(ctx context.Context, action, arg string) botReply {
	c := g.app.console
	req := serverRequest(action, arg)
	if err := req.Validate(); err != nil {
		return note("Invalid request.")
	}
	if req.Action == "wait-empty" || req.Action == "cancel-empty" {
		report, err := c.currentHealth()
		if err != nil || !report.Live || report.Pending != (req.Action == "cancel-empty") || (!report.Pending && !report.RestartReady) {
			return note("Check the companion, pending restart and restart script.")
		}
	}
	if !c.executing.TryLock() {
		return note("Another console command is running.")
	}
	defer c.executing.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if c.terminalSocket != "" {
		status := c.discordBridge(ctx, req, 7*time.Second)
		if status.Message != "" {
			return note(status.Message)
		}
		return note("Bridge state · " + status.State)
	}
	if c.address == "" {
		return note("Configure the tmux bridge or RCON to send commands.")
	}
	command := req.RestartCommand()
	if action == "stop" {
		command = "stop"
	}
	output, err := runRCON(ctx, c.address, c.password, command)
	if err != nil {
		return note("RCON could not confirm delivery. Check the console before retrying.")
	}
	if output != "" {
		return note(codeBlock(output))
	}
	return note("Sent to RCON. Check the server console for confirmation.")
}

func (c *paperConsole) discordBridge(ctx context.Context, req control.Request, timeout time.Duration) control.Status {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", c.terminalSocket+".control")
	if err != nil {
		return control.Status{State: "unknown", Message: "Terminal bridge unavailable."}
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	var status control.Status
	if json.NewEncoder(conn).Encode(req) != nil || json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&status) != nil {
		return control.Status{State: "unknown", Message: "Bridge reply unavailable. Check the console before retrying."}
	}
	return status
}

func discordStageable(u pluginUpdate) bool {
	return validUpdateFilename(u.Filename) && u.Status == "newer-release" && canDownloadUpdate(u.Release) && len(u.Release.Artifacts) == 0
}

func (g *discordGateway) findUpdate(ctx context.Context, id string) (pluginUpdate, bool) {
	updates, err := g.currentUpdates(ctx)
	if err == nil {
		for _, u := range updates {
			if u.ID == id {
				return u, true
			}
		}
	}
	return pluginUpdate{}, false
}

func updateFingerprint(u pluginUpdate) string {
	data, _ := json.Marshal(u.Release)
	return fmt.Sprintf("%x", sha256.Sum256(append(data, u.plugin.SHA256...)))
}

func (g *discordAction) applyUpdate(ctx context.Context, action, selection string) botReply {
	id, fingerprint, _ := strings.Cut(selection, ":")
	a := g.app
	u, ok := g.findUpdate(ctx, id)
	if !ok || updateFingerprint(u) != fingerprint {
		return note("This release is no longer eligible.")
	}
	if action == "skip" {
		_, err := a.db.ExecContext(ctx, "INSERT OR IGNORE INTO skipped_updates(server_path,update_id) VALUES(?,?)", a.notifications.directory, id)
		if err != nil {
			return note("Could not skip this release.")
		}
		a.live.publish("updates")
		return g.handledNote("Skipped " + u.Name + " " + u.Release.Version + ". Restore it from the dashboard.")
	}
	if !discordStageable(u) {
		return note("Use the dashboard to review this release.")
	}
	var auth providerAuthorization
	if u.Release.githubAsset != "" {
		values, _ := a.credentials.active(ctx)
		auth = values.authorization(githubAPI)
	}
	source, err := a.downloadUpdate(ctx, u.Release, auth)
	if err != nil {
		return note("Could not download this release. Check the dashboard.")
	}
	defer source.Close()
	d := a.delivery
	attempt, err := d.stage(ctx, u, u.Release.Artifact, source)
	if err != nil {
		return note("Staging failed. Check the release and installed JAR in the dashboard.")
	}
	if attempt.NeedsReview {
		return g.handledNote("Staged. Review this JAR in the dashboard before queuing.")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	current, ok := g.findUpdate(ctx, id)
	saved, err := d.attempt(ctx, attempt.ID)
	if !ok || updateFingerprint(current) != fingerprint || err != nil || saved.Status != "staged" {
		return note("Update state changed. Check update history.")
	}
	if _, err = d.queue(ctx, saved, filepath.Join(d.stagingDir, saved.ID+".jar")); err != nil {
		return note("Could not queue the staged JAR. Check update history.")
	}
	return g.handledNote(u.Name + " " + u.Release.Version + " queued for the next restart.")
}
