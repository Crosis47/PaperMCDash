package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const loginPrefix = "[12:34:56] [Server thread/INFO]: "
const deniedJoin = loginPrefix + "Disconnecting New_Player (/192.0.2.1:12345): You are not whitelisted on this server!"
const deniedAgain = loginPrefix + "GameProfile[id=abc, name=New_Player, properties={}] (/192.0.2.1:12345) lost connection: You are not whitelisted on this server!"

func TestDeniedPlayer(t *testing.T) {
	for line, want := range map[string]string{
		deniedJoin:  "New_Player",
		deniedAgain: "New_Player",
		"[12:44:56.233] [User Authenticator #2/INFO]: Disconnecting com.mojang.authlib.GameProfile@abc[id=abc,name=.Beta_2,properties={textures=[abc]}] (/[2001:db8::1]:5678): §cYou are not white-listed on this server!\r\n": ".Beta_2",
		"[08:10:10 INFO]: Example lost connection: You are not on the whitelist.":                    "Example",
		loginPrefix + "192.0.2.1 lost connection: Not whitelisted":                                   "",
		"[08:10:10] [INFO]: Example lost connection: You are not on the whitelist.":                  "Example",
		loginPrefix + ".Example Player#1234 lost connection: multiplayer.disconnect.not_whitelisted": ".Example Player#1234",
		loginPrefix + "<Steve> Disconnecting Alex: You are not whitelisted!":                         "",
		loginPrefix + "[Chat] Alex lost connection: Not whitelisted":                                 "",
		loginPrefix + "Alex issued server command: /whitelist add Bob":                               "",
		loginPrefix + "Disconnecting /192.0.2.1:12345: You are not whitelisted!":                     "",
		loginPrefix + "Alex lost connection: Timed out":                                              "",
		loginPrefix + "Disconnecting Alex: You are banned from this server!":                         "",
		loginPrefix + "Alex joined the game":                                                         "",
	} {
		if got := deniedPlayer(line); got != want {
			t.Errorf("%q got %q, want %q", line, got, want)
		}
	}
}

func TestWhitelistLogFilter(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "latest.log")
	data := []byte(loginPrefix + "Someone joined the game\n" + deniedJoin + "\n" + loginPrefix + ".Bedrock lost connection: Not whitelisted\n")
	if err := os.WriteFile(log, data, 0600); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	if _, err := gz.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	const name = "2026-12-18-1.log.gz"
	if err := os.WriteFile(filepath.Join(dir, name), archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	handler := (&dashboard{console: &paperConsole{logPath: log}}).routes("")
	for path, want := range map[string]string{
		"latest.log?whitelist=1":                       "New_Player,.Bedrock",
		"latest.log?whitelist=1&tail=1&search=bedrock": ".Bedrock",
		name + "?whitelist=1&exclude=bedrock":          "New_Player",
		name + "?whitelist=1&hide=INFO":                "",
	} {
		req := httptest.NewRequest("GET", "http://127.0.0.1/api/console/logs/"+path, nil)
		req.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var result struct {
			Output  string
			Players []string
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || strings.Join(result.Players, ",") != want || strings.Contains(result.Output, "Someone") || strings.Count(result.Output, "\n") != len(result.Players) {
			t.Errorf("%s: %s", path, w.Body)
		}
	}
}

func TestWhitelistOnlySubscription(t *testing.T) {
	app := notificationDashboard(t)
	n := app.notifications
	dir := t.TempDir()
	path := filepath.Join(dir, "latest.log")
	n.console = &paperConsole{logPath: path, pluginsDir: dir}
	ctx := t.Context()
	var h notificationHealth
	var m crashMonitor
	defer m.close()
	check := func() { n.checkHealth(ctx, &h, &m) }
	if err := n.save(ctx, "admin", notificationConfig{Channel: "discord", Webhook: testHook, Events: []string{"whitelist"}, PlayerFilter: "new_player"}, false); err != nil {
		t.Fatal(err)
	}
	var sent string
	n.send = func(_ context.Context, _ notificationConfig, body string) error { sent += body; return nil }
	if err := os.WriteFile(path, []byte(deniedJoin+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check()
	if err := n.flush(ctx); err != nil || sent != "" {
		t.Fatal("historical alert", sent, err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(deniedJoin + "\n" + deniedAgain + "\n" + loginPrefix + "Other lost connection: Not whitelisted\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	check()
	check()
	if err := n.flush(ctx); err != nil || strings.Count(sent, "New_Player") != 1 || strings.Contains(sent, "Other") || strings.Contains(sent, "192.0.") || !strings.Contains(sent, "not whitelisted") {
		t.Fatal(sent, err)
	}
	m.whitelistAlert("New_Player", time.Now().Add(61*time.Second))
	if err := n.flush(ctx); err != nil || strings.Count(sent, "New_Player") != 2 {
		t.Fatal(sent, err)
	}
}
