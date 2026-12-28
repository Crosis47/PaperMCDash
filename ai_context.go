package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Assemble a fresh, bounded snapshot once for each interactive turn.
type aiSnapshot struct {
	remaining int
	parts     []string
	omitted   []string
}

// Keep whole sections. A verbose capture must not crowd out every smaller
// diagnostic, or turn a valid question into an oversized request.
func (s *aiSnapshot) add(name string, value any) {
	raw, err := json.MarshalIndent(value, "", "  ")
	if len(raw)+len(name)+8 > s.remaining || len(raw) > 8<<10 {
		raw, err = json.Marshal(value)
	}
	part := fmt.Sprintf("  %q: %s", name, raw)
	if err != nil || len(part)+2 > s.remaining {
		s.omitted = append(s.omitted, name)
		return
	}
	s.parts = append(s.parts, part)
	s.remaining -= len(part) + 2
}

// Trim lists on record boundaries, leaving room for other data sources.
func addRows[T any](s *aiSnapshot, name string, rows []T, limit int) {
	left := min(limit, s.remaining-len(name)-10)
	for i, row := range rows {
		raw, _ := json.Marshal(row)
		left -= len(raw) + 1
		if left < 0 {
			s.omitted = append(s.omitted, fmt.Sprintf("%d %s entries", len(rows)-i, name))
			rows = rows[:i]
			break
		}
	}
	if len(rows) > 0 {
		s.add(name, rows)
	}
}

func aiExcerpt(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(text) <= limit {
		return text
	}
	const suffix = "\n[Remaining text omitted]"
	if limit <= len(suffix) {
		return ""
	}
	n := limit - len(suffix)
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + suffix
}

func (a *assistant) dashboardContext(r *http.Request, q aiQuestion, info *aiTurnInfo, budget int) (string, error) {
	a.mu.Lock()
	cfg, reports := a.cfg, a.reports
	a.mu.Unlock()
	if q.Revision != "" && q.Revision != cfg.Revision {
		return "", errors.New("Settings changed. Reload before sending.")
	}
	app := a.app
	app.mu.Lock()
	state := app.state
	app.mu.Unlock()
	now := time.Now().UTC()
	ctx := r.Context()
	query := q.Prompt
	if query == "" {
		query = q.Messages[len(q.Messages)-1].Content
	}
	terms := memoryTerms(query)
	const heading = "\n\nDashboard snapshot\n{\n"
	page := redactAI(q.PageContext)
	excerpt := aiExcerpt(page, min(60000, max(0, budget-(12<<10))))
	if len(excerpt) < len(page) {
		info.Notices = append(info.Notices, "Some page details were omitted to fit the request.")
	}
	s := aiSnapshot{remaining: budget - len(excerpt) - len(heading) - 2}
	s.add("assembledAt", now)
	h := app.aiReadings()
	s.add("server", app.healthEvidence(h))

	archive, _ := app.console.spikeArchive(now)
	ticks := archive.Spikes
	if q.SpikeTime != 0 {
		i := slices.IndexFunc(ticks, func(t spikeTick) bool { return t.Time == q.SpikeTime })
		if i < 0 {
			if stored, ok := a.historyProfile(ctx, q.SpikeTime); ok {
				ticks = []spikeTick{stored}
				i = 0
			}
		}
		if i < 0 {
			info.Notices = append(info.Notices, "The selected tick profile has expired or is unavailable.")
			s.add("selectedTick", map[string]any{"endUnixMs": q.SpikeTime, "available": false})
		} else {
			s.add("slowTickProfiles", spikeEvidence(ticks[i:i+1], true))
		}
	}
	if cfg.Knowledge != "" {
		s.add("serverKnowledge", cfg.knowledgeEvidence())
	}
	s.addMetrics(app, h, now)
	previous := recallIncidents(reports, "related", query, "")
	if len(previous) == 0 {
		previous = recallIncidents(reports, "recent", "", "")
	}
	if len(previous) > 0 {
		s.add("historicalInvestigations", previous)
	}
	s.addInventory(ctx, app, state, strings.ToLower(query))
	s.addInstallHistory(ctx, app, 0)
	if q.SpikeTime == 0 && len(ticks) > 0 {
		slices.SortStableFunc(ticks, func(x, y spikeTick) int { return cmp.Compare(y.MS, x.MS) })
		n := min(len(ticks), 3)
		for n > 1 {
			raw, _ := json.Marshal(spikeEvidence(ticks[:n], true))
			if len(raw) < s.remaining-4096 {
				break
			}
			n--
		}
		s.add("slowTickProfiles", spikeEvidence(ticks[:n], true))
	}
	if app.console != nil {
		s.addLogs(ctx, app.console, terms)
	}
	owner, ok := a.chatOwner(r)
	if !ok {
		owner = ""
	}
	s.addSettings(ctx, app, state, owner)
	if len(s.omitted) > 0 {
		info.Notices = append(info.Notices, "Omitted to fit the request — "+strings.Join(s.omitted, ", ")+".")
	}
	if len(s.parts) == 0 {
		return excerpt, nil
	}
	return excerpt + heading + strings.Join(s.parts, ",\n") + "\n}", nil
}

// Only project public plugin labels and version checks, never source URLs,
// download links, raw lookup errors, paths or provider settings.
func (s *aiSnapshot) addInventory(ctx context.Context, app *dashboard, state snapshot, query string) {
	// Put matching names first so a large server still gets useful results.
	plugins := slices.Clone(state.Plugins)
	matches := func(p Plugin) bool { return p.Name != "" && strings.Contains(query, strings.ToLower(p.Name)) }
	slices.SortStableFunc(plugins, func(x, y Plugin) int {
		switch {
		case matches(x) == matches(y):
			return 0
		case matches(x):
			return -1
		default:
			return 1
		}
	})
	tracked := map[string]int{}
	var installed []diagnosticPlugin
	var checks []string
	for _, p := range plugins {
		if !reportIdentifier.MatchString(p.Name) {
			continue
		}
		v := p.Version
		if !reportIdentifier.MatchString(v) {
			v = ""
		}
		installed = append(installed, diagnosticPlugin{redactAI(p.Name), redactAI(v)})
		fields := []string{p.Name}
		if reportIdentifier.MatchString(p.APIVersion) {
			fields = append(fields, "API "+p.APIVersion)
		}
		for _, dep := range p.Required {
			if reportIdentifier.MatchString(dep) {
				fields = append(fields, "requires "+dep)
			}
		}
		for _, dep := range p.Optional {
			if reportIdentifier.MatchString(dep) {
				fields = append(fields, "optional "+dep)
			}
		}
		if p.Choice != nil && p.Choice.Provider == "Local" {
			fields = append(fields, "locally managed")
		}
		if len(p.Sources) == 0 && p.Release != nil && reportIdentifier.MatchString(p.Release.Version) && reportIdentifier.MatchString(p.ReleaseState) {
			fields = append(fields, p.ReleaseState+" "+p.Release.Version)
		}
		if p.Duplicate {
			fields = append(fields, "duplicate")
		}
		for _, src := range p.Sources {
			if !reportIdentifier.MatchString(src.Provider) {
				continue
			}
			label := src.Provider
			if src.Tracked {
				tracked[label]++
				label += " tracked"
			}
			if reportIdentifier.MatchString(src.ReleaseState) {
				label += " " + src.ReleaseState
			}
			if src.Match != nil {
				label += " exact match"
			} else if src.Confirmed {
				label += " confirmed"
			}
			if src.LookupIssue != nil {
				label += " lookup failed"
			}
			if v := src.Release; v != nil && reportIdentifier.MatchString(v.Version) {
				label += " " + v.Version
				if reportIdentifier.MatchString(v.Compatibility) {
					label += " (" + v.Compatibility + ")"
				}
			}
			if v := src.LatestRelease; v != nil && reportIdentifier.MatchString(v.Version) {
				label += " newest listed " + v.Version
				if reportIdentifier.MatchString(v.Compatibility) {
					label += " (" + v.Compatibility + ")"
				}
			}
			fields = append(fields, label)
		}
		if len(fields) > 1 {
			checks = append(checks, redactAI(strings.Join(fields, " | ")))
		}
	}

	var candidates []map[string]string
	updates := availableUpdates(plugins)
	var skipped map[string]bool
	if len(updates) > 0 && app.db != nil {
		skipped, _ = app.skippedUpdates(ctx, state.Directory)
	}
	for _, u := range updates {
		if reportIdentifier.MatchString(u.Name) && u.Release != nil && reportIdentifier.MatchString(u.Release.Version) {
			candidate := map[string]string{"name": redactAI(u.Name), "version": redactAI(u.Release.Version), "status": u.Status}
			if skipped != nil {
				candidate["skipped"] = fmt.Sprint(skipped[u.ID])
			}
			candidates = append(candidates, candidate)
		}
	}
	if state.ScannedAt != nil {
		s.add("scannedAt", state.ScannedAt)
	}
	addRows(s, "plugins", installed, 20<<10)
	addRows(s, "releaseCandidates", candidates, 8<<10)
	addRows(s, "pluginSourceChecks", checks, 16<<10)
	if app.credentials != nil {
		if statuses, err := app.credentials.statuses(ctx); err == nil {
			access := map[string]string{}
			for _, p := range statuses {
				access[p.ID] = p.State
			}
			issues := map[string]int{}
			for _, issue := range state.LookupIssues {
				if reportIdentifier.MatchString(issue.Provider) {
					issues[issue.Provider] = issue.Status
				}
			}
			s.add("repositories", map[string]any{"access": access, "trackedCounts": tracked, "lookupFailuresByHTTPStatus": issues})
		}
	}
}

func (s *aiSnapshot) addInstallHistory(ctx context.Context, app *dashboard, offset int) {
	if app.delivery != nil {
		attempts, err := app.delivery.attempts(ctx, "ORDER BY created DESC LIMIT 25 OFFSET ?", offset)
		if err == nil && len(attempts) > 0 {
			var history []map[string]any
			for _, u := range attempts {
				if !reportIdentifier.MatchString(u.Plugin) {
					continue
				}
				row := map[string]any{"plugin": u.Plugin, "status": u.Status, "created": u.Created, "rollback": u.RollbackOf != ""}
				if reportIdentifier.MatchString(u.OriginalVersion) {
					row["from"] = u.OriginalVersion
				}
				if reportIdentifier.MatchString(u.ReplacementVersion) {
					row["to"] = u.ReplacementVersion
				}
				history = append(history, row)
			}
			s.add("recentInstalls", history)
		}
	}
}

func (s *aiSnapshot) addNotifications(ctx context.Context, n *notifier, owner string) {
	// Use the event index only. Destinations, player filters and secrets
	// remain encrypted, and other admins' subscriptions are out of scope.
	rows, err := n.store.db.QueryContext(ctx, "SELECT channel,events FROM notification_settings WHERE scope=? AND owner=?", n.scope, owner)
	if err != nil {
		return
	}
	defer rows.Close()
	channels := map[string]any{}
	for rows.Next() {
		var channel, events string
		if rows.Scan(&channel, &events) != nil {
			return
		}
		channels[channel] = map[string]any{"enabled": n.enabled(channel), "events": strings.Trim(events, ",")}
	}
	if rows.Err() == nil && len(channels) > 0 {
		s.add("notifications", channels)
	}
}

// Aggregate only known packet groups. Never copy player names, plugin
// channel identifiers or socket addresses into the request.
func aiTraffic(players *[]playerPing) map[string]networkRate {
	if players == nil {
		return nil
	}
	groups := map[string]networkRate{}
	for _, p := range *players {
		t := p.Traffic
		if t == nil || t.IntervalMS <= 0 {
			continue
		}
		for name, pair := range t.Groups {
			switch name {
			case "Chunks", "Entities", "Blocks", "Chat & commands", "Inventory", "Plugin messages", "Movement", "Other packets":
				rate := groups[name]
				rate.RxBps += float64(pair[0]) * 8000 / float64(t.IntervalMS)
				rate.TxBps += float64(pair[1]) * 8000 / float64(t.IntervalMS)
				groups[name] = rate
			}
		}
	}
	return groups
}

func matchesLogLine(line string, terms map[string]bool) bool {
	for word := range memoryTerms(line) {
		if terms[word] {
			return true
		}
	}
	return false
}

func (s *aiSnapshot) addLogs(ctx context.Context, c *paperConsole, terms map[string]bool) {
	crash := terms["crash"] || terms["crashes"] || terms["crashed"] || terms["watchdog"]
	if c.crashDir != "" {
		s.addCrash(c, crash)
	}
	if c.logPath == "" {
		return
	}
	// Use the same bounded, regular-file-only read as the live console.
	var cursor logCursor
	msg := map[string]any{}
	if err := cursor.update(ctx, c.logPath, "console", msg); err != nil {
		return
	}
	raw, _ := msg["text"].(string)
	tail := redactAI(raw)
	idx := newErrorIndex()
	if idx.read(ctx, strings.NewReader(tail), false) == nil {
		groups := idx.snapshot().Groups
		var summaries []string
		for _, g := range groups[:min(12, len(groups))] {
			summaries = append(summaries, fmt.Sprintf("%s %s %s ×%d %s", g.Last, g.Level, aiExcerpt(g.Source, 96), g.Count, aiExcerpt(g.Message, 360)))
		}
		addRows(s, "recentLogErrorsAndWarnings", summaries, 6<<10)
	}
	all := crash || terms["log"] || terms["logs"] || terms["console"] || terms["error"] || terms["errors"] ||
		terms["exception"] || terms["startup"] || terms["failed"] || terms["warnings"]
	// Include lines matching the question even when it never mentions logs.
	var lines []string
	left := 12 << 10
	for _, line := range slices.Backward(strings.Split(strings.TrimSpace(tail), "\n")) {
		if line == "" || (!all && !matchesLogLine(line, terms)) {
			continue
		}
		line = aiExcerpt(line, 800)
		if left < len(line) || len(lines) >= 50 {
			break
		}
		lines = append(lines, line)
		left -= len(line)
	}
	slices.Reverse(lines)
	addRows(s, "recentPaperLog", lines, 16<<10)
}

func (s *aiSnapshot) addCrash(c *paperConsole, crash bool) {
	if info, err := os.Lstat(filepath.Clean(c.crashDir)); err != nil || !info.IsDir() {
		return
	}
	entries, err := os.ReadDir(c.crashDir)
	if err != nil {
		return
	}
	for _, entry := range slices.Backward(entries) {
		if !entry.Type().IsRegular() || !reportName.MatchString(entry.Name()) {
			continue
		}
		s.add("latestCrashReport", entry.Name())
		if crash {
			root, err := os.OpenRoot(c.crashDir)
			if err != nil {
				return
			}
			defer root.Close()
			file, _, err := openRegularFile(root, entry.Name())
			if err != nil {
				return
			}
			defer file.Close()
			if data, err := io.ReadAll(io.LimitReader(file, 8192)); err == nil {
				s.add("latestCrashExcerpt", redactAI(string(data)))
			}
		}
		return
	}
}

func (s *aiSnapshot) addMetrics(app *dashboard, h healthReport, now time.Time) {
	if h.Live {
		s.add("performanceTrend", sampledTrend(h))
		if p := h.Profile; p != nil && p.Samples > 0 {
			s.add("mainThreadProfile", profileEvidence(p))
		}
		if len(h.Samples) > 0 {
			last := h.Samples[len(h.Samples)-1]
			s.add("network", map[string]any{"hostBitsPerSecond": last.Network, "averagePingMs": last.Ping,
				"playerTrafficBitsPerSecond": aiTraffic(h.Players)})
			s.add("restart", map[string]any{"pending": h.Pending, "remainingSeconds": h.Remaining})
		}
	}
	if m := app.notifications.maria; m != nil {
		if db := m.latest.Load(); db != nil {
			data := databaseEvidence(db)
			data["stale"] = now.Sub(db.Checked) >= 45*time.Second
			if db.Limit > 0 {
				data["uptimeSeconds"] = db.Uptime
			}
			if db.Window > 0 {
				data["queriesPerSecond"], data["failedConnections"] = db.QPS, db.Failed
			}
			if db.HasBuffer {
				data["bufferUsedPercent"] = db.BufferUsed
			}
			if db.HasLocks {
				data["deadlocks"], data["lockWaits"] = db.Deadlocks, db.Waits
			}
			s.add("database", data)
		}
	}
	if app.paper != nil {
		p := app.paper.snapshot()
		data := map[string]any{"currentBuild": p.Current, "checked": p.Checked, "updateAvailable": p.available(), "checkFailed": p.Problem != ""}
		if p.Latest != nil {
			data["latestBuild"] = p.Latest.Build
		}
		if p.Staged != nil {
			data["stagedBuild"] = p.Staged.Build
		}
		s.add("paperUpdates", data)
	}
}

func (s *aiSnapshot) addSettings(ctx context.Context, app *dashboard, state snapshot, owner string) {
	if settings := reportSettings(os.Getenv("PPU_REPORT_SERVER_DIR"), paperReportFiles); len(settings) > 0 {
		s.add("paperSettings", settings)
	}
	if settings := reportSettings(state.Directory, pluginReportFiles); len(settings) > 0 {
		s.add("pluginSettings", settings)
	}
	if owner != "" {
		s.addNotifications(ctx, app.notifications, owner)
	}
}
