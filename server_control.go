package main

import (
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/Crosis47/PaperMCDash/internal/control"
	"golang.org/x/mod/semver"
)

func (console *paperConsole) serverControl(authenticated bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authenticated || console.terminalSocket == "" {
			writeError(w, http.StatusForbidden, "Server controls require an authenticated native terminal")
			return
		}
		req := control.Request{Action: "status"}
		if r.Method == http.MethodPost {
			contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if contentType != "application/json" {
				writeError(w, http.StatusUnsupportedMediaType, "Expected JSON")
				return
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF {
				writeError(w, 400, "Invalid server action")
				return
			}
			switch req.Action {
			case "start", "stop", "restart", "wait-empty", "cancel-empty":
			default:
				writeError(w, 400, "Invalid server action")
				return
			}
			if err := req.Validate(); err != nil {
				writeError(w, 400, err.Error())
				return
			}
			if req.Action == "wait-empty" || req.Action == "cancel-empty" {
				report, err := console.currentHealth()
				if err != nil || !report.Live || report.Pending != (req.Action == "cancel-empty") || (!report.Pending && !report.RestartReady) {
					writeError(w, http.StatusConflict, "Check the companion status and Paper restart script before retrying.")
					return
				}
			}
		}
		console.sendControl(w, r, req)
	}
}

func (console *paperConsole) sendControl(w http.ResponseWriter, r *http.Request, req control.Request) {
	dialer := net.Dialer{Timeout: 2 * time.Second}
	conn, err := dialer.DialContext(r.Context(), "unix", console.terminalSocket+".control")
	if err != nil {
		writeError(w, 503, "Control bridge unavailable. Check the paper-terminal service and bridge version.")
		return
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(7 * time.Second))
	var status control.Status
	if json.NewEncoder(conn).Encode(req) != nil || json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&status) != nil {
		writeError(w, 502, "No response from the bridge. Verify server state before retrying.")
		return
	}
	if status.BridgeVersion == "" {
		status.BridgeVersion = "v0.2.0-beta.3"
	}
	writeJSON(w, http.StatusOK, struct {
		control.Status
		UpdateBridge bool   `json:"updateBridge"`
		Interval     string `json:"interval"`
		Reason       string `json:"reason"`
	}{status, semver.Compare(status.BridgeVersion, control.Version) < 0, envOr("PPU_RESTART_INTERVAL", "60"), os.Getenv("PPU_RESTART_REASON")})
}
