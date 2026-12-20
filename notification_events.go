package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"log"
	"strings"
	"time"
)

func (n *notifier) emit(ctx context.Context, kind, key, body string) {
	limit := 650
	if kind != "tps" && kind != "mspt" {
		body = strings.Join(strings.Fields(body), " ")
		limit = 240
	}
	if n.maria != nil && (kind == "tps" || kind == "mspt") {
		extra := "\n" + n.maria.summary()
		if text := []rune(body); len(text)+len([]rune(extra)) > limit {
			body = string(text[:max(0, limit-len([]rune(extra))-1)]) + "…"
		}
		body += extra
	}
	if r := []rune(body); len(r) > limit {
		body = string(r[:limit-1]) + "…"
	}
	_, err := n.store.db.ExecContext(ctx, `INSERT OR IGNORE INTO notification_queue(scope,owner,channel,event_id,body)
		SELECT scope,owner,channel,?,? FROM notification_settings
		WHERE scope=? AND (channel!='smtp' OR ?) AND (channel!='sms' OR ?) AND (channel!='discord_dm' OR ?) AND instr(events,?)>0 AND NOT EXISTS
		(SELECT 1 FROM skipped_updates WHERE server_path=? AND update_id=?)`, kind+":"+key, body, n.scope, n.smtp != nil, n.sms != nil, n.enabled("discord_dm"), ","+kind+",", n.directory, key)
	if err != nil && ctx.Err() == nil {
		log.Print("Cannot queue dashboard notification")
	}
}

func (n *notifier) scan(ctx context.Context, plugins []Plugin, failed bool) {
	n.mu.Lock()
	changed := failed != n.scanFailed
	n.scanFailed = failed
	n.mu.Unlock()
	if changed {
		msg := "Plugin checks recovered."
		if failed {
			msg = "One or more plugin checks failed. Check the dashboard for details."
		}
		n.emit(ctx, "scan", rand.Text(), msg)
	}
	for _, u := range availableUpdates(plugins) {
		kind, label := "available", "Update available"
		if u.Status == "review" {
			kind, label = "review", "Review needed"
		}
		n.emit(ctx, kind, u.ID, fmt.Sprintf("%s · %s %s → %s", label, u.Name, u.Current, u.Release.Version))
	}
}

func (n *notifier) attempt(ctx context.Context, a updateAttempt) {
	var kind, label string
	switch a.Status {
	case "queued":
		kind, label = "queue", "Queued for restart"
	case "unstaged":
		kind, label = "queue", "Unstaged"
	case "verified":
		kind, label = "verified", "Installed and enabled"
	case "startup-failed":
		kind, label = "failed", "Failed to enable"
	case "installed-changed":
		kind, label = "failed", "Installed JAR changed unexpectedly"
	case "publication-interrupted":
		kind, label = "failed", "Queue interrupted"
	default:
		return
	}
	if a.RollbackOf != "" {
		label = "Rollback · " + label
	}
	n.emit(ctx, kind, a.ID+":"+a.Status, fmt.Sprintf("%s · %s %s → %s", label, a.Plugin, a.OriginalVersion, a.ReplacementVersion))
}

type notificationHealth struct {
	activity               activityMonitor
	seen, missing, pending bool
	online                 int
	last, uptime           int64
	tps, mspt              tickIncident
}

// Count fresh dashboard checks for persistence, but include all intermediate
// companion samples in the worst readings reported for each incident.
type tickIncident struct {
	bad, good           int
	start, healthySince int64
	minTPS, maxMSPT     float64
}

const incidentChecks = 3

func (i *tickIncident) check(kind string, breached bool, r healthReport, last int64, emit func(string, string)) {
	const checks = incidentChecks
	p := r.Samples[len(r.Samples)-1]
	active := i.bad >= checks
	if !breached && !active {
		*i = tickIncident{}
		return
	}
	if i.bad == 0 {
		i.start, i.minTPS = p.Time, p.TPS
	}
	for _, sample := range r.Samples {
		if sample.Time > last && sample.Time >= i.start {
			i.minTPS = min(i.minTPS, sample.TPS)
			i.maxMSPT = max(i.maxMSPT, sample.MSPT)
		}
	}
	title := "Low TPS (<18)"
	if kind == "mspt" {
		title = "High MSPT (≥50 ms)"
	}
	elapsed := p.Time - i.start
	if breached {
		i.good = 0
		if active {
			return
		}
		i.bad++
		if i.bad < checks {
			return
		}
		title += " for "
	} else {
		if i.good == 0 {
			i.healthySince = p.Time
		}
		i.good++
		if i.good < checks {
			return
		}
		title = strings.ToUpper(kind) + " recovered after "
		elapsed = i.healthySince - i.start
		defer func() { *i = tickIncident{} }()
	}
	title += (time.Duration(elapsed) * time.Millisecond).Round(time.Second).String()
	msg := fmt.Sprintf("%s · %s UTC\nNow %.2f TPS (1 min) · %.2f MSPT\nWorst %.2f TPS · %.2f MSPT\n%d/%d players",
		title, time.UnixMilli(p.Time).UTC().Format("15:04:05"), p.TPS, p.MSPT, i.minTPS, i.maxMSPT, p.Online, r.Capacity)
	if p.Ping != nil && p.Online > 0 {
		msg += fmt.Sprintf(" · %.0f ms avg ping", *p.Ping)
	}
	if r.MaxHeap > 0 {
		msg += fmt.Sprintf(" · Heap %.1f/%.1f GiB (%.0f%%)", float64(p.Heap)/(1<<30), float64(r.MaxHeap)/(1<<30), 100*float64(p.Heap)/float64(r.MaxHeap))
	}
	msg += fmt.Sprintf(" · Uptime %s", time.Duration(r.Uptime)*time.Second)
	if p.MSPT > 50 {
		msg += fmt.Sprintf("\nTicks average %.2f ms over the 50 ms budget for 20 TPS.", p.MSPT-50)
	} else if p.MSPT == 50 {
		msg += "\nTicks are using the full 50 ms budget for 20 TPS."
	} else if p.TPS < 18 {
		msg += "\nTick time is within budget. One-minute TPS can lag behind recovery."
	}
	if s := r.Plan; s != nil {
		msg += fmt.Sprintf("\nPlan · minute ending %ds ago · %.0f peak players · %.0f entities · %.0f loaded chunks · %.2f TPS",
			(p.Time-s.Time)/1000, s.Players, s.Entities, s.Chunks, s.TPS)
		if a := s.Average; a != nil {
			msg += fmt.Sprintf("\nPrior hour avg (%d samples) · %.1f peak players · %.0f entities · %.0f loaded chunks · %.2f TPS",
				a.Samples, a.Players, a.Entities, a.Chunks, a.TPS)
		}
	}
	until := p.Time
	if !breached {
		until = i.healthySince
	}
	if profile := r.Profile; profile != nil && profile.End >= i.start && profile.Start <= until && profile.Samples >= 20 {
		msg += "\n" + profile.summary()
	}
	emit(kind, msg)
}

func (p *tickProfile) summary() string {
	label := fmt.Sprintf("%d main-thread samples", p.Samples)
	if p.Running {
		label += " so far"
	}
	var top []string
	for _, entry := range p.Top {
		if len(top) == 3 {
			break
		}
		top = append(top, fmt.Sprintf("%.40s %.1f%%", entry.Plugin, 100*float64(entry.Hits)/float64(p.Samples)))
	}
	if len(top) == 0 {
		return label + " · No plugin frames identified."
	}
	lead := p.Top[0]
	return fmt.Sprintf("%s (includes waits) · %s\nTop method in %.40s · %.70s (%d hits)", label, strings.Join(top, ", "), lead.Plugin, lead.Method, lead.MethodHits)
}

func (h *notificationHealth) observe(r healthReport, emit func(string, string)) {
	if !r.Live || len(r.Samples) == 0 {
		if !h.missing && (h.seen || len(r.Samples) > 0) {
			h.missing = true
			h.tps, h.mspt = tickIncident{}, tickIncident{}
			emit("heartbeat", "Companion heartbeat lost. Server status is unknown.")
		}
		return
	}
	p := r.Samples[len(r.Samples)-1]
	if p.Time == h.last {
		return
	}
	if h.missing {
		emit("heartbeat", "Companion heartbeat restored.")
	}
	restarted := r.Uptime < h.uptime || p.Time < h.last
	h.activity.sample(r, restarted || h.missing || p.Time-h.last > 15000, emit)
	if restarted || p.Time-h.last > 15000 {
		h.tps, h.mspt = tickIncident{}, tickIncident{}
	}
	if h.seen && !h.missing && !restarted && h.online > 0 && p.Online == 0 {
		emit("empty", "The last player left. The server is empty.")
	}
	if r.Pending && !h.pending {
		emit("restart", "Restart scheduled for when the server is empty.")
	}
	h.tps.check("tps", p.TPS < 18, r, h.last, emit)
	h.mspt.check("mspt", p.MSPT >= 50, r, h.last, emit)
	h.last, h.online, h.pending, h.seen, h.missing, h.uptime = p.Time, p.Online, r.Pending, true, false, r.Uptime
}

func (n *notifier) monitorHealth(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var health notificationHealth
	var crashes crashMonitor
	defer crashes.close()
	for {
		n.checkHealth(ctx, &health, &crashes)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (n *notifier) checkHealth(ctx context.Context, health *notificationHealth, crashes *crashMonitor) {
	var active, watchCrashes, summary, disk bool
	if err := n.store.db.QueryRowContext(ctx, `SELECT
				count(*) FILTER (WHERE events LIKE '%,heartbeat,%' OR events LIKE '%,tps,%' OR events LIKE '%,mspt,%' OR events LIKE '%,empty,%' OR events LIKE '%,restart,%' OR events LIKE '%,memory,%' OR events LIKE '%,latency,%' OR events LIKE '%,players,%' OR events LIKE '%,countdown,%') > 0,
				count(*) FILTER (WHERE events LIKE '%,crash,%' OR events LIKE '%,lifecycle,%' OR events LIKE '%,first,%' OR events LIKE '%,whitelist,%' OR events LIKE '%,exceptions,%' OR events LIKE '%,countdown,%') > 0,
				count(*) FILTER (WHERE events LIKE '%,daily,%' OR events LIKE '%,weekly,%') > 0,
				count(*) FILTER (WHERE events LIKE '%,disk,%') > 0
				FROM notification_settings WHERE scope=? AND (channel!='smtp' OR ?) AND (channel!='sms' OR ?) AND (channel!='discord_dm' OR ?)`, n.scope, n.smtp != nil, n.sms != nil, n.enabled("discord_dm")).Scan(&active, &watchCrashes, &summary, &disk); err != nil {
		return
	}
	if n.gateway != nil && n.console.logPath != "" {
		watchCrashes = true
	}
	if !watchCrashes {
		crashes.close()
		*crashes = crashMonitor{}
	}
	if !active && !summary && !disk {
		*health = notificationHealth{}
	}
	if !active && !watchCrashes && !summary && !disk {
		return
	}
	report, _ := n.console.currentHealth()
	n.periodic(ctx, &health.activity, report, summary, disk, time.Now())
	if watchCrashes {
		crashes.activity = func(kind, msg string) { n.emit(ctx, kind, rand.Text(), msg) }
		crashes.poll(n.console.logPath, report, func(msg string) { n.emit(ctx, "crash", rand.Text(), msg) })
		if n.gateway != nil {
			n.gateway.crashed.Store(crashes.incident)
		}
	}
	if active {
		health.observe(report, func(kind, msg string) { n.emit(ctx, kind, rand.Text(), msg) })
	}
}

func (n *notifier) run(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := n.flush(ctx); err != nil && ctx.Err() == nil {
				log.Print("Notification queue unavailable")
			}
		}
	}
}

// Read a short digest and close the rows before delivery. SQLite uses one
// connection, which must stay available to scans and dashboard requests.
func (n *notifier) flush(ctx context.Context) error {
	db := n.store.db
	now := time.Now().Unix()
	var owner, channel string
	err := db.QueryRowContext(ctx, "SELECT owner,channel FROM notification_queue WHERE scope=? AND (channel!='smtp' OR ?) AND (channel!='sms' OR ?) AND (channel!='discord_dm' OR ?) AND tries<3 AND due<=? ORDER BY due,rowid LIMIT 1", n.scope, n.smtp != nil, n.sms != nil, n.enabled("discord_dm"), now).Scan(&owner, &channel)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	c, _, loadErr := n.load(ctx, owner, channel)
	rows, err := db.QueryContext(ctx, "SELECT rowid,body,tries,event_id FROM notification_queue WHERE scope=? AND owner=? AND channel=? AND tries<3 AND due<=? ORDER BY rowid LIMIT 12", n.scope, owner, channel, now)
	if err != nil {
		return err
	}
	defer rows.Close()
	type item struct {
		id    int64
		tries int
	}
	var batch []item
	var text strings.Builder
	for rows.Next() {
		var i item
		var body string
		if err = rows.Scan(&i.id, &body, &i.tries, &c.eventID); err != nil {
			return err
		}
		if (strings.HasPrefix(c.eventID, "first:") || strings.HasPrefix(c.eventID, "players:") || strings.HasPrefix(c.eventID, "whitelist:")) && !matchesPlayer(c.PlayerFilter, body) {
			batch = append(batch, i)
			continue
		}
		if text.Len()+len(body) > 1700 {
			break
		}
		batch = append(batch, i)
		text.WriteString(body + "\n")
		if channel == "sms" || channel == "discord_dm" && n.gateway != nil {
			break
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil || len(batch) == 0 {
		return err
	}
	deliveryErr := loadErr
	muted := text.Len() == 0
	if !muted && loadErr == nil && channel == "discord_dm" && n.gateway != nil {
		muted, deliveryErr = n.gateway.prepareAlert(ctx, owner, &c, text.String())
	}
	if !muted && deliveryErr == nil && len(c.Events) > 0 {
		deliveryErr = n.deliver(ctx, c, text.String())
	}
	ok := deliveryErr == nil && len(c.Events) > 0
	if ctx.Err() != nil {
		return ctx.Err()
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result := "Delivered"
	if muted {
		result = "Filtered or muted"
	}
	if channel == "sms" {
		result = "Accepted by SMS gateway"
	}
	for _, i := range batch {
		tries, due := 3, int64(0)
		if !ok {
			result = "Delivery failed"
			if channel == "discord_dm" && loadErr == nil {
				result = discordDeliveryMessage(deliveryErr)
			}
			tries = i.tries + 1
			due = now + int64(60*tries)
		}
		// Only releases and install attempts need persistent deduplication.
		if tries == 3 {
			if _, err = tx.ExecContext(ctx, `DELETE FROM notification_queue WHERE id=? AND
				(event_id NOT LIKE 'available:%' AND event_id NOT LIKE 'paper:%' AND event_id NOT LIKE 'review:%' AND event_id NOT LIKE 'queue:%' AND event_id NOT LIKE 'verified:%' AND event_id NOT LIKE 'failed:%')`, i.id); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "UPDATE notification_queue SET tries=?, due=?, body=CASE WHEN ?=3 THEN '' ELSE body END WHERE rowid=? AND scope=? AND owner=? AND channel=?", tries, due, tries, i.id, n.scope, owner, channel); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE notification_settings SET last_result=? WHERE scope=? AND owner=? AND channel=?", result+" · "+time.Now().UTC().Format(time.RFC3339), n.scope, owner, channel); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	n.live.publish("settings:" + owner)
	return nil
}
