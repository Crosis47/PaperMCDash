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

type healthPoint struct {
	Time   int64    `json:"time"`
	Online int      `json:"online"`
	Ping   *float64 `json:"ping"`
	TPS    float64  `json:"tps"`
	MSPT   float64  `json:"mspt"`
	Heap   int64    `json:"heap"`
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

type healthReport struct {
	Profile      *tickProfile  `json:"profile,omitempty"`
	Schema       int           `json:"schema"`
	Minecraft    string        `json:"minecraft"`
	Capacity     int           `json:"capacity"`
	MaxHeap      int64         `json:"maxHeap"`
	Uptime       int64         `json:"uptime"`
	RestartReady bool          `json:"restartReady"`
	Pending      bool          `json:"pending"`
	Remaining    int           `json:"remaining"`
	Samples      []healthPoint `json:"samples"`
	Live         bool          `json:"live"`
}

func readHealth(directory string) (healthReport, error) {
	var report healthReport
	root, err := os.OpenRoot(directory)
	if err != nil {
		return report, err
	}
	defer root.Close()
	const name = "PaperMCDash/health.json"
	const limit = 64 << 10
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
	if err != nil || len(data) > limit || json.Unmarshal(data, &report) != nil ||
		report.Schema != 1 || report.MaxHeap <= 0 || report.Capacity < 0 || report.Uptime < 0 ||
		len(report.Samples) == 0 || len(report.Samples) > 120 || report.Remaining < 0 || report.Remaining > 30 {
		return healthReport{}, invalid
	}
	var previous int64
	for _, p := range report.Samples {
		if p.Time <= previous || p.Online < 0 || p.TPS < 0 || p.TPS > 20 || p.MSPT < 0 || p.Heap < 0 || p.Heap > report.MaxHeap ||
			(p.Ping != nil && *p.Ping < 0) {
			return healthReport{}, invalid
		}
		previous = p.Time
	}
	if report.Profile != nil && !report.Profile.valid(previous) {
		report.Profile = nil
	}
	report.Live = report.fresh()
	return report, nil
}

func (report healthReport) fresh() bool {
	age := time.Since(time.UnixMilli(report.Samples[len(report.Samples)-1].Time))
	return age >= -3*time.Second && age <= 15*time.Second
}

const healthReadError = "Cannot read PaperMCDash/health.json. Check the companion version and file permissions."

func (console *paperConsole) health(w http.ResponseWriter, r *http.Request) {
	report, err := readHealth(console.pluginsDir)
	if errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, healthReadError)
		return
	}
	writeJSON(w, http.StatusOK, report)
}
