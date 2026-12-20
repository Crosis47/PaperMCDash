package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	dg "github.com/bwmarrin/discordgo"
)

type botReply struct {
	title, body string
	buttons     []dg.Button
}

func note(text string) botReply { return botReply{"PaperMCDash", text, nil} }
func button(label, action, arg string, style dg.ButtonStyle) dg.Button {
	return dg.Button{Label: label, Style: style, CustomID: "pm:" + action + ":" + arg}
}

func discordClip(text string, limit int) string {
	n := 0
	for i, r := range text {
		n += utf16.RuneLen(r)
		if n >= limit {
			return text[:i] + "…"
		}
	}
	return text
}

func (r botReply) render() ([]*dg.MessageEmbed, []dg.MessageComponent) {
	color := 0x388BFD
	switch r.title {
	case "Server crash", "Server errors", "High MSPT", "Low TPS":
		color = 0xE05260
	case "Server online", "Recovered", "Delivered":
		color = 0x2DA870
	case "Confirm action", "Updates", "Telemetry unavailable":
		color = 0xE8AC39
	}
	var buttons []dg.MessageComponent
	for _, b := range r.buttons {
		buttons = append(buttons, b)
	}
	rows := []dg.MessageComponent{}
	for row := range slices.Chunk(buttons, 5) {
		rows = append(rows, dg.ActionsRow{Components: row})
	}
	return []*dg.MessageEmbed{{Title: discordClip(r.title, 250), Description: discordClip(r.body, 3900), Color: color, Timestamp: time.Now().UTC().Format(time.RFC3339)}}, rows
}

func healthView(r healthReport, action string) botReply {
	if action == "profile" {
		if r.Profile == nil {
			return note("No recent profile available.")
		}
		return botReply{"Last profile", fmt.Sprintf("<t:%d:R> · %s\nSampling includes waits. A plugin on the stack may be waiting for other work.", r.Profile.Start/1000, r.Profile.summary()), nil}
	}
	if !r.Live || len(r.Samples) == 0 {
		return botReply{"Telemetry unavailable", "No fresh companion readings. Server state unknown.", nil}
	}
	p := r.Samples[len(r.Samples)-1]
	if action == "players" {
		if p.Online == 0 {
			return note("No players online.")
		}
		if r.Players == nil {
			return note("Player list unavailable. Check companion version and roster settings.")
		}
		var names []string
		for _, player := range *r.Players {
			if player.Excluded == "unavailable" {
				names = append(names, player.Name+" · Ping unavailable")
				continue
			}
			names = append(names, fmt.Sprintf("%s · %d ms", player.Name, player.Ping))
		}
		return botReply{fmt.Sprintf("Players · %d/%d", p.Online, r.Capacity), strings.Join(names, "\n"), nil}
	}
	msg := fmt.Sprintf("**%d/%d** players · **%.2f** TPS · **%.2f** MSPT\nHeap %.1f/%.1f GiB · Uptime %s", p.Online, r.Capacity, p.TPS, p.MSPT, float64(p.Heap)/(1<<30), float64(r.MaxHeap)/(1<<30), time.Duration(r.Uptime)*time.Second)
	if p.Ping != nil {
		msg += fmt.Sprintf("\nAverage ping %.0f ms", *p.Ping)
	}
	if r.Pending {
		msg += "\nRestart pending when empty"
	}
	if s := r.Stats; s != nil && action != "status" {
		msg += fmt.Sprintf("\n**TPS** 5s %.2f · 1m %.2f · 5m %.2f · 15m %.2f\n**MSPT** average / min / max", s.TPS5, p.TPS, s.TPS5m, s.TPS15m)
		for _, w := range s.Windows {
			msg += fmt.Sprintf("\n%ds · %.2f / %.2f / %.2f", w.Seconds, w.Avg, w.Min, w.Max)
		}
		if s.CPU != nil {
			msg += fmt.Sprintf("\nSystem CPU %.1f%%", *s.CPU)
		}
		if s.Process != nil {
			msg += fmt.Sprintf(" · JVM CPU %.1f%%", *s.Process)
		}
	}
	return botReply{"Server online", msg, nil}
}

func (g *discordGateway) currentUpdates(ctx context.Context) ([]pluginUpdate, error) {
	updates, dir := g.app.updateCandidates()
	rows, err := g.app.db.QueryContext(ctx, "SELECT update_id FROM skipped_updates WHERE server_path=?", dir)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	skip := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		skip[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(updates, func(u pluginUpdate) bool { return skip[u.ID] }), nil
}

func releaseButtons(u pluginUpdate, admin bool) []dg.Button {
	var buttons []dg.Button
	if admin && discordStageable(u) {
		buttons = append(buttons, button("Stage update", "stage", u.ID, dg.SuccessButton))
	}
	if link, err := url.Parse(u.Release.NotesURL); err == nil && link.Scheme == "https" && link.Host != "" && link.User == nil && len(link.String()) < 512 {
		buttons = append(buttons, dg.Button{Label: "Release notes", Style: dg.LinkButton, URL: link.String()})
	}
	if admin {
		buttons = append(buttons, button("Skip version", "skip", u.ID, dg.SecondaryButton))
	}
	return append(buttons, button("Remind tomorrow", "remind", u.ID, dg.SecondaryButton))
}

func (g *discordGateway) inventory(ctx context.Context, action, arg string, admin bool) botReply {
	if action == "pending" {
		attempts, err := g.app.delivery.attempts(ctx, "AND status IN ('staged','publishing','queued') ORDER BY created DESC")
		if err != nil {
			return note("Update history unavailable.")
		}
		var items []string
		for _, a := range attempts {
			items = append(items, a.Plugin+" · "+a.ReplacementVersion+" · "+a.Status)
		}
		if len(items) == 0 {
			return note("No pending updates.")
		}
		return botReply{"Pending updates", strings.Join(items, "\n"), nil}
	}
	if action == "plugin" {
		g.app.mu.Lock()
		plugins := g.app.state.Plugins
		g.app.mu.Unlock()
		for _, p := range plugins {
			if strings.EqualFold(p.Name, arg) {
				version := p.Version
				for _, s := range p.Sources {
					if s.Tracked {
						version = s.installedVersion(p.Version)
						break
					}
				}
				msg := "Installed " + version + " · " + strings.Join(p.Authors, ", ") + "\n" + p.Description
				for _, s := range p.Sources {
					msg += "\n" + s.Provider
					if s.Tracked {
						msg += " (tracked)"
					}
					if s.Release != nil {
						msg += " · " + s.Release.Version
					}
				}
				return botReply{p.Name, msg, nil}
			}
		}
		return note("No matching installed plugin.")
	}
	updates, err := g.currentUpdates(ctx)
	if err != nil {
		return note("Update list unavailable.")
	}
	if len(updates) == 0 {
		return note("No updates in the current scan.")
	}
	if action == "update" {
		for _, u := range updates {
			if u.ID == arg {
				return botReply{u.Name, fmt.Sprintf("%s → %s · %s · %s", u.Current, u.Release.Version, u.Release.Provider, u.Status), releaseButtons(u, admin)}
			}
		}
		return note("This release is no longer available.")
	}
	page, _ := strconv.Atoi(arg)
	if page < 0 || page > (len(updates)-1)/5 {
		page = 0
	}
	reply := botReply{title: "Updates", body: fmt.Sprintf("%d releases · Page %d of %d", len(updates), page+1, (len(updates)+4)/5)}
	for _, u := range updates[page*5 : min(len(updates), page*5+5)] {
		reply.body += fmt.Sprintf("\n%s · %s → %s (%s)", u.Name, u.Current, u.Release.Version, u.Status)
		reply.buttons = append(reply.buttons, button(discordClip(u.Name, 70), "update", u.ID, dg.PrimaryButton))
	}
	if page > 0 {
		reply.buttons = append(reply.buttons, button("Previous", "updates", strconv.Itoa(page-1), dg.SecondaryButton))
	}
	if page*5+5 < len(updates) {
		reply.buttons = append(reply.buttons, button("Next", "updates", strconv.Itoa(page+1), dg.SecondaryButton))
	}
	return reply
}

var reportFile = regexp.MustCompile(`^crash-\d{4}-\d\d-\d\d_\d\d\.\d\d\.\d\d-server\.txt$`)
var privateLine = regexp.MustCompile(`(?i)token|password|secret|authorization|bearer |webhook|api[_-]?key|https?://`)

func (g *discordGateway) diagnostics(action, arg string) botReply {
	if action == "report" {
		if g.reports == "" {
			return note("Mount the Paper crash-reports directory read-only and set PPU_CRASH_REPORT_DIR.")
		}
		root, err := os.OpenRoot(g.reports)
		if err != nil {
			return note("Crash reports unavailable.")
		}
		defer root.Close()
		entries, err := os.ReadDir(g.reports)
		if err == nil {
			for _, e := range slices.Backward(entries) {
				if !reportFile.MatchString(e.Name()) || !e.Type().IsRegular() {
					continue
				}
				f, err := root.Open(e.Name())
				if err != nil {
					continue
				}
				data, err := io.ReadAll(io.LimitReader(f, 16<<10))
				f.Close()
				if err != nil {
					continue
				}
				var lines []string
				for _, l := range strings.Split(string(data), "\n") {
					if strings.HasPrefix(l, "-- ") {
						break
					}
					if !privateLine.MatchString(l) {
						lines = append(lines, l)
					}
				}
				return botReply{"Latest report · " + e.Name(), codeBlock(strings.Join(lines, "\n")), nil}
			}
		}
		return note("No server crash report found. Watchdog shutdowns may only appear in latest.log.")
	}
	text, err := readConsoleTail(g.app.console.logPath)
	if err != nil || text == "" {
		return note("Paper log unavailable. Check PPU_CONSOLE_LOG.")
	}
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		if privateLine.MatchString(l) || l == "" {
			continue
		}
		if action == "logs-errors" {
			if !strings.Contains(l, "/ERROR]") && !strings.Contains(l, "/FATAL]") {
				continue
			}
		} else if arg == "" || !strings.Contains(strings.ToLower(l), strings.ToLower(arg)) {
			continue
		}
		lines = append(lines, discordClip(l, 320))
	}
	if len(lines) == 0 {
		return note("No matching lines in the last 64 KiB.")
	}
	return botReply{"Recent Paper log", codeBlock(strings.Join(lines[max(0, len(lines)-10):], "\n")), nil}
}

func codeBlock(text string) string {
	return "```\n" + discordClip(strings.ReplaceAll(text, "`", "'"), 3600) + "\n```"
}
