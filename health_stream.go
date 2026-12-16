package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// One file monitor serves every open Dashboard and Updates tab. Each client
// needs only the most recent snapshot, even if its connection falls behind.
type healthFeed struct {
	mu        sync.Mutex
	listeners map[chan []byte]struct{}
	current   []byte
}

func (feed *healthFeed) subscribe(directory string) (<-chan []byte, func()) {
	feed.mu.Lock()
	defer feed.mu.Unlock()
	if feed.listeners == nil {
		feed.listeners = make(map[chan []byte]struct{})
		go feed.monitor(directory)
	}
	ch := make(chan []byte, 1)
	feed.listeners[ch] = struct{}{}
	if feed.current != nil {
		ch <- feed.current
	}
	return ch, func() {
		feed.mu.Lock()
		delete(feed.listeners, ch)
		feed.mu.Unlock()
	}
}

func (feed *healthFeed) monitor(directory string) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var modified time.Time
	var report healthReport
	var lastSend time.Time
	var previousError bool
	for ; ; <-ticker.C {
		feed.mu.Lock()
		if len(feed.listeners) == 0 {
			feed.listeners = nil
			feed.current = nil
			feed.mu.Unlock()
			return
		}
		feed.mu.Unlock()

		// The companion atomically replaces this file. Only parse it again
		// after a change, and expire the last reading if Paper stops ticking.
		root, err := os.OpenRoot(directory)
		var stamp time.Time
		if err == nil {
			var info os.FileInfo
			info, err = root.Lstat("PaperMCDash/health.json")
			root.Close()
			if err == nil {
				stamp = info.ModTime()
			}
		}
		changed := !stamp.Equal(modified)
		if err != nil {
			report = healthReport{}
		} else if changed || previousError || len(report.Samples) == 0 {
			report, err = readHealth(directory)
		}
		failed := err != nil && !errors.Is(err, os.ErrNotExist)
		if len(report.Samples) > 0 {
			fresh := report.fresh()
			changed = changed || report.Live != fresh
			report.Live = fresh
		}
		if !changed && failed == previousError && time.Since(lastSend) < 8*time.Second {
			continue
		}
		previousError, modified, lastSend = failed, stamp, time.Now()
		data := []byte("null")
		if failed {
			data, _ = json.Marshal(map[string]string{"error": healthReadError})
		} else if len(report.Samples) > 0 {
			data, _ = json.Marshal(report)
		}
		feed.mu.Lock()
		feed.current = data
		for ch := range feed.listeners {
			select {
			case <-ch:
			default:
			}
			ch <- data
		}
		feed.mu.Unlock()
	}
}

func (app *dashboard) healthStream() http.HandlerFunc {
	feed := new(healthFeed)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") == "" {
			writeError(w, http.StatusForbidden, "Missing dashboard origin")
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
		updates, unsubscribe := feed.subscribe(app.console.pluginsDir)
		defer unsubscribe()
		for {
			select {
			case <-ctx.Done():
				return
			case data := <-updates:
				if app.oidc != nil && app.oidc.sessionRole(r) == 0 {
					ws.Close(websocket.StatusPolicyViolation, "Session expired")
					return
				}
				send, stop := context.WithTimeout(ctx, 5*time.Second)
				err := ws.Write(send, websocket.MessageText, data)
				stop()
				if err != nil {
					return
				}
			}
		}
	}
}
