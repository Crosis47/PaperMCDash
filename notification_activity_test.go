package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestActivityAlerts(t *testing.T) {
	var h notificationHealth
	got := map[string]int{}
	emit := func(k, m string) { got[k]++ }
	roster := []playerPing{{Name: "Alpha"}}
	ping := 205.0
	report := healthReport{Live: true, Players: &roster, MaxHeap: 100, Pending: true}
	for i := range 5 {
		if i == 1 {
			roster = []playerPing{{Name: "Beta"}}
		}
		report.Samples = []healthPoint{{Time: int64(5000*i + 100), Online: 1, TPS: 20, Ping: &ping, Heap: 91}}
		h.observe(report, emit)
	}
	ping = 140
	report.Samples = []healthPoint{{Time: 26000, Online: 1, TPS: 20, Ping: &ping, Heap: 40}}
	h.observe(report, emit)
	if got["players"] != 2 || got["memory"] != 2 || got["latency"] != 2 {
		t.Fatal(got)
	}
	m := crashMonitor{activity: emit}
	for range 4 {
		m.observe("[18:00:01] [Server thread/ERROR]: Could not pass event PlayerMoveEvent to Example v1.2", func(string) {})
	}
	m.observe("[18:00:02] [Server thread/INFO]: [PaperMCDash] First join: Beta", func(string) {})
	m.observe("[18:00:03] [Server thread/INFO]: Stopping server", func(string) {})
	if got["lifecycle"] != 1 || got["exceptions"] != 1 || got["first"] != 1 {
		t.Fatal(got)
	}
}
func TestReportsAndFilters(t *testing.T) {
	a := notificationDashboard(t)
	ctx := t.Context()
	n := a.notifications
	if err := n.save(ctx, "test", notificationConfig{Channel: "discord", Webhook: testHook, PlayerFilter: "Alpha, Beta", Events: []string{"players", "weekly", "daily"}}, false); err != nil {
		t.Fatal(err)
	}
	var m activityMonitor
	monday := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	r := healthReport{Live: true, Samples: []healthPoint{{TPS: 19, MSPT: 33, Online: 7}}, Plan: &planSample{planMetrics: planMetrics{Entities: 555, Chunks: 999}}}
	n.periodic(ctx, &m, r, true, false, monday.Add(-time.Minute))
	n.periodic(ctx, &m, r, true, false, monday)
	n.periodic(ctx, &m, r, true, false, monday)
	n.emit(ctx, "players", "1", "Beta joined.")
	n.emit(ctx, "players", "2", "Unwanted joined.")
	var sent string
	n.send = func(_ context.Context, _ notificationConfig, body string) error { sent += body; return nil }
	if err := n.flush(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Count(sent, "Plan peaks 555") != 2 || !strings.Contains(sent, "Beta joined.") || strings.Contains(sent, "Unwanted") {
		t.Fatal(sent)
	}
}
