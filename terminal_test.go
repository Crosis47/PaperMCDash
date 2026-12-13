package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Crosis47/PaperMCDash/internal/control"
	"github.com/coder/websocket"
)

func TestTerminalResizeProtocol(t *testing.T) {
	path := filepath.Join(t.TempDir(), "term")
	listener, err := net.Listen("unix", path+".control")
	if err != nil {
		t.Skipf("Unix socket unavailable: %v", err)
	}
	defer listener.Close()
	app := &dashboard{console: &paperConsole{terminalSocket: path}}
	server := httptest.NewServer(app.terminal(true))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {server.URL}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	var req control.Request
	decoder := json.NewDecoder(conn)
	if decoder.Decode(&req) != nil || req.Action != "terminal" {
		t.Fatal("missing terminal handshake")
	}
	io.WriteString(conn, "fit\n80 24 4\ninitlive")
	for i, want := range []string{"[80,24,true]", "init", "live"} {
		kind, data, err := ws.Read(ctx)
		if err != nil || string(data) != want || (kind == websocket.MessageText) != (i == 0) {
			t.Fatalf("frame %d: %q, %v", i, data, err)
		}
	}
	const size = `{"cols":132,"rows":40}`
	for _, kind := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		if err := ws.Write(ctx, kind, []byte(size)); err != nil {
			t.Fatal(err)
		}
		var in control.TerminalInput
		if err := decoder.Decode(&in); err != nil {
			t.Fatal(err)
		}
		if kind == websocket.MessageText && (!in.ValidSize() || in.Cols != 132 || in.Rows != 40) ||
			kind == websocket.MessageBinary && (string(in.Keys) != size || in.Cols != 0 || in.Rows != 0) {
			t.Fatalf("mixed keystrokes and resize: %+v", in)
		}
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"cols":999999,"rows":40}`)); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(&req); err != io.EOF {
		t.Fatalf("expected invalid size to close the connection, got %v", err)
	}
}
