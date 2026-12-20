package main

import (
	"compress/gzip"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestErrorsAndCrashes(t *testing.T) {
	dir := t.TempDir()
	logs := filepath.Join(dir, "latest.log")
	const sample = "[10:01:02] [Server thread/ERROR]: [Example] Task #18 failed\njava.lang.IllegalArgumentException: bad config\n\tat example.run(example.java:1)\n" +
		"[10:02:00] [Server thread/INFO]: <someone> [ERROR] not an error\n" +
		"[10:03:00] [Server thread/WARN]: [Example] Slow command\n" +
		"[10:04:01] [Server thread/ERROR]: [Example] Task #29 failed\njava.lang.IllegalArgumentException: bad config\n\tat example.run(example.java:2)\n" +
		"[10:05:01] [Server thread/ERROR]: [Example] Task #30 failed\njava.lang.NullPointerException: missing\n" +
		"[10:06:02] [Server thread/ERROR]: Could not pass event PlayerJoinEvent to Example v1\n" +
		"[10:07:02] [Server thread/ERROR]: java.lang.IllegalStateException: bad\n" +
		"[10:08:02] [Server thread/ERROR]: java.lang.IllegalStateException: bad"
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("latest.log", sample)
	const report = "crash-2026-12-20_11.11.11-server.txt"
	write(report, "Crash report <example>")
	write("secret.txt", "private")
	archive := "2026-12-19-1.log.gz"
	f, err := os.Create(filepath.Join(dir, archive))
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	if _, err := gz.Write([]byte(sample)); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	app := &dashboard{console: &paperConsole{logPath: logs, crashDir: dir}}
	h := app.routes("")
	get := func(path string, code int) string {
		req := httptest.NewRequest("GET", "http://localhost"+path, nil)
		req.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != code {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	for _, name := range []string{"latest.log", archive} {
		var result errorSummary
		if err := json.Unmarshal([]byte(get("/api/console/logs/"+name+"?errors=1", 200)), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Groups) != 5 || result.Partial {
			t.Fatalf("unexpected groups %v", result)
		}
		first := result.Groups[0]
		if first.Count != 2 || first.First != "10:01:02" || first.Last != "10:04:01" || first.Source != "Example" || !strings.Contains(first.Example, "example.java:2") || result.Groups[1].Count != 2 || result.Groups[4].Source != "Example" {
			t.Fatalf("incorrect grouping %+v", first)
		}
	}
	if names := strings.TrimSpace(get("/api/console/crashes", 200)); names != "[\""+report+"\"]" {
		t.Fatal(names)
	}
	if !strings.Contains(get("/api/console/crashes/"+report, 200), "Crash report") {
		t.Fatal("report not returned")
	}
	get("/api/console/crashes/secret.txt", 404)
	get("/api/console/logs/secret.txt?errors=1", 404)
	if err := os.Symlink(filepath.Join(dir, "secret.txt"), filepath.Join(dir, "crash-2026-12-21_11.11.11-server.txt")); err == nil {
		get("/api/console/crashes/crash-2026-12-21_11.11.11-server.txt", 404)
	}
	for _, path := range []string{"/api/console/crashes", "/api/console/logs/latest.log?errors=1"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 403 {
			t.Fatalf("remote %s returned %d", path, w.Code)
		}
	}
	if strings.Contains(get("/", 200), "id=\"update-attempts\"") || !strings.Contains(get("/updates/history", 200), "id=\"update-attempts\"") || !strings.Contains(get("/errors", 200), "id=\"error-rows\"") {
		t.Fatal("dashboard sections misplaced")
	}
}

func TestErrorScanLimitsAndCauses(t *testing.T) {
	const header = "[09:12:00] [Server thread/ERROR]: [Demo] Event failed\njava.lang.RuntimeException: wrapped\n"
	file, err := os.CreateTemp(t.TempDir(), "latest")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	content := strings.Repeat("x", 70000) + "\n" +
		header + "Caused by: java.lang.IllegalStateException: stopped\n" +
		header + "Caused by: java.io.IOException: missing\n" +
		header + "Caused by: java.io.IOException: missing\n" + strings.Repeat("  at plugin.handler\n", 800)
	if _, err := file.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	summary, err := aggregateLog(t.Context(), file, int64(len(content)), false)
	if err != nil || !summary.Partial || len(summary.Groups) != 2 || summary.Groups[0].Count != 2 ||
		!strings.Contains(summary.Groups[0].Example, "example shortened") {
		t.Fatalf("unexpected scan %+v, %v", summary, err)
	}
}
