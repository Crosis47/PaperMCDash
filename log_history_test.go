package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPlainArchiveTimes(t *testing.T) {
	content := "[25:01:02] invalid\n[08:15:01] start\n[08:20:32] end\n" +
		strings.Repeat("x", 4096) + "[12:00:00] continuation\nstack trace"
	got, err := archiveTimes(t.Context(), strings.NewReader(content), false)
	if err != nil || got != (logTimes{Start: "08:15:01", End: "08:20:32"}) {
		t.Fatalf("unexpected range %+v, error %v", got, err)
	}
}

func TestLogHistory(t *testing.T) {
	dir := t.TempDir()
	name := "2026-12-13-10.log.gz"
	file, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	compressed := gzip.NewWriter(file)
	content := "startup\n[23:59:40] start\n" + strings.Repeat("界", historyPageSize/3+2) + "\n[00:01:23.456] shutdown"
	if _, err := compressed.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{"2026-12-13-9.log", "2026-12-12-1.log.gz", "secrets.txt", "debug.log"} {
		if err := os.WriteFile(filepath.Join(dir, other), []byte("plain"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	app := &dashboard{console: &paperConsole{logPath: filepath.Join(dir, "latest.log")}}
	handler := app.routes("")
	get := func(path string, local bool, code int) string {
		t.Helper()
		req := httptest.NewRequest("GET", "http://127.0.0.1/api/console/logs"+path, nil)
		if local {
			req.RemoteAddr = "127.0.0.1:1234"
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != code {
			t.Fatalf("%s: HTTP %d, want %d", path, rec.Code, code)
		}
		return strings.TrimSpace(rec.Body.String())
	}
	get("", false, 403)
	get("/"+name, false, 403)
	get("/debug.log", true, 404)
	get("/2026-12-12-1.log.gz", true, 422)
	get("/"+name+"?offset=-1", true, 400)
	get("/"+name+"?range=1", false, 403)
	get("/2026-12-12-1.log.gz?range=1", true, 422)
	if got := get("/"+name+"?range=1", true, 200); got != `{"start":"23:59:40","end":"00:01:23"}` {
		t.Fatal(got)
	}
	if got := get("/2026-12-13-9.log?range=1", true, 200); got != `{"start":"","end":""}` {
		t.Fatal(got)
	}
	if got := get("", true, 200); got != `["2026-12-13-10.log.gz","2026-12-13-9.log","2026-12-12-1.log.gz"]` {
		t.Fatal(got)
	}
	var result strings.Builder
	for {
		var page struct {
			Output string
			More   bool
			Next   int
		}
		body := get(fmt.Sprintf("/%s?offset=%d", name, result.Len()), true, 200)
		if err := json.Unmarshal([]byte(body), &page); err != nil {
			t.Fatal(err)
		}
		if !utf8.ValidString(page.Output) || len(page.Output) > historyPageSize || page.More && len(page.Output) == 0 {
			t.Fatal("invalid page")
		}
		result.WriteString(page.Output)
		if page.Next != result.Len() {
			t.Fatal("incorrect next offset")
		}
		if !page.More {
			break
		}
	}
	if result.String() != content {
		t.Fatal("archive changed across pages")
	}
	if got := get("/"+name+"?search=SHUTDOWN", true, 200); !strings.Contains(got, "shutdown") || strings.Contains(got, "startup") {
		t.Fatal("search did not reach the end of the compressed log")
	}
	if got := get("/"+name+"?rule=line:like:%25SHUTDOWN&rule=line:not-like:start", true, 200); !strings.Contains(got, "shutdown") || strings.Contains(got, "startup") {
		t.Fatal("archive filters did not reach the last page")
	}
	get("/"+name+"?rule=message:invalid:text", true, 400)
	const live = "[12:10:00] [Server thread/INFO]: Spawn loaded\n[12:10:01] [Server thread/WARN]: Spawn delayed\n[12:10:02] [Server thread/ERROR]: Spawn failed\n"
	writeFile(t, dir, "latest.log", []byte(strings.Repeat("old line\n", historyPageSize/8)+live))
	get("/latest.log", false, 403)
	if got := get("", true, 200); !strings.HasPrefix(got, `["latest.log",`) {
		t.Fatal(got)
	}
	var filtered struct {
		Output string
		Next   int
		More   bool
	}
	check := func(query string) {
		t.Helper()
		if err := json.Unmarshal([]byte(get("/latest.log?"+query, true, 200)), &filtered); err != nil {
			t.Fatal(err)
		}
	}
	check("tail=1")
	if !strings.HasSuffix(filtered.Output, live) || filtered.More || len(filtered.Output) > historyPageSize {
		t.Fatal("latest tail missing")
	}
	check("search=spawn&hide=INFO&exclude=DELAYED")
	if filtered.Output != "[12:10:02] [Server thread/ERROR]: Spawn failed\n" || filtered.More {
		t.Fatalf("wrong filtered result %+v", filtered)
	}
	check("tail=1&rule=level:equal:ERROR&rule=message:equal:spawn+loaded&match=any&hide=WARN")
	if filtered.Output != "[12:10:00] [Server thread/INFO]: Spawn loaded\n[12:10:02] [Server thread/ERROR]: Spawn failed\n" {
		t.Fatalf("wrong match-any result %q", filtered.Output)
	}
	check("rule=message:like:spawn&rule=level:not-equal:INFO&rule=message:not-ends:delayed")
	if filtered.Output != "[12:10:02] [Server thread/ERROR]: Spawn failed\n" {
		t.Fatalf("wrong match-all result %q", filtered.Output)
	}
	check("hide=WARN&hide=ERROR")
	if !filtered.More || filtered.Next == 0 {
		t.Fatal("missing next page")
	}
	check(fmt.Sprintf("hide=WARN&hide=ERROR&offset=%d", filtered.Next))
	if filtered.More || !strings.HasSuffix(filtered.Output, "Spawn loaded\n") {
		t.Fatal("invalid filtered cursor")
	}
}

func TestLogRuleOperators(t *testing.T) {
	const line = "[12:34:56.123] [Server thread/INFO]: [VoidGen] World: spawn loaded.\r\n"
	for encoded, want := range map[string]bool{
		"line:equal:" + strings.TrimSpace(line): true,
		"plugin:equal:VOIDGEN":                  true,
		"plugin:not-equal:voidgen":              false,
		"message:equal:World: spawn loaded.":    true,
		"message:equal:spawn":                   false,
		"message:not-equal:spawn":               true,
		"message:like:SPAWN":                    true,
		"message:like:world%sp_wn%":             true,
		"message:not-like:%sp_wn%":              false,
		"message:not-like:failed":               true,
		"message:like:%[a-z]%":                  false,
		"message:starts:world:":                 true,
		"message:not-starts:world":              false,
		"message:ends:loaded.":                  true,
		"message:not-ends:loaded.":              false,
		"level:equal:info":                      true,
	} {
		rules, err := parseLogRules([]string{encoded})
		if err != nil || (logFilter{rules: rules}).matches([]byte(line)) != want {
			t.Errorf("rule %q, expected %v, err %v", encoded, want, err)
		}
	}
}
