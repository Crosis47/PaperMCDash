package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode"
)

type networkRate struct {
	RxBps float64 `json:"rxBps"`
	TxBps float64 `json:"txBps"`
}

type gcTotals struct {
	Collections int64 `json:"collections"`
	ElapsedMS   int64 `json:"elapsedMs"`
}

type healthPoint struct {
	GC      *gcTotals    `json:"gc,omitempty"`
	Network *networkRate `json:"network,omitempty"`
	Time    int64        `json:"time"`
	Online  int          `json:"online"`
	Ping    *float64     `json:"ping"`
	TPS     float64      `json:"tps"`
	MSPT    float64      `json:"mspt"`
	Heap    int64        `json:"heap"`
}

type profileEntry struct {
	Plugin     string `json:"plugin"`
	Hits       int    `json:"hits"`
	Method     string `json:"method"`
	MethodHits int    `json:"methodHits"`
}

type tickProfile struct {
	Start   int64          `json:"start"`
	End     int64          `json:"end"`
	Running bool           `json:"running"`
	Manual  bool           `json:"manual"`
	Samples int            `json:"samples"`
	Top     []profileEntry `json:"top"`
}

func (p *tickProfile) valid(last int64) bool {
	if p.Start <= 0 || p.End < p.Start || p.End > last+3000 || p.Samples < 0 || p.Samples > 400 || len(p.Top) > 5 {
		return false
	}
	left := p.Samples
	for _, e := range p.Top {
		if e.Plugin == "" || len(e.Plugin) > 128 || e.Method == "" || len(e.Method) > 384 ||
			strings.IndexFunc(e.Plugin+e.Method, unicode.IsControl) >= 0 || e.Hits > left || e.MethodHits < 1 || e.MethodHits > e.Hits {
			return false
		}
		left -= e.Hits
	}
	return true
}

type planMetrics struct {
	Players  float64 `json:"players"`
	Entities float64 `json:"entities"`
	Chunks   float64 `json:"chunks"`
	TPS      float64 `json:"tps"`
}

func (m planMetrics) valid() bool {
	return m.Players >= 0 && m.Entities >= 0 && m.Chunks >= 0 && m.TPS >= 0 && m.TPS <= 25
}

type planAverage struct {
	planMetrics
	Samples int `json:"samples"`
}

type planSample struct {
	planMetrics
	Time    int64        `json:"time"`
	Average *planAverage `json:"average,omitempty"`
}

type playerTraffic struct {
	Edition    string              `json:"edition"`
	Received   int64               `json:"received"`
	Sent       int64               `json:"sent"`
	IntervalMS int64               `json:"intervalMs"`
	Groups     map[string][2]int64 `json:"groups"`
	Channels   map[string][4]int64 `json:"channels"`
}

type pluginTraffic struct {
	Owners     map[string]string   `json:"owners"`
	Sockets    map[string][4]int64 `json:"sockets"`
	SQLSources map[string][]string `json:"sqlSources,omitempty"`
	IntervalMS int64               `json:"intervalMs"`
}

// Only known evidence codes for an actual SQL row belong in the admin report.
func (s *pluginTraffic) filterSQLSources() {
	for label, sources := range s.SQLSources {
		if _, ok := s.Sockets[label]; !ok || !strings.HasSuffix(label, " · SQL") || len(sources) > 6 {
			delete(s.SQLSources, label)
			continue
		}
		for _, source := range sources {
			switch source {
			case "package", "loader", "worker", "pool", "unknown", "conflict":
			default:
				delete(s.SQLSources, label)
			}
		}
	}
}

func validTransfers(set map[string][4]int64) bool {
	for name, v := range set {
		if len(name) == 0 || len(name) > 160 || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
			v[0] < 0 || v[1] < 0 || v[2] < v[0] || v[3] < v[1] {
			return false
		}
	}
	return true
}

func (t *playerTraffic) valid() bool {
	if t.IntervalMS <= 0 || t.Received < 0 || t.Sent < 0 || len(t.Groups) > 8 || len(t.Channels) > 25 || !validTransfers(t.Channels) ||
		(t.Edition != "Java protocol" && t.Edition != "Bedrock") {
		return false
	}
	for name, pair := range t.Groups {
		if len(name) == 0 || len(name) > 96 || strings.IndexFunc(name, unicode.IsControl) >= 0 || pair[0] < 0 || pair[1] < 0 {
			return false
		}
	}
	return true
}

type playerPing struct {
	PingSource string         `json:"pingSource,omitempty"`
	Traffic    *playerTraffic `json:"traffic,omitempty"`
	Name       string         `json:"name"`
	Ping       int            `json:"ping"`
	Excluded   string         `json:"excluded,omitempty"`
}

type healthReport struct {
	PluginTraffic *pluginTraffic `json:"pluginTraffic,omitempty"`
	Players       *[]playerPing  `json:"players,omitempty"`
	Plan          *planSample    `json:"plan,omitempty"`
	Stats         *tickStats     `json:"stats,omitempty"`
	Direct        bool           `json:"direct,omitempty"`
	Profile       *tickProfile   `json:"profile,omitempty"`
	Schema        int            `json:"schema"`
	Minecraft     string         `json:"minecraft"`
	PaperBuild    *int           `json:"paperBuild,omitempty"`
	Capacity      int            `json:"capacity"`
	MaxHeap       int64          `json:"maxHeap"`
	Uptime        int64          `json:"uptime"`
	RestartReady  bool           `json:"restartReady"`
	Pending       bool           `json:"pending"`
	Remaining     int            `json:"remaining"`
	Samples       []healthPoint  `json:"samples"`
	Live          bool           `json:"live"`
}

func readHealth(directory string) (healthReport, error) {
	var report healthReport
	root, err := os.OpenRoot(directory)
	if err != nil {
		return report, err
	}
	defer root.Close()
	const name = "PaperMCDash/health.json"
	const limit = 512 << 10
	invalid := errors.New("invalid companion report")
	info, err := root.Lstat(name)
	if err != nil {
		return report, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return report, invalid
	}
	file, err := root.Open(name)
	if err != nil {
		return report, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return report, invalid
	}
	return parseHealth(data)
}

func parseHealth(data []byte) (healthReport, error) {
	var report healthReport
	invalid := errors.New("invalid companion report")
	if json.Unmarshal(data, &report) != nil ||
		report.Schema != 1 || report.MaxHeap <= 0 || report.Capacity < 0 || report.Uptime < 0 ||
		len(report.Samples) == 0 || len(report.Samples) > 120 || report.Remaining < 0 || report.Remaining > 30 {
		return healthReport{}, invalid
	}
	var previous int64
	for i, p := range report.Samples {
		if p.GC != nil && (p.GC.Collections < 0 || p.GC.ElapsedMS < 0) {
			report.Samples[i].GC = nil
		}
		if n := p.Network; n != nil && (n.RxBps < 0 || n.TxBps < 0) {
			report.Samples[i].Network = nil
		}
		if p.Time <= previous || p.Online < 0 || p.TPS < 0 || p.TPS > 20 || p.MSPT < 0 || p.Heap < 0 || p.Heap > report.MaxHeap ||
			(p.Ping != nil && *p.Ping < 0) {
			return healthReport{}, invalid
		}
		previous = p.Time
	}
	if report.Profile != nil && !report.Profile.valid(previous) {
		report.Profile = nil
	}
	if s := report.Plan; s != nil {
		if !s.valid() || s.Time <= 0 || s.Time > previous || previous-s.Time > 180000 {
			report.Plan = nil
		} else if a := s.Average; a != nil && (!a.valid() || a.Samples < 5 || a.Samples > 63) {
			s.Average = nil
		}
	}
	report.Live = report.fresh()
	if s := report.PluginTraffic; s != nil && (s.IntervalMS <= 0 || len(s.Owners) > 128 || len(s.Sockets) > 128 || !validTransfers(s.Sockets)) {
		report.PluginTraffic = nil
	} else if s != nil {
		s.filterSQLSources()
	}
	if list := report.Players; list != nil {
		if !report.Live || len(*list) != report.Samples[len(report.Samples)-1].Online {
			report.Players = nil
		} else {
			for i, p := range *list {
				if p.Traffic != nil && !p.Traffic.valid() {
					(*list)[i].Traffic = nil
				}
				if p.Name == "" || len(p.Name) > 128 || p.Ping < 0 || (p.Excluded != "" && p.Excluded != "lan" && p.Excluded != "unknown" && p.Excluded != "unavailable") {
					report.Players = nil
					break
				}
			}
		}
	}
	report.Direct = false
	if report.Stats != nil && !report.Stats.valid(report.Samples[len(report.Samples)-1]) {
		report.Stats = nil
	}
	return report, nil
}

func (report healthReport) fresh() bool {
	age := time.Since(time.UnixMilli(report.Samples[len(report.Samples)-1].Time))
	return age >= -3*time.Second && age <= 15*time.Second
}

const healthReadError = "Cannot read PaperMCDash/health.json. Check the companion version and file permissions."

func (console *paperConsole) health(w http.ResponseWriter, r *http.Request, showPlayers bool) {
	report, err := console.currentHealth()
	if errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, healthReadError)
		return
	}
	if !showPlayers || !report.Live {
		report.Players = nil
		report.PluginTraffic = nil
	}
	writeJSON(w, http.StatusOK, report)
}
