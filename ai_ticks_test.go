package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAIIndividualTickEvidence(t *testing.T) {
	app := aiFixture(t)
	now := time.Now().UnixMilli()
	h := healthReport{
		Schema: 1, Live: true, Minecraft: "26.3", MaxHeap: 1000,
		Samples: []healthPoint{
			{Time: now - 1000, MSPT: 20, TPS: 20, Heap: 950, GC: &gcTotals{Collections: 3, ElapsedMS: 10}},
			{Time: now, MSPT: 21.8, TPS: 20, Heap: 210, GC: &gcTotals{Collections: 4, ElapsedMS: 34}},
		},
		Stats: &tickStats{
			Windows:     []tickWindow{{5, 100, 21.8, 20, 200}, {10, 100, 21.8, 20, 200}, {60, 100, 21.8, 20, 200}},
			Consistency: &tickConsistency{P95: 20, P99: 20, OverBudget: 1, LongestRun: 1},
			Intervals:   []tickInterval{{Start: now / 10000 * 10000, Count: 100, OverBudget: 1, MaxMS: 200, PeakEnd: now}},
			Ticks:       []tickReading{{99, now - 200, 20}, {100, now, 200}},
			JavaMajor:   21, InitialHeap: 500, Processors: 8,
		},
		Profile: &tickProfile{Start: now - 1000, End: now, Samples: 8, Top: []profileEntry{{Plugin: "HiddenPlugin", Method: "HiddenMethod", Hits: 3, MethodHits: 2}}},
	}
	raw, _ := json.Marshal(h)
	parsed, err := parseHealth(raw)
	if err != nil || parsed.Stats == nil || len(parsed.Stats.Intervals) != 1 {
		t.Fatal("valid companion timing discarded", err)
	}
	app.console = &paperConsole{}
	app.console.feed.direct = parsed
	app.console.feed.received = time.Now()
	for _, result := range []any{app.aiHealth(), app.aiTrend()} {
		data, _ := json.Marshal(result)
		for _, want := range []string{`"max":200`, `"maxMs":200`, `"overBudget":1`, `"p99":20`, `"javaMajor":21`, `"maxHeapBytes":1000`, "rolling average"} {
			if !strings.Contains(string(data), want) {
				t.Fatalf("missing %s in %s", want, data)
			}
		}
		if strings.Contains(string(data), "Hidden") {
			t.Fatal("unexpected plugin profile disclosure")
		}
	}
	preview := func(profile bool) string {
		t.Helper()
		msgs, err := app.assistant.prepare(aiQuestion{Health: true, Trend: true, Profile: profile, Messages: []aiMessage{{Role: "user", Content: "Why did ticks spike?"}}}, &aiPreview{})
		if err != nil {
			t.Fatal(err)
		}
		return msgs[0].Content
	}
	body := preview(false)
	if strings.Count(body, `"tickDiagnostics"`) != 1 || !strings.Contains(body, `"maxMSPT": 21.8`) || !strings.Contains(body, `"maxMs": 200`) || !strings.Contains(body, `"elapsedMs": 24`) || strings.Contains(body, "Hidden") {
		t.Fatal(body)
	}
	if !strings.Contains(preview(true), "HiddenMethod") {
		t.Fatal("selected profile missing")
	}
	h.Stats.Intervals[0].OverBudget = 0
	raw, _ = json.Marshal(h)
	parsed, err = parseHealth(raw)
	if err != nil || parsed.Stats == nil || parsed.Stats.Intervals != nil {
		t.Fatal("inconsistent optional intervals must be dropped independently")
	}
}

func TestAutomaticProfileConsent(t *testing.T) {
	app := aiFixture(t)
	app.console = &paperConsole{}
	cfg := aiConfig{Model: "test", Format: "responses", Endpoint: "https://example.org/v1/responses", Monitor: true}
	if (aiConfig{InvestigationProfile: true}).monitoring() {
		t.Fatal("profile sharing enabled automatic checks")
	}
	check := func(age time.Duration, want bool) {
		t.Helper()
		now := time.Now()
		end := now.Add(-age).UnixMilli()
		app.console.feed.direct = healthReport{
			Live: true, Samples: []healthPoint{{Time: now.UnixMilli(), TPS: 17}},
			Profile: &tickProfile{Start: end - 8000, End: end, Samples: 50, Top: []profileEntry{
				{Plugin: "DemoPlugin", Method: "Tasks.run", Hits: 7, MethodHits: 3},
				{Plugin: "Other", Method: "Secret.value", Hits: 3, MethodHits: 2},
			}},
		}
		app.console.feed.received = now
		d := aiDetectors{ticks: aiIncident{last: now.UnixMilli() - 5000, bad: 2}}
		reason, ev := d.detect(app, cfg, now)
		data, _ := json.Marshal(ev)
		raw := string(data)
		if reason != performanceIncident || strings.Contains(raw, "mainThreadProfile") != want ||
			strings.Contains(raw, "DemoPlugin") != want || strings.Contains(raw, "Tasks.run") != want ||
			strings.Contains(raw, "Secret.value") || strings.Contains(raw, "ExamplePlugin") {
			t.Fatalf("unexpected evidence: %s", raw)
		}
	}
	check(time.Second, false)
	cfg.InvestigationProfile = true
	if err := app.assistant.save(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	cfg = app.assistant.cfg
	check(time.Second, true)
	check(61*time.Second, false)
	cfg.InvestigationProfile = false
	check(time.Second, false)
}

func TestAITrendMissingCounters(t *testing.T) {
	h := healthReport{Live: true, Samples: []healthPoint{
		{Time: 1000, GC: &gcTotals{Collections: 4, ElapsedMS: 5}},
		{Time: 2000, GC: &gcTotals{Collections: 1, ElapsedMS: 1}},
		{Time: 9000, GC: &gcTotals{Collections: 6, ElapsedMS: 10}},
		{Time: 10000},
	}}
	raw, _ := json.Marshal(healthTrend(h))
	if strings.Contains(string(raw), "gcDelta") || !strings.Contains(string(raw), `"available":false`) {
		t.Fatal(string(raw))
	}
}
