package main

import (
	"context"
	"crypto/subtle"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/coder/websocket"
)

type tickWindow struct {
	Seconds int     `json:"seconds"`
	Count   int     `json:"count"`
	Avg     float64 `json:"avg"`
	Min     float64 `json:"min"`
	Max     float64 `json:"max"`
}
type tickReading struct {
	Number int64   `json:"number"`
	Time   int64   `json:"time"`
	MS     float64 `json:"ms"`
}
type tickConsistency struct {
	P95        float64 `json:"p95"`
	P99        float64 `json:"p99"`
	OverBudget int     `json:"overBudget"`
	LongestRun int     `json:"longestRun"`
}

type tickInterval struct {
	Start      int64   `json:"start"`
	Count      int     `json:"count"`
	OverBudget int     `json:"overBudget"`
	MaxMS      float64 `json:"maxMs"`
	PeakEnd    int64   `json:"peakEnd"`
}

type tickStats struct {
	JavaMajor   int              `json:"javaMajor,omitempty"`
	InitialHeap int64            `json:"initialHeap,omitempty"`
	Processors  int              `json:"processors,omitempty"`
	Intervals   []tickInterval   `json:"intervals,omitempty"`
	Consistency *tickConsistency `json:"consistency,omitempty"`
	Instant     float64          `json:"instant"`
	TPS5        float64          `json:"tps5"`
	TPS5m       float64          `json:"tps5m"`
	TPS15m      float64          `json:"tps15m"`
	Windows     []tickWindow     `json:"windows"`
	Ticks       []tickReading    `json:"ticks"`
	CPU         *float64         `json:"cpu"`
	Process     *float64         `json:"process"`
	Committed   int64            `json:"committed"`
	PingPlayers int              `json:"pingPlayers"`
	ExcludeLAN  bool             `json:"excludeLan"`
}

func (s *tickStats) valid(p healthPoint) bool {
	if len(s.Windows) != 3 || len(s.Ticks) > 512 || s.PingPlayers < 0 || s.PingPlayers > p.Online || s.Committed < 0 {
		return false
	}
	for _, v := range []float64{s.Instant, s.TPS5, s.TPS5m, s.TPS15m} {
		if v < 0 || v > 1000 {
			return false
		}
	}
	for _, v := range []*float64{s.CPU, s.Process} {
		if v != nil && (*v < 0 || *v > 100) {
			return false
		}
	}
	for i, w := range s.Windows {
		if w.Seconds != [3]int{5, 10, 60}[i] || w.Count < 1 || w.Count > 2048 || w.Min < 0 || w.Min > w.Avg+1e-6 || w.Max+1e-6 < w.Avg {
			return false
		}
	}
	if c := s.Consistency; c != nil {
		w := s.Windows[2]
		if c.P95 < w.Min || c.P95 > c.P99 || c.P99 > w.Max ||
			c.LongestRun < 0 || c.LongestRun > c.OverBudget || c.OverBudget > w.Count ||
			(c.LongestRun == 0) != (c.OverBudget == 0) || (w.Max > 50) != (c.OverBudget > 0) {
			s.Consistency = nil
		}
	}
	if len(s.Intervals) > 0 && !s.validIntervals(p.Time) {
		s.Intervals = nil
	}
	var prev, number int64
	for _, t := range s.Ticks {
		if t.Number <= number || t.Time < prev || t.Time > p.Time || t.MS < 0 {
			return false
		}
		prev = t.Time
		number = t.Number
	}
	return true
}

func (s *tickStats) validIntervals(last int64) bool {
	if len(s.Intervals) > 7 {
		return false
	}
	var previous int64
	var peak float64
	var count, slow int
	for _, b := range s.Intervals {
		if b.Start <= previous || b.Start%10000 != 0 || b.PeakEnd < b.Start || b.PeakEnd-b.Start >= 10000 ||
			b.PeakEnd > last || last-b.PeakEnd > 75000 || b.Count < 1 || b.Count > 2048 ||
			b.OverBudget < 0 || b.OverBudget > b.Count || b.MaxMS < 0 || (b.MaxMS > 50) != (b.OverBudget > 0) {
			return false
		}
		previous = b.Start
		count += b.Count
		slow += b.OverBudget
		peak = max(peak, b.MaxMS)
	}
	return count == s.Windows[2].Count && peak == s.Windows[2].Max && (s.Consistency == nil || slow == s.Consistency.OverBudget)
}

func (c *paperConsole) currentHealth() (healthReport, error) {
	c.feed.mu.Lock()
	report, received := c.feed.direct, c.feed.received
	c.feed.mu.Unlock()
	if time.Since(received) < 2*time.Second && report.fresh() {
		return report, nil
	}
	return readHealth(c.pluginsDir)
}

func (c *paperConsole) authorizedCompanion(r *http.Request) bool {
	key := r.Header.Get("X-PaperMCDash-Key")
	if len(key) != 72 || r.Header.Get("Origin") != "" || r.Header.Get("Upgrade") == "" {
		return false
	}
	root, err := os.OpenRoot(c.pluginsDir)
	if err != nil {
		return false
	}
	defer root.Close()
	const name = "PaperMCDash/live.key"
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 72 {
		return false
	}
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	expected, err := io.ReadAll(io.LimitReader(f, 73))
	return err == nil && subtle.ConstantTimeCompare([]byte(key), expected) == 1
}

func (c *paperConsole) pushHealth(w http.ResponseWriter, r *http.Request) {
	if !c.authorizedCompanion(r) {
		http.Error(w, "Companion authentication required", 403)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	defer func() {
		// Wake the recorder without blocking the companion or waiting for the next poll.
		c.feed.mu.Lock()
		defer c.feed.mu.Unlock()
		select {
		case c.feed.historyWake <- struct{}{}:
		default:
		}
	}()
	ws.SetReadLimit(512 << 10)
	var previous time.Time
	var mode string
	for {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		kind, data, err := ws.Read(ctx)
		cancel()
		if err != nil || kind != websocket.MessageText {
			return
		}
		if time.Since(previous) < 100*time.Millisecond {
			continue
		}
		previous = time.Now()
		report, err := parseHealth(data)
		if err != nil || !report.Live || len(report.Samples) != 1 || report.Stats == nil {
			return
		}
		report.Direct = true
		feed := &c.feed
		feed.mu.Lock()
		feed.current = healthMessage{}
		feed.received = time.Now()
		nextMode := "idle"
		if len(feed.listeners) > 0 {
			nextMode = "live"
			feed.broadcast(report.message())
		}
		// Retain a bounded history for newly opened tabs and HTTP readers.
		points := feed.direct.Samples
		point := report.Samples[0]
		if len(points) > 0 && report.Uptime >= feed.direct.Uptime && point.Time > points[len(points)-1].Time {
			if len(points) > 1 && point.Time-points[len(points)-2].Time < 1000 {
				points = points[:len(points)-1]
			}
			if len(points) >= 120 {
				points = points[1:]
			}
			report.Samples = append(append([]healthPoint(nil), points...), point)
		}
		if feed.historyWake != nil {
			feed.retainTicks(report)
		}
		feed.direct = report
		feed.mu.Unlock()
		if nextMode != mode {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			err := ws.Write(ctx, websocket.MessageText, []byte(nextMode))
			cancel()
			if err != nil {
				return
			}
			mode = nextMode
		}
	}
}
