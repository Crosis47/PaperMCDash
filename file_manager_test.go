package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadOnlyMountError(t *testing.T) {
	rec := httptest.NewRecorder()
	fileError(rec, &os.PathError{Op: "open", Path: "/private/path", Err: syscall.EROFS})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "read-only") || strings.Contains(rec.Body.String(), "/private/path") {
		t.Fatalf("unexpected mount error: %d %s", rec.Code, rec.Body.String())
	}
}

func TestFileManagerRoutes(t *testing.T) {
	folder := t.TempDir()
	target := filepath.Join(folder, "paper.yml")
	original := "# Keep this comment\r\nfeature: true\r\n"
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(content), 0640); err != nil {
			t.Fatal(err)
		}
	}
	write(target, original)
	write(filepath.Join(folder, "html.txt"), "<script>alert(1)</script>")
	write(filepath.Join(folder, "binary.dat"), "binary\x00data")
	if err := os.Mkdir(filepath.Join(folder, "world"), 0750); err != nil {
		t.Fatal(err)
	}
	external := t.TempDir()
	outside := filepath.Join(external, "outside.yml")
	write(outside, "outside: true\n")
	symlinkErr := os.Symlink(external, filepath.Join(folder, "linked"))
	config, err := json.Marshal(map[string]string{"Server": folder})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := openFileManager(t.Context(), string(config), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.close)
	manager.db, err = openStore(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.db.Close() })
	manager.auth = &oidcAuth{config: oidcConfig{sessionCookie: fileSessionCookie}, sessions: map[string]oidcSession{
		"admin": {role: oidcAdmin, renewedAt: time.Now().Add(-48 * time.Hour)},
	}}
	handler := (&dashboard{files: manager}).routes("")
	send := func(method, action, name, session, body, contentType, version string, remote bool) *httptest.ResponseRecorder {
		t.Helper()
		query := url.Values{"root": {"Server"}, "path": {name}}
		req := httptest.NewRequest(method, "http://localhost/api/files/"+action+"?"+query.Encode(), strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:4321"
		if remote {
			req.RemoteAddr = "198.51.100.10:4321"
		}
		if session != "" {
			req.AddCookie(&http.Cookie{Name: fileSessionCookie, Value: session})
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if version != "" {
			req.Header.Set("If-Match", `"`+version+`"`)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}
	check := func(response *httptest.ResponseRecorder, expected int, fragment string) {
		t.Helper()
		if response.Code != expected || !strings.Contains(response.Body.String(), fragment) {
			t.Fatalf("HTTP %d, body %s; wanted %d containing %q", response.Code, response.Body, expected, fragment)
		}
	}
	version := func(response *httptest.ResponseRecorder) string {
		t.Helper()
		var result struct{ Version string }
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Version == "" {
			t.Fatalf("expected file version in %s: %v", response.Body, err)
		}
		return result.Version
	}
	contents := func(name, expected string) {
		t.Helper()
		content, err := os.ReadFile(filepath.Join(folder, name))
		if err != nil || string(content) != expected {
			t.Fatalf("%s = %q, %v; want %q", name, content, err, expected)
		}
	}
	const binary = "application/octet-stream"
	const yaml = "text/plain; charset=utf-8"
	list := send("GET", "list", "", "", "", "", "", false)
	check(list, 200, `"name":"paper.yml"`)
	if !strings.HasPrefix(list.Body.String(), `[{"name":"world","directory":true`) {
		t.Fatalf("expected directories first: %s", list.Body)
	}
	check(send("GET", "list", "world", "", "", "", "", false), 200, "[]")
	check(send("GET", "list", "", "", "", "", "", true), 403, "")
	check(send("GET", "list", "", "admin", "", "", "", true), 200, "world")
	check(send("GET", "preview", "../outside.yml", "admin", "", "", "", false), 400, "Invalid file path")
	check(send("GET", "preview", "binary.dat", "", "", "", "", false), 415, "UTF-8")
	attachment := send("GET", "download", "html.txt", "", "", "", "", false)
	check(attachment, 200, "<script>alert(1)</script>")
	if attachment.Header().Get("Content-Disposition") != "attachment; filename=html.txt" {
		t.Fatal("download was not presented as an attachment")
	}
	if symlinkErr == nil {
		if strings.Contains(list.Body.String(), "linked") {
			t.Fatal("directory symlink appeared in listing")
		}
		for _, action := range []string{"preview", "download"} {
			check(send("GET", action, "linked/outside.yml", "admin", "", "", "", false), 400, "")
		}
		check(send("PUT", "upload", "linked/outside.yml", "admin", "updated", binary, "", false), 400, "")
		check(send("POST", "folder", "linked/new", "admin", "", "", "", false), 400, "")
	} else {
		t.Logf("Could not create a symlink on this host: %v", symlinkErr)
	}

	for _, session := range []string{"", "not-an-admin"} {
		check(send("POST", "folder", "new", session, "", "", "", false), 403, "Sign in")
		check(send("PUT", "upload", "new.txt", session, "new", binary, "", false), 403, "Sign in")
		check(send("PUT", "yaml", "paper.yml", session, original, yaml, "version", false), 403, "Sign in")
	}
	check(send("POST", "folder", "world/region", "admin", "", "", "", false), 201, "created")
	check(send("GET", "list", "world/region", "admin", "", "", "", false), 200, "[]")
	check(send("POST", "folder", "world/region", "admin", "", "", "", false), 409, "already")
	check(send("POST", "folder", "paper.yml", "admin", "", "", "", false), 409, "already")
	check(send("POST", "folder", "../new", "admin", "", "", "", false), 400, "Invalid")
	check(send("PUT", "upload", "world/new.txt", "admin", "fresh contents", binary, "", false), 200, "")
	contents("world/new.txt", "fresh contents")

	firstConflict := send("PUT", "upload", "paper.yml", "admin", "replacement", binary, "", false)
	check(firstConflict, 409, `"name":"paper.yml"`)
	contents("paper.yml", original) // Canceling requires no request and leaves the file in place.
	changed := "feature: external\n"
	write(target, changed)
	secondConflict := send("PUT", "upload", "paper.yml", "admin", "replacement", binary, version(firstConflict), false)
	check(secondConflict, 409, `"name":"paper.yml"`)
	contents("paper.yml", changed)
	check(send("PUT", "upload", "paper.yml", "admin", original, binary, version(secondConflict), false), 200, "")

	opened := send("GET", "preview", "paper.yml", "admin", "", "", "", false)
	check(opened, 200, `"editable":true`)
	check(send("POST", "yaml/validate", "paper.yml", "", original, yaml, "", false), 403, "Sign in")
	check(send("POST", "yaml/validate", "paper.yml", "admin", "feature: [", yaml, "", false), 200, `"valid":false`)
	check(send("POST", "yaml/validate", "paper.yml", "admin", "feature: changed", yaml, "", false), 200, `"valid":true`)
	contents("paper.yml", original)
	check(send("PUT", "yaml", "paper.yml", "admin", "root:\n  first: 1\n x: 2", yaml, version(opened), false), 422, "line ")
	contents("paper.yml", original)
	revised := strings.Replace(original, "true", "false", 1)
	saved := send("PUT", "yaml", "paper.yml", "admin", revised, yaml, version(opened), false)
	check(saved, 200, "")
	check(send("GET", "versions", "paper.yml", "", "", "", "", false), 403, "Sign in")
	check(send("GET", "versions", "paper.yml", "admin", "", "", "", false), 200, `"id":1`)
	var backup string
	if err := manager.db.QueryRow("SELECT content FROM file_versions WHERE id=1").Scan(&backup); err != nil || backup != original {
		t.Fatalf("backup %q: %v", backup, err)
	}
	write(filepath.Join(folder, "latest.log"), "log")
	check(send("PUT", "edit", "latest.log", "admin", "change", yaml, "x", false), 400, "editable")
	write(filepath.Join(folder, "server.ini"), "[server]\nport=2000")
	ini := send("GET", "preview", "server.ini", "admin", "", "", "", false)
	check(ini, 200, `"format":"ini"`)
	check(send("PUT", "edit", "server.ini", "admin", "[bad", yaml, version(ini), false), 422, "line 1")
	check(send("PUT", "edit", "server.ini", "admin", "[server]\nport=3000", yaml, version(ini), false), 200, "version")
	contents("server.ini", "[server]\nport=3000")
	script := filepath.Join(folder, "start.sh")
	const initialScript = "#!/usr/bin/env bash\nargs=(--nogui)\n"
	write(script, initialScript)
	if err := os.Chmod(script, 0750); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(script)
	if err != nil {
		t.Fatal(err)
	}
	openedScript := send("GET", "preview", "start.sh", "admin", "", "", "", false)
	check(openedScript, 200, "\"format\":\"bash\"")
	check(send("PUT", "edit", "start.sh", "admin", "#!/bin/bash\nif true; then\n", yaml, version(openedScript), false), 422, "line 2")
	contents("start.sh", initialScript)
	revisedScript := "#!/bin/bash\r\nargs=(--nogui)\r\necho \"$@\"\r\n"
	check(send("PUT", "edit", "start.sh", "admin", revisedScript, yaml, version(openedScript), false), 200, "version")
	contents("start.sh", revisedScript)
	if after, err := os.Stat(script); err != nil || after.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("script permissions changed: %v", err)
	}
	contents("paper.yml", revised)
	check(send("PUT", "yaml", "paper.yml", "admin", original, yaml, version(saved), false), 200, "")
	contents("paper.yml", original)
	write(target, changed)
	check(send("PUT", "yaml", "paper.yml", "admin", revised, yaml, version(saved), false), 409, "changed on disk")
	contents("paper.yml", changed)
	if info, err := os.Stat(target); err != nil || info.Mode().Perm()&0007 != 0 && os.PathSeparator != '\\' {
		t.Fatalf("replacement did not preserve mode: %v, %v", info, err)
	}
	if entries, err := os.ReadDir(folder); err != nil {
		t.Fatal(err)
	} else {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), fileTempPrefix) {
				t.Fatalf("temporary upload left on disk: %s", entry.Name())
			}
		}
	}
}

func TestEditorRetention(t *testing.T) {
	db, err := openStore(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager := fileManager{db: db}
	for i := range 23 {
		for range 2 {
			if err := manager.backupText(t.Context(), "root", "config.ini", []byte(strings.Repeat("x", i))); err != nil {
				t.Fatal(err)
			}
		}
	}
	var count, shortest, longest int
	err = db.QueryRow("SELECT COUNT(*), MIN(length(content)), MAX(length(content)) FROM file_versions").Scan(&count, &shortest, &longest)
	if err != nil || count != 20 || shortest != 3 || longest != 22 {
		t.Fatalf("retained %d versions, lengths %d to %d: %v", count, shortest, longest, err)
	}
}

func TestScriptFormat(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"start.sh", "#!/bin/sh\n", "shell"},
		{"start.sh", "#!/usr/bin/env -S bash -e\r\n", "bash"},
		{"scripts/start.SH", "#!/bin/bash -eu\n", "bash"},
		{"start.bash", "", "bash"},
		{"home/.bashrc", "", "bash"},
		{"home/.profile", "", "shell"},
		{"plugin.jar", "#!/bin/bash\n", ""},
	} {
		if got := scriptFormat(editorFormat(tc.name), tc.body); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestEditorSyntax(t *testing.T) {
	for _, test := range []struct{ format, valid, invalid string }{
		{"json", `{"x":1}`, `{"x":1,}`},
		{"jsonc", "// notes\n{\"a\":1,}", "/* incomplete"},
		{"toml", "[server]\nport = 25565", "[broken"},
		{"ini", "; config\n[server]\nport=25565", "[broken"},
		{"shell", "#!/bin/sh\nif test -f paper.jar; then echo ready; fi\n", "args=(one two)"},
		{"bash", "args=(one two)\n[[ -n \"$1\" ]] && echo ok\n", "args=(one two"},
		{"xml", "<server/>", "<one/><two/>"},
		{"hocon", "server { port = 25565 }", "server { port = }"},
		{"hocon", "include required(file(\"defaults.conf\"))\nport = ${?PORT}", "server {"},
		{"properties", `key=\u00a7`, `key=\uZZZZ`},
	} {
		t.Run(test.format, func(t *testing.T) {
			if err := syntaxErrorFor(test.format, test.valid); err != nil {
				t.Error(err)
			}
			if err := syntaxErrorFor(test.format, test.invalid); err == nil {
				t.Errorf("accepted %q", test.invalid)
			}
		})
	}
}

func TestFileActions(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	config, _ := json.Marshal(map[string]string{"Source": src, "Target": dst})
	auth := &oidcAuth{config: oidcConfig{sessionCookie: fileSessionCookie}, sessions: map[string]oidcSession{
		"admin": {role: oidcAdmin, renewedAt: time.Now()},
	}}
	manager, err := openFileManager(t.Context(), string(config), auth)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.close()
	mux := http.NewServeMux()
	manager.registerRoutes(mux, true)
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.yml", "first")
	write("b.yml", "second")
	if err := os.Mkdir(filepath.Join(src, "folder"), 0700); err != nil {
		t.Fatal(err)
	}
	write("folder/inner", "nested")
	list := func() map[string]string {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/files/list?root=Source", nil))
		var entries []fileEntry
		if err := json.Unmarshal(w.Body.Bytes(), &entries); err != nil {
			t.Fatal(err)
		}
		result := map[string]string{}
		for _, entry := range entries {
			result[entry.Name] = entry.Revision
		}
		return result
	}
	revisions := list()
	send := func(action, source, root, parent, name, session string, want int) {
		t.Helper()
		q := url.Values{"root": {"Source"}, "path": {source}, "toRoot": {root}, "toPath": {parent}, "name": {name}}
		r := httptest.NewRequest("POST", "/api/files/"+action+"?"+q.Encode(), nil)
		r.Header.Set("If-Match", `"`+revisions[source]+`"`)
		r.AddCookie(&http.Cookie{Name: fileSessionCookie, Value: session})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %q: got %d %s, want %d", action, source, w.Code, w.Body.String(), want)
		}
	}
	for _, action := range []string{"rename", "copy", "move", "delete"} {
		send(action, "a.yml", "Target", "", "copy", "", 403)
		send(action, ".", "Target", "", "copy", "admin", 400)
		send(action, "../other", "Target", "", "copy", "admin", 400)
	}
	send("copy", "a.yml", "Target", "../bad", "copy", "admin", 400)
	send("copy", "folder", "Source", "folder", "loop", "admin", 400)
	send("copy", "folder", "Target", "", "new", "admin", 200)
	send("copy", "a.yml", "Target", "new", "copy", "admin", 200)
	send("copy", "b.yml", "Target", "new", "copy", "admin", 409)
	send("rename", "a.yml", "", "", "../bad", "admin", 400)
	send("rename", "a.yml", "", "", "b.yml", "admin", 409)
	send("delete", "folder", "", "", "", "admin", 409)
	send("rename", "folder", "", "", "renamed", "admin", 200)
	send("rename", "b.yml", "", "", "c.yml", "admin", 200)
	write("a.yml", "changed")
	send("move", "a.yml", "Source", "renamed", "", "admin", 409)
	send("delete", "a.yml", "", "", "", "admin", 409)
	revisions = list()
	send("delete", "c.yml", "", "", "", "admin", 200)
	if _, err := os.Stat(filepath.Join(src, "c.yml")); !os.IsNotExist(err) {
		t.Fatalf("expected deleted file, got %v", err)
	}
	for name, want := range map[string]string{
		filepath.Join(src, "a.yml"): "changed", filepath.Join(src, "renamed", "inner"): "nested",
		filepath.Join(dst, "new", "copy"): "first", filepath.Join(dst, "new", "inner"): "nested",
	} {
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
	write("move.txt", "original")
	write("renamed/move.txt", "existing")
	if err := os.MkdirAll(filepath.Join(src, "sub", "child"), 0700); err != nil {
		t.Fatal(err)
	}
	write("sub/child/test", "nested")
	revisions = list()
	send("move", "move.txt", "Source", "renamed", "", "admin", 409)
	send("move", "move.txt", "Target", "", "", "admin", 400)
	send("move", "move.txt", "Source", "../bad", "", "admin", 400)
	send("move", "sub", "Source", "sub/child", "", "admin", 400)
	send("move", "move.txt", "Source", "sub/child", "", "admin", 200)
	revisions = list()
	send("move", "sub", "Source", "renamed", "", "admin", 200)
	for _, name := range []string{"move.txt", "sub"} {
		if _, err := os.Stat(filepath.Join(src, name)); !os.IsNotExist(err) {
			t.Fatalf("expected %q to be moved, got %v", name, err)
		}
	}
	for name, want := range map[string]string{
		"renamed/move.txt": "existing", "renamed/sub/child/move.txt": "original", "renamed/sub/child/test": "nested",
	} {
		if got, err := os.ReadFile(filepath.Join(src, name)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
	if err := os.Symlink(dst, filepath.Join(src, "renamed", "link")); err == nil {
		revisions = list()
		send("copy", "renamed", "Target", "", "blocked", "admin", 400)
		entries, err := os.ReadDir(dst)
		if err != nil || len(entries) != 1 {
			t.Errorf("partial copy left behind: %v %v", entries, err)
		}
	}
}
