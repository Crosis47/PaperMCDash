package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
	"unicode"
)

type spikePath struct {
	Thread              string   `json:"thread"`
	State               string   `json:"state"`
	Event               string   `json:"event"`
	Plugin              string   `json:"plugin,omitempty"`
	Frames              []string `json:"frames"`
	Owner               int64    `json:"owner,omitempty"`
	LockInfoUnavailable bool     `json:"lockInfoUnavailable,omitempty"`
}
type spikeTrace struct {
	Path    spikePath `json:"path"`
	Hits    int       `json:"hits"`
	Offset  float64   `json:"offsetMs"`
	Last    float64   `json:"lastMs"`
	Overlap float64   `json:"overlapMs"`
	CPU     float64   `json:"sampledCpuMs"`
}
type spikeNeighbors struct {
	Count int     `json:"count"`
	Avg   float64 `json:"avgMs"`
	Max   float64 `json:"maxMs"`
	Over  int     `json:"overBudget"`
}
type sparkMethod struct {
	Method  string  `json:"method"`
	Percent float64 `json:"percent"`
}
type sparkWindow struct {
	Start   int64         `json:"start"`
	End     int64         `json:"end"`
	Engine  string        `json:"engine"`
	Partial bool          `json:"partial"`
	Methods []sparkMethod `json:"methods"`
}
type sparkSnapshot struct {
	Observed   int64        `json:"observed"`
	TPS        *float64     `json:"tps10s,omitempty"`
	Mean       *float64     `json:"meanMs10s,omitempty"`
	Peak       *float64     `json:"maxMs10s,omitempty"`
	Background *sparkWindow `json:"background,omitempty"`
}

func (w sparkWindow) valid(at int64) bool {
	if (w.Engine != "JavaSampler" && w.Engine != "AsyncSampler") || w.Start <= 0 || w.Start > at || w.End < at || w.End-w.Start > 60000 || len(w.Methods) > 5 {
		return false
	}
	for _, m := range w.Methods {
		if len(m.Method) > 640 || strings.IndexFunc(m.Method, unicode.IsControl) >= 0 || m.Percent < 0 || m.Percent > 100 {
			return false
		}
	}
	return true
}

type spikeTick struct {
	Spark  *sparkSnapshot  `json:"spark,omitempty"`
	Before *spikeNeighbors `json:"before,omitempty"`
	After  *spikeNeighbors `json:"after,omitempty"`
	Number int64           `json:"number"`
	Time   int64           `json:"time"`
	MS     float64         `json:"ms"`
	CPU    *float64        `json:"cpuMs,omitempty"`
	GC     float64         `json:"gcMs"`
	JFR    bool            `json:"jfr"`
	Traces []spikeTrace    `json:"traces,omitempty"`
}
type spikeArchive struct {
	Updated int64       `json:"updated"`
	JFR     bool        `json:"jfr"`
	Spikes  []spikeTick `json:"spikes"`
}

func (c *paperConsole) spikeArchive(now time.Time) (spikeArchive, error) {
	var empty spikeArchive
	if c == nil {
		return empty, os.ErrNotExist
	}
	root, err := os.OpenRoot(c.pluginsDir)
	if err != nil {
		return empty, err
	}
	defer root.Close()
	const name = "PaperMCDash/spikes.json"
	const limit = 8 << 20
	invalid := errors.New("invalid spike archive")
	info, err := root.Lstat(name)
	if err != nil {
		return empty, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return empty, invalid
	}
	f, err := root.Open(name)
	if err != nil {
		return empty, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	var a spikeArchive
	if err != nil || len(b) > limit || json.Unmarshal(b, &a) != nil || len(a.Spikes) > 24 || a.Updated > now.UnixMilli()+3000 {
		return empty, invalid
	}
	if now.UnixMilli()-a.Updated > 45000 {
		return empty, os.ErrNotExist
	}
	var prev int64
	for i := range a.Spikes {
		s := &a.Spikes[i]
		if s.Number <= prev || s.Time > a.Updated || s.Time < a.Updated-600000 || s.MS <= 50 || s.MS > 600000 || s.GC < 0 || s.CPU != nil && *s.CPU < 0 || len(s.Traces) > 16 {
			return empty, invalid
		}
		prev = s.Number
		if sp := s.Spark; sp != nil {
			if sp.Observed < s.Time || sp.Observed > a.Updated {
				s.Spark = nil
			} else if sp.Background != nil && !sp.Background.valid(s.Time) {
				sp.Background = nil
			}
		}
		for _, tr := range s.Traces {
			p := tr.Path
			if tr.Hits < 1 || tr.Offset < 0 || tr.Last < tr.Offset || tr.Overlap < 0 || tr.CPU < 0 || len(p.Frames) == 0 || len(p.Frames) > 48 {
				return empty, invalid
			}
			for _, v := range append([]string{p.Plugin, p.Thread, p.State, p.Event}, p.Frames...) {
				if len(v) > 640 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
					return empty, invalid
				}
			}
		}
	}
	return a, nil
}

func (app *dashboard) spikeHandler(authenticated bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !app.canSeePlayers(r, authenticated) {
			writeError(w, 403, "Administrator access required.")
			return
		}
		a, err := app.console.spikeArchive(time.Now())
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, 200, nil)
			return
		}
		if err != nil {
			writeError(w, 503, "Cannot read companion tick profiles.")
			return
		}
		writeJSON(w, 200, a)
	}
}

const spikeExplanation = "Real tick times are Unix milliseconds at tick end. Spark stats cover 10 seconds ending at observed. Spark background methods are approximate main-thread self sample percentages across the stated window, possibly incomplete. They cannot attribute a specific tick. Before and after summarize up to 40 neighboring ticks on each side excluding this one. Frames run caller to leaf. cpuMs measures main-thread CPU between hooks. sampledCpuMs estimates CPU between samples attributed to the later stack, not exact method time. Offsets are milliseconds from tick start. Wall hits sample main-thread state roughly every 10 ms. JFR worker execution samples show concurrency only, not causation. Check lock owner IDs. When lockInfoUnavailable is true the stack and state were sampled separately without lock details. JFR event overlap and GC pauses can overlap each other and wall samples. Missing samples cannot rule out a cause. Stacks and paths are bounded. Separate measured contributors from hypotheses and cite tick numbers, timings, confidence and missing evidence."

// Bound provider input independently from the local profiler. Never attach the
// whole archive. Prioritize the worst ticks and preserve evidence of waits.
func spikeEvidence(ticks []spikeTick, details bool) map[string]any {
	sorted := append([]spikeTick(nil), ticks...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].MS > sorted[j].MS })
	sorted = sorted[:min(3, len(sorted))]
	for i := range sorted {
		s := &sorted[i]
		paths := s.Traces
		s.Traces = nil
		if s.Spark != nil && s.Spark.Background != nil {
			sp := *s.Spark
			w := *sp.Background
			sp.Background = nil
			if details {
				w.Methods = append([]sparkMethod(nil), w.Methods...)
				for i, m := range w.Methods {
					w.Methods[i].Method = redactAI(m.Method)
				}
				sp.Background = &w
			}
			s.Spark = &sp
		}
		if !details {
			continue
		}
		budget := map[string]int{"wall": 4000, "event": 3000, "worker": 3000}
		counts := map[string]int{}
		for _, tr := range paths {
			kind := "event"
			if tr.Path.Thread != "main" {
				kind = "worker"
			} else if tr.Path.Event == "wall" {
				kind = "wall"
			}
			if counts[kind] >= 2 {
				continue
			}
			tr.Path.Plugin = redactAI(tr.Path.Plugin)
			tr.Path.Thread = redactAI(tr.Path.Thread)
			tr.Path.State = redactAI(tr.Path.State)
			tr.Path.Event = redactAI(tr.Path.Event)
			tr.Path.Frames = append([]string(nil), tr.Path.Frames...)
			for idx, frame := range tr.Path.Frames {
				tr.Path.Frames[idx] = redactAI(frame)
			}
			limit := budget[kind]
			// Hybrid archives lead with the onset. Leave room for a detailed wall path.
			if kind == "wall" && counts[kind] == 0 && tr.Path.LockInfoUnavailable {
				limit /= 2
			}
			raw, _ := json.MarshalIndent(tr, "", "  ")
			// Prefer the executing leaf frames of a deep stack over dropping it.
			for len(raw) > limit && len(tr.Path.Frames) > 3 {
				tr.Path.Frames = tr.Path.Frames[1:]
				raw, _ = json.MarshalIndent(tr, "", "  ")
			}
			if len(raw) > limit {
				continue
			}
			counts[kind]++
			budget[kind] -= len(raw)
			s.Traces = append(s.Traces, tr)
		}
	}
	return map[string]any{"ticks": sorted, "pathsEnabled": details, "interpretation": spikeExplanation}
}

const spikeIncident = "Individual tick spikes"

func (d *aiDetectors) spikeCheck(archive spikeArchive, now time.Time) (bool, []spikeTick) {
	var recent []spikeTick
	var latest int64
	slow := 0
	severe := false
	for _, s := range archive.Spikes {
		if now.UnixMilli()-s.Time > 60000 {
			continue
		}
		recent = append(recent, s)
		if s.MS >= 75 {
			slow++
			latest = max(latest, s.Time)
		}
		if s.MS >= 150 && s.Time > d.lastSpike && now.UnixMilli()-s.Time <= 20000 {
			severe = true
		}
	}
	fresh := latest > d.lastSpike && now.UnixMilli()-latest <= 20000
	d.lastSpike = max(d.lastSpike, latest)
	return fresh && (severe || slow >= 3), recent
}
