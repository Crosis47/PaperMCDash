package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Events contain no records. Clients fetch changed resources through their
// existing permission-checked endpoints. Coalesce bursts for slow readers.
type liveBus struct {
	mu      sync.Mutex
	clients map[*subscription]bool
}

type subscription struct {
	topics  map[string]bool
	pending map[string]bool
	wake    chan struct{}
}

func (b *liveBus) publish(topic string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for sub := range b.clients {
		if sub.topics[topic] {
			name, _, _ := strings.Cut(topic, ":")
			sub.pending[name] = true
			select {
			case sub.wake <- struct{}{}:
			default:
			}
		}
	}
}

func (b *liveBus) subscribe(topics []string) (*subscription, func()) {
	s := &subscription{topics: map[string]bool{}, pending: map[string]bool{}, wake: make(chan struct{}, 1)}
	for _, topic := range topics {
		s.topics[topic] = true
	}
	b.mu.Lock()
	if b.clients == nil {
		b.clients = make(map[*subscription]bool)
	}
	b.clients[s] = true
	b.mu.Unlock()
	return s, func() { b.mu.Lock(); delete(b.clients, s); b.mu.Unlock() }
}

func (b *liveBus) take(s *subscription) map[string]bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	events := s.pending
	s.pending = map[string]bool{}
	return events
}

type livePlan struct {
	topics   []string
	health   bool
	allowed  func() bool
	monitor  func(context.Context) any
	interval time.Duration
}

func (app *dashboard) planLive(r *http.Request, authenticated bool) (livePlan, bool) {
	page := r.URL.Query().Get("page")
	p := livePlan{}
	admin := func() bool { return app.canSeePlayers(r, authenticated) }
	if r.URL.Path == "/api/files/live" {
		m := app.files
		if m == nil || page != "files" {
			return p, false
		}
		p.allowed = func() bool { return admin() || (app.oidc == nil && m.canWrite(r)) }
		root := m.roots[r.URL.Query().Get("root")]
		path := r.URL.Query().Get("path")
		if path == "" {
			path = "."
		}
		if !p.allowed() || root == nil || !validFilePath(path) {
			return p, false
		}
		p.monitor, p.interval = watchDirectory(root, path), time.Second
		return p, true
	}
	switch page {
	case "assistant", "investigations":
		if app.assistant == nil {
			return p, false
		}
		p.allowed = admin
		p.topics = []string{"investigations", "ai-progress"}
	case "network", "dashboard":
		p.health = app.console != nil
		if page == "dashboard" {
			p.topics = []string{"inventory", "updates", "paper"}
			if app.canDeliver(r) {
				p.topics = append(p.topics, "history")
			}
		}
	case "plugins", "sources":
		p.topics = []string{"inventory", "updates"}
	case "repositories":
		p.allowed = admin
		p.topics = []string{"inventory", "credentials"}
	case "history":
		p.allowed = func() bool { return app.canDeliver(r) }
		p.topics = []string{"history"}
	case "database":
		p.topics = []string{"database"}
		if authenticated && admin() {
			p.topics = append(p.topics, "schemas")
		}
	case "notifications":
		if app.notifications == nil {
			return p, false
		}
		owner, _ := app.notifications.identity(r)
		if owner == "" {
			return p, false
		}
		p.topics = []string{"settings:" + owner, "link:" + owner, "gateway"}
		p.allowed = func() bool { current, _ := app.notifications.identity(r); return owner == current }
	case "logs", "errors", "console":
		if app.console == nil || !admin() {
			return p, false
		}
		p.allowed = admin
		p.monitor, p.interval = app.console.watchLogs(page), 350*time.Millisecond
	default:
		return p, false
	}
	return p, p.allowed == nil || p.allowed()
}

func (app *dashboard) liveStream(authenticated bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		plan, ok := app.planLive(r, authenticated)
		if !ok {
			writeError(w, 403, "Live view unavailable")
			return
		}
		// Pages already fetching the inventory get the sidebar fields with it.
		if !slices.Contains(plan.topics, "inventory") {
			plan.topics = append(plan.topics, "sidebar")
		}
		app.streamPage(w, r, plan, authenticated, false)
	}
}

func (app *dashboard) streamPage(w http.ResponseWriter, r *http.Request, plan livePlan, authenticated, legacy bool) {
	if r.Header.Get("Origin") == "" {
		writeError(w, 403, "Missing dashboard origin")
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if app.ctx != nil {
		stop := context.AfterFunc(app.ctx, cancel)
		defer stop()
	}
	ctx = ws.CloseRead(ctx)
	valid := func() bool {
		return (app.oidc == nil || app.oidc.sessionRole(r) != 0) && (plan.allowed == nil || plan.allowed())
	}
	write := func(data []byte) bool {
		if !valid() {
			ws.Close(websocket.StatusPolicyViolation, "Session expired")
			return false
		}
		send, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		return ws.Write(send, websocket.MessageText, data) == nil
	}
	send := func(value any) bool { data, err := json.Marshal(value); return err == nil && write(data) }
	var health <-chan healthMessage
	if plan.health {
		updates, unsubscribe := app.console.feed.subscribe(app.console.pluginsDir)
		defer unsubscribe()
		health = updates
	}
	sub, leave := app.live.subscribe(plan.topics)
	defer leave()
	var check, heartbeat <-chan time.Time
	if !legacy {
		if plan.monitor != nil {
			ticker := time.NewTicker(plan.interval)
			defer ticker.Stop()
			check = ticker.C
		}
		pulse := time.NewTicker(8 * time.Second)
		defer pulse.Stop()
		heartbeat = pulse.C
		if !write([]byte(`{"event":"ready"}`)) {
			return
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat:
			if !write([]byte(`{"event":"heartbeat"}`)) {
				return
			}
		case <-check:
			if !valid() {
				return
			}
			if value := plan.monitor(ctx); value != nil && !send(value) {
				return
			}
		case <-sub.wake:
			for topic := range app.live.take(sub) {
				event := map[string]any{"event": topic}
				if topic == "database" && app.notifications != nil && app.notifications.maria != nil {
					event["sample"] = app.notifications.maria.latest.Load()
				}
				if !send(event) {
					return
				}
			}
		case msg := <-health:
			data := msg.public
			if msg.admin != nil && app.canSeePlayers(r, authenticated) {
				data = msg.admin
			}
			if !write(data) {
				return
			}
		}
	}
}

// Watch only metadata in the active folder. After the first snapshot,
// a large folder needs only the changed entries and deleted names.
func watchDirectory(root *os.Root, path string) func(context.Context) any {
	var last map[string]string
	var failed bool
	return func(ctx context.Context) any {
		entries, err := directoryEntries(root, path)
		if err != nil {
			if failed {
				return nil
			}
			failed = true
			return map[string]any{"event": "folder", "unavailable": true}
		}
		reset := last == nil || failed
		next := make(map[string]string, len(entries))
		changed := []fileEntry{}
		for _, entry := range entries {
			if reset || last[entry.Name] != entry.Revision {
				changed = append(changed, entry)
			}
			next[entry.Name] = entry.Revision
			delete(last, entry.Name)
		}
		var removed []string
		for name := range last {
			removed = append(removed, name)
		}
		last, failed = next, false
		if !reset && len(changed)+len(removed) == 0 {
			return nil
		}
		return map[string]any{"event": "folder", "reset": reset, "entries": changed, "removed": removed}
	}
}

type jarStamp struct{ size, modified int64 }

func jarStamps(dir string) (map[string]jarStamp, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	stamps := map[string]jarStamp{}
	for _, entry := range entries {
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".jar") || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		stamps[entry.Name()] = jarStamp{info.Size(), info.ModTime().UnixNano()}
	}
	return stamps, nil
}

// Check the top-level JARs once for the entire server. Require two matching
// observations so copying a JAR does not start a scan on every write.
func (app *dashboard) watchPlugins(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	previous, _ := jarStamps(app.state.Directory)
	changed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			current, err := jarStamps(app.state.Directory)
			if err != nil {
				continue
			}
			if !maps.Equal(current, previous) {
				previous, changed = current, true
			} else if changed {
				app.mu.Lock()
				app.startScanLocked(true)
				app.mu.Unlock()
				changed = false
			}
		}
	}
}
