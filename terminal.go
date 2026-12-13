package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/Crosis47/PaperMCDash/internal/control"
	"github.com/coder/websocket"
)

// Never send protocol negotiation or resize commands to a legacy keystroke socket.
func openTerminal(ctx context.Context, path string) (net.Conn, *bufio.Reader, bool, error) {
	dialer := net.Dialer{Timeout: 3 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", path+".control")
	if err == nil {
		conn.SetDeadline(time.Now().Add(4 * time.Second))
		reader := bufio.NewReader(conn)
		if json.NewEncoder(conn).Encode(control.Request{Action: "terminal"}) == nil {
			if reply, err := reader.ReadSlice('\n'); err == nil && string(reply) == "fit\n" {
				conn.SetDeadline(time.Time{})
				return conn, reader, true, nil
			}
		}
		conn.Close()
	}
	conn, err = dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, nil, false, err
	}
	return conn, bufio.NewReader(conn), false, nil
}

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
		bridge, reader, fit, err := openTerminal(ctx, app.console.terminalSocket)
		if err != nil {
			ws.Close(websocket.StatusTryAgainLater, "Bridge unavailable")
			return
		}
		defer bridge.Close()
		context.AfterFunc(ctx, func() { bridge.Close() })
		bridge.SetReadDeadline(time.Now().Add(5 * time.Second))
		header, err := reader.ReadSlice('\n')
		var cols, rows, snapshot int
		if err == nil && fit {
			_, err = fmt.Sscan(string(header), &cols, &rows, &snapshot)
		} else if err == nil {
			_, err = fmt.Sscan(string(header), &cols, &rows)
		}
		if err != nil || cols < 1 || rows < 1 || cols > 1000 || rows > 500 || fit && (snapshot <= 0 || snapshot > 32<<20) {
			ws.Close(websocket.StatusTryAgainLater, "Paper pane unavailable")
			return
		}
		if err = ws.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf("[%d,%d,%t]", cols, rows, fit))); err != nil {
			return
		}
		if fit {
			writer, err := ws.Writer(ctx, websocket.MessageBinary)
			if err != nil {
				return
			}
			if _, err := io.CopyN(writer, reader, int64(snapshot)); err != nil || writer.Close() != nil {
				return
			}
		}
		bridge.SetReadDeadline(time.Time{})
		go func() {
			defer cancel()
			encoder := json.NewEncoder(bridge)
			for {
				kind, input, err := ws.Read(ctx)
				if err != nil {
					return
				}
				if app.oidc != nil && app.oidc.sessionRole(r) != oidcAdmin {
					return
				}
				bridge.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if kind == websocket.MessageText {
					var size struct{ Cols, Rows int }
					if !fit || json.Unmarshal(input, &size) != nil {
						return
					}
					frame := control.TerminalInput{Cols: size.Cols, Rows: size.Rows}
					if !frame.ValidSize() || encoder.Encode(frame) != nil {
						return
					}
				} else if len(input) == 0 {
					continue
				} else if fit {
					if encoder.Encode(control.TerminalInput{Keys: input}) != nil {
						return
					}
				} else if _, err = bridge.Write(input); err != nil {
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
