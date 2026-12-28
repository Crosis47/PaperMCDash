package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type dashboardArgs struct {
	tickSearch
	Section, Query, File string
	Offset               int
}

var dashboardSections = []string{"plugins", "installs", "metrics_network_profiles_paper", "database_history", "database_analysis", "settings_notifications", "investigations", "ticks", "archives", "logs", "errors", "crashes"}

const unavailable = "Source unavailable, not configured, or no matching records."
const lookupLimit = 24 << 10

func toolJSON(v any) string {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil || string(data) == "null" {
		return unavailable
	}
	return aiExcerpt(redactAI(string(data)), lookupLimit)
}

func (g *aiAgent) reader(ctx context.Context, name string, q dashboardArgs) (string, func() string) {
	app := g.a.app
	switch name {
	case "tick_history":
		return "historical ticks and profiles", func() string { return g.a.searchTicks(ctx, q.tickSearch, time.Now()) }
	case "server_health":
		return "server health", func() string { return toolJSON(app.aiHealth()) }
	case "performance_trend":
		return "performance trends", func() string { return toolJSON(app.aiTrend()) }
	case "plugin_inventory":
		return "plugin inventory", func() string { return toolJSON(app.aiPlugins()) }
	case "inspect_dashboard":
		if slices.Contains(dashboardSections, q.Section) && q.Offset >= 0 && q.Offset <= 1000000 && len(q.Query) <= 256 {
			return strings.ReplaceAll(q.Section, "_", " "), func() string { return g.inspect(ctx, q) }
		}
	}
	return "tool availability", func() string {
		return "Unknown read-only lookup or invalid parameters. Use the listed tools and sections."
	}
}

func (g *aiAgent) inspect(ctx context.Context, q dashboardArgs) string {
	app := g.a.app
	app.mu.Lock()
	state := app.state
	app.mu.Unlock()
	now := time.Now().UTC()
	s := aiSnapshot{remaining: lookupLimit}
	query := strings.ToLower(q.Query)
	switch q.Section {
	case "plugins":
		var matches []Plugin
		for _, p := range state.Plugins {
			if strings.Contains(strings.ToLower(p.Name), query) {
				matches = append(matches, p)
			}
		}
		start := min(q.Offset, len(matches))
		end := min(start+20, len(matches))
		state.Plugins = matches[start:end]
		s.add("matchingPlugins", len(matches))
		s.add("endOffset", end)
		s.addInventory(ctx, app, state, "")
	case "installs":
		s.addInstallHistory(ctx, app, q.Offset)
	case "metrics_network_profiles_paper":
		s.addMetrics(app, app.aiReadings(), now)
	case "settings_notifications":
		s.addSettings(ctx, app, state, g.owner)
	case "database_analysis":
		n := app.notifications
		if n.maria == nil {
			return "MariaDB monitoring is disabled."
		}
		before := now.UnixMilli()
		if query != "" {
			stamp, err := strconv.ParseInt(query, 10, 64)
			if err != nil {
				return "Use an end time in Unix milliseconds."
			}
			before = min(before, stamp)
		}
		rows, err := n.store.db.QueryContext(ctx, "SELECT report FROM maria_analysis WHERE instance=? AND checked>=? AND checked<=? ORDER BY checked DESC LIMIT 10 OFFSET ?", n.maria.instance, now.Add(-30*24*time.Hour).UnixMilli(), before, q.Offset)
		if err != nil {
			return unavailable
		}
		defer rows.Close()
		var buckets []map[string]any
		for rows.Next() {
			var data []byte
			var b analysisBucket
			if rows.Scan(&data) != nil || json.Unmarshal(data, &b) != nil {
				return unavailable
			}
			// Exclude schema names, profile identifiers and raw queries.
			sample := map[string]any{"startMs": b.Time, "endMs": b.Last, "samples": b.Samples, "seconds": b.Seconds, "peakConnections": b.PeakConnections, "totals": b.Totals, "databaseSettings": b.Config, "dirtyPercent": b.DirtyPercent}
			if b.TickSamples > 0 {
				sample["minecraft"] = b.Minecraft
				sample["peakPlayers"] = b.PeakPlayers
				sample["averageTPS"] = b.TPS / float64(b.TickSamples)
				sample["averageMSPT"] = b.MSPT / float64(b.TickSamples)
			}
			buckets = append(buckets, sample)
		}
		if rows.Err() != nil {
			return unavailable
		}
		addRows(&s, "databaseAndTickHistory", buckets, lookupLimit-256)
	case "database_history":
		n := app.notifications
		if n.maria == nil {
			return "MariaDB monitoring is disabled."
		}
		rows, err := n.store.db.QueryContext(ctx, "SELECT report FROM maria_history WHERE instance=? AND checked>? ORDER BY checked DESC LIMIT 48 OFFSET ?", n.maria.instance, now.Add(-24*time.Hour).UnixMilli(), q.Offset)
		if err != nil {
			return unavailable
		}
		defer rows.Close()
		var samples []map[string]any
		for rows.Next() {
			var data []byte
			var db mariaReport
			if rows.Scan(&data) != nil || json.Unmarshal(data, &db) != nil {
				return unavailable
			}
			sample := databaseEvidence(&db)
			if db.Window > 0 {
				sample["qps"] = db.QPS
				sample["failedConnections"] = db.Failed
			}
			if db.HasLocks {
				sample["lockWaits"] = db.Waits
				sample["deadlocks"] = db.Deadlocks
			}
			if db.HasBuffer {
				sample["bufferUsedPercent"] = db.BufferUsed
			}
			samples = append(samples, sample)
		}
		if rows.Err() != nil {
			return unavailable
		}
		if len(samples) > 0 {
			return toolJSON(samples)
		}
	case "investigations":
		g.a.mu.Lock()
		reports := g.a.reports
		knowledge := g.a.cfg.knowledgeEvidence()
		g.a.mu.Unlock()
		s.add("serverKnowledge", knowledge)
		var results []priorIncident
		for _, r := range reports {
			mode := "recent"
			if query != "" {
				mode = "related"
			}
			results = append(results, recallIncidents([]aiReport{r}, mode, query, "")...)
		}
		s.add("matches", len(results))
		results = results[min(q.Offset, len(results)):]
		addRows(&s, "investigations", results[:min(5, len(results))], 20<<10)
	case "ticks":
		archive, _ := app.console.spikeArchive(now)
		var index []string
		for _, tick := range archive.Spikes {
			if strconv.FormatInt(tick.Time, 10) == query {
				return toolJSON(spikeEvidence([]spikeTick{tick}, true))
			}
			index = append(index, fmt.Sprintf("%d %.2f ms", tick.Time, tick.MS))
		}
		if query != "" {
			if stamp, err := strconv.ParseInt(query, 10, 64); err == nil {
				if tick, ok := g.a.historyProfile(ctx, stamp); ok {
					return toolJSON(spikeEvidence([]spikeTick{tick}, true))
				}
			}
			for _, tick := range g.a.investigationTicks() {
				if strconv.FormatInt(tick.Time, 10) == query {
					data := spikeEvidence([]spikeTick{tick}, len(tick.Traces) > 0)
					data["source"] = "isolated saved investigation, no player attribution"
					return toolJSON(data)
				}
			}
			return "No retained capture with that end time. Use tick_history for historical timings and exact profileEndMs."
		}
		return toolJSON(map[string]any{"savedInvestigations": g.a.isolatedTicks(0, now.UnixMilli()), "liveCaptures": index[min(q.Offset, len(index)):], "history": "Use tick_history for earlier sessions and expired live graphs."})
	case "archives", "logs", "errors", "crashes":
		if app.console != nil {
			return app.console.lookupLog(ctx, q)
		}
	}
	if len(s.omitted) > 0 {
		s.parts = append(s.parts, fmt.Sprintf("%q: %q", "partial", strings.Join(s.omitted, ", ")))
	}
	if len(s.parts) == 0 {
		return unavailable
	}
	return redactAI("{\n" + strings.Join(s.parts, ",\n") + "\n}")
}

func (c *paperConsole) lookupLog(ctx context.Context, q dashboardArgs) string {
	dir := ""
	if c.logPath != "" {
		dir = filepath.Dir(c.logPath)
	}
	if q.Section == "archives" {
		var names []string
		if dir != "" {
			names = append(names, "latest.log")
		}
		for _, kind := range []string{"log", "crash"} {
			folder, pattern := dir, archiveName
			if kind == "crash" {
				folder, pattern = c.crashDir, reportName
			}
			if folder == "" {
				continue
			}
			entries, _ := os.ReadDir(folder)
			for _, entry := range slices.Backward(entries) {
				if entry.Type().IsRegular() && pattern.MatchString(entry.Name()) {
					names = append(names, entry.Name())
				}
			}
		}
		names = names[min(q.Offset, len(names)):]
		return toolJSON(names[:min(200, len(names))])
	}
	name := q.File
	crash := q.Section == "crashes"
	if crash {
		dir = c.crashDir
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			return unavailable
		}
		if name == "" {
			entries, _ := os.ReadDir(dir)
			for _, entry := range slices.Backward(entries) {
				if entry.Type().IsRegular() && reportName.MatchString(entry.Name()) {
					name = entry.Name()
					break
				}
			}
		}
		if !reportName.MatchString(name) {
			return unavailable
		}
	} else if name == "" || name == "latest.log" {
		name = filepath.Base(c.logPath)
	} else if !archiveName.MatchString(name) {
		return unavailable
	}
	if dir == "" {
		return unavailable
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return unavailable
	}
	defer root.Close()
	file, info, err := openRegularFile(root, name)
	if err != nil {
		return unavailable
	}
	defer file.Close()
	compressed := strings.HasSuffix(name, ".gz")
	query := strings.ToLower(q.Query)
	var matches []string
	partial := false
	if q.Section == "errors" {
		summary, err := aggregateLog(ctx, file, info.Size(), compressed)
		if err != nil {
			return unavailable
		}
		partial = summary.Partial
		for _, group := range summary.Groups {
			text := redactAI(fmt.Sprintf("%s to %s %s %s x%d %s\n%s", group.First, group.Last, group.Level, group.Source, group.Count, group.Message, group.Example))
			if strings.Contains(strings.ToLower(text), query) {
				matches = append(matches, text)
			}
		}
	} else {
		const limit = 4 << 20
		var input io.Reader = file
		if compressed {
			gz, err := gzip.NewReader(file)
			if err != nil {
				return unavailable
			}
			defer gz.Close()
			input = gz
		} else if !crash && info.Size() > limit {
			partial = true
			input = io.NewSectionReader(file, info.Size()-limit, limit)
		}
		data, err := io.ReadAll(io.LimitReader(input, limit+1))
		if err != nil || ctx.Err() != nil {
			return unavailable
		}
		partial = partial || len(data) > limit
		lines := strings.Split(redactAI(string(data)), "\n")
		if !crash {
			slices.Reverse(lines)
		}
		for _, line := range lines {
			if line != "" && strings.Contains(strings.ToLower(line), query) {
				matches = append(matches, line)
			}
		}
	}
	start := min(q.Offset, len(matches))
	var b strings.Builder
	for _, line := range matches[start:] {
		line = aiExcerpt(line, 8192)
		if b.Len()+len(line) > lookupLimit-256 {
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
		start++
	}
	return fmt.Sprintf("Matches %d, end offset %d, source truncated %t (log lines newest first)\n%s", len(matches), start, partial, b.String())
}
