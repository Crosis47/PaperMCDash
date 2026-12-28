package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAIContextAcrossPages(t *testing.T) {
	app := aiFixture(t)
	a := app.assistant
	now := time.Now()
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Setenv("PPU_REPORT_SERVER_DIR", dir)
	write("server.properties", "view-distance=9\nrcon.password=private-rcon\n")
	write("crash-2026-11-22_11.11.11-server.txt", "Crash diagnostic\ntoken=private-crash")
	log := write("latest.log", "[12:00:00] [Server thread/WARN]: [ExamplePlugin] Slow startup\n[12:00:01] [Server thread/INFO]: Ready\npassword=private-log\n")
	app.console = &paperConsole{pluginsDir: dir, logPath: log, crashDir: dir}
	players := []playerPing{{Name: "private-player", Traffic: &playerTraffic{IntervalMS: 1000, Groups: map[string][2]int64{"Chunks": {10, 20}, "private-group": {30, 40}}}}}
	app.console.feed.received = now
	app.console.feed.direct = healthReport{Live: true, Players: &players, Samples: []healthPoint{{Time: now.UnixMilli(), Network: &networkRate{RxBps: 1234}, TPS: 19}}}
	app.notifications.maria = &mariaMonitor{}
	app.notifications.maria.latest.Store(&mariaReport{Limit: 120, Connections: 30, Checked: now, Issues: []string{"private-db"}})
	app.paper = &paperUpdater{status: paperStatus{Current: 80, Latest: &paperArtifact{Build: 90}, StagePath: "private-paper"}}
	app.state.Plugins[0].Key = "example"
	app.state.Plugins[0].Required = []string{"Dependency"}
	app.state.Plugins[0].Sources = []SourceListing{{Source: Source{Provider: "Modrinth", URL: "private-source"}, Tracked: true, ReleaseState: "newer-release", Release: &Release{Version: "1.2.4", Compatibility: "compatible", Download: "private-download"}}}
	app.state.LookupIssues = []lookupIssue{{Provider: "GitHub", Status: 429, Reason: "private-reason"}}
	app.delivery = &updateDelivery{db: app.db, pluginsDir: dir}
	if err := app.delivery.save(t.Context(), updateAttempt{ID: "one", Plugin: "ExamplePlugin", Status: "queued", Created: now, Destination: "private-install"}); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"admin", "other"} {
		event := "mspt"
		if owner == "other" {
			event = "private-other"
		}
		if err := app.notifications.save(t.Context(), owner, notificationConfig{Channel: "discord", Events: []string{event}, Webhook: "private-address", PlayerFilter: "private-filter"}, false); err != nil {
			t.Fatal(err)
		}
	}
	a.cfg = aiConfig{Revision: "r", Knowledge: "Scheduled backup", Key: "private-provider"}
	a.reports = []aiReport{{Time: now, Incident: crashIncident, Answer: "Earlier crash", Evidence: "private-evidence"}}
	r := httptest.NewRequest("POST", "/api/ai/ask", nil)
	q := aiQuestion{Revision: "r", Prompt: "Why did it crash? Check logs.", PageContext: "\n\nOpen plugin example\napi_key=private-page"}
	q.Messages = []aiMessage{{"user", q.Prompt}}
	review := &aiTurnInfo{}
	msgs, err := a.prepare(r, q, review)
	if err != nil {
		t.Fatal(err)
	}
	content := msgs[0].Content
	_, raw, ok := strings.Cut(content, "Dashboard snapshot\n")
	if !ok || !json.Valid([]byte(raw)) || strings.Contains(content, "private") || len(review.Notices) > 0 {
		t.Fatalf("unexpected snapshot or sensitive data %v\n%s", review.Notices, content)
	}
	for _, want := range []string{"Open plugin example", "[redacted]", "Scheduled backup", "Earlier crash", "performanceTrend", "rxBps", "1234", "Chunks", "160", "database", "connections", "latestBuild", "1.2.4", "releaseCandidates", "requires Dependency", "429", "queued", "mspt", "view-distance", "Slow startup", "Ready", "Crash diagnostic"} {
		if !strings.Contains(content, want) {
			t.Errorf("missing %q in automatic snapshot", want)
		}
	}
	updates := availableUpdates(app.state.Plugins)
	if len(updates) != 1 {
		t.Fatal("missing update fixture")
	}
	if _, err := app.db.Exec("INSERT INTO skipped_updates(server_path,update_id) VALUES(?,?)", app.state.Directory, updates[0].ID); err != nil {
		t.Fatal(err)
	}
	bucket, _ := json.Marshal(analysisBucket{Time: now.UnixMilli(), TickSamples: 2, MSPT: 100, Storage: map[string]int64{"private-schema": 100}})
	if _, err := app.db.Exec("INSERT INTO maria_analysis(instance,checked,report) VALUES(?,?,?)", app.notifications.maria.instance, now.UnixMilli(), string(bucket)); err != nil {
		t.Fatal(err)
	}
	g := aiAgent{a: a, owner: "admin"}
	for section, want := range map[string]string{
		"plugins": "skipped", "settings_notifications": "mspt", "database_analysis": "averageMSPT", "installs": "queued",
		"metrics_network_profiles_paper": "Chunks", "investigations": "Earlier crash", "logs": "Ready", "errors": "Slow startup", "crashes": "Crash diagnostic", "archives": "latest.log",
	} {
		_, read := g.reader(t.Context(), "inspect_dashboard", dashboardArgs{Section: section})
		got := read()
		if !strings.Contains(got, want) || strings.Contains(got, "private") || section == "plugins" && !strings.Contains(got, "true") {
			t.Errorf("%s lookup: %s", section, got)
		}
	}
	for _, section := range []string{"logs", "crashes", "errors"} {
		if got := g.inspect(t.Context(), dashboardArgs{Section: section, File: "../server.properties"}); got != unavailable {
			t.Fatal("unexpected path accepted", section)
		}
	}
	// A new turn gets current data. Its transcript metadata excludes attachments.
	if review.Question != q.Prompt {
		t.Fatal("snapshot in transcript")
	}
	write("latest.log", "[12:00:00] [Server thread/WARN]: [ExamplePlugin] New information\n")
	q.Messages = []aiMessage{{"user", q.Prompt}}
	next, err := a.prepare(r, q, &aiTurnInfo{})
	if err != nil || !strings.Contains(next[0].Content, "New information") || strings.Contains(next[0].Content, "Slow startup") {
		t.Fatal("stale context", err)
	}
}

func TestAIContextBudget(t *testing.T) {
	app := aiFixture(t)
	for i := range 2100 {
		app.state.Plugins = append(app.state.Plugins, Plugin{Name: fmt.Sprintf("Sample%04d", i), Version: "1.2.3", Required: []string{"Dependency"}})
	}
	r := httptest.NewRequest("POST", "/api/ai/ask", nil)
	for _, page := range []string{"", strings.Repeat("観測", 50000)} {
		review := &aiTurnInfo{}
		q := aiQuestion{Messages: []aiMessage{{"user", "previous"}, {"assistant", "reply"}, {"user", "Is Sample2099 installed?"}}, PageContext: page}
		msgs, err := app.assistant.prepare(r, q, review)
		if err != nil || len(msgs) != 3 {
			t.Fatal("lost recent exchange", err)
		}
		text := msgs[2].Content
		_, raw, _ := strings.Cut(text, "Dashboard snapshot\n")
		if !utf8.ValidString(text) || !json.Valid([]byte(raw)) || !strings.Contains(raw, "Sample2099") || !strings.Contains(raw, "pluginCount") || len(text)+len("previousreply") > aiTextLimit || len(review.Notices) == 0 {
			t.Fatalf("invalid or incomplete budgeted snapshot, size %d notices %v", len(text), review.Notices)
		}
		for _, notice := range review.Notices {
			if strings.Contains(text, notice) {
				t.Fatal("snapshot notice leaked to provider")
			}
		}
	}
}
