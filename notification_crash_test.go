package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const crashLine = "[19:10:20] [Server thread/ERROR]: Encountered an unexpected exception"
const recoveredLine = "[19:11:22] [Server thread/INFO]: Done (17.3s)! For help, type \"help\""

func TestCrashSignals(t *testing.T) {
	var m crashMonitor
	var messages []string
	emit := func(body string) { messages = append(messages, body) }
	for _, line := range []string{
		"[19:00:00] [Server thread/INFO]: Stopping server",
		"[19:00:01] [Paper Watchdog Thread/ERROR]: The server has not responded for 10 seconds! Creating thread dump",
		"[19:00:02] [Server thread/ERROR]: [Example] Encountered an unexpected exception",
		"[19:00:03] [Server thread/INFO]: <player> " + crashLine,
		"[19:00:04] [Server thread/ERROR]: Could not pass event",
		recoveredLine,
	} {
		m.observe(line, emit)
	}
	if len(messages) != 0 {
		t.Fatal(messages)
	}
	m.last = healthPoint{Time: time.Now().UnixMilli(), Online: 5, TPS: 16, MSPT: 80, Heap: 2 << 30}
	m.observe("[19:10:00.023] [Paper Watchdog Thread/ERROR]: The server has stopped responding! This is (probably) not a Paper bug.", emit)
	m.observe(crashLine, emit)
	m.observe("[19:10:21] [Server thread/ERROR]: This crash report has been saved to: secret", emit)
	m.observe(recoveredLine, emit)
	m.observe(recoveredLine, emit)
	if len(messages) != 2 || !strings.Contains(messages[0], "watchdog") || !strings.Contains(messages[0], "5 players · 16.00 TPS · 80.00 MSPT · 2.0 GiB") || !strings.Contains(messages[1], "recovered") {
		t.Fatal(messages)
	}
	m.observe("[19:12:01] [Server thread/ERROR]: This crash report has been saved to: secret", emit)
	if len(messages) != 3 || strings.Contains(messages[2], "secret") {
		t.Fatal(messages)
	}
}

func TestCrashOnlySubscription(t *testing.T) {
	app := notificationDashboard(t)
	n := app.notifications
	dir := t.TempDir()
	path := filepath.Join(dir, "latest.log")
	n.console = &paperConsole{logPath: path, pluginsDir: dir}
	var health notificationHealth
	var crashes crashMonitor
	defer crashes.close()
	ctx := t.Context()
	check := func() { n.checkHealth(ctx, &health, &crashes) }
	appendLog := func(lines string) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err = f.WriteString(lines); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.save(ctx, "owner", notificationConfig{Channel: "discord", Webhook: testHook, Events: []string{"crash"}}, false); err != nil {
		t.Fatal(err)
	}
	var sent []string
	n.send = func(_ context.Context, _ notificationConfig, body string) error {
		sent = append(sent, body)
		return nil
	}
	flush := func(want int) {
		t.Helper()
		if err := n.flush(ctx); err != nil || len(sent) != want {
			t.Fatalf("delivery %v: %v", sent, err)
		}
	}
	appendLog(crashLine + "\n")
	check()
	appendLog(crashLine)
	check()
	flush(0)
	appendLog("\n" + crashLine + "\n")
	check()
	check()
	flush(1)
	if !strings.Contains(sent[0], "Server crash") || strings.Count(sent[0], "Server crash") != 1 {
		t.Fatal(sent)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	appendLog(recoveredLine + "\n")
	check()
	flush(2)
	if !strings.Contains(sent[1], "recovered") {
		t.Fatal(sent)
	}
	if runtime.GOOS != "windows" {
		appendLog(crashLine + "\n")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		appendLog(recoveredLine + "\n")
		check()
		flush(3)
		if !strings.Contains(sent[2], "Server crash") || !strings.Contains(sent[2], "recovered") {
			t.Fatal(sent)
		}
	}
}
