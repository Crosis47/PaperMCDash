package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func configuredHistory(t *testing.T) *assistant {
	t.Helper()
	t.Setenv("PPU_AI_TICK_RETENTION_DAYS", "")
	a := aiFixture(t).assistant
	if err := a.save(t.Context(), aiConfig{Provider: "Custom", Format: "responses", Model: "test", Endpoint: "https://example.com/v1/responses"}, false); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestHistoricalPlayerSpikeSearch(t *testing.T) {
	a := configuredHistory(t)
	ctx := t.Context()
	now := time.Now()
	start := now.Add(-3 * time.Hour).UnixMilli()
	var rec tickRecorder
	var ticks []tickReading
	var spikes []spikeTick
	players := []playerPing{{Name: "SamplePlayer"}, {Name: "OtherAccount"}}
	// Replay overlapping five-second file updates and evict live profiles.
	// There is one tick above budget every four seconds for three minutes.
	for n := int64(1); n <= 4000; n++ {
		tick := tickReading{n, start + n*50, 50}
		if n%80 == 0 && n <= 3600 {
			tick.MS = 72
			spikes = append(spikes, spikeTick{Number: n, Time: tick.Time + 1, MS: tick.MS, Traces: []spikeTrace{
				{Hits: 2, Path: spikePath{Thread: "main", Event: "wall", Plugin: "Example", Frames: []string{"secret=hidden", "Example.check"}}},
				{Hits: 1, Path: spikePath{Thread: "worker-32", Event: "wall", Frames: []string{"Worker.unrelated"}}},
			}})
		}
		ticks = append(ticks, tick)
		if n%100 != 0 {
			continue
		}
		if n == 2000 {
			rec = tickRecorder{}
		} // dashboard restart
		h := healthReport{Live: true, Players: &players, Stats: &tickStats{Ticks: ticks[max(0, len(ticks)-240):]}}
		archive := spikeArchive{Updated: tick.Time, Spikes: spikes[max(0, len(spikes)-24):]}
		if err := a.saveTickBatch(ctx, &rec, a.cfg.Revision, h, archive); err != nil {
			t.Fatal(err)
		}
	}
	// A different session, new sequence, much larger isolated stall.
	other := []playerPing{{Name: "OtherAccount"}}
	h := healthReport{Live: true, Players: &other, Stats: &tickStats{Ticks: []tickReading{{1, now.Add(-time.Minute).UnixMilli(), 987}}}}
	if err := a.saveTickBatch(ctx, &rec, a.cfg.Revision, h, spikeArchive{}); err != nil {
		t.Fatal(err)
	}
	if err := a.app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	a = a.app.assistant
	g := aiAgent{a: a, calls: []agentCall{{"id", "tick_history", `{"player":"sampleplayer","windowSeconds":180,"minGapMs":3000,"maxGapMs":5000}`}}}
	if err := g.resolve(ctx, "responses", nil, nil); err != nil {
		t.Fatal(err)
	}
	got := g.outputs[0].(map[string]any)["output"].(string)
	var result struct {
		ObservedTicks, Over50ms int
		PeakMs                  float64
		StrongestWindow         struct {
			MatchingGaps, MatchedProfiles        int
			SampledMainThreadPathsByDistinctTick map[string]int
		}
	}
	if json.Unmarshal([]byte(got), &result) != nil || result.ObservedTicks != 4000 || result.Over50ms != 45 || result.PeakMs != 72 || result.StrongestWindow.MatchingGaps != 44 || result.StrongestWindow.MatchedProfiles != 45 || result.StrongestWindow.SampledMainThreadPathsByDistinctTick["Example wall Example.check"] != 45 {
		t.Fatal(got)
	}
	for _, bad := range []string{"SamplePlayer", "OtherAccount", "Worker.unrelated", "hidden"} {
		if strings.Contains(got, bad) {
			t.Fatal("unexpected result", bad)
		}
	}
	detail := g.inspect(ctx, dashboardArgs{Section: "ticks", Query: fmt.Sprint(spikes[0].Time)})
	if !strings.Contains(detail, "Example.check") || strings.Contains(detail, "hidden") {
		t.Fatal(detail)
	}
	from := time.UnixMilli(start + 185000).UTC().Format(time.RFC3339Nano)
	data := a.searchTicks(ctx, tickSearch{Player: "SamplePlayer", Start: from}, now)
	if !strings.Contains(data, `"over50ms": 0`) {
		t.Fatal(data)
	}
	if got := a.searchTicks(ctx, tickSearch{Player: "Unknown"}, now); !strings.Contains(got, "No matching") {
		t.Fatal(got)
	}
	if got := a.searchTicks(ctx, tickSearch{}, now.Add(91*24*time.Hour)); !strings.Contains(got, "No matching") {
		t.Fatal(got)
	}
	if err := a.save(ctx, a.cfg, true); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := a.app.db.QueryRow("SELECT count(*) FROM assistant_ticks").Scan(&rows); err != nil || rows != 0 {
		t.Fatal("history retained after provider removal", rows, err)
	}
}

func TestTickSearchBreaks(t *testing.T) {
	s := tickScan{query: tickSearch{WindowSeconds: 180, MinGapMs: 3000, MaxGapMs: 5000}}
	for _, tick := range []tickReading{{1, 1000, 55}, {81, 5000, 60}, {1, 9000, 70}} {
		s.observe(tick)
	}
	if s.bestMatched != 0 || s.breaks != 2 {
		t.Fatal("bridged missing ticks or restart", s)
	}
}

func TestTickRecorderFileWithoutViewer(t *testing.T) {
	a := configuredHistory(t)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "PaperMCDash"), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	h := healthReport{Schema: 1, MaxHeap: 100, Samples: []healthPoint{{Time: now}}, Stats: &tickStats{
		Windows: []tickWindow{{5, 1, 80, 80, 80}, {10, 1, 80, 80, 80}, {60, 1, 80, 80, 80}}, Ticks: []tickReading{{Number: 42, Time: now - 100, MS: 80}},
	}}
	data, _ := json.Marshal(h)
	if err := os.WriteFile(filepath.Join(dir, "PaperMCDash", "health.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	a.app.console = &paperConsole{pluginsDir: dir}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); a.recordTickHistory(ctx) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := a.searchTicks(ctx, tickSearch{}, time.Now()); strings.Contains(got, `"over50ms": 1`) && strings.Contains(got, `"matchedProfiles": 0`) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no history from health.json")
}

func TestHistoricalIncidentFallback(t *testing.T) {
	a := configuredHistory(t)
	now := time.Now()
	stamp := now.Add(-time.Hour).UnixMilli()
	tick := spikeTick{Time: stamp, MS: 87, Number: 40, Traces: []spikeTrace{{Hits: 1, Path: spikePath{Thread: "main", Frames: []string{"Example.task"}}}}}
	evidence, _ := json.Marshal(map[string]any{"slowTickProfiles": spikeEvidence([]spikeTick{tick}, true), "unrelated": "hidden"})
	a.reports = []aiReport{{Time: now, Evidence: string(evidence)}}
	got := a.searchTicks(t.Context(), tickSearch{Player: "SamplePlayer"}, now)
	if !strings.Contains(got, fmt.Sprint(stamp)) || !strings.Contains(got, "without player attribution") {
		t.Fatal(got)
	}
	g := aiAgent{a: a}
	q := dashboardArgs{Section: "ticks", Query: fmt.Sprint(stamp)}
	if got = g.inspect(t.Context(), q); !strings.Contains(got, "87") || strings.Contains(got, "Example.task") || strings.Contains(got, "hidden") {
		t.Fatal(got)
	}
	a.cfg.InvestigationStacks = true
	if got = g.inspect(t.Context(), q); !strings.Contains(got, "Example.task") || strings.Contains(got, "hidden") {
		t.Fatal(got)
	}
}

func TestTickArchiveBounds(t *testing.T) {
	a := configuredHistory(t)
	ctx := t.Context()
	now := time.Now().Truncate(15 * time.Minute).Add(-time.Minute).UnixMilli()
	tx, err := a.app.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 1; i <= profileCapacity; i++ {
		if _, err := tx.Exec("INSERT INTO assistant_ticks(scope,kind,stamp,payload) VALUES(?,?,?,?)", a.scope, capturedProfile, now-int64(i), []byte("placeholder")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec("INSERT INTO assistant_ticks(scope,kind,stamp,payload) VALUES(?,?,?,?)", a.scope, timingBatch, a.app.tickCutoff(time.UnixMilli(now))-100, []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = a.saveTickBatch(ctx, &tickRecorder{}, a.cfg.Revision, healthReport{}, spikeArchive{Updated: now, Spikes: []spikeTick{{Number: 1, Time: now, MS: 60}}}); err != nil {
		t.Fatal(err)
	}
	if err = a.app.purgeExpiredChats(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	var oldest int64
	if err = a.app.db.QueryRow("SELECT count(*),min(stamp) FROM assistant_ticks").Scan(&count, &oldest); err != nil || count != profileCapacity || oldest != now-profileCapacity+1 {
		t.Fatal(count, oldest, err)
	}
}

func TestTickQuarterRetention(t *testing.T) {
	a := configuredHistory(t)
	ctx := t.Context()
	now := time.Now().Truncate(time.Hour)
	cutoff := now.Add(-90 * 24 * time.Hour).UnixMilli()
	var rec tickRecorder
	h := healthReport{Live: true, Stats: &tickStats{Ticks: []tickReading{{10, cutoff - 50, 90}, {11, cutoff, 50}, {12, cutoff + 50, math.Nextafter(50, 51)}}}}
	if err := a.saveTickBatch(ctx, &rec, a.cfg.Revision, h, spikeArchive{}); err != nil {
		t.Fatal(err)
	}
	tx, err := a.app.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	key, err := a.app.credentials.protector(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	add := func(stamp int64) {
		t.Helper()
		if _, err := tx.Exec("INSERT INTO assistant_ticks(scope,kind,stamp,payload) VALUES(?,?,?,?)", a.scope, capturedProfile, stamp, key.Seal(nil, nil, []byte("{}"), a.tickAAD(capturedProfile, stamp))); err != nil {
			t.Fatal(err)
		}
	}
	add(cutoff - 1)
	add(cutoff)
	for i := range 150 {
		add(cutoff + 600000 + int64(i)*1000)
	}
	for i := range profileCapacity {
		add(now.UnixMilli() - int64(i) - 1)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = a.app.purgeTickHistory(ctx, now); err != nil {
		t.Fatal(err)
	}
	var count int
	var first int64
	if err = a.app.db.QueryRow("SELECT count(*),min(stamp) FROM assistant_ticks WHERE kind=?", capturedProfile).Scan(&count, &first); err != nil || count != profileCapacity+profilesPerQuarterHour || first != cutoff {
		t.Fatal(count, first, err)
	}
	got := a.searchTicks(ctx, tickSearch{}, now)
	if !strings.Contains(got, `"observedTicks": 2`) || !strings.Contains(got, `"over50ms": 1`) {
		t.Fatal(got)
	}
	if err = a.app.purgeTickHistory(ctx, now.Add(91*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err = a.app.db.QueryRow("SELECT count(*) FROM assistant_ticks").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestTickBatchCompatibility(t *testing.T) {
	a := configuredHistory(t)
	ticks := []tickReading{{4321000, 1800000000000, 50}, {4321001, 1800000000000, math.Nextafter(50, 51)}, {4321200, 1800000010000, 1.25}}
	legacy := binary.LittleEndian.AppendUint32(nil, math.MaxUint32)
	for _, tick := range ticks {
		legacy = binary.LittleEndian.AppendUint64(legacy, uint64(tick.Number))
		legacy = binary.LittleEndian.AppendUint64(legacy, uint64(tick.Time))
		legacy = binary.LittleEndian.AppendUint64(legacy, math.Float64bits(tick.MS))
	}
	for _, data := range [][]byte{legacy, a.packTicks(healthReport{}, ticks)} {
		i := 0
		err := unpackTicks(data, nil, func(tick tickReading) {
			if tick != ticks[i] {
				t.Fatal(tick)
			}
			i++
		})
		if err != nil || i != len(ticks) {
			t.Fatal(err, i)
		}
		if unpackTicks(data[:len(data)-1], nil, func(tickReading) {}) == nil {
			t.Fatal("accepted truncated history")
		}
	}
}

func TestTickRetentionSetting(t *testing.T) {
	for _, test := range []struct {
		env  string
		days int
	}{{"", 90}, {"1", 1}, {"30", 30}, {"365", 365}, {"0", 0}, {"366", 0}, {"1.5", 0}} {
		t.Run("days-"+test.env, func(t *testing.T) {
			t.Setenv("PPU_AI_ENABLED", "false")
			t.Setenv("PPU_MCP_TOKEN", "")
			t.Setenv("PPU_AI_TICK_RETENTION_DAYS", test.env)
			app := &dashboard{}
			err := app.setupAssistants("")
			if test.days == 0 {
				if err == nil {
					t.Fatal("accepted invalid retention")
				}
				return
			}
			now := time.Now()
			if err != nil || app.tickDays() != test.days || app.tickCutoff(now) != now.Add(-time.Duration(test.days)*24*time.Hour).UnixMilli() {
				t.Fatal(app.tickDays(), err)
			}
		})
	}
}

func TestTickRetentionChanges(t *testing.T) {
	a := configuredHistory(t)
	now := time.Now()
	stamp := now.Add(-60 * 24 * time.Hour).UnixMilli()
	h := healthReport{Live: true, Stats: &tickStats{Ticks: []tickReading{{21, stamp, 55}}}}
	ctx := t.Context()
	if err := a.saveTickBatch(ctx, &tickRecorder{}, a.cfg.Revision, h, spikeArchive{}); err != nil {
		t.Fatal(err)
	}
	seen := func() bool { return strings.Contains(a.searchTicks(ctx, tickSearch{}, now), `"observedTicks": 1`) }
	if !seen() {
		t.Fatal("sample missing under default policy")
	}
	a.app.tickHistoryDays = 30
	if seen() {
		t.Fatal("shortened window exposed expired sample before cleanup")
	}
	if err := a.app.purgeTickHistory(ctx, now); err != nil {
		t.Fatal(err)
	}
	a.app.tickHistoryDays = 365
	if seen() {
		t.Fatal("purged sample recovered after lengthening retention")
	}
}
