package main

import (
	"context"
	"encoding/json"
	"time"
)

// Count fresh observations independently of notification subscriptions. Only one
// investigation can start per incident, even when TPS and MSPT breach together.
type aiIncident struct {
	last, uptime int64
	bad, good    int
	active       bool
}

func (i *aiIncident) observe(h healthReport) bool {
	if !h.Live || len(h.Samples) == 0 {
		*i = aiIncident{}
		return false
	}
	p := h.Samples[len(h.Samples)-1]
	if p.Time == i.last {
		return false
	}
	if h.Uptime < i.uptime || p.Time < i.last || p.Time-i.last > 15000 {
		*i = aiIncident{}
	}
	i.last, i.uptime = p.Time, h.Uptime
	if p.TPS >= 18 && p.MSPT < 50 {
		i.bad = 0
		i.good++
		if i.good >= incidentChecks {
			i.active = false
		}
		return false
	}
	i.good = 0
	i.bad++
	if i.active || i.bad < incidentChecks {
		return false
	}
	i.active = true
	return true
}

func (a *assistant) monitor(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var incident aiIncident
	var revision string
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			a.mu.Lock()
			cfg := a.cfg
			a.mu.Unlock()
			if !cfg.Monitor {
				continue
			}
			if revision != cfg.Revision {
				incident = aiIncident{}
				revision = cfg.Revision
			}
			h, _ := a.app.console.currentHealth()
			if incident.observe(h) {
				a.investigate(ctx, cfg, now, a.app.healthEvidence(h))
			}
		}
	}
}

func (a *assistant) investigate(ctx context.Context, cfg aiConfig, now time.Time, evidence map[string]any) {
	a.mu.Lock()
	if !cfg.Monitor || a.cfg.Revision != cfg.Revision || now.Unix()-a.lastAttempt < 3600 {
		a.mu.Unlock()
		return
	}
	// Reserve the budget before dispatch. Failed calls and restarts count.
	_, err := a.app.db.ExecContext(ctx, "UPDATE assistant_settings SET last_attempt=? WHERE scope=?", now.Unix(), a.scope)
	if err != nil {
		a.mu.Unlock()
		return
	}
	a.lastAttempt = now.Unix()
	generation := a.generation
	a.mu.Unlock()
	data, _ := json.Marshal(evidence)
	report := aiReport{Time: now.UTC(), Evidence: string(data)}
	report.Answer, err = cfg.ask(generation, []aiMessage{{"user", "TPS fell below 18 or MSPT reached 50 for three consecutive checks. Diagnose the performance incident. Give likely causes, limits of the evidence, and next checks.\n" + report.Evidence}})
	notice := "An automatic performance investigation is ready in Ask AI."
	if err != nil {
		report.Answer = err.Error()
		notice = "An automatic investigation failed. Check Ask AI for details."
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.Revision != cfg.Revision {
		return
	}
	key, err := a.app.credentials.protector(ctx, false)
	if err != nil {
		return
	}
	if _, err = a.app.db.ExecContext(ctx, "UPDATE assistant_settings SET report=? WHERE scope=?", a.seal(key, "report", report), a.scope); err != nil {
		return
	}
	a.latest = report
	a.app.live.publish("investigations")
	a.app.notifications.emit(ctx, "investigation", now.UTC().Format(time.RFC3339), notice)
}
