package main

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Exercise the real threshold with a private detector and a relative clock.
// The same fixed samples are used for preview and dispatch, with no client-supplied evidence.
func simulatedLag(cfg aiConfig) (aiReport, string, bool) {
	var detector aiIncident
	h := healthReport{Live: true, Uptime: 3600, MaxHeap: 8 << 30}
	triggered := false
	for i, point := range []healthPoint{
		{TPS: 16.8, MSPT: 64, Heap: 3 << 30, Online: 8},
		{TPS: 16.2, MSPT: 72, Heap: 3 << 30, Online: 8},
		{TPS: 15.6, MSPT: 78, Heap: 3 << 30, Online: 8},
	} {
		point.Time = int64(i+1) * 5000
		h.Samples = append(h.Samples, point)
		triggered = detector.observe(h)
	}
	if !triggered {
		return aiReport{}, "", false
	}
	evidence := map[string]any{
		"simulation": true, "timeUnit": "milliseconds from start of simulation",
		"maxHeapBytes": h.MaxHeap, "samples": h.Samples,
		"definitions": "TPS is the one-minute average. MSPT is the rolling average, not a single tick.",
	}
	evidence["slowTickProfiles"] = spikeEvidence([]spikeTick{{Number: 300, Time: 15000, MS: 78, JFR: true, Traces: []spikeTrace{
		{Path: spikePath{Thread: "main", State: "TIMED_WAITING", Event: "wall", Plugin: "DemoScheduler", Frames: []string{"Server.tick", "DemoScheduler.save", "Thread.sleep"}}, Hits: 6, Offset: 9, Last: 59},
		{Path: spikePath{Thread: "main", State: "event", Event: "ThreadSleep", Plugin: "DemoScheduler", Frames: []string{"Server.tick", "DemoScheduler.save", "Thread.sleep"}}, Hits: 1, Offset: 4, Last: 67, Overlap: 63},
	}}}, true)
	cfg.InvestigationKnowledge = false
	cfg.InvestigationRecall = false
	report, prompt := prepareInvestigation(cfg, time.Time{}, performanceIncident, evidence, nil)
	return report, "Simulation only. All measurements are synthetic. Label the result as a test and do not make claims about a real server.\n" + prompt, true
}

// Simulations use interactive capacity and stream only to the requesting admin.
// They never reserve the monitor budget, publish notifications or store reports.
func (a *assistant) simulateIncident(w http.ResponseWriter, r *http.Request, cfg aiConfig, generation context.Context, revision string) {
	w.Header().Set("Cache-Control", "no-store")
	if cfg.Revision == "" {
		writeError(w, 409, "Set up an AI provider in Monitoring settings before simulating an incident.")
		return
	}
	cfg.SuggestKnowledge = false
	report, prompt, ok := simulatedLag(cfg)
	if !ok {
		writeError(w, 500, "The performance detector did not trigger. No request was sent.")
		return
	}
	if r.Method == "GET" {
		endpoint, err := url.Parse(cfg.Endpoint)
		if err != nil || endpoint.Host == "" {
			writeError(w, 409, "Check your saved provider endpoint before running the simulation.")
			return
		}
		writeJSON(w, 200, map[string]any{"revision": cfg.Revision, "provider": cfg.Provider, "host": endpoint.Host, "model": report.Model, "effort": report.Effort, "prompt": prompt, "performanceEnabled": cfg.Monitor})
		return
	}
	if revision != cfg.Revision {
		writeError(w, 409, "Settings changed. Reopen the simulation to review the new provider.")
		return
	}
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	default:
		writeError(w, 429, "The assistant is busy. Try again shortly.")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(generation, cancel)()
	cfg.Model = report.Model
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Accel-Buffering", "no")
	send, stop := aiStreamWriter(ctx, w, cancel)
	defer stop()
	send(aiProgress{})
	var latest aiProgress
	answer, err := cfg.askProgress(ctx, []aiMessage{{"user", prompt}}, report.Effort, nil, func(p aiProgress) { latest = p; send(p) })
	if ctx.Err() != nil {
		send(map[string]string{"error": "Simulation canceled."})
		return
	}
	if err != nil {
		send(map[string]string{"error": err.Error()})
		return
	}
	latest.Answer = answer
	send(struct {
		aiProgress
		Done bool `json:"done"`
	}{latest, true})
}
