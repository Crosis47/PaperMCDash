package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
)

var errPoolLost = errors.New("Live context unavailable. Review recent text before reconnecting or choose HTTP.")
var errPoolTurn = errors.New("Pooler did not complete the live request. Check Pooler before retrying. Review recent text to reconnect or choose HTTP.")

// Derive only the native Responses route on the configured Pooler origin.
// Validate the original exact trusted URL and reuse its restricted transport.
func (c aiConfig) poolEndpoint() string {
	if c.Provider != "Codex Pooler" || c.NoStream || c.Format != "responses" {
		return ""
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.RawPath != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	path := strings.TrimSuffix(u.Path, "/")
	switch {
	case strings.HasSuffix(path, "/backend-api/codex/v1/responses"), strings.HasSuffix(path, "/backend-api/codex/responses"):
	case strings.HasSuffix(path, "/v1/responses"):
		path = strings.TrimSuffix(path, "/v1/responses") + "/backend-api/codex/responses"
	default:
		return ""
	}
	u.Path = path
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else if u.Scheme == "http" {
		u.Scheme = "ws"
	} else {
		return ""
	}
	return u.String()
}

// A handle is single-use. Only idle sockets are in the map. The browser never
// receives the upstream response ID, session headers or compaction material.
type poolSession struct {
	windowNumber                                     int
	pendingTurn                                      string
	owner, model, revision, thread, window, previous string
	compact                                          json.RawMessage
	conn                                             *websocket.Conn
	ctx                                              context.Context
	cancel                                           context.CancelFunc
	events                                           chan []byte
	idle                                             *time.Timer
}

func (a *assistant) releasePool(owner, id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.pool[id]; s != nil && s.owner == owner {
		delete(a.pool, id)
		s.idle.Stop()
		s.cancel()
	}
}

func (a *assistant) poolLookup(owner, id string, cfg aiConfig, take bool) *poolSession {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.pool[id]
	if s == nil || s.ctx.Err() != nil || s.owner != owner || s.revision != cfg.Revision || s.model != cfg.Model {
		return nil
	}
	if take {
		delete(a.pool, id)
		s.idle.Stop()
	}
	return s
}

func (a *assistant) parkPool(s *poolSession) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pool == nil {
		a.pool = make(map[string]*poolSession)
	}
	if len(a.pool) >= 12 || s.ctx.Err() != nil || a.cfg.Revision != s.revision {
		s.cancel()
		return ""
	}
	id := rand.Text()
	a.pool[id] = s
	s.idle = time.AfterFunc(10*time.Minute, func() { a.releasePool(s.owner, id) })
	return id
}

func (a *assistant) dialPool(ctx, generation context.Context, cfg aiConfig, owner string) (*poolSession, error) {
	client, err := cfg.client()
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()
	header := make(http.Header)
	thread := uuid.NewString()
	header.Set("session-id", thread)
	header.Set("thread-id", thread)
	header.Set("x-client-request-id", thread)
	header.Set("x-codex-window-id", thread+":0")
	if cfg.Key != "" {
		header.Set("Authorization", "Bearer "+cfg.Key)
	}
	connect, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(connect, cfg.poolEndpoint(), &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil {
		return nil, errors.New("Cannot open Pooler’s native WebSocket. Check the route and proxy or choose HTTP. No prompt was sent.")
	}
	conn.SetReadLimit(2 << 20)
	life, closeSession := context.WithCancel(generation)
	s := &poolSession{conn: conn, owner: owner, model: cfg.Model, revision: cfg.Revision, thread: thread, window: uuid.NewString(), ctx: life, cancel: closeSession, events: make(chan []byte)}
	context.AfterFunc(life, func() {
		conn.CloseNow()
		a.mu.Lock()
		defer a.mu.Unlock()
		for id, idle := range a.pool {
			if idle == s {
				idle.idle.Stop()
				delete(a.pool, id)
			}
		}
	})
	// Continue reading between turns to handle ping and close frames.
	go func() {
		defer closeSession()
		for {
			kind, data, err := conn.Read(life)
			if err != nil || kind != websocket.MessageText {
				return
			}
			select {
			case s.events <- data:
			case <-life.Done():
				return
			}
		}
	}()
	return s, nil
}

func (s *poolSession) frame(q aiQuestion, messages []aiMessage, images []string) ([]byte, error) {
	var input []any
	// Pre-turn compaction and its continuation share a turn identity,
	// but the continuation enters a new context window without an anchor.
	turn := s.pendingTurn
	if turn == "" {
		turn = uuid.NewString()
	}
	windowID := s.thread + ":" + strconv.Itoa(s.windowNumber)
	meta := map[string]any{"session_id": s.thread, "thread_id": s.thread, "turn_id": turn, "root_turn_id": turn, "window_id": windowID, "context_window_id": s.window, "window_number": s.windowNumber, "request_kind": "turn"}
	frame := map[string]any{"type": "response.create", "model": s.model, "store": false, "stream": true, "instructions": aiInstructions, "prompt_cache_key": s.thread}
	if s.previous != "" {
		frame["previous_response_id"] = s.previous
	}
	if q.Compact {
		if s.previous == "" {
			return nil, errPoolLost
		}
		input = []any{map[string]string{"type": "compaction_trigger"}}
		meta["request_kind"] = "compaction"
		s.pendingTurn = turn
		meta["compaction"] = map[string]string{"implementation": "responses_compaction_v2", "phase": "pre_turn", "strategy": "memento", "trigger": "manual", "reason": "user_requested"}
	} else {
		if len(s.compact) > 0 {
			input = append(input, s.compact)
		}
		for i, m := range messages {
			kind := "input_text"
			if m.Role == "assistant" {
				kind = "output_text"
			}
			content := []map[string]string{{"type": kind, "text": m.Content}}
			if i == len(messages)-1 {
				for _, img := range images {
					content = append(content, map[string]string{"type": "input_image", "image_url": "data:image/jpeg;base64," + img})
				}
			}
			input = append(input, map[string]any{"type": "message", "role": m.Role, "content": content})
		}
		frame["max_output_tokens"] = 4096
		reasoning := map[string]string{}
		if q.Effort != "none" {
			reasoning["summary"] = "auto"
		}
		if q.Effort != "" {
			reasoning["effort"] = q.Effort
		}
		frame["reasoning"] = reasoning
	}
	encoded, _ := json.Marshal(meta)
	frame["client_metadata"] = map[string]string{"session_id": s.thread, "thread_id": s.thread, "turn_id": turn, "root_turn_id": turn, "x-codex-window-id": windowID, "x-codex-turn-metadata": string(encoded)}
	frame["input"] = input
	return json.Marshal(frame)
}

func (a *assistant) poolTurn(ctx, generation context.Context, cfg aiConfig, owner string, q aiQuestion, messages []aiMessage, images []string, notify func(aiProgress)) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var s *poolSession
	if q.Session != "" {
		s = a.poolLookup(owner, q.Session, cfg, true)
		if s == nil {
			return "", errPoolLost
		}
	} else {
		var err error
		s, err = a.dialPool(ctx, generation, cfg, owner)
		if err != nil {
			return "", err
		}
	}
	frame, err := s.frame(q, messages, images)
	if err != nil || ctx.Err() != nil || s.conn.Write(ctx, websocket.MessageText, frame) != nil {
		s.cancel()
		return "", errPoolTurn
	}
	if err = s.receive(ctx, cfg, q.Compact, notify); err != nil || ctx.Err() != nil {
		s.cancel()
		return "", errPoolTurn
	}
	if s.previous == "" && len(s.compact) == 0 {
		s.cancel()
		return "", nil
	}
	handle := a.parkPool(s)
	if q.Compact && handle == "" {
		return "", errPoolLost
	}
	return handle, nil
}

func (s *poolSession) receive(ctx context.Context, cfg aiConfig, compact bool, notify func(aiProgress)) error {
	stream := aiStream{cfg: cfg, notify: notify}
	remaining := 8 << 20
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.ctx.Done():
			return errPoolLost
		case data := <-s.events:
			remaining -= len(data)
			if remaining < 0 {
				return errAIStream
			}
			var event struct {
				Type     string
				Response struct {
					ID     string
					Output []json.RawMessage
				}
				Item json.RawMessage
			}
			if json.Unmarshal(data, &event) != nil || event.Type == "" {
				return errAIStream
			}
			if event.Type == "response.output_item.done" && compact {
				s.compact = event.Item
			}
			if err := stream.event(event.Type, data); err != nil {
				return err
			}
			if stream.answer.Len() > 64<<10 || stream.summary.Len() > 64<<10 {
				return errAIStream
			}
			if stream.finished {
				if compact {
					if len(event.Response.Output) > 0 {
						s.compact = event.Response.Output[len(event.Response.Output)-1]
					}
					var item struct {
						Type      string
						Encrypted string `json:"encrypted_content"`
					}
					if json.Unmarshal(s.compact, &item) != nil || item.Type != "compaction" || strings.TrimSpace(item.Encrypted) == "" {
						return errAIStream
					}
					s.previous = ""
					s.window = uuid.NewString()
					s.windowNumber++
					return nil
				}
				s.pendingTurn = ""
				s.previous = strings.TrimSpace(event.Response.ID)
				s.compact = nil
				_, err := stream.finalAnswer()
				return err
			}
			if notify != nil && time.Since(stream.last) >= 80*time.Millisecond && (stream.answer.Len() > 0 || stream.summary.Len() > 0 || stream.activity != "") {
				notify(stream.snapshot(false))
				stream.last = time.Now()
			}
		}
	}
}
