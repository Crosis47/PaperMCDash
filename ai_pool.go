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

// Only these pre-dispatch failures allow automatic HTTP fallback.
var errUpgradeUnavailable = errors.New("WebSocket upgrade unavailable. No prompt was sent.")
var errFrameLimit = errors.New("The request exceeds the WebSocket message limit. No prompt was sent.")
var errPoolLost = errors.New("Live context unavailable. Send again to reconnect with recent messages.")
var errPoolBinary = errors.New("The provider returned a binary WebSocket frame. Check the native Responses endpoint.")
var errPoolSize = errors.New("The provider exceeded the dashboard’s response size limit. Try a shorter question or fewer attachments.")

// Standard Responses upgrades the configured URL in place. Only Pooler
// uses a native route. Both reuse the exact HTTP endpoint's restricted client.
func (c aiConfig) poolEndpoint() string {
	if c.NoStream || c.Format != "responses" {
		return ""
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Hostname() == "" || u.RawPath != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(c.Endpoint, "#") {
		return ""
	}
	path := strings.TrimSuffix(u.Path, "/")
	switch {
	case c.Provider != "Codex Pooler":
		if !strings.HasSuffix(path, "/responses") {
			return ""
		}
		path = u.Path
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
	maxMessageBytes                                  int
	windowNumber                                     int
	pendingTurn                                      string
	owner, model, revision, thread, window, previous string
	compact                                          json.RawMessage
	conn                                             *websocket.Conn
	ctx                                              context.Context
	cancel                                           context.CancelFunc

	events chan []byte
	idle   *time.Timer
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
	s.idle = time.AfterFunc(30*time.Minute, func() { a.releasePool(s.owner, id) })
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
	if cfg.Provider == "Codex Pooler" {
		header.Set("session-id", thread)
		header.Set("thread-id", thread)
		header.Set("x-client-request-id", thread)
		header.Set("x-codex-window-id", thread+":0")
	}
	if cfg.Key != "" {
		header.Set("Authorization", "Bearer "+cfg.Key)
	}
	connect, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, upgrade, err := websocket.Dial(connect, cfg.poolEndpoint(), &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Don't route around an authentication refusal, redirect or rate limit.
		if upgrade != nil {
			code := upgrade.StatusCode
			if code == 401 || code == 403 || code == 407 || code == 429 || code >= 300 && code < 400 {
				return nil, errors.New("WebSocket upgrade refused (HTTP " + strconv.Itoa(code) + "). No prompt was sent.")
			}
		}
		return nil, errUpgradeUnavailable
	}
	conn.SetReadLimit(2 << 20)
	life, end := context.WithCancelCause(generation)
	closeSession := func() { end(nil) }
	s := &poolSession{conn: conn, owner: owner, model: cfg.Model, revision: cfg.Revision, thread: thread, window: uuid.NewString(), ctx: life, cancel: closeSession, events: make(chan []byte)}
	if limit, err := strconv.Atoi(upgrade.Header.Get("x-codex-websocket-max-message-bytes")); err == nil && limit > 0 {
		s.maxMessageBytes = limit
	}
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
	// Keep the same heartbeat across turns. Only user activity renews idle expiry.
	go poolKeepalive(life, conn.Ping, closeSession)
	// Continue reading between turns to handle ping, pong and close frames.
	go func() {
		defer closeSession()
		for {
			kind, data, err := conn.Read(life)
			if err != nil || kind != websocket.MessageText {
				if errors.Is(err, websocket.ErrMessageTooBig) {
					end(errPoolSize)
				} else if code := websocket.CloseStatus(err); code > 0 {
					end(poolCloseCode(code))
				} else if err == nil {
					end(errPoolBinary)
				}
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

func poolKeepalive(ctx context.Context, ping func(context.Context) error, closeSession func()) {
	ticker := time.NewTicker(aiKeepaliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check, cancel := context.WithTimeout(ctx, 45*time.Second)
			err := ping(check)
			cancel()
			if err != nil {
				closeSession()
				return
			}
		}
	}
}

func (s *poolSession) frame(cfg aiConfig, q aiQuestion, messages []aiMessage, images []string) ([]byte, error) {
	if cfg.Provider != "Codex Pooler" {
		if q.Compact {
			return nil, errors.New("Compaction requires Codex Pooler.")
		}
		frame := cfg.responsesPayload(messages, q.Effort, images)
		frame["type"] = "response.create"
		if s.previous != "" {
			frame["previous_response_id"] = s.previous
		}
		cfg.agent.configure(frame, "responses")
		return json.Marshal(frame)
	}
	var input []any
	// Pre-turn compaction and its continuation share a turn identity,
	// but the continuation enters a new context window without an anchor.
	turn := s.pendingTurn
	if turn == "" {
		turn = uuid.NewString()
	}
	windowID := s.thread + ":" + strconv.Itoa(s.windowNumber)
	meta := map[string]any{"session_id": s.thread, "thread_id": s.thread, "turn_id": turn, "root_turn_id": turn, "window_id": windowID, "context_window_id": s.window, "window_number": s.windowNumber, "request_kind": "turn"}
	frame := map[string]any{"type": "response.create", "model": s.model, "store": false, "stream": true, "instructions": cfg.instructions(), "prompt_cache_key": s.thread}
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
	cfg.agent.configure(frame, "responses")
	return json.Marshal(frame)
}

// Continuations only contain the new question. Never replay them over
// HTTP without prior context, or replay any turn after a write attempt.
func (a *assistant) streamTurn(ctx, generation context.Context, cfg aiConfig, owner string, q aiQuestion, messages []aiMessage, images []string, notify func(aiProgress)) (session, transport string, err error) {
	if q.Native {
		session, err = a.poolTurn(ctx, generation, cfg, owner, q, messages, images, notify)
		if (err != errUpgradeUnavailable && err != errFrameLimit) || q.Session != "" || q.Compact || ctx.Err() != nil || generation.Err() != nil {
			return session, "websocket", err
		}
	}
	_, err = cfg.askHTTP(ctx, messages, q.Effort, images, notify, 0)
	return "", "http", err
}

func (a *assistant) poolTurn(ctx, generation context.Context, cfg aiConfig, owner string, q aiQuestion, messages []aiMessage, images []string, notify func(aiProgress)) (string, error) {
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
	for {
		frame, err := s.frame(cfg, q, messages, images)
		if err != nil {
			s.cancel()
			return "", err
		}
		if s.maxMessageBytes > 0 && len(frame) > s.maxMessageBytes {
			s.cancel()
			if cfg.agent != nil && cfg.agent.rounds > 0 {
				return "", errors.New("Tool results exceeded the WebSocket frame limit.")
			}
			return "", errFrameLimit
		}
		if ctx.Err() != nil || s.conn.Write(ctx, websocket.MessageText, frame) != nil {
			s.cancel()
			return "", errors.New("The live connection failed while sending the request. Check the provider before trying again.")
		}
		err = s.receive(ctx, cfg, q.Compact, notify)
		if err != nil || ctx.Err() != nil {
			s.cancel()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "", errAIDuration
			}
			if ctx.Err() != nil {
				return "", errors.New("Live request canceled.")
			}
			return "", err
		}
		if !cfg.agent.pending() {
			break
		}
		if s.previous == "" {
			s.cancel()
			return "", errAIStream
		}
		if err := cfg.agent.resolve(ctx, "responses", nil, notify); err != nil {
			s.cancel()
			return "", err
		}
	}
	if owner == "" || s.previous == "" && len(s.compact) == 0 {
		s.cancel()
		return "", nil
	}
	handle := a.parkPool(s)
	if q.Compact && handle == "" {
		return "", errPoolLost
	}
	return handle, nil
}

type poolCloseCode int

func (code poolCloseCode) Error() string { return "WebSocket close code " + strconv.Itoa(int(code)) }

func (s *poolSession) receive(ctx context.Context, cfg aiConfig, compact bool, notify func(aiProgress)) error {
	stream := aiStream{cfg: cfg, notify: notify}
	defer stream.flushPartial()
	remaining := 8 << 20
	var finalItems, finalText strings.Builder
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.ctx.Done():
			cause := context.Cause(s.ctx)
			if cause == errPoolBinary || cause == errPoolSize {
				return cause
			}
			stage := "before completion"
			if remaining == 8<<20 {
				stage = "before the first reply"
			}
			if code, ok := cause.(poolCloseCode); ok {
				if code == 1009 {
					return errors.New("The WebSocket rejected a large message (1009). Remove attachments or choose HTTP.")
				}
				stage += " (" + code.Error() + ")"
			}
			return errors.New("The WebSocket closed " + stage + ". Check the proxy and provider or choose HTTP.")
		case data := <-s.events:
			remaining -= len(data)
			if remaining < 0 {
				return errPoolSize
			}
			var event struct {
				Type, Text string
				Error      json.RawMessage
				Response   struct {
					Status string
					ID     string
					Output []json.RawMessage
				}
				Item json.RawMessage
			}
			if json.Unmarshal(data, &event) != nil || event.Type == "" {
				return errAIStream
			}
			switch event.Type {
			case "error", "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
				return poolRejection(data)
			case "response.completed", "response.done":
				if event.Response.Status != "" && event.Response.Status != "completed" {
					return poolRejection(data)
				}
			case "response.output_text.done":
				if !compact {
					finalText.WriteString(event.Text)
				}
			case "response.output_item.done":
				if compact {
					s.compact = event.Item
				} else {
					var item struct {
						Type, Role string
						Content    []aiBlock
					}
					if json.Unmarshal(event.Item, &item) == nil && item.Type == "message" && item.Role == "assistant" {
						for _, b := range item.Content {
							if b.Type == "output_text" {
								finalItems.WriteString(b.Text)
							}
						}
					}
				}
			}
			if len(event.Error) > 0 && string(event.Error) != "null" {
				return poolRejection(data)
			}
			if err := stream.event(event.Type, data); err != nil {
				return err
			}
			if stream.answer.Len() > 64<<10 || stream.summary.Len() > 64<<10 || finalItems.Len() > 64<<10 || finalText.Len() > 64<<10 {
				return errPoolSize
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
				// Some gateways finish with usage and an ID only. Prefer the
				// terminal output, then deltas, then explicit public text.
				if stream.answer.Len() == 0 {
					if finalItems.Len() > 0 {
						stream.answer.WriteString(finalItems.String())
					} else {
						stream.answer.WriteString(finalText.String())
					}
				}
				if stream.answer.Len() == 0 && !cfg.agent.pending() {
					return errors.New("The provider completed the request without a text answer. Check model support or choose HTTP.")
				}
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

// Only allow known error codes and fields through. Provider messages can echo
// credentials, prompts, internal URLs and prior response identifiers.
func poolRejection(data []byte) error {
	type reason struct{ Code, Param, Type string }
	var e struct {
		Type, Code string
		Status     int
		Error      reason
		Response   struct {
			Error   reason
			Details struct{ Reason string } `json:"incomplete_details"`
		}
	}
	_ = json.Unmarshal(data, &e)
	problem := e.Error
	if problem.Code == "" && e.Response.Error.Code != "" {
		problem = e.Response.Error
	}
	code := problem.Code
	if code == "" {
		code = e.Response.Details.Reason
	}
	if code == "" {
		code = e.Code
	}
	if code == "" {
		code = problem.Type
	}
	switch code {
	case "previous_response_not_found", "invalid_previous_response_id", "pinned_continuation_unavailable":
		return errPoolLost
	case "native_websocket_message_too_large", "request_too_large":
		return errors.New("The provider rejected a large request. Remove attachments or choose HTTP.")
	case "context_length_exceeded":
		return errors.New("The provider’s context limit was reached. Start a new chat or choose a model with a larger context window.")
	case "max_output_tokens":
		return errAIOutputLimit
	case "usage_limit_reached", "usage_limit_exceeded", "insufficient_quota", "credit_balance_exhausted", "api_key_spend_limit_exceeded":
		return errors.New("The provider reported a usage limit. Check the account quota.")
	case "rate_limit_exceeded", "slow_down", "websocket_connection_limit_reached":
		return errors.New("The provider is rate limiting live requests. Wait before retrying.")
	case "model_not_found", "unsupported_model", "model_not_supported":
		return errors.New("The provider rejected the model. Check model access or choose another model.")
	case "invalid_api_key", "invalid_authentication", "unauthorized", "upstream_unauthorized":
		return errors.New("The provider reported an authentication failure. Check the key and upstream account.")
	case "server_is_overloaded", "overloaded_error", "upstream_request_timeout":
		return errors.New("The provider’s upstream timed out or is overloaded. Check its status before retrying.")
	case "content_filter":
		return errors.New("The provider filtered the response.")
	}
	switch problem.Param {
	case "previous_response_id":
		return errPoolLost
	case "reasoning", "reasoning.effort", "reasoning.summary", "model", "input", "max_output_tokens", "client_metadata", "client_metadata.x-codex-turn-metadata", "prompt_cache_key", "stream", "store":
		return errors.New("The provider rejected the " + problem.Param + " field. Check model compatibility or choose HTTP.")
	}
	if e.Status >= 400 && e.Status <= 599 {
		return errors.New("The provider rejected the live request (status " + strconv.Itoa(e.Status) + "). Check the provider request log.")
	}
	if e.Type == "response.incomplete" {
		return errors.New("The provider returned an incomplete answer. Check its request log before retrying.")
	}
	return errors.New("The provider reported a failed live request. Check the provider request log or choose HTTP.")
}
