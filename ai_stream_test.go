package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestAIStreamFormats(t *testing.T) {
	for _, test := range []struct {
		format, frames, answer, summary, activity string
		tokens                                    int
	}{
		{"responses", `: keepalive
event: response.output_text.delta
data: {"delta":
data: "first"}

data: {"type":"response.reasoning_text.delta","delta":"private"}

data: {"type":"response.reasoning_summary_text.delta","delta":"Public secret"}

data: {"type":"response.web_search_call.completed","arguments":"private"}

data: {"type":"response.completed","response":{"usage":{"total_tokens":10},"output":[{"content":[{"type":"output_text","text":"Final secret"}]}]}}

`, "Final [redacted]", "Public [redacted]", "Web search complete", 10},
		{"messages", `data: {"type":"message_start","message":{"usage":{"input_tokens":3}}}

data: {"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"private"}}

data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}

data: {"type":"message_stop"}

`, "hello", "", "", 7},
		{"chat", `data: {"choices":[{"delta":{"content":"hi sec","reasoning_content":"private"}}]}

data: {"choices":[{"delta":{"content":"ret ✅"},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"total_tokens":5}}

data: [DONE]

`, "hi [redacted] ✅", "", "", 5},
		{"chat", ` {"choices":[{"message":{"content":"single"}}]}`, "single", "", "", 0},
	} {
		t.Run(test.format, func(t *testing.T) {
			cfg := aiConfig{Key: "secret", Format: test.format}
			var last aiProgress
			got, err := cfg.readAIResponse(strings.NewReader(strings.ReplaceAll(test.frames, "\n", "\r\n")), func(p aiProgress) {
				raw, _ := json.Marshal(p)
				if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "sec") {
					t.Errorf("sensitive field: %s", raw)
				}
				last = p
			})
			if err != nil || got != test.answer || last != (aiProgress{test.answer, test.summary, test.activity, test.tokens}) {
				t.Fatalf("%q %+v %v", got, last, err)
			}
		})
	}
}

func TestAIStreamTerminalFrameAndReadFailures(t *testing.T) {
	cfg := aiConfig{Format: "responses"}
	const delta = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"answer\"}\n\n"
	const done = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}"
	for _, suffix := range []string{"", "\n", "\r\n"} {
		answer, err := cfg.readAIResponse(strings.NewReader(delta+done+suffix), nil)
		if err != nil || answer != "answer" {
			t.Fatalf("terminal frame %q: %q %v", suffix, answer, err)
		}
	}
	for cause, want := range map[error]string{
		context.DeadlineExceeded:       "timed out",
		context.Canceled:               "canceled",
		io.ErrUnexpectedEOF:            "closed unexpectedly",
		io.EOF:                         "without a completion event",
		fmt.Errorf("private endpoint"): "Could not read",
	} {
		r, w := io.Pipe()
		go func() {
			io.WriteString(w, delta)
			w.CloseWithError(cause)
		}()
		answer, err := cfg.readAIResponse(r, nil)
		r.Close()
		if answer != "" || err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private") {
			t.Fatalf("cause %v: %q %v", cause, answer, err)
		}
	}
}

func TestAIStreamRejectsPartial(t *testing.T) {
	for _, end := range []string{"", "data: [DONE]", `data: {"type":"response.incomplete"}`, `data: {"type":"error","message":"private"}`, "data: garbage"} {
		got, err := (aiConfig{Format: "responses"}).readAIResponse(strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"+end+"\n\n"), nil)
		if got != "" || err == nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("%q %v", got, err)
		}
	}
}

func TestAIStopStream(t *testing.T) {
	app := aiFixture(t)
	stopped := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream    bool
			Reasoning struct{ Summary, Effort string }
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || !body.Stream || body.Reasoning.Summary != "auto" || body.Reasoning.Effort != "high" {
			t.Error("stream options missing")
		}
		fmt.Fprintln(w, `data: {"type":"response.output_text.delta","delta":"partial"}`)
		fmt.Fprintln(w)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-time.After(4 * time.Second):
			t.Error("provider was not canceled")
		}
	}))
	defer provider.Close()
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", provider.URL)
	app.assistant.cfg = aiConfig{Revision: "r", Provider: "Codex Pooler", Format: "responses", Endpoint: provider.URL, Model: "m"}
	server := httptest.NewServer(http.HandlerFunc(app.assistant.handle))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "POST", server.URL+"/api/ai/ask", strings.NewReader(`{"revision":"r","effort":"high","messages":[{"role":"user","content":"test"}]}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/x-ndjson")
	resp, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	decoder := json.NewDecoder(resp.Body)
	var p aiProgress
	if decoder.Decode(&p) != nil || decoder.Decode(&p) != nil || p.Answer != "partial" {
		t.Fatalf("missing live update: %d %+v", resp.StatusCode, p)
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Error("Stop did not reach provider")
	}
}

func TestAIQuietStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		ctx, stop := context.WithTimeoutCause(parent, aiStreamLimit, errAIDuration)
		defer stop()
		w := httptest.NewRecorder()
		send, closeWriter := aiStreamWriter(ctx, w, cancel)
		defer closeWriter()
		send(aiProgress{Answer: "start"})
		time.Sleep(45*time.Minute + time.Second)
		synctest.Wait()
		if ctx.Err() != nil || strings.Count(w.Body.String(), "\n") != 181 {
			t.Fatalf("quiet stream ended or lost keepalives: %v %q", ctx.Err(), w.Body.String())
		}
		send(aiProgress{Answer: "finish"})
		time.Sleep(15 * time.Minute)
		synctest.Wait()
		if context.Cause(ctx) != errAIDuration {
			t.Fatal(context.Cause(ctx))
		}
		size := w.Body.Len()
		time.Sleep(time.Minute)
		if w.Body.Len() != size {
			t.Fatal("keepalive after timeout")
		}
	})
}

func TestAIHTTPInterruptedAnswer(t *testing.T) {
	cfg := aiConfig{Format: "responses", Key: "secret"}
	frames := "data: " + `{"type":"response.output_text.delta","delta":"Start "}` + "\n\ndata: " + `{"type":"response.output_text.delta","delta":"tail sec"}` + "\n\ndata: " + `{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"error":{"message":"private"}}}` + "\n\n"
	var last aiProgress
	answer, err := cfg.readAIResponse(strings.NewReader(frames), func(p aiProgress) { last = p })
	if answer != "" || err != errAIOutputLimit || last.Answer != "Start tail " {
		t.Fatalf("answer %q, error %v, partial %+v", answer, err, last)
	}
}
