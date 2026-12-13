package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/Crosis47/PaperMCDash/internal/control"
)

func TestBridgeInstallRequiresAdminIntent(t *testing.T) {
	console := &paperConsole{terminalSocket: "/run/paper-terminal/console.sock"}
	for _, authenticated := range []bool{false, true} {
		req := httptest.NewRequest("POST", "/api/console/bridge-install", nil)
		rec := httptest.NewRecorder()
		console.installBridge(authenticated)(rec, req)
		want := http.StatusForbidden
		if authenticated {
			want = http.StatusBadRequest
		}
		if rec.Code != want {
			t.Fatalf("expected %d, got %d", want, rec.Code)
		}
	}
}

func TestBridgeUpdateStatus(t *testing.T) {
	previous := control.Version
	control.Version = "v0.2.0-beta.4"
	defer func() { control.Version = previous }()
	console := &paperConsole{terminalSocket: filepath.Join(t.TempDir(), "bridge")}
	socket, err := net.Listen("unix", console.terminalSocket+".control")
	if err != nil {
		t.Skipf("Unix socket unavailable: %v", err)
	}
	defer socket.Close()
	for _, version := range []string{"", "v0.2.0-beta.3", "v0.2.0-beta.4", "v0.2.0-beta.10"} {
		go func() {
			conn, err := socket.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			var request control.Request
			if json.NewDecoder(conn).Decode(&request) == nil {
				json.NewEncoder(conn).Encode(control.Status{State: "stopped", CanStart: true, BridgeVersion: version})
			}
		}()
		rec := httptest.NewRecorder()
		console.serverControl(true)(rec, httptest.NewRequest("GET", "/api/console/server", nil))
		var result struct{ UpdateBridge, CanStart bool }
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || !result.CanStart || result.UpdateBridge != (version == "" || version == "v0.2.0-beta.3") {
			t.Fatalf("version %q: %s", version, rec.Body)
		}
	}
}
