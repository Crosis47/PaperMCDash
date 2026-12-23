package main

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

type assistant struct {
	app         *dashboard
	scope       string
	slots       chan struct{}
	pool        map[string]*poolSession
	mu          sync.Mutex
	cfg         aiConfig
	active      *aiInvestigation
	latest      aiReport
	reports     []aiReport
	lastAttempt int64
	stop        context.CancelFunc
	generation  context.Context
}

type aiReport struct {
	Suggestion    string     `json:"suggestion,omitempty"`
	NoteEdited    *time.Time `json:"noteEdited,omitempty"`
	Resolution    string     `json:"resolution,omitempty"`
	KnowledgeUsed *time.Time `json:"knowledgeUsed,omitempty"`
	Recalled      int        `json:"recalled,omitempty"`
	Model         string     `json:"model,omitempty"`
	Effort        string     `json:"effort,omitempty"`
	ID            string     `json:"id"`
	Incident      string     `json:"incident"`
	Failed        bool       `json:"failed"`
	Resolved      *time.Time `json:"resolved,omitempty"`
	Followup      string     `json:"followup,omitempty"`
	Time          time.Time  `json:"time"`
	Evidence      string     `json:"evidence"`
	Answer        string     `json:"answer"`
}

// Keep the latest report at the top level for readers through beta.39.
type aiHistory struct {
	aiReport
	Previous []aiReport `json:"previous,omitempty"`
}

func (app *dashboard) loadAssistant() error {
	a := &assistant{app: app, scope: app.notifications.scope, slots: make(chan struct{}, 2)}
	a.generation, a.stop = context.WithCancel(app.ctx)
	var settings, report []byte
	err := app.db.QueryRowContext(app.ctx, "SELECT config, report, last_attempt FROM assistant_settings WHERE scope=?", a.scope).Scan(&settings, &report, &a.lastAttempt)
	if err == nil {
		key, err := app.credentials.protector(app.ctx, false)
		if err != nil {
			return err
		}
		open := func(raw []byte, kind string, out any) bool {
			plain, err := key.Open(nil, nil, raw, a.aad(kind))
			return err == nil && json.Unmarshal(plain, out) == nil
		}
		if !open(settings, "settings", &a.cfg) {
			return errors.New("cannot decrypt AI settings or report")
		}
		if len(report) > 0 {
			var history aiHistory
			if !open(report, "report", &history) || history.Time.IsZero() {
				return errors.New("cannot decrypt AI investigation history")
			}
			if history.ID == "" {
				history.ID = history.Time.UTC().Format(time.RFC3339Nano)
				history.Incident = performanceIncident
			}
			a.latest = history.aiReport
			a.reports = append([]aiReport{a.latest}, history.Previous...)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	app.assistant = a
	return nil
}

func (a *assistant) aad(kind string) []byte { return []byte("assistant:" + a.scope + ":" + kind) }
func (a *assistant) seal(key cipher.AEAD, kind string, value any) []byte {
	data, _ := json.Marshal(value)
	return key.Seal(nil, nil, data, a.aad(kind))
}

func (a *assistant) save(ctx context.Context, c aiConfig, remove bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.saveLocked(ctx, c, remove)
}

func (a *assistant) saveLocked(ctx context.Context, c aiConfig, remove bool) error {
	if c.Revision != a.cfg.Revision {
		return errors.New("Settings changed. Reload before saving.")
	}
	failure := errors.New("Cannot save AI settings. Check the data directory and encryption key.")
	if remove {
		if _, err := a.app.db.ExecContext(ctx, "DELETE FROM assistant_settings WHERE scope=?", a.scope); err != nil {
			return failure
		}
		c = aiConfig{}
		a.latest = aiReport{}
		a.reports = nil
		a.lastAttempt = 0
	} else {
		c.Knowledge = strings.TrimSpace(c.Knowledge)
		if err := validateNote(c.Knowledge, 4000); err != nil {
			return err
		}
		c.KnowledgeUpdated = a.cfg.KnowledgeUpdated
		if c.Knowledge == "" {
			c.KnowledgeUpdated = nil
		} else if c.Knowledge != a.cfg.Knowledge {
			now := time.Now().UTC()
			c.KnowledgeUpdated = &now
		}
		if err := c.validate(); err != nil {
			return err
		}
		c.reuseKey(a.cfg)
		c.Revision = rand.Text()
		store := a.app.credentials
		store.mu.Lock()
		defer store.mu.Unlock()
		key, err := store.protector(ctx, true)
		if err != nil {
			return failure
		}
		if _, err = a.app.db.ExecContext(ctx, `INSERT INTO assistant_settings(scope,config) VALUES(?,?)
    ON CONFLICT(scope) DO UPDATE SET config=excluded.config`, a.scope, a.seal(key, "settings", c)); err != nil {
			return failure
		}
	}
	a.stop()
	a.active = nil
	a.app.live.publish("ai-progress")
	a.generation, a.stop = context.WithCancel(a.app.ctx)
	a.cfg = c
	a.app.live.publish("investigations")
	return nil
}

type aiQuestion struct {
	Spikes    bool        `json:"spikes,omitempty"`
	SpikeTime int64       `json:"spikeTime,omitempty"`
	Knowledge bool        `json:"knowledge,omitempty"`
	Recall    string      `json:"recall,omitempty"`
	Native    bool        `json:"native,omitempty"`
	Session   string      `json:"session,omitempty"`
	Compact   bool        `json:"compact,omitempty"`
	Prompt    string      `json:"prompt,omitempty"`
	Image     string      `json:"image,omitempty"`
	Images    []string    `json:"images,omitempty"`
	Model     string      `json:"model,omitempty"`
	Effort    string      `json:"effort,omitempty"`
	Revision  string      `json:"revision"`
	Messages  []aiMessage `json:"messages"`
	Health    bool        `json:"health"`
	Trend     bool        `json:"trend"`
	Profile   bool        `json:"profile"`
	Plugins   bool        `json:"plugins"`
}

func profileEvidence(p *tickProfile) map[string]any {
	// Redact labels individually before serialization, including unattended requests.
	top := make([]profileEntry, len(p.Top))
	for i, entry := range p.Top {
		entry.Plugin = redactAI(entry.Plugin)
		entry.Method = redactAI(entry.Method)
		top[i] = entry
	}
	return map[string]any{
		"startUnixMs": p.Start, "endUnixMs": p.End, "running": p.Running, "manual": p.Manual, "samples": p.Samples, "top": top,
		"note": "Plugin and method hits are sampled stack frames, not CPU ownership. Check time overlap with the spikes before drawing conclusions.",
	}
}

// Preview notices are local UI feedback and must never enter provider input.
type aiPreview struct {
	Notices  []string    `json:"notices,omitempty"`
	Messages []aiMessage `json:"messages"`
	Question string      `json:"question"`
}

func (a *assistant) prepare(q aiQuestion, preview *aiPreview) ([]aiMessage, error) {
	n := len(q.Messages)
	if n == 0 || n > 13 || n%2 == 0 {
		return nil, errors.New("Start a new conversation.")
	}
	if preview != nil {
		context := map[string]any{}
		if err := a.previewMemory(q, context, preview); err != nil {
			return nil, err
		}
		if q.Spikes {
			archive, _ := a.app.console.spikeArchive(time.Now())
			var selected []spikeTick
			for _, s := range archive.Spikes {
				if q.SpikeTime == 0 || q.SpikeTime == s.Time {
					selected = append(selected, s)
				}
			}
			if len(selected) > 0 {
				context["slowTickProfiles"] = spikeEvidence(selected, true)
			} else {
				preview.Notices = append(preview.Notices, "No matching slow tick profiles. Enable spike-profiler in the companion and wait for a tick over 50 ms.")
			}
		}
		if q.Health || q.Trend || q.Profile {
			h := a.app.aiReadings()
			if q.Profile {
				p := h.Profile
				if !h.Live || p == nil || p.Samples == 0 {
					preview.Notices = append(preview.Notices, "No main-thread profile was available. Run dashprofile in the Paper console to capture one.")
				} else {
					context["mainThreadProfile"] = profileEvidence(p)
				}
			}
			if q.Health {
				context["server"] = a.app.healthEvidence(h)
			}
			if q.Trend && q.Health {
				context["performanceTrend"] = sampledTrend(h)
			} else if q.Trend {
				context["performanceTrend"] = healthTrend(h)
			}
		}
		if q.Plugins {
			context["plugins"] = a.app.aiPlugins()
		}
		if len(context) > 0 {
			context["assembledAt"] = time.Now().UTC()
			data, _ := json.MarshalIndent(context, "", "  ")
			q.Messages[n-1].Content += "\n\nDashboard snapshot\n" + string(data)
		}
	}
	total := 0
	for i, m := range q.Messages {
		if i%2 == 0 && m.Role != "user" || i%2 == 1 && m.Role != "assistant" || m.Content == "" {
			return nil, errors.New("Invalid conversation.")
		}
		clean := redactAI(m.Content)
		if preview == nil && clean != m.Content {
			return nil, errors.New("Review redactions before sending.")
		}
		q.Messages[i].Content = clean
		total += len(clean)
	}
	// Keep complete exchanges together when a long saved conversation is resumed.
	for preview != nil && total > 96<<10 && len(q.Messages) > 1 {
		total -= len(q.Messages[0].Content) + len(q.Messages[1].Content)
		q.Messages = q.Messages[2:]
	}
	if total > 96<<10 {
		return nil, errors.New("Too much context. Select fewer lines or clear the chat.")
	}
	return q.Messages, nil
}

const aiStreamLimit = time.Hour
const aiKeepaliveInterval = 15 * time.Second

var errAIDuration = errors.New("The request exceeded the one-hour time limit. Check the provider before retrying.")

// Quiet reasoning can last many minutes. Blank NDJSON lines keep the browser
// connection alive without changing the displayed answer or polling the model.
func aiStreamWriter(ctx context.Context, w http.ResponseWriter, cancel context.CancelFunc) (func(any), func()) {
	encoder := json.NewEncoder(w)
	flush := http.NewResponseController(w)
	var mu sync.Mutex
	send := func(value any) {
		mu.Lock()
		defer mu.Unlock()
		_ = flush.SetWriteDeadline(time.Now().Add(45 * time.Second))
		var err error
		if value == nil {
			_, err = io.WriteString(w, "\n")
		} else {
			err = encoder.Encode(value)
		}
		if err != nil || flush.Flush() != nil {
			cancel()
		}
	}
	life, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(aiKeepaliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-life.Done():
				return
			case <-ticker.C:
				send(nil)
			}
		}
	}()
	return send, func() { stop(); <-done }
}

func (a *assistant) handle(w http.ResponseWriter, r *http.Request) {
	// Dashboard authentication has run and setup requires Basic or OIDC.
	if a.app.oidc != nil && a.app.oidc.sessionRole(r) != oidcAdmin {
		writeError(w, 403, "Administrator access required")
		return
	}
	ctx := r.Context()
	a.mu.Lock()
	active := a.active
	cfg, report, generation, reports := a.cfg, a.latest, a.generation, a.reports
	a.mu.Unlock()
	route := r.Method + " " + r.URL.Path
	switch route {
	case "GET /api/ai/chats", "PUT /api/ai/chats", "DELETE /api/ai/chats":
		a.chats(w, r)
		return
	case "GET /api/ai/settings":
		hasKey := cfg.Key != ""
		cfg.Key = ""
		writeJSON(w, 200, map[string]any{"settings": cfg, "hasKey": hasKey, "poolEndpoint": cfg.poolEndpoint(), "healthAvailable": a.app.console != nil,
			"logAvailable": a.app.console != nil && a.app.console.logPath != "", "databaseAvailable": a.app.notifications.maria != nil})
		return
	case "GET /api/ai/investigations":
		writeJSON(w, 200, map[string]any{"reports": reports, "enabled": cfg.monitoring()})
		return
	case "GET /api/ai/progress":
		w.Header().Set("Cache-Control", "no-store")
		var elapsed int64
		if active != nil {
			elapsed = time.Since(active.Start).Milliseconds()
		}
		writeJSON(w, 200, map[string]any{"active": active, "elapsed": elapsed})
		return
	case "GET /api/ai/report":
		writeJSON(w, 200, report)
		return
	}
	decode := func(dst any) bool {
		content, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		limit := int64(192 << 10)
		if route == "POST /api/ai/preview" {
			limit = 2 << 20
		}
		if route == "POST /api/ai/ask" {
			limit += maxChatImages * maxImageEncoded
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
		decoder.DisallowUnknownFields()
		if content != "application/json" || decoder.Decode(dst) != nil || decoder.Decode(new(any)) != io.EOF {
			writeError(w, 400, "Expected a bounded JSON request. Select less text if necessary.")
			return false
		}
		return true
	}
	switch route {
	case "GET /api/ai/simulation", "POST /api/ai/simulation":
		var input struct {
			Revision string `json:"revision"`
		}
		if r.Method == "POST" && !decode(&input) {
			return
		}
		a.simulateIncident(w, r, cfg, generation, input.Revision)
	case "POST /api/ai/disconnect":
		var input struct{ Session string }
		if !decode(&input) {
			return
		}
		if owner, ok := a.chatOwner(r); ok && input.Session != "" {
			a.releasePool(owner, input.Session)
		}
		writeJSON(w, 200, true)
	case "PUT /api/ai/investigations":
		var input struct {
			ID         string  `json:"id"`
			Resolution *string `json:"resolution,omitempty"`
			Resolved   *bool   `json:"resolved"`
		}
		if !decode(&input) {
			return
		}
		if input.Resolved == nil || input.ID == "" {
			writeError(w, 400, "Choose a report and status.")
			return
		}
		if err := a.resolve(ctx, input.ID, *input.Resolved, input.Resolution); err != nil {
			writeError(w, 409, err.Error())
			return
		}
		writeJSON(w, 200, true)
	case "POST /api/ai/models":
		var input aiConfig
		if !decode(&input) {
			return
		}
		if input.Revision != cfg.Revision {
			writeError(w, 409, "Provider settings changed. Reload before listing models.")
			return
		}
		if err := input.validateProvider(); err != nil {
			writeError(w, 400, err.Error())
			return
		}
		input.reuseKey(cfg)
		ids, err := input.models(ctx)
		if err != nil {
			writeError(w, 502, err.Error())
			return
		}
		writeJSON(w, 200, ids)
	case "PUT /api/ai/knowledge":
		var input struct{ Revision, Knowledge string }
		if !decode(&input) {
			return
		}
		if !cfg.SuggestKnowledge || cfg.Revision == "" || cfg.Revision != input.Revision {
			writeError(w, 409, "Settings changed. Reload before reviewing this suggestion.")
			return
		}
		previous := cfg.Knowledge
		cfg.Knowledge = strings.TrimSpace(input.Knowledge)
		if cfg.Knowledge == "" || cfg.Knowledge == previous {
			writeError(w, 400, "Review the suggested change before saving.")
			return
		}
		a.mu.Lock()
		if a.active != nil || len(a.slots) > 0 {
			a.mu.Unlock()
			writeError(w, 409, "An AI request is running. Wait for it to finish before saving server knowledge.")
			return
		}
		err := a.saveLocked(ctx, cfg, false)
		saved := a.cfg
		a.mu.Unlock()
		if err != nil {
			writeError(w, 400, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"revision": saved.Revision, "knowledge": saved.Knowledge, "knowledgeUpdated": saved.KnowledgeUpdated})
	case "PUT /api/ai/settings", "DELETE /api/ai/settings":
		var input aiConfig
		if !decode(&input) {
			return
		}
		if err := a.save(ctx, input, r.Method == "DELETE"); err != nil {
			writeError(w, 400, err.Error())
			return
		}
		writeJSON(w, 200, true)
	case "POST /api/ai/preview", "POST /api/ai/ask":
		var q aiQuestion
		if !decode(&q) {
			return
		}
		if cfg.Revision == "" || cfg.Revision != q.Revision {
			writeError(w, 409, "Provider settings changed. Reload before sending.")
			return
		}
		// Chat overrides apply only to this request.
		if q.Model != "" {
			if len(q.Model) > 200 || strings.TrimSpace(q.Model) != q.Model || strings.ContainsAny(q.Model, "\r\n") {
				writeError(w, 400, "Invalid model ID.")
				return
			}
			cfg.Model = q.Model
		}
		if !validEffort(cfg.Format, q.Effort) {
			writeError(w, 400, "Choose a supported reasoning level.")
			return
		}
		preview := r.URL.Path == "/api/ai/preview"
		var owner string
		if q.Native || q.Session != "" || q.Compact {
			var ok bool
			owner, ok = a.chatOwner(r)
			if !ok || !q.Native || cfg.poolEndpoint() == "" || (!preview && !q.Compact && r.Header.Get("Accept") != "application/x-ndjson") {
				writeError(w, 400, "Choose a streaming Codex Pooler Responses endpoint for a live chat.")
				return
			}
			if q.Compact && (preview || q.Session == "" || len(q.Messages) != 0 || len(q.Images) != 0 || q.Image != "") || !q.Compact && q.Session != "" && len(q.Messages) != 1 {
				writeError(w, 400, "Invalid live chat request.")
				return
			}
			if q.Session != "" && a.poolLookup(owner, q.Session, cfg, false) == nil {
				if preview && q.Prompt != "" {
					writeJSON(w, 200, map[string]bool{"reconnect": true})
					return
				}
				writeError(w, 409, errPoolLost.Error())
				return
			}
		}
		var messages []aiMessage
		var review *aiPreview
		if preview {
			review = &aiPreview{}
		}
		var err error
		if !q.Compact {
			messages, err = a.prepare(q, review)
		}
		if err != nil {
			writeError(w, 400, err.Error())
			return
		}
		if preview {
			if q.Prompt != "" {
				review.Messages = messages
				review.Question = redactAI(q.Prompt)
				writeJSON(w, 200, review)
				return
			}
			writeJSON(w, 200, messages)
			return
		}
		select {
		case a.slots <- struct{}{}:
			defer func() { <-a.slots }()
		default:
			writeError(w, 429, "The assistant is busy. Try again shortly.")
			return
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(generation, cancel)()
		images, valid := q.chatImages()
		if !valid {
			writeError(w, 400, "Attach up to four valid JPEG images of at most 3 MiB each.")
			return
		}
		ctx, deadline := context.WithTimeoutCause(ctx, aiStreamLimit, errAIDuration)
		defer deadline()
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(aiStreamLimit + 10*time.Second))
		if q.Compact {
			session, err := a.poolTurn(ctx, generation, cfg, owner, q, nil, nil, nil)
			if err != nil {
				writeError(w, 502, err.Error())
				return
			}
			writeJSON(w, 200, map[string]string{"session": session})
			return
		}
		if r.Header.Get("Accept") == "application/x-ndjson" {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Accel-Buffering", "no")
			send, stop := aiStreamWriter(ctx, w, cancel)
			defer stop()
			send(aiProgress{})
			var latest aiProgress
			notify := func(p aiProgress) {
				latest = p
				p.Answer = cfg.visibleAnswer(p.Answer)
				if ctx.Err() == nil {
					send(p)
				}
			}
			var session string
			if q.Native {
				session, err = a.poolTurn(ctx, generation, cfg, owner, q, messages, images, notify)
			} else {
				_, err = cfg.askHTTP(ctx, messages, q.Effort, images, notify, 0)
			}
			if cause := context.Cause(ctx); cause == errAIDuration {
				err = cause
			}
			if err != nil || ctx.Err() != nil {
				message := "Request canceled."
				if err != nil {
					message = err.Error()
				}
				send(map[string]string{"error": message})
			} else {
				answer, suggestion := cfg.splitSuggestion(latest.Answer)
				latest.Answer = answer
				send(struct {
					aiProgress
					Suggestion string `json:"suggestion,omitempty"`
					Done       bool   `json:"done"`
					Session    string `json:"session,omitempty"`
				}{latest, suggestion, true, session})
			}
			return
		}
		answer, err := cfg.askHTTP(ctx, messages, q.Effort, images, nil, 0)
		if context.Cause(ctx) == errAIDuration {
			err = errAIDuration
		}
		if err != nil {
			writeError(w, 502, err.Error())
			return
		}
		answer, suggestion := cfg.splitSuggestion(answer)
		writeJSON(w, 200, map[string]string{"answer": answer, "suggestion": suggestion})
	default:
		http.NotFound(w, r)
	}
}
