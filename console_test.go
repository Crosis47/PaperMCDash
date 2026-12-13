package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestConsoleFollowsReplacementLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "latest.log")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		got, err := readConsoleTail(path)
		if err != nil || got != want {
			t.Fatalf("log length = %d, error = %v, want %q", len(got), err, want)
		}
	}
	write(strings.Repeat("x", consoleTailBytes) + "\nOld startup\n")
	check("Old startup\n")
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	write("New startup\n")
	check("New startup\n")
}

func TestConsoleRequiresAuthenticationForRemoteLogsAndCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "latest.log")
	if err := os.WriteFile(path, []byte("Paper startup"), 0600); err != nil {
		t.Fatal(err)
	}
	app := &dashboard{console: &paperConsole{logPath: path, address: "127.0.0.1:25575"}}
	for _, tc := range []struct {
		name, method, path, password string
		local, signIn                bool
		want                         int
	}{
		{"local log", "GET", "/api/console", "", true, false, http.StatusOK},
		{"remote log without password", "GET", "/api/console", "", false, false, http.StatusForbidden},
		{"remote log before signing in", "GET", "/api/console", "secret", false, false, http.StatusUnauthorized},
		{"remote log after signing in", "GET", "/api/console", "secret", false, true, http.StatusOK},
		{"local command without password", "POST", "/api/console/command", "", true, false, http.StatusForbidden},
		{"remote command before signing in", "POST", "/api/console/command", "secret", false, false, http.StatusUnauthorized},
		{"local suggestions without password", "GET", "/api/console/completions", "", true, false, http.StatusForbidden},
		{"remote suggestions before signing in", "GET", "/api/console/completions", "secret", false, false, http.StatusUnauthorized},
		{"terminal before signing in", "GET", "/api/console/terminal", "secret", false, false, http.StatusUnauthorized},
		{"unconfigured terminal", "GET", "/api/console/terminal", "secret", false, true, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://127.0.0.1"+tc.path, nil)
			if tc.local {
				req.RemoteAddr = "127.0.0.1:1000"
			}
			if tc.signIn {
				req.SetBasicAuth("admin", tc.password)
			}
			rec := httptest.NewRecorder()
			app.routes(tc.password).ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got HTTP %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestTerminalColorPolicy(t *testing.T) {
	for _, tc := range []struct {
		path, socket string
		allowStyles  bool
	}{
		{"/console", "/run/paper-terminal/console.sock", true},
		{"/console", "", false},
		{"/", "/run/paper-terminal/console.sock", false},
		{"/files", "/run/paper-terminal/console.sock", false},
	} {
		app := &dashboard{console: &paperConsole{terminalSocket: tc.socket}}
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.SetBasicAuth("admin", "secret")
		rec := httptest.NewRecorder()
		app.routes("secret").ServeHTTP(rec, req)
		policy := rec.Header().Get("Content-Security-Policy")
		if rec.Code != http.StatusOK ||
			strings.Contains(policy, "style-src-elem 'self' 'unsafe-inline'") != tc.allowStyles ||
			strings.Contains(policy, "style-src-attr 'unsafe-inline'") != tc.allowStyles {
			t.Errorf("GET %s (socket %q): HTTP %d, policy %q", tc.path, tc.socket, rec.Code, policy)
		}
	}
}

func TestTerminalRequiresAuthenticationAndOrigin(t *testing.T) {
	console := &paperConsole{terminalSocket: "/run/paper-terminal/console.sock"}
	if console.validate(false) == nil {
		t.Fatal("unauthenticated native terminal accepted")
	}
	app := &dashboard{console: console}
	for _, origin := range []string{"", "https://other.example"} {
		req := httptest.NewRequest("GET", "https://dashboard.example/api/console/terminal", nil)
		req.SetBasicAuth("admin", "secret")
		req.Header.Set("Origin", origin)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		rec := httptest.NewRecorder()
		app.routes("secret").ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("origin %q returned %d", origin, rec.Code)
		}
	}
}

func TestParseConsoleCompletions(t *testing.T) {
	help := "/time (set|add|query)/list [uuids]/give <targets> <item>\n" +
		"/lp [<args>]/luckperms:lp [<args>]/tp -> teleport/bukkit:? [<args>]/stop/time (set|add|query)"
	want := []consoleCompletion{
		{Name: "bukkit:?"},
		{Name: "give"},
		{Name: "list", Subcommands: []string{"uuids"}},
		{Name: "lp"},
		{Name: "luckperms:lp"},
		{Name: "stop"},
		{Name: "time", Subcommands: []string{"add", "query", "set"}},
		{Name: "tp"},
	}
	if got := parseConsoleCompletions(help); !reflect.DeepEqual(got, want) {
		t.Fatalf("completions = %#v, want %#v", got, want)
	}
}
