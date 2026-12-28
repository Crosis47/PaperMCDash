package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
)

func agentFixture(t *testing.T) (*dashboard, *atomic.Int32) {
	app := aiFixture(t)
	dir := t.TempDir()
	app.console = &paperConsole{logPath: filepath.Join(dir, "latest.log")}
	if err := os.WriteFile(filepath.Join(dir, "2026-01-02-1.log"), []byte("ExamplePlugin failed with E42\npassword: hidden-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var frames atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"model"}]}`)
			return
		}
		if r.Method != "GET" {
			t.Error("unexpected HTTP replay")
			w.WriteHeader(400)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(2 << 20)
		for {
			_, raw, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			n := frames.Add(1)
			var frame struct {
				Input    []json.RawMessage
				Tools    []json.RawMessage
				Previous string `json:"previous_response_id"`
			}
			if json.Unmarshal(raw, &frame) != nil || len(frame.Tools) != 5 || !bytes.Contains(raw, []byte(`"name":"tick_history"`)) || len(frame.Input) == 0 {
				t.Error("bad frame")
				return
			}
			if n > 1 && frame.Previous != fmt.Sprint(n-1) {
				t.Error("lost context")
			}
			item := `{"type":"message","content":[{"type":"output_text","text":"ExamplePlugin failed with E42."}]}`
			switch n {
			case 1:
				item = `{"type":"function_call","call_id":"inventory-id","name":"plugin_inventory","arguments":"{}"}`
			case 2:
				if !bytes.Contains(frame.Input[0], []byte("ExamplePlugin")) || !bytes.Contains(frame.Input[0], []byte("inventory-id")) {
					t.Error("no plugin result")
				}
				item = `{"type":"function_call","call_id":"log-id","name":"inspect_dashboard","arguments":"{\"section\":\"logs\",\"file\":\"2026-01-02-1.log\"}"}`
			case 3:
				if !bytes.Contains(frame.Input[0], []byte("E42")) || bytes.Contains(raw, []byte("hidden-value")) || bytes.Contains(raw, []byte("Dashboard snapshot")) {
					t.Error("wrong log result")
				}
			}
			reply := fmt.Sprintf(`{"type":"response.completed","response":{"id":"%d","output":[%s]}}`, n, item)
			if conn.Write(r.Context(), websocket.MessageText, []byte(reply)) != nil {
				return
			}
		}
	}))
	t.Cleanup(provider.Close)
	cfg := aiConfig{Provider: "Custom", Format: "responses", Endpoint: provider.URL + "/v1/responses", Key: "test-key", Model: "model"}
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", cfg.Endpoint)
	if err := app.assistant.save(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	return app, &frames
}

func TestAIAgentWebsocket(t *testing.T) {
	app, frames := agentFixture(t)
	defer app.assistant.stop()
	r := httptest.NewRequest("POST", "/api/ai/ask", strings.NewReader(`{"revision":"`+app.assistant.cfg.Revision+`","prompt":"Why did it fail?","messages":[{"role":"user","content":"Why did it fail?"}]}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/x-ndjson")
	w := httptest.NewRecorder()
	app.assistant.handle(w, r)
	body := w.Body.String()
	if frames.Load() != 3 || !strings.Contains(body, "Checking plugin inventory") || !strings.Contains(body, "Checking logs") || !strings.Contains(body, `"done":true`) || strings.Contains(body, "log-id") || strings.Contains(body, "hidden-value") {
		t.Fatal(body)
	}
}

func TestAIAgentHTTP(t *testing.T) {
	for _, test := range []struct{ format, first, second, marker string }{
		{"responses", `{"output":[{"type":"function_call","call_id":"abc","name":"plugin_inventory","arguments":"{}"}]}`, `{"output":[{"content":[{"type":"output_text","text":"ok"}]}]}`, "function_call_output"},
		{"messages", "event: content_block_start\ndata: " + `{"content_block":{"type":"tool_use","id":"abc","name":"plugin_inventory"}}` + "\n\nevent: content_block_delta\ndata: " + `{"delta":{"type":"input_json_delta","partial_json":"{}"}}` + "\n\nevent: message_stop\ndata: {}\n\n", `{"content":[{"type":"text","text":"ok"}]}`, "tool_result"},
		{"chat", "data: " + `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"abc","function":{"name":"plugin_inventory","arguments":"{"}}]}}]}` + "\n\ndata: " + `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n", `{"choices":[{"message":{"content":"ok"}}]}`, "tool_call_id"},
	} {
		t.Run(test.format, func(t *testing.T) {
			app := aiFixture(t)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				if !bytes.Contains(data, []byte(`"tools"`)) {
					t.Error("tools missing")
				}
				if calls.Add(1) == 1 {
					fmt.Fprint(w, test.first)
					return
				}
				if !bytes.Contains(data, []byte(test.marker)) || !bytes.Contains(data, []byte("ExamplePlugin")) || !bytes.Contains(data, []byte("abc")) {
					t.Error("missing result")
				}
				fmt.Fprint(w, test.second)
			}))
			defer server.Close()
			cfg := aiConfig{Provider: "Custom", Endpoint: server.URL + "/v1/responses", Model: "model", Format: test.format, agent: &aiAgent{a: app.assistant}}
			t.Setenv("PPU_AI_TRUSTED_ENDPOINT", cfg.Endpoint)
			answer, err := cfg.askHTTP(t.Context(), []aiMessage{{"user", "why?"}}, "", nil, func(aiProgress) {}, 0)
			if err != nil || answer != "ok" || calls.Load() != 2 {
				t.Fatal(answer, err, calls.Load())
			}
		})
	}
}

func TestAIAgentLimits(t *testing.T) {
	app := aiFixture(t)
	g := aiAgent{a: app.assistant}
	for _, name := range []string{"execute_command", "inspect_dashboard"} {
		_, read := g.reader(t.Context(), name, dashboardArgs{Section: "files", File: "../config.yml"})
		if !strings.Contains(read(), "Unknown") {
			t.Fatal("unexpected tool")
		}
	}
	for i := 0; i < 7; i++ {
		g.calls = []agentCall{{"id", "server_health", "{}"}}
		if err := g.resolve(t.Context(), "responses", nil, nil); (i == 6) != (err != nil) {
			t.Fatal(i, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	g.rounds = 0
	if g.resolve(ctx, "responses", nil, nil) != context.Canceled {
		t.Fatal("ignored cancellation")
	}
}
