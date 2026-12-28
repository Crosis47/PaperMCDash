package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
)

func TestPoolKeepalive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		count := 0
		go poolKeepalive(ctx, func(check context.Context) error {
			count++
			if count > 180 {
				<-check.Done()
				return check.Err()
			}
			return nil
		}, stop)
		synctest.Wait()
		time.Sleep(45*time.Minute + time.Second)
		synctest.Wait()
		if count != 180 || ctx.Err() != nil {
			t.Fatalf("45 minutes: %d pings, %v", count, ctx.Err())
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if count != 181 || ctx.Err() == nil {
			t.Fatal("unanswered ping did not close the connection")
		}
	})
}

func TestPoolContinuity(t *testing.T) {
	app := aiFixture(t)
	var upgrades, calls atomic.Int32
	closed := make(chan struct{}, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/backend-api/codex/responses" || r.Header.Get("Authorization") != "Bearer mock-key" || r.Header.Get("session-id") == "" || r.Header.Get("session-id") != r.Header.Get("thread-id") {
			t.Error("wrong native request")
			w.WriteHeader(400)
			return
		}
		upgrades.Add(1)
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { ws.CloseNow(); closed <- struct{}{} }()
		var compactTurn, oldWindow string
		for {
			_, data, err := ws.Read(r.Context())
			if err != nil {
				return
			}
			var frame struct {
				Metadata      map[string]string `json:"client_metadata"`
				Type, Model   string
				Stream, Store bool
				Previous      string `json:"previous_response_id"`
				Input         []struct {
					Type      string
					Encrypted string `json:"encrypted_content"`
				}
			}
			if json.Unmarshal(data, &frame) != nil || frame.Type != "response.create" || frame.Model != "model" || !frame.Stream || frame.Store {
				t.Error("invalid frame")
				return
			}
			n := calls.Add(1)
			result := fmt.Sprintf(`{"type":"response.completed","response":{"status":"completed","id":"resp_hidden_%d","output":[{"type":"message","content":[{"type":"output_text","text":"Answer %d"}]}]}}`, n, n)
			switch n {
			case 1:
				if frame.Previous != "" || len(frame.Input) != 1 || !bytes.Contains(data, []byte("first prompt")) {
					t.Error("first turn")
				}
			case 2:
				ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.output_item.done","item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Answer 2"}]}}`))
				result = `{"type":"response.done","response":{"id":"resp_hidden_2","usage":{"total_tokens":42}}}`
				if frame.Previous != "resp_hidden_1" || len(frame.Input) != 1 || !bytes.Contains(data, []byte("second prompt")) || bytes.Contains(data, []byte("first prompt")) {
					t.Error("delta request")
				}
			case 3:
				compactTurn = frame.Metadata["turn_id"]
				oldWindow = frame.Metadata["x-codex-window-id"]
				var meta struct{ Compaction map[string]string }
				if json.Unmarshal([]byte(frame.Metadata["x-codex-turn-metadata"]), &meta) != nil || meta.Compaction["phase"] != "pre_turn" || meta.Compaction["trigger"] != "manual" || compactTurn == "" {
					t.Error("invalid compaction metadata")
				}
				if frame.Previous != "resp_hidden_2" || len(frame.Input) != 1 || frame.Input[0].Type != "compaction_trigger" {
					t.Error("compact request")
				}
				result = `{"type":"response.completed","response":{"id":"resp_hidden_3","output":[{"type":"compaction","id":"cmp_id","encrypted_content":"opaque-secret"}]}}`
			case 4:
				if frame.Metadata["turn_id"] != compactTurn || frame.Metadata["x-codex-window-id"] == oldWindow {
					t.Error("invalid post-compaction identity")
				}
				if frame.Previous != "" || len(frame.Input) != 2 || frame.Input[0].Encrypted != "opaque-secret" || frame.Input[1].Type != "message" {
					t.Error("compact replay")
				}
			case 5:
				if frame.Previous != "resp_hidden_4" || len(frame.Input) != 1 {
					t.Error("next turn")
				}
				result = `{"type":"error","status":400,"error":{"code":"previous_response_not_found","message":"opaque-secret"}}`
			case 6:
				if frame.Previous != "" || len(frame.Input) != 3 {
					t.Error("reviewed history restart")
				}
			default:
				t.Error("unexpected retry")
			}
			if n == 1 {
				ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.output_text.delta","delta":"Partial"}`))
			}
			if ws.Write(r.Context(), websocket.MessageText, []byte(result)) != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	a := app.assistant
	defer a.stop()
	cfg := aiConfig{Revision: "r", Provider: "Codex Pooler", Endpoint: upstream.URL + "/v1/responses", Format: "responses", Model: "model", Key: "mock-key"}
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", cfg.Endpoint)
	a.cfg = cfg
	call := func(path string, q aiQuestion, status int) string {
		t.Helper()
		raw, _ := json.Marshal(q)
		req := httptest.NewRequest("POST", "/api/ai/"+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/x-ndjson")
		w := httptest.NewRecorder()
		a.handle(w, req)
		text := w.Body.String()
		if w.Code != status || strings.Contains(text, "opaque-secret") || strings.Contains(text, "resp_hidden") {
			t.Fatalf("invalid status or leaked provider data (%d) %s", w.Code, text)
		}
		if status != 200 {
			return ""
		}
		if calls.Load() == 1 && !strings.Contains(text, "Partial") {
			t.Error("missing streamed partial")
		}
		lines := strings.Split(strings.TrimSpace(text), "\n")
		var reply struct{ Session, Error string }
		if json.Unmarshal([]byte(lines[len(lines)-1]), &reply) != nil {
			t.Fatal(text)
		}
		if calls.Load() == 5 && path == "ask" {
			if reply.Error != errPoolLost.Error() {
				t.Error("expected error")
			}
			return ""
		}
		if calls.Load() == 2 && path == "ask" && !strings.Contains(text, "Answer 2") {
			t.Fatal(text)
		}
		if reply.Session == "" {
			t.Fatal(text)
		}
		return reply.Session
	}
	q := aiQuestion{Revision: "r", Native: true, Messages: []aiMessage{{"user", "first prompt"}}}
	first := call("ask", q, 200)
	if a.poolLookup("other", first, cfg, false) != nil {
		t.Fatal("owner mismatch")
	}
	q.Session = first
	q.Model = "other"
	call("ask", q, 409)
	q.Model = ""
	q.Messages = []aiMessage{{"user", "second prompt"}}
	second := call("ask", q, 200)
	call("ask", q, 409)
	third := call("ask", aiQuestion{Native: true, Revision: "r", Session: second, Compact: true}, 200)
	q.Session = third
	q.Messages[0].Content = "after compact"
	q.Session = call("ask", q, 200)
	call("ask", q, 200)
	call("ask", q, 409)
	q.Prompt = "start over"
	q.Messages = []aiMessage{{"user", "first prompt"}, {"assistant", "Answer 1"}, {"user", "start over"}}
	session := call("ask", q, 200)
	if calls.Load() != 6 || upgrades.Load() != 2 {
		t.Fatal("unexpected dispatch counts")
	}
	a.releasePool("admin", session)
	for range 2 {
		select {
		case <-closed:
		case <-time.After(3 * time.Second):
			t.Fatal("socket leaked")
		}
	}
}

func TestPoolEndpoint(t *testing.T) {
	c := aiConfig{Provider: "Codex Pooler", Format: "responses", Endpoint: "https://example.org/proxy/v1/responses"}
	if c.poolEndpoint() != "wss://example.org/proxy/backend-api/codex/responses" {
		t.Fatal(c.poolEndpoint())
	}
	c.NoStream = true
	if c.poolEndpoint() != "" {
		t.Fatal("single reply mode")
	}
	c.NoStream = false
	for _, provider := range []string{"OpenAI", "Custom", "OpenRouter"} {
		c.Provider = provider
		if c.poolEndpoint() != "wss://example.org/proxy/v1/responses" {
			t.Fatal("wrong standard endpoint", c.poolEndpoint())
		}
	}
	for _, format := range []string{"chat", "messages"} {
		c.Format = format
		if c.poolEndpoint() != "" {
			t.Fatal("unexpected WebSocket", format)
		}
	}
	c.Format = "responses"
	for _, endpoint := range []string{"https://example.org/v1/chat/completions", "https://u:p@example.org/v1/responses", "https://example.org/v1/responses?secret=abc", "https://example.org/v1/responses#frag"} {
		c.Endpoint = endpoint
		if c.poolEndpoint() != "" {
			t.Fatal("unsafe or unsupported endpoint")
		}
	}
}
func TestPoolEvents(t *testing.T) {
	const done = `{"type":"response.done","response":{"status":"completed","usage":{"total_tokens":42}}}`
	const delta = `{"type":"response.output_text.delta","delta":"Public"}`
	const text = `{"type":"response.output_text.done","text":"Public"}`
	for _, tc := range []struct {
		name    string
		events  []string
		failure string
	}{
		{"text only", []string{text, done}, ""},
		{"no duplicates", []string{delta, text, done}, ""},
		{"reasoning only", []string{`{"type":"response.output_item.done","item":{"type":"reasoning","content":[{"type":"output_text","text":"private"}]}}`, done}, "without a text answer"},
		{"failed", []string{delta, `{"type":"response.done","response":{"status":"failed","error":{"code":"rate_limit_exceeded","message":"private"}}}`}, "rate limiting"},
		{"incomplete", []string{text, `{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`}, "4,096"},
		{"parameter", []string{`{"type":"error","error":{"param":"reasoning.summary","message":"private"}}`}, "reasoning.summary"},
		{"unknown", []string{`{"type":"error","status":403,"error":{"code":"private","param":"private"}}`}, "403"},
		{"too big", []string{`{"type":"response.output_text.done","text":"` + strings.Repeat("x", 65537) + `"}`}, "size limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			s := poolSession{ctx: t.Context(), events: make(chan []byte, len(tc.events))}
			for _, e := range tc.events {
				s.events <- []byte(e)
			}
			var last aiProgress
			err := s.receive(ctx, aiConfig{Format: "responses"}, false, func(p aiProgress) { last = p })
			if tc.failure == "" {
				if err != nil || last.Answer != "Public" || last.Tokens != 42 {
					t.Fatalf("%+v %v", last, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.failure) || strings.Contains(err.Error()+last.Answer+last.Summary, "private") {
				t.Fatalf("%+v %v", last, err)
			}
		})
	}
}

func TestPoolBeforeFirstReply(t *testing.T) {
	for _, limit := range []bool{true, false} {
		a := aiFixture(t).assistant
		defer a.stop()
		received := make(chan bool, 1)
		h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if limit {
				w.Header().Set("x-codex-websocket-max-message-bytes", "10")
			}
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer ws.CloseNow()
			_, _, err = ws.Read(r.Context())
			received <- err == nil
			if err == nil {
				ws.Close(websocket.StatusInternalError, "private")
			}
		}))
		defer h.Close()
		cfg := aiConfig{Provider: "Codex Pooler", Format: "responses", Endpoint: h.URL + "/v1/responses", Model: "model"}
		t.Setenv("PPU_AI_TRUSTED_ENDPOINT", cfg.Endpoint)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		_, err := a.poolTurn(ctx, t.Context(), cfg, "admin", aiQuestion{}, []aiMessage{{"user", "question"}}, nil, nil)
		cancel()
		want := "before the first reply (WebSocket close code 1011)"
		if limit {
			want = "No prompt was sent"
		}
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private") {
			t.Fatalf("expected %s, got %v", want, err)
		}
		select {
		case sent := <-received:
			if sent == limit {
				t.Fatal("unexpected dispatch")
			}
		case <-time.After(time.Second):
			t.Fatal("socket not closed")
		}
	}
}

// Exercise transport negotiation through the streaming API without any
// browser-supplied preference. Count actual prompt writes independently.
func TestAIWebSocketPreference(t *testing.T) {
	for _, mode := range []string{"standard", "unsupported", "pooler-unsupported", "size", "rejected", "closed", "denied", "limited", "http", "no-stream", "investigation", "investigation-http", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			a := aiFixture(t).assistant
			defer a.stop()
			var upgrades, posts, frames atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-key" {
					t.Error("missing provider key")
				}
				if r.Method == "POST" {
					posts.Add(1)
					var payload struct {
						Input  []aiMessage
						Stream bool
					}
					if r.URL.Path != "/v1/responses" || json.NewDecoder(r.Body).Decode(&payload) != nil || len(payload.Input) != 1 || (mode == "investigation-http" && payload.Input[0].Content != "question" || mode != "investigation-http" && !strings.HasPrefix(payload.Input[0].Content, "question\n\nDashboard snapshot")) || payload.Stream != (mode != "no-stream") {
						t.Error("incorrect HTTP payload")
					}
					fmt.Fprint(w, `{"output":[{"content":[{"type":"output_text","text":"HTTP result"}]}]}`)
					return
				}
				upgrades.Add(1)
				if r.Header.Get("Upgrade") != "websocket" || r.Method != "GET" || r.ContentLength > 0 {
					t.Error("unexpected handshake")
				}
				if mode == "pooler-unsupported" {
					if r.URL.Path != "/backend-api/codex/responses" {
						t.Error("missing native route")
					}
					w.WriteHeader(404)
					return
				}
				if r.URL.Path != "/v1/responses" || r.Header.Get("session-id") != "" {
					t.Error("standard upgrade used native metadata")
				}
				switch mode {
				case "redirect":
					w.Header().Set("Location", "/different")
					w.WriteHeader(307)
					return
				case "unsupported", "investigation-http":
					w.WriteHeader(405)
					return
				case "limited":
					w.WriteHeader(429)
					return
				case "denied":
					w.WriteHeader(401)
					return
				case "size":
					w.Header().Set("x-codex-websocket-max-message-bytes", "5")
				}
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.CloseNow()
				for {
					_, raw, err := conn.Read(r.Context())
					if err != nil {
						return
					}
					n := frames.Add(1)
					var event map[string]any
					if json.Unmarshal(raw, &event) != nil || event["type"] != "response.create" || event["model"] != "model" || event["store"] != false || event["client_metadata"] != nil || event["stream"] != nil || event["prompt_cache_key"] != nil || !bytes.Contains(raw, []byte(`"effort":"high"`)) {
						t.Error("bad standard frame")
					}
					if n == 1 && (!bytes.Contains(raw, []byte("question")) || event["previous_response_id"] != nil) || n == 2 && (event["previous_response_id"] != "internal-anchor" || !bytes.Contains(raw, []byte("follow-up"))) {
						t.Error("invalid continuation")
					}
					if mode == "closed" {
						return
					}
					reply := `{"type":"response.completed","response":{"id":"internal-anchor","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"WS result"}]}]}}`
					if mode == "rejected" {
						reply = `{"type":"error","error":{"code":"model_not_found","message":"private"}}`
					}
					if conn.Write(r.Context(), websocket.MessageText, []byte(reply)) != nil {
						return
					}
				}
			}))
			defer provider.Close()
			cfg := aiConfig{Revision: "r", Provider: "Custom", Endpoint: provider.URL + "/v1/responses", Format: "responses", Model: "model", Key: "test-key", NoStream: mode == "no-stream"}
			if mode == "pooler-unsupported" {
				cfg.Provider = "Codex Pooler"
			}
			t.Setenv("PPU_AI_TRUSTED_ENDPOINT", cfg.Endpoint)
			a.cfg = cfg
			call := func(prompt, session string) map[string]any {
				data := map[string]any{"revision": "r", "messages": []aiMessage{{"user", prompt}}, "effort": "high", "session": session}
				if mode == "http" {
					data["native"] = false
				}
				raw, _ := json.Marshal(data)
				r := httptest.NewRequest("POST", "/api/ai/ask", bytes.NewReader(raw))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Accept", "application/x-ndjson")
				w := httptest.NewRecorder()
				a.handle(w, r)
				body := w.Body.String()
				lines := strings.Split(strings.TrimSpace(body), "\n")
				var last map[string]any
				if w.Code != 200 || strings.Contains(body, "internal-anchor") || strings.Contains(body, "private") || json.Unmarshal([]byte(lines[len(lines)-1]), &last) != nil {
					t.Fatal(body)
				}
				return last
			}
			if mode == "investigation" || mode == "investigation-http" {
				answer, err := a.askInvestigation(t.Context(), cfg, "question", "high", nil)
				want := "WS result"
				if mode == "investigation-http" {
					want = "HTTP result"
				}
				a.mu.Lock()
				idle := len(a.pool)
				a.mu.Unlock()
				if err != nil || answer != want || idle != 0 || upgrades.Load() != 1 || frames.Load()+posts.Load() != 1 {
					t.Fatalf("investigation %q: %v, %d idle sessions", answer, err, idle)
				}
				return
			}
			last := call("question", "")
			var wantFrames, wantPosts int32
			wantUpgrades := int32(1)
			switch mode {
			case "standard":
				session, _ := last["session"].(string)
				if last["transport"] != "websocket" || last["answer"] != "WS result" || session == "" {
					t.Fatal(last)
				}
				if next := call("follow-up", session); next["answer"] != "WS result" {
					t.Fatal(next)
				}
				wantFrames = 2
			case "closed", "rejected", "limited", "denied", "redirect":
				if last["error"] == nil {
					t.Fatal(last)
				}
				if mode == "closed" || mode == "rejected" {
					wantFrames = 1
				}
			default:
				if mode == "http" || mode == "no-stream" {
					wantUpgrades = 0
				}
				wantPosts = 1
				if last["transport"] != "http" || last["answer"] != "HTTP result" || last["session"] != nil {
					t.Fatal(last)
				}
			}
			if frames.Load() != wantFrames || upgrades.Load() != wantUpgrades || posts.Load() != wantPosts {
				t.Fatalf("upgrades %d, websocket prompts %d, HTTP prompts %d", upgrades.Load(), frames.Load(), posts.Load())
			}
		})
	}
}
