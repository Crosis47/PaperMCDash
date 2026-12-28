package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

type tickSearch struct {
	Player, Start, End                string
	WindowSeconds, MinGapMs, MaxGapMs int64
}

func (a *assistant) historyProfile(ctx context.Context, stamp int64) (spikeTick, bool) {
	var s spikeTick
	if stamp < a.app.tickCutoff(time.Now()) {
		return s, false
	}
	key, err := a.app.credentials.protector(ctx, false)
	if err != nil {
		return s, false
	}
	err = a.walkTicks(ctx, key, capturedProfile, stamp, stamp, func(b []byte) error { return json.Unmarshal(b, &s) })
	return s, err == nil && s.Time == stamp
}

// Investigation snapshots may predate continuous history. Keep these
// isolated observations separate from measured runs and roster matches.
func (a *assistant) investigationTicks() []spikeTick {
	a.mu.Lock()
	reports, share := a.reports, a.cfg.InvestigationStacks
	a.mu.Unlock()
	var ticks []spikeTick
	seen := map[int64]bool{}
	for _, r := range reports {
		var saved struct {
			SlowTickProfiles struct {
				PathsEnabled bool
				Ticks        []spikeTick
			}
		}
		if json.Unmarshal([]byte(r.Evidence), &saved) != nil {
			continue
		}
		for _, t := range saved.SlowTickProfiles.Ticks {
			if t.Time <= 0 || t.MS <= 50 || seen[t.Time] {
				continue
			}
			seen[t.Time] = true
			if !share || !saved.SlowTickProfiles.PathsEnabled {
				t.Traces = nil
				t.Spark = nil
			}
			ticks = append(ticks, t)
		}
	}
	return ticks
}

func (a *assistant) isolatedTicks(from, to int64) string {
	var index []string
	for _, t := range a.investigationTicks() {
		if t.Time >= from && t.Time <= to {
			index = append(index, fmt.Sprintf("%s profileEndMs=%d %.2fms", time.UnixMilli(t.Time).UTC().Format(time.RFC3339), t.Time, t.MS))
		}
	}
	if len(index) == 0 {
		return ""
	}
	return "\nIsolated captures from saved investigations in this time range, without player attribution. These cannot establish cadence. Use inspect_dashboard ticks with the exact profileEndMs.\n" + strings.Join(index, "\n")
}

// A gap counts only between adjacent over-budget ticks with uninterrupted
// observed tick numbers. Never infer cadence across a restart or missing batch.
type tickScan struct {
	query                            tickSearch
	first, last                      tickReading
	count, slow, breaks              int
	peak                             float64
	recent                           []int64
	matched, bestMatched, bestCount  int
	segmentStart, bestStart, bestEnd int64
	segments                         []string
	segmentSlow                      int
}

func (s *tickScan) matches(gap int64) bool {
	return gap >= s.query.MinGapMs && (s.query.MaxGapMs == 0 || gap <= s.query.MaxGapMs)
}

func (s *tickScan) finishSegment() {
	if s.last.Time == 0 {
		return
	}
	if len(s.segments) == 12 {
		s.segments = s.segments[1:]
	}
	s.segments = append(s.segments, fmt.Sprintf("%s to %s, %d over budget", time.UnixMilli(s.segmentStart).UTC().Format(time.RFC3339Nano), time.UnixMilli(s.last.Time).UTC().Format(time.RFC3339Nano), s.segmentSlow))
	s.segmentSlow = 0
}

func (s *tickScan) observe(t tickReading) {
	if s.count == 0 || t.Number != s.last.Number+1 || t.Time < s.last.Time || t.Time-s.last.Time > int64(math.Ceil(t.MS))+2000 {
		if s.count == 0 {
			s.first = t
		} else {
			s.breaks++
			s.finishSegment()
		}
		s.segmentStart = t.Time
		s.recent = nil
		s.matched = 0
	}
	s.count++
	s.last = t
	s.peak = max(s.peak, t.MS)
	if t.MS <= 50 {
		return
	}
	s.slow++
	s.segmentSlow++
	start := max(s.segmentStart, t.Time-s.query.WindowSeconds*1000)
	for len(s.recent) > 0 && s.recent[0] < start {
		if len(s.recent) > 1 && s.matches(s.recent[1]-s.recent[0]) {
			s.matched--
		}
		s.recent = s.recent[1:]
	}
	if n := len(s.recent); n > 0 && s.matches(t.Time-s.recent[n-1]) {
		s.matched++
	}
	s.recent = append(s.recent, t.Time)
	if s.matched > s.bestMatched || s.matched == s.bestMatched && len(s.recent) >= s.bestCount {
		s.bestMatched = s.matched
		s.bestCount = len(s.recent)
		s.bestStart = start
		s.bestEnd = t.Time
	}
}

func (a *assistant) searchTicks(ctx context.Context, q tickSearch, now time.Time) string {
	start, end := a.app.tickCutoff(now), now.UnixMilli()
	for _, bound := range []struct {
		raw   string
		value *int64
	}{{q.Start, &start}, {q.End, &end}} {
		if bound.raw != "" {
			stamp, err := time.Parse(time.RFC3339, bound.raw)
			if err != nil {
				return "Provide RFC3339 timestamps with a UTC offset or omit times to search by player."
			}
			*bound.value = stamp.UnixMilli()
		}
	}
	start = max(start, a.app.tickCutoff(now))
	end = min(end, now.UnixMilli())
	if start > end {
		return fmt.Sprintf("No overlap with the configured tick history window (%d days).", a.app.tickDays())
	}
	if q.WindowSeconds == 0 {
		q.WindowSeconds = 180
	}
	if q.WindowSeconds < 1 || q.WindowSeconds > 900 || q.MinGapMs < 0 || q.MaxGapMs < 0 || q.MaxGapMs > 0 && q.MaxGapMs < q.MinGapMs || len(q.Player) > 128 {
		return "Invalid search. Use a 1–900 second window and nonnegative, ordered gap bounds in milliseconds."
	}
	key, err := a.app.credentials.protector(ctx, false)
	if err != nil {
		return unavailable
	}
	var player *uint64
	if name := strings.TrimSpace(q.Player); name != "" {
		m := a.playerMarker(name)
		player = &m
	}
	scan := func(from, to int64, visit func(tickReading)) error {
		// The database key is the last tick in the overlapping 12s file batch.
		return a.walkTicks(ctx, key, timingBatch, from, to+12000, func(b []byte) error {
			return unpackTicks(b, player, func(t tickReading) {
				if t.Time >= from && t.Time <= to {
					visit(t)
				}
			})
		})
	}
	s := tickScan{query: q}
	if err = scan(start, end, s.observe); err != nil {
		return "Cannot read the encrypted tick history."
	}
	if s.count == 0 {
		return "No matching observed ticks. Recording starts when Ask AI is configured. Roster samples can be missing. Try a time range without a player and check logs. Missing data does not rule out spikes." + a.isolatedTicks(start, end)
	}
	s.finishSegment()
	out := map[string]any{
		"latestObservedSegments": s.segments,
		"firstObservedUTC":       time.UnixMilli(s.first.Time).UTC(), "lastObservedUTC": time.UnixMilli(s.last.Time).UTC(),
		"observedTicks": s.count, "over50ms": s.slow, "peakMs": s.peak, "coverageBreaks": s.breaks,
		"scope": "Observed batches only. First and last are bounds, not proof of continuous coverage. Player presence is sampled at batch end, not a cause.",
	}
	if s.slow == 0 {
		return toolJSON(out)
	}
	// Rescan only the winning span. The first pass retains no full-session array.
	type event struct {
		EndMs, Number int64
		MS            float64
		GapMs         int64
		ProfileEndMs  int64
	}
	var events []event
	var durations []float64
	byNumber := map[int64]int{}
	err = scan(s.bestStart, s.bestEnd, func(t tickReading) {
		durations = append(durations, t.MS)
		if t.MS <= 50 {
			return
		}
		e := event{Number: t.Number, EndMs: t.Time, MS: t.MS}
		if n := len(events); n > 0 {
			e.GapMs = t.Time - events[n-1].EndMs
		}
		byNumber[t.Number] = len(events)
		events = append(events, e)
	})
	if err != nil || len(events) == 0 || len(events) != s.bestCount {
		return "History changed during the search. Repeat this lookup."
	}
	slices.Sort(durations)
	type evidence struct {
		EndMs             int64
		CPUms             *float64
		GCms              float64
		MainThreadSamples []string
	}
	var examples []evidence
	recurring := map[string]int{}
	profiles := 0
	err = a.walkTicks(ctx, key, capturedProfile, max(a.app.tickCutoff(now), s.bestStart-10), s.bestEnd+10, func(b []byte) error {
		var p spikeTick
		if err := json.Unmarshal(b, &p); err != nil {
			return err
		}
		idx, ok := byNumber[p.Number]
		if !ok {
			return nil
		}
		e := &events[idx]
		// The companion derives graph times from a monotonic clock, while
		// the profiler records wall time separately. Require all three to match.
		if e.ProfileEndMs != 0 || math.Abs(float64(p.Time-e.EndMs)) > 10 || math.Abs(e.MS-p.MS) > 0.001 {
			return nil
		}
		e.ProfileEndMs = p.Time
		profiles++
		ex := evidence{EndMs: p.Time, CPUms: p.CPU, GCms: p.GC}
		seen := map[string]bool{}
		for _, trace := range p.Traces {
			path := trace.Path
			if path.Thread != "main" || len(path.Frames) == 0 {
				continue
			}
			label := aiExcerpt(redactAI(strings.TrimSpace(path.Plugin+" "+path.Event+" "+path.Frames[len(path.Frames)-1])), 160)
			if !seen[label] {
				seen[label] = true
				recurring[label]++
				if len(ex.MainThreadSamples) < 2 {
					ex.MainThreadSamples = append(ex.MainThreadSamples, label)
				}
			}
		}
		if len(examples) < 6 {
			examples = append(examples, ex)
		}
		return nil
	})
	if err != nil {
		return "Could not read retained stack profiles."
	}
	names := make([]string, 0, len(recurring))
	for name := range recurring {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		if recurring[a] != recurring[b] {
			return recurring[b] - recurring[a]
		}
		return strings.Compare(a, b)
	})
	top := map[string]int{}
	for _, name := range names[:min(8, len(names))] {
		top[name] = recurring[name]
	}
	out["strongestWindow"] = map[string]any{
		"selection": "Most adjacent slow-tick gaps matching requested bounds in an uninterrupted window ending on a slow tick. Ties favor more slow ticks then later windows. This is a candidate, not an established cause.",
		"startUTC":  time.UnixMilli(s.bestStart).UTC(), "endUTC": time.UnixMilli(s.bestEnd).UTC(), "observedTicks": len(durations),
		"over50ms": len(events), "matchingGaps": s.bestMatched, "totalGaps": len(events) - 1, "minGapMs": q.MinGapMs, "maxGapMsOrZeroForUnbounded": q.MaxGapMs,
		"p95Ms": durations[(len(durations)*95-1)/100], "peakMs": durations[len(durations)-1],
		"matchedProfiles": profiles, "sampledMainThreadPathsByDistinctTick": top, "profileExamples": examples,
		"interpretation": "Samples are leads only. Inspect profileEndMs using inspect_dashboard ticks for full details. Missing profiles cannot identify a plugin. Use narrower start/end times to inspect additional events.",
	}
	// Keep the search explanation and evidence intact even during sustained lag.
	var lines []string
	for i, e := range events[:min(100, len(events))] {
		line := fmt.Sprintf("%d #%d %.3fms", e.EndMs, e.Number, e.MS)
		if i > 0 {
			line += " gapMs=" + strconv.FormatInt(e.GapMs, 10)
		}
		if e.ProfileEndMs != 0 {
			line += " profileEndMs=" + strconv.FormatInt(e.ProfileEndMs, 10)
		}
		lines = append(lines, line)
	}
	out["windowEventsFirst100EndUnixMs"] = lines
	return toolJSON(out)
}
