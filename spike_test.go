package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHybridSpikeEvidence(t *testing.T) {
	early := spikeTrace{Hits: 1, Offset: 6, Last: 6, Path: spikePath{Thread: "main", Event: "wall", LockInfoUnavailable: true}}
	for i := 0; i < 48; i++ {
		early.Path.Frames = append(early.Path.Frames, strings.Repeat("x", 120))
	}
	blocked := spikeTrace{Hits: 4, Offset: 32, Last: 62, Path: spikePath{Thread: "main", Event: "wall", Owner: 42, Frames: []string{"Plugin.lock"}}}
	ticks := []spikeTick{{Number: 1, MS: 72, Traces: []spikeTrace{early, blocked}}}
	got := spikeEvidence(ticks, true)["ticks"].([]spikeTick)[0].Traces
	if len(got) != 2 || !got[0].Path.LockInfoUnavailable || got[1].Path.Owner != 42 {
		t.Fatalf("lost mixed sampling evidence: %+v", got)
	}
}

func TestSpikeCaptureAndSharing(t *testing.T) {
	app := aiFixture(t)
	dir := t.TempDir()
	app.console = &paperConsole{pluginsDir: dir}
	if err := os.Mkdir(filepath.Join(dir, "PaperMCDash"), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	trace := spikeTrace{Hits: 12, Path: spikePath{Thread: "main", State: "BLOCKED", Event: "wall", Owner: 42, Plugin: "SlowPlugin", Frames: []string{"Server.tick", "SlowPlugin.lock", "secret=value"}}}
	tick := spikeTick{Number: 8, MS: 250, Time: now.Add(-5 * time.Second).UnixMilli(), Traces: []spikeTrace{trace}}
	tick.Spark = &sparkSnapshot{Observed: now.UnixMilli(), Background: &sparkWindow{
		Start: tick.Time - 10000, End: now.UnixMilli(), Engine: "JavaSampler",
		Methods: []sparkMethod{{Method: "SparkOnly.hotPath", Percent: 20}, {Method: "token=unsafe", Percent: 2}},
	}}
	data := spikeArchive{Updated: now.UnixMilli(), Spikes: []spikeTick{tick}}
	write := func() {
		raw, _ := json.Marshal(data)
		if err := os.WriteFile(filepath.Join(dir, "PaperMCDash", "spikes.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	d := aiDetectors{}
	if reason, _ := d.detect(app, aiConfig{InvestigationStacks: true}, now); reason != "" {
		t.Fatal("sharing enabled a trigger")
	}
	cfg := aiConfig{SpikeMonitor: true}
	reason, ev := d.detect(app, cfg, now)
	raw, _ := json.Marshal(ev)
	if reason != spikeIncident || strings.Contains(string(raw), "SlowPlugin") || strings.Contains(string(raw), "SparkOnly") || !strings.Contains(string(raw), "slowTickProfiles") {
		t.Fatal(reason, string(raw))
	}
	if reason, _ := d.detect(app, cfg, now); reason != "" {
		t.Fatal("old spike fired twice")
	}
	cfg.InvestigationStacks = true
	d = aiDetectors{}
	reason, ev = d.detect(app, cfg, now)
	raw, _ = json.Marshal(ev)
	if reason != spikeIncident || !strings.Contains(string(raw), "SlowPlugin.lock") || !strings.Contains(string(raw), "SparkOnly.hotPath") || strings.Contains(string(raw), "token=unsafe") || strings.Contains(string(raw), "secret=value") {
		t.Fatal(reason, string(raw))
	}
	q := aiQuestion{Messages: []aiMessage{{"user", "lag?"}}, SpikeTime: tick.Time}
	preview := &aiTurnInfo{}
	msgs, err := app.assistant.prepare(httptest.NewRequest("POST", "/api/ai/ask", nil), q, preview)
	if err != nil || !strings.Contains(msgs[0].Content, "SlowPlugin.lock") || !strings.Contains(msgs[0].Content, "SparkOnly.hotPath") || strings.Contains(msgs[0].Content, "secret=value") {
		t.Fatal(err, msgs)
	}
	q.Messages[0].Content = "lag?"
	q.SpikeTime++
	msgs, err = app.assistant.prepare(httptest.NewRequest("POST", "/api/ai/ask", nil), q, preview)
	if err != nil || len(preview.Notices) != 1 || strings.Contains(msgs[0].Content, "slowTickProfiles") || !strings.Contains(msgs[0].Content, "selectedTick") {
		t.Fatal("substituted a different tick")
	}
	if _, err := app.console.spikeArchive(now.Add(time.Minute)); err == nil {
		t.Fatal("stale recorder")
	}
	req := httptest.NewRequest("GET", "/api/health/spikes", nil)
	req.RemoteAddr = "192.0.2.3:1234"
	w := httptest.NewRecorder()
	app.spikeHandler(false)(w, req)
	if w.Code != 403 {
		t.Fatalf("unauthenticated request %d", w.Code)
	}
	w = httptest.NewRecorder()
	app.spikeHandler(true)(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "SlowPlugin.lock") {
		t.Fatal(w.Body.String())
	}
	data.Spikes[0].Spark.Background.End = tick.Time - 1
	write()
	archive, err := app.console.spikeArchive(now)
	if err != nil || archive.Spikes[0].Spark.Background != nil || len(archive.Spikes[0].Traces) != 1 {
		t.Fatal("non-overlapping Spark profile was retained or lost tick")
	}
	data.Spikes[0].Traces[0].Path.Frames = make([]string, 49)
	write()
	if _, err := app.console.spikeArchive(now); err == nil {
		t.Fatal("unbounded path")
	}
}

func TestSpikeThresholds(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		values []float64
		want   bool
	}{
		{[]float64{149}, false}, {[]float64{150}, true}, {[]float64{75, 75, 74}, false}, {[]float64{75, 75, 75}, true},
	} {
		var a spikeArchive
		for i, v := range tc.values {
			a.Spikes = append(a.Spikes, spikeTick{Time: now.UnixMilli() - 5000 + int64(i), MS: v})
		}
		var d aiDetectors
		if got, _ := d.spikeCheck(a, now); got != tc.want {
			t.Fatal(tc.values)
		}
		d = aiDetectors{}
		if got, _ := d.spikeCheck(a, now.Add(30*time.Second)); got {
			t.Fatal("old trigger")
		}
	}
}
