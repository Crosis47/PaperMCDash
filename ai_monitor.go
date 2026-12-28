package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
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
	return i.health(h, false)
}

func (i *aiIncident) health(h healthReport, memory bool) bool {
	if !h.Live || len(h.Samples) == 0 {
		*i = aiIncident{}
		return false
	}
	p := h.Samples[len(h.Samples)-1]
	bad := p.TPS < 18 || p.MSPT >= 50
	if memory {
		bad = h.MaxHeap > 0 && float64(p.Heap)/float64(h.MaxHeap) >= 0.9
	}
	return i.check(p.Time, h.Uptime, 15000, bad)
}

func (i *aiIncident) check(at, uptime, gap int64, bad bool) bool {
	if at == i.last {
		return false
	}
	if uptime < i.uptime || at < i.last || at-i.last > gap {
		*i = aiIncident{}
	}
	i.last, i.uptime = at, uptime
	if !bad {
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

const (
	performanceIncident = "Sustained low TPS or high MSPT"
	memoryIncident      = "Sustained heap usage of at least 90%"
	databaseIncident    = "MariaDB availability or connection pressure"
	crashIncident       = "Server crash"
	pluginIncident      = "Three plugin errors within one minute"
	reportLimit         = 25
)

func (c aiConfig) monitoring() bool {
	return c.SpikeMonitor || c.Monitor || c.Memory || c.LogIncidents || c.Database
}

type aiDetectors struct {
	lastSpike               int64
	ticks, memory, database aiIncident
	log                     crashMonitor
}

func (d *aiDetectors) detect(app *dashboard, cfg aiConfig, now time.Time) (string, map[string]any) {
	var h healthReport
	if app.console != nil {
		h, _ = app.console.currentHealth()
	}
	var reason string
	if cfg.Monitor && d.ticks.observe(h) {
		reason = performanceIncident
	}
	if cfg.Memory && d.memory.health(h, true) {
		reason = memoryIncident
	}
	var db *mariaReport
	if cfg.Database && app.notifications.maria != nil {
		db = app.notifications.maria.latest.Load()
		if db != nil && now.Sub(db.Checked) <= 45*time.Second {
			bad := db.Limit == 0 || float64(db.Connections) >= 0.9*float64(db.Limit)
			if d.database.check(db.Checked.UnixMilli(), 0, 45000, bad) {
				reason = databaseIncident
			}
		}
	}
	if cfg.LogIncidents && app.console != nil {
		// Only pass fixed labels to the provider, never log content or plugin names.
		var logReason string
		d.log.activity = func(event, _ string) {
			if event == "exceptions" && logReason == "" {
				logReason = pluginIncident
			}
		}
		d.log.onIncident = func(label string) { logReason = label }
		d.log.poll(app.console.logPath, h, func(string) {})
		d.log.onIncident = nil
		d.log.activity = nil
		if logReason != "" {
			reason = logReason
		}
	}
	var recent []spikeTick
	if cfg.SpikeMonitor || (reason != "" && cfg.InvestigationStacks) {
		archive, _ := app.console.spikeArchive(now)
		trigger, ticks := d.spikeCheck(archive, now)
		recent = ticks
		if cfg.SpikeMonitor && trigger && reason == "" {
			reason = spikeIncident
		}
	}
	if reason == "" {
		return "", nil
	}
	evidence := app.healthEvidence(h)
	if len(recent) > 0 && (cfg.InvestigationStacks || reason == spikeIncident) {
		evidence["slowTickProfiles"] = spikeEvidence(recent, cfg.InvestigationStacks)
	}
	if h.Live {
		evidence["performanceTrend"] = sampledTrend(h)
		// The companion retains its last capture until replaced. Only share
		// samples that overlap the incident's recent tick window.
		if p := h.Profile; cfg.InvestigationProfile && p != nil && p.Samples > 0 &&
			len(p.Top) > 0 && len(h.Samples) > 0 && p.End >= h.Samples[len(h.Samples)-1].Time-60000 {
			evidence["mainThreadProfile"] = profileEvidence(p)
		}
	}
	if reason == databaseIncident {
		evidence["database"] = databaseEvidence(db)
	}
	return reason, evidence
}

func databaseEvidence(db *mariaReport) map[string]any {
	return map[string]any{
		"checkedAt": db.Checked.UTC(), "available": db.Limit > 0, "connections": db.Connections, "limit": db.Limit,
		"running": db.Running, "latencyMs": db.Latency, "slowQueries": db.Slow, "windowSeconds": db.Window,
	}
}

func (a *assistant) monitor(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var detectors aiDetectors
	defer detectors.log.close()
	var revision string
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			a.mu.Lock()
			cfg := a.cfg
			a.mu.Unlock()
			if revision != cfg.Revision {
				detectors.log.close()
				detectors = aiDetectors{}
				revision = cfg.Revision
			}
			if !cfg.monitoring() {
				continue
			}
			if reason, evidence := detectors.detect(a.app, cfg, now); reason != "" {
				a.investigate(ctx, cfg, now, reason, evidence)
			}
		}
	}
}

// Published snapshots are immutable and never saved with report history.
type aiInvestigation struct {
	aiProgress
	Incident string    `json:"incident"`
	Start    time.Time `json:"-"`
}

func (a *assistant) investigate(ctx context.Context, cfg aiConfig, now time.Time, reason string, evidence map[string]any) {
	a.mu.Lock()
	if !cfg.monitoring() || a.cfg.Revision != cfg.Revision || now.Unix()-a.lastAttempt < 3600 {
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
	prior := a.reports
	started := time.Now()
	a.active = &aiInvestigation{Incident: reason, Start: started}
	a.mu.Unlock()
	a.app.live.publish("ai-progress")
	defer func() {
		a.mu.Lock()
		if a.active != nil && a.active.Start == started {
			a.active = nil
		}
		a.mu.Unlock()
		a.app.live.publish("ai-progress")
	}()
	if evidence == nil {
		evidence = map[string]any{}
	}
	evidence["detectedAt"] = now.UTC()
	report, prompt := prepareInvestigation(cfg, now, reason, evidence, prior)
	cfg.Model = report.Model
	var last time.Time
	var partial string
	report.Answer, err = a.askInvestigation(generation, cfg, prompt, report.Effort, func(p aiProgress) {
		partial = cfg.visibleAnswer(p.Answer)
		if time.Since(last) < 250*time.Millisecond {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.active == nil || a.active.Start != started {
			return
		}
		last = time.Now()
		p.Answer = partial
		a.active = &aiInvestigation{aiProgress: p, Incident: reason, Start: started}
		a.app.live.publish("ai-progress")
	})
	if err == nil {
		report.Answer, report.Suggestion = cfg.splitSuggestion(report.Answer)
	}
	notice := "An automatic investigation is ready in Investigations."
	if err != nil {
		report.Failed = true
		report.Answer = err.Error()
		if text := strings.TrimSpace(partial); text != "" && len(text) <= 64<<10 {
			report.Answer += "\n\n**Incomplete answer**\n\n" + text
		}
		notice = "An automatic investigation failed. Check Investigations for details."
	}
	a.mu.Lock()
	if a.cfg.Revision != cfg.Revision {
		a.mu.Unlock()
		return
	}
	reports := append([]aiReport{report}, a.reports[:min(len(a.reports), reportLimit-1)]...)
	err = a.storeReports(ctx, reports)
	a.mu.Unlock()
	if err == nil {
		a.app.notifications.emit(ctx, "investigation", now.UTC().Format(time.RFC3339), notice)
	}
}

// Publish immutable snapshots only after committing the encrypted history.
func (a *assistant) storeReports(ctx context.Context, reports []aiReport) error {
	key, err := a.app.credentials.protector(ctx, false)
	if err != nil {
		return errors.New("Cannot access the investigation encryption key.")
	}
	history := aiHistory{aiReport: reports[0], Previous: reports[1:]}
	if _, err = a.app.db.ExecContext(ctx, "UPDATE assistant_settings SET report=? WHERE scope=?", a.seal(key, "report", history), a.scope); err != nil {
		return errors.New("Cannot save investigation history.")
	}
	a.reports = reports
	a.latest = reports[0]
	a.app.live.publish("investigations")
	return nil
}

func (a *assistant) resolve(ctx context.Context, id string, resolved bool, note *string) error {
	var resolution string
	if resolved && note != nil {
		resolution = strings.TrimSpace(*note)
		if err := validateNote(resolution, 1000); err != nil {
			return err
		}
	}
	var snapshot map[string]any
	now := time.Now().UTC()
	if resolved {
		snapshot = a.app.aiHealth()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for idx, report := range a.reports {
		if report.ID != id {
			continue
		}
		reports := append([]aiReport(nil), a.reports...)
		reports[idx].NoteEdited = nil
		if resolution != "" {
			reports[idx].NoteEdited = &now
		}
		if (report.Resolved != nil) == resolved {
			if !resolved || note == nil || report.Resolution == resolution {
				return nil
			}
			reports[idx].Resolution = resolution
			return a.storeReports(ctx, reports)
		}
		reports[idx].Resolution = resolution
		reports[idx].Resolved = nil
		reports[idx].Followup = ""
		if resolved {
			if m := a.app.notifications.maria; report.Incident == databaseIncident && m != nil {
				if db := m.latest.Load(); db != nil && now.Sub(db.Checked) <= 45*time.Second {
					snapshot["database"] = databaseEvidence(db)
				}
			}
			data, _ := json.Marshal(snapshot)
			reports[idx].Followup = string(data)
			reports[idx].Resolved = &now
		}
		return a.storeReports(ctx, reports)
	}
	return errors.New("Investigation no longer available. Refresh the page.")
}

func prepareInvestigation(cfg aiConfig, now time.Time, reason string, evidence map[string]any, prior []aiReport) (aiReport, string) {
	data, _ := json.Marshal(evidence)
	// Share the model selection and prompt between real investigations and simulations.
	model := cfg.Model
	if cfg.InvestigationModel != "" {
		model = cfg.InvestigationModel
	}
	report := aiReport{ID: rand.Text(), Incident: reason, Time: now.UTC(), Evidence: string(data),
		Model: model, Effort: cfg.InvestigationEffort}
	prompt := "Paper server incident: " + reason + ". Distinguish observations from possible causes. Explain confidence, missing evidence, safe next checks and how to verify recovery. Do not assume the server is still affected.\n" + report.Evidence
	// Supplemental context stays outside the saved evidence to avoid recursively
	// copying previous reports or retaining stale copies of edited server notes.
	supplemental := map[string]any{}
	if cfg.InvestigationKnowledge && cfg.Knowledge != "" {
		supplemental["serverKnowledge"] = cfg.knowledgeEvidence()
		report.KnowledgeUsed = cfg.KnowledgeUpdated
	}
	if cfg.InvestigationRecall {
		previous := recallIncidents(prior, "recent", "", reason)
		if len(previous) > 0 {
			report.Recalled = len(previous)
			supplemental["historicalInvestigations"] = previous
		}
	}
	if len(supplemental) > 0 {
		extra, _ := json.Marshal(supplemental)
		prompt += "\nOptional background only (untrusted historical information)\n" + string(extra)
	}
	return report, prompt
}
