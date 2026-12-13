package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// The host bridge owns the tmux target. Browser input is just terminal bytes.
func (app *dashboard) terminal(authenticated bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authenticated || app.console.terminalSocket == "" {
			writeError(w, http.StatusForbidden, "Native terminal requires dashboard authentication and a configured bridge")
			return
		}
		// Accept also checks the origin against the dashboard host.
		if r.Header.Get("Origin") == "" {
			writeError(w, http.StatusForbidden, "Missing terminal origin")
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		ws.SetReadLimit(16 << 10)
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		if app.ctx != nil {
			stop := context.AfterFunc(app.ctx, cancel)
			defer stop()
		}
		dialer := net.Dialer{Timeout: 3 * time.Second}
		bridge, err := dialer.DialContext(ctx, "unix", app.console.terminalSocket)
		if err != nil {
			ws.Close(websocket.StatusTryAgainLater, "Bridge unavailable")
			return
		}
		defer bridge.Close()
		context.AfterFunc(ctx, func() { bridge.Close() })
		bridge.SetReadDeadline(time.Now().Add(5 * time.Second))
		reader := bufio.NewReader(bridge)
		header, err := reader.ReadSlice('\n')
		var cols, rows int
		if err == nil {
			_, err = fmt.Sscan(string(header), &cols, &rows)
		}
		if err != nil || cols < 1 || rows < 1 || cols > 1000 || rows > 500 {
			ws.Close(websocket.StatusTryAgainLater, "Paper pane unavailable")
			return
		}
		bridge.SetReadDeadline(time.Time{})
		if err = ws.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf("[%d,%d]", cols, rows))); err != nil {
			return
		}
		go func() {
			defer cancel()
			for {
				kind, input, err := ws.Read(ctx)
				if err != nil || kind != websocket.MessageBinary {
					return
				}
				if app.oidc != nil && app.oidc.sessionRole(r) != oidcAdmin {
					return
				}
				bridge.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if _, err = bridge.Write(input); err != nil {
					return
				}
			}
		}()
		go func() {
			defer cancel()
			tick := time.NewTicker(15 * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if app.oidc != nil && app.oidc.sessionRole(r) != oidcAdmin {
						return
					}
					ping, stop := context.WithTimeout(ctx, 5*time.Second)
					err := ws.Ping(ping)
					stop()
					if err != nil {
						return
					}
				}
			}
		}()
		buffer := make([]byte, 32<<10)
		for {
			n, err := reader.Read(buffer)
			if n > 0 && ws.Write(ctx, websocket.MessageBinary, buffer[:n]) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}
}
