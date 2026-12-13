package main

import (
	"bufio"
	_ "embed"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/Crosis47/PaperMCDash/internal/control"
)

//go:embed bridge-installer.py
var installerScript []byte

func (console *paperConsole) bridgeSetup(authenticated bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authenticated || console.terminalSocket == "" {
			writeError(w, http.StatusForbidden, "Enable authenticated native terminal access first")
			return
		}
		if r.URL.Query().Has("download") {
			w.Header().Set("Content-Disposition", "attachment; filename=bridge-installer.py")
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(installerScript)
			return
		}
		info, err := os.Stat(console.terminalSocket + ".install")
		writeJSON(w, 200, map[string]any{"ready": err == nil && info.Mode()&os.ModeSocket != 0, "version": control.Version})
	}
}

func (console *paperConsole) installBridge(authenticated bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authenticated || console.terminalSocket == "" {
			writeError(w, http.StatusForbidden, "Enable authenticated native terminal access first")
			return
		}
		// No client-supplied artifact, version, path or host command.
		if r.Header.Get("X-PaperMCDash-Action") != "install-bridge" || r.ContentLength != 0 {
			writeError(w, http.StatusBadRequest, "Invalid bridge installation request")
			return
		}
		dialer := net.Dialer{Timeout: 3 * time.Second}
		conn, err := dialer.DialContext(r.Context(), "unix", console.terminalSocket+".install")
		if err != nil {
			writeError(w, 503, "Host installer unavailable. Check papermcdash-bridge.socket on the host.")
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(140 * time.Second))
		http.NewResponseController(w).SetWriteDeadline(time.Now().Add(145 * time.Second))
		if _, err = fmt.Fprintln(conn, control.Version); err == nil {
			reply, readErr := bufio.NewReader(io.LimitReader(conn, 64)).ReadString('\n')
			if readErr == nil && reply == "ok\n" {
				writeJSON(w, 200, map[string]string{"version": control.Version})
				return
			}
		}
		writeError(w, 502, "Bridge installation could not be verified. Check journalctl -u 'papermcdash-bridge@*' on the host.")
	}
}
