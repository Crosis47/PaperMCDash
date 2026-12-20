package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type thresholdAlert struct {
	count int
	fired bool
}

func (a *thresholdAlert) check(high bool, name, value string, emit func(string)) {
	if high {
		a.count++
		if a.count == 3 {
			a.fired = true
			emit(name + " · " + value)
		}
	} else {
		if a.fired {
			emit(name + " recovered · " + value)
		}
		*a = thresholdAlert{}
	}
}

type activityMonitor struct {
	memory, latency thresholdAlert
	roster          map[string]bool
	remaining       int
	diskLow         bool
	checked         time.Time
	lastMinute      int64
}

func (m *activityMonitor) sample(r healthReport, reset bool, emit func(string, string)) {
	p := r.Samples[len(r.Samples)-1]
	if reset {
		m.memory = thresholdAlert{}
		m.latency = thresholdAlert{}
		m.roster = nil
		m.remaining = 0
	}
	if r.MaxHeap > 0 {
		usage := float64(p.Heap) / float64(r.MaxHeap) * 100
		m.memory.check(usage >= 90, "High heap usage", fmt.Sprintf("%.1f%% of %.1f GiB", usage, float64(r.MaxHeap)/(1<<30)), func(s string) { emit("memory", s) })
	}
	if p.Ping != nil && p.Online > 0 {
		m.latency.check(*p.Ping >= 200, "High average ping", fmt.Sprintf("%.0f ms · %d online", *p.Ping, p.Online), func(s string) { emit("latency", s) })
	} else {
		m.latency = thresholdAlert{}
	}
	if r.Pending && p.Online == 0 && r.Remaining > 0 {
		if m.remaining == 0 || m.remaining > 10 && r.Remaining <= 10 {
			emit("countdown", fmt.Sprintf("Empty restart · %d seconds remaining if nobody joins.", r.Remaining))
		}
		m.remaining = r.Remaining
	} else {
		m.remaining = 0
	}
	if r.Players == nil {
		m.roster = nil
		return
	}
	current := map[string]bool{}
	for _, player := range *r.Players {
		current[player.Name] = true
		if m.roster != nil && !m.roster[player.Name] {
			emit("players", player.Name+" joined.")
		}
	}
	for name := range m.roster {
		if !current[name] {
			emit("players", name+" left.")
		}
	}
	m.roster = current
}

func matchesPlayer(filter, body string) bool {
	if strings.TrimSpace(filter) == "" {
		return true
	}
	name, _, found := strings.Cut(body, " · ")
	if !found {
		name, _, _ = strings.Cut(body, " ")
	}
	for _, f := range strings.Split(filter, ",") {
		if strings.EqualFold(strings.TrimSpace(f), name) {
			return true
		}
	}
	return false
}

type exceptionBurst struct {
	first time.Time
	count int
}

var pluginError = regexp.MustCompile(`^(?:Could not pass event \S+ to |Error occurred while (?:enabling|disabling) |\[)([A-Za-z0-9_.-]{1,64})(?:\]| |$)`)
var firstJoin = regexp.MustCompile(`^\[PaperMCDash\] First join: ([A-Za-z0-9_.-]{1,32})$`)

func (m *crashMonitor) activityLine(level, text string) {
	if m.activity == nil {
		return
	}
	if level == "INFO" {
		switch {
		case strings.HasPrefix(text, "Done (") && strings.Contains(text, "For help"):
			m.activity("lifecycle", "Paper finished starting.")
			if m.restarting {
				m.activity("countdown", "Paper finished starting after the empty-server restart request.")
				m.restarting = false
			}
		case text == "Stopping server":
			m.activity("lifecycle", "Paper is shutting down.")
		case strings.HasPrefix(text, "[PaperMCDash] Server empty for 30 seconds. Requesting Paper restart."):
			m.restarting = true
		case strings.HasPrefix(text, "[PaperMCDash] First join: "):
			if match := firstJoin.FindStringSubmatch(text); match != nil {
				m.activity("first", match[1]+" joined for the first time.")
			}
		}
		return
	}
	match := pluginError.FindStringSubmatch(text)
	if match == nil {
		return
	}
	now := time.Now()
	if m.errors == nil {
		m.errors = make(map[string]exceptionBurst)
	}
	if len(m.errors) >= 256 {
		for name, e := range m.errors {
			if now.Sub(e.first) > time.Minute {
				delete(m.errors, name)
			}
		}
	}
	name := match[1]
	e := m.errors[name]
	if now.Sub(e.first) > time.Minute {
		if len(m.errors) >= 256 {
			return
		}
		e = exceptionBurst{first: now}
	}
	e.count++
	m.errors[name] = e
	if e.count == 3 {
		m.activity("exceptions", name+" logged three errors within a minute. Check latest.log.")
	}
}

func (n *notifier) periodic(ctx context.Context, m *activityMonitor, r healthReport, summary, disk bool, now time.Time) {
	if disk && now.Sub(m.checked) >= time.Minute {
		m.checked = now
		if free, ok := diskAvailable(n.directory); ok && m.diskLow != (free < 10) {
			m.diskLow = free < 10
			label := "Disk space recovered"
			if m.diskLow {
				label = "Low disk space"
			}
			n.emit(ctx, "disk", rand.Text(), fmt.Sprintf("%s · %.1f%% free on plugins volume.", label, free))
		}
	}
	minute := now.Unix() / 60
	if !summary || minute == m.lastMinute {
		return
	}
	db := n.store.db
	if r.Live && len(r.Samples) > 0 {
		p := r.Samples[len(r.Samples)-1]
		var entities, chunks any
		if r.Plan != nil && p.Time-r.Plan.Time <= 120000 {
			entities = r.Plan.Entities
			chunks = r.Plan.Chunks
		}
		if _, err := db.ExecContext(ctx, "INSERT OR REPLACE INTO notification_metrics VALUES(?,?,?,?,?,?,?)", n.scope, minute, p.Online, p.TPS, p.MSPT, entities, chunks); err != nil {
			return
		}
	}
	m.lastMinute = minute
	if minute%1440 != 0 {
		return
	}
	db.ExecContext(ctx, "DELETE FROM notification_metrics WHERE scope=? AND minute<?", n.scope, minute-7*1440)
	for kind, days := range map[string]int64{"daily": 1, "weekly": 7} {
		if days == 7 && now.UTC().Weekday() != time.Monday {
			continue
		}
		var count, peak int
		var tps, mspt, entities, chunks float64
		err := db.QueryRowContext(ctx, `SELECT count(*),max(players),avg(tps),avg(mspt),coalesce(max(entities),0),coalesce(max(chunks),0) FROM notification_metrics WHERE scope=? AND minute>=? AND minute<?`, n.scope, minute-days*1440, minute).Scan(&count, &peak, &tps, &mspt, &entities, &chunks)
		if err != nil || count == 0 {
			continue
		}
		msg := fmt.Sprintf("Last %dd · %d sampled minutes · %d peak players · %.2f average TPS · %.2f average MSPT", days, count, peak, tps, mspt)
		if chunks > 0 {
			msg += fmt.Sprintf(" · Plan peaks %.0f entities, %.0f chunks", entities, chunks)
		}
		n.emit(ctx, kind, fmt.Sprint(minute), msg)
	}
}
