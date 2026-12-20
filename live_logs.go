package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"time"
)

// One cursor per subscription. On rotation, truncation or a missed burst
// send a fresh bounded snapshot instead of appending to the old file.
type logCursor struct {
	previous os.FileInfo
	offset   int64
	anchor   []byte
	errors   *errorIndex
	groups   map[string]errorGroup
	partial  bool
}

func (console *paperConsole) watchLogs(page string) func(context.Context) any {
	var cursor logCursor
	var archives, crashes time.Time
	var missing bool
	changed := func(path string, last *time.Time) bool {
		if path == "" {
			return false
		}
		var stamp time.Time
		if info, err := os.Lstat(path); err == nil {
			stamp = info.ModTime()
		}
		different := !stamp.Equal(*last)
		*last = stamp
		return different
	}
	// The browser fetches the lists on ready. Only signal later changes.
	if page == "errors" {
		changed(console.crashDir, &crashes)
	}
	if page != "console" && console.logPath != "" {
		changed(filepath.Dir(console.logPath), &archives)
	}
	return func(ctx context.Context) any {
		msg := map[string]any{"event": "log"}
		if page == "errors" && changed(console.crashDir, &crashes) {
			msg["crashes"] = true
		}
		if console.logPath != "" {
			dir := filepath.Dir(console.logPath)
			if page != "console" && changed(dir, &archives) {
				msg["archives"] = true
			}
			err := cursor.update(ctx, console.logPath, page, msg)
			if err != nil {
				if !missing {
					msg["missing"] = true
				}
				missing = true
				cursor = logCursor{}
			} else {
				if missing {
					msg["archives"] = true
				}
				missing = false
			}
		}
		if len(msg) == 1 {
			return nil
		}
		return msg
	}
}

func (c *logCursor) update(ctx context.Context, path, page string, msg map[string]any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return os.ErrInvalid
	}
	same := c.previous != nil && os.SameFile(c.previous, info)
	if same && info.Size() == c.previous.Size() && info.ModTime() == c.previous.ModTime() {
		return nil
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	file, info, err := openRegularFile(root, filepath.Base(path))
	if err != nil {
		return err
	}
	defer file.Close()
	size := info.Size()
	reset := !same || !os.SameFile(c.previous, info) || size <= c.previous.Size() || size-c.offset > historyPageSize
	if !reset && len(c.anchor) > 0 {
		check := make([]byte, len(c.anchor))
		_, err = file.ReadAt(check, c.offset-int64(len(check)))
		reset = err != nil || !bytes.Equal(c.anchor, check)
	}
	limit := int64(historyPageSize)
	if page == "errors" {
		limit = 16 << 20
	}
	if page == "console" {
		limit = consoleTailBytes
	}
	if reset {
		c.offset = max(0, size-limit)
	}
	data, err := io.ReadAll(io.NewSectionReader(file, c.offset, size-c.offset))
	if err != nil {
		return err
	}
	if reset && c.offset > 0 {
		var prev [1]byte
		if _, err = file.ReadAt(prev[:], c.offset-1); err != nil {
			return err
		}
		if prev[0] != '\n' {
			if i := bytes.IndexByte(data, '\n'); i >= 0 {
				data = data[i+1:]
			}
		}
	}
	// Hold incomplete lines for the next write. Never split a UTF-8 character.
	if end := bytes.LastIndexByte(data, '\n'); end >= 0 {
		c.offset = size - int64(len(data)-end-1)
		data = data[:end+1]
	} else if int64(len(data)) < limit {
		data = nil
	} else {
		c.offset = size
	}
	c.previous = info
	c.anchor = make([]byte, min(c.offset, 64))
	if len(c.anchor) > 0 {
		if _, err = file.ReadAt(c.anchor, c.offset-int64(len(c.anchor))); err != nil {
			return err
		}
	}
	if page != "errors" {
		if reset || len(data) > 0 {
			msg["reset"] = reset
			msg["text"] = string(data)
		}
		return nil
	}
	if reset {
		c.errors = newErrorIndex()
		c.errors.partial = size > limit
		c.groups = nil
	}
	if err := c.errors.read(ctx, bytes.NewReader(data), false); err != nil {
		return err
	}
	snapshot := c.errors.snapshot()
	next := make(map[string]errorGroup, len(snapshot.Groups))
	var delta []*errorGroup
	var removed []string
	for _, g := range snapshot.Groups {
		next[g.ID] = *g
		if c.groups[g.ID] != *g {
			delta = append(delta, g)
		}
	}
	for key := range c.groups {
		if _, ok := next[key]; !ok {
			removed = append(removed, key)
		}
	}
	if reset || len(delta)+len(removed) > 0 || c.partial != snapshot.Partial {
		msg["reset"], msg["groups"], msg["removed"], msg["partial"] = reset, delta, removed, snapshot.Partial
	}
	c.groups, c.partial = next, snapshot.Partial
	return nil
}
