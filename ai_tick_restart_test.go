package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func restartAssistant(t *testing.T, dir string) *assistant {
	t.Helper()
	db, err := openStore(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	app := &dashboard{ctx: t.Context(), db: db, credentials: newCredentialStore(db, dir), state: snapshot{Directory: "/plugins"}}
	app.notifications = newNotifier(app, true)
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	return app.assistant
}

// Exit a real process with the database still open and a second transaction
// uncommitted. The replacement dashboard must use only on-disk state.
func TestTickProcessRestart(t *testing.T) {
	const env = "PAPERDASH_TEST_TICK_STORE"
	if dir := os.Getenv(env); dir != "" {
		a := restartAssistant(t, dir)
		if err := a.save(t.Context(), aiConfig{Provider: "Custom", Format: "responses", Model: "test", Endpoint: "https://example.com/v1/responses"}, false); err != nil {
			t.Fatal(err)
		}
		stamp := time.Now().Add(-time.Minute).UnixMilli()
		players := []playerPing{{Name: "Alex"}}
		h := healthReport{Live: true, Players: &players, Stats: &tickStats{Ticks: []tickReading{{900, stamp - 50, 21}, {901, stamp, 74}}}}
		archive := spikeArchive{Updated: stamp, Spikes: []spikeTick{{Number: 901, Time: stamp, MS: 74, Traces: []spikeTrace{{Hits: 3, Path: spikePath{Thread: "main", Frames: []string{"Example.work"}}}}}}}
		if err := a.saveTickBatch(t.Context(), &tickRecorder{}, a.cfg.Revision, h, archive); err != nil {
			t.Fatal(err)
		}
		tx, err := a.app.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec("DELETE FROM assistant_ticks WHERE scope=?", a.scope); err != nil {
			t.Fatal(err)
		}
		os.Exit(42)
	}
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTickProcessRestart$")
	cmd.Env = append(os.Environ(), env+"="+dir)
	if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 42 {
		t.Fatalf("writer failed: %v %s", err, out)
	}
	a := restartAssistant(t, dir)
	now := time.Now()
	var stamp int64
	if err := a.app.db.QueryRow("SELECT max(stamp) FROM assistant_ticks WHERE kind=?", timingBatch).Scan(&stamp); err != nil {
		t.Fatal(err)
	}
	// A file read after relaunch can overlap the final committed batch.
	players := []playerPing{{Name: "Alex"}}
	rec := tickRecorder{}
	for _, ticks := range [][]tickReading{
		{{901, stamp + 1, 74}, {902, stamp + 50, 18}},
		{{1, now.UnixMilli() - 100, 80}, {2, now.UnixMilli() - 50, 20}},
	} {
		h := healthReport{Live: true, Players: &players, Stats: &tickStats{Ticks: ticks}}
		if err := a.saveTickBatch(t.Context(), &rec, a.cfg.Revision, h, spikeArchive{}); err != nil {
			t.Fatal(err)
		}
	}
	got := a.searchTicks(t.Context(), tickSearch{Player: "alex"}, now)
	if !strings.Contains(got, `"observedTicks": 5`) || !strings.Contains(got, `"coverageBreaks": 1`) || !strings.Contains(got, `"over50ms": 2`) {
		t.Fatal(got)
	}
	p, ok := a.historyProfile(t.Context(), stamp)
	if !ok || len(p.Traces) != 1 || p.Traces[0].Path.Frames[0] != "Example.work" {
		t.Fatal("profile lost across process restart")
	}
}

func TestTickDisconnectAndShutdown(t *testing.T) {
	a := configuredHistory(t)
	dir := t.TempDir()
	folder := filepath.Join(dir, "PaperMCDash")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("k", 72)
	if err := os.WriteFile(filepath.Join(folder, "live.key"), []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	a.app.console = &paperConsole{pluginsDir: dir}
	now := time.Now().UnixMilli()
	h := healthReport{Schema: 1, MaxHeap: 100, Samples: []healthPoint{{Time: now}}, Stats: &tickStats{
		Windows: []tickWindow{{5, 1, 60, 60, 60}, {10, 1, 60, 60, 60}, {60, 1, 60, 60, 60}}, Ticks: []tickReading{{41, now - 300, 60}},
	}}
	data, _ := json.Marshal(h)
	if err := os.WriteFile(filepath.Join(folder, "health.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); a.recordTickHistory(ctx) }()
	defer func() { cancel(); <-done }()
	waitFor := func(want int64) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			var last int64
			if err := a.app.db.QueryRow("SELECT coalesce(max(stamp),0) FROM assistant_ticks WHERE kind=?", timingBatch).Scan(&last); err == nil && last == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("last published tick was not committed", want)
	}
	waitFor(now - 300)
	srv := httptest.NewServer(http.HandlerFunc(a.app.console.pushHealth))
	defer srv.Close()
	send := func(tick tickReading) *websocket.Conn {
		t.Helper()
		ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
		defer stop()
		headers := http.Header{}
		headers.Set("X-PaperMCDash-Key", key)
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{HTTPHeader: headers})
		if err != nil {
			t.Fatal(err)
		}
		h.Stats.Ticks = []tickReading{tick}
		raw, _ := json.Marshal(h)
		if err := ws.Write(ctx, websocket.MessageText, raw); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ws.Read(ctx); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	ws := send(tickReading{42, now - 250, 60})
	ws.CloseNow()
	waitFor(now - 250)
	ws = send(tickReading{43, now - 200, 60})
	defer ws.CloseNow()
	cancel()
	<-done
	waitFor(now - 200)
	got := a.searchTicks(t.Context(), tickSearch{}, time.Now())
	if !strings.Contains(got, `"observedTicks": 3`) || !strings.Contains(got, `"coverageBreaks": 0`) {
		t.Fatal(got)
	}
}
