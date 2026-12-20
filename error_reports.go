package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type errorGroup struct {
	ID      string `json:"id"`
	Level   string `json:"level"`
	Source  string `json:"source"`
	Message string `json:"message"`
	First   string `json:"first"`
	Last    string `json:"last"`
	Count   int    `json:"count"`
	Example string `json:"example"`
}

type errorSummary struct {
	Groups  []*errorGroup `json:"groups"`
	Partial bool          `json:"partial"`
}

var eventHeader = regexp.MustCompile(`^\[(\d\d:\d\d:\d\d)(?:[.,]\d+)?\]\s+\[(?:[^\]]+/)?([A-Z]+)\](?: \[([^\]]+)\])?:?\s*(.*)$`)
var pluginHint = regexp.MustCompile(`(?i)^(?:\[([^\]]+)\]|(?:Could not pass event \S+ to |Error occurred while (?:enabling|disabling) |Task #\d+ for |Plugin )([\w.-]+))`)
var variableID = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}\b|#\d+\b`)
var exceptionLine = regexp.MustCompile(`^(?:Caused by: |Suppressed: |[\w.$]+(?:Exception|Error)(?:$|:))`)

func aggregateLog(ctx context.Context, file *os.File, size int64, compressed bool) (errorSummary, error) {
	const limit = 16 << 20
	result := errorSummary{Groups: []*errorGroup{}}
	var input io.Reader = file
	if compressed {
		gz, err := gzip.NewReader(file)
		if err != nil {
			return result, err
		}
		defer gz.Close()
		input = gz
	} else if size > limit {
		result.Partial = true
		input = io.NewSectionReader(file, size-limit-1, limit+1)
	}
	index := newErrorIndex()
	index.skip, index.partial = result.Partial, result.Partial
	if err := index.read(ctx, io.LimitReader(input, limit+1), compressed); err != nil {
		return result, err
	}
	return index.snapshot(), nil
}

// Keep the last event open between appends. Java can write the exception
// and the cause in separate writes after the timestamped log header.
type errorIndex struct {
	seen          map[string]errorGroup
	current       *errorGroup
	cause         string
	partial, skip bool
}

func newErrorIndex() *errorIndex { return &errorIndex{seen: map[string]errorGroup{}} }

func (index *errorIndex) pending() (string, errorGroup) {
	g := *index.current
	key := g.Level + "\n" + g.Source + "\n" + variableID.ReplaceAllString(g.Message+"\n"+index.cause, "<id>")
	g.ID = fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	if prior, ok := index.seen[key]; ok {
		g.Count += prior.Count
		g.First = prior.First
	}
	return key, g
}

func (index *errorIndex) commit() {
	if index.current == nil {
		return
	}
	key, g := index.pending()
	if _, ok := index.seen[key]; ok || len(index.seen) < 500 {
		index.seen[key] = g
	} else {
		index.partial = true
	}
	index.current, index.cause = nil, ""
}

func (index *errorIndex) snapshot() errorSummary {
	result := errorSummary{Groups: []*errorGroup{}, Partial: index.partial}
	var pending string
	if index.current != nil {
		key, g := index.pending()
		if _, ok := index.seen[key]; ok || len(index.seen) < 500 {
			pending = key
			result.Groups = append(result.Groups, &g)
		} else {
			result.Partial = true
		}
	}
	for key, g := range index.seen {
		if key != pending {
			result.Groups = append(result.Groups, &g)
		}
	}
	slices.SortFunc(result.Groups, func(a, b *errorGroup) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		if a.First != b.First {
			return strings.Compare(a.First, b.First)
		}
		return strings.Compare(a.Message, b.Message)
	})
	return result
}

func (index *errorIndex) read(ctx context.Context, input io.Reader, compressed bool) error {
	reader := bufio.NewReaderSize(input, 64<<10)
	const limit = 16 << 20
	for consumed := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, err := reader.ReadSlice('\n')
		consumed += len(raw)
		if err == bufio.ErrBufferFull {
			index.partial, index.skip = true, true
			index.commit()
			continue
		}
		if err != nil && err != io.EOF {
			return err
		}
		if index.skip {
			index.skip = false
			if err == io.EOF {
				break
			}
			continue
		}
		if consumed > limit && compressed {
			index.partial = true
			break
		}
		line := strings.TrimRight(string(raw), "\r\n")
		parts := eventHeader.FindStringSubmatch(line)
		body := strings.TrimSpace(line)
		if parts != nil {
			body = parts[4]
			// Some plugins log each frame with its own timestamp and severity.
			frame := strings.HasPrefix(body, "at ") || strings.HasPrefix(body, "... ") ||
				strings.HasPrefix(body, "Caused by: ") || strings.HasPrefix(body, "Suppressed: ")
			if index.current == nil || parts[2] != index.current.Level || !frame {
				index.commit()
				switch parts[2] {
				case "ERROR", "FATAL", "SEVERE", "WARN", "WARNING":
					source := parts[3]
					if hint := pluginHint.FindStringSubmatch(body); hint != nil {
						source = hint[1] + hint[2]
					}
					if source == "" {
						source = "Unknown"
					}
					index.current = &errorGroup{Level: parts[2], Source: source, Message: body, First: parts[1], Last: parts[1], Count: 1}
				}
			}
		} else if paperTime.MatchString(line) {
			index.commit()
		}
		if index.current != nil {
			if strings.HasPrefix(body, "Caused by: ") || (index.cause == "" && exceptionLine.MatchString(body)) {
				index.cause = body
			}
			if len(index.current.Example) < 8192 && line != "" {
				index.current.Example += line + "\n"
				if len(index.current.Example) > 8192 {
					index.current.Example = index.current.Example[:8192] + "\n… [example shortened]"
				}
			}
		}

		if err == io.EOF {
			break
		}
	}
	return nil
}

var reportName = regexp.MustCompile(`^crash-[0-9]{4}-[0-9]{2}-[0-9]{2}_[0-9]{2}\.[0-9]{2}\.[0-9]{2}-server(?:-[0-9]+)?\.txt$`)

func (console *paperConsole) crashReports(authenticated bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authenticated && !localCredentialRequest(r) {
			writeError(w, 403, "Crash reports require local or authenticated access.")
			return
		}
		dir := console.crashDir
		if dir == "" {
			writeError(w, 403, "Set PPU_CRASH_REPORTS to the Paper crash-reports directory to view reports.")
			return
		}
		dir = filepath.Clean(dir)
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			writeError(w, 404, "Crash report directory unavailable. Paper may not have created it yet. Check the configured path and mount.")
			return
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			writeError(w, 403, "Cannot open the crash report directory.")
			return
		}
		defer root.Close()
		name := r.PathValue("report")
		if name == "" {
			entries, err := os.ReadDir(dir)
			if err != nil {
				writeError(w, 403, "Cannot list crash reports.")
				return
			}
			names := []string{}
			for _, entry := range entries {
				if reportName.MatchString(entry.Name()) && entry.Type().IsRegular() {
					names = append(names, entry.Name())
				}
			}
			slices.Reverse(names)
			writeJSON(w, 200, names)
			return
		}
		if !reportName.MatchString(name) {
			writeError(w, 404, "Unknown server crash report.")
			return
		}
		before, err := root.Lstat(name)
		if err != nil || !before.Mode().IsRegular() {
			writeError(w, 404, "Report unavailable.")
			return
		}
		file, err := root.Open(name)
		if err != nil {
			writeError(w, 403, "Cannot open this crash report.")
			return
		}
		defer file.Close()
		opened, err := file.Stat()
		if err != nil || !os.SameFile(before, opened) {
			writeError(w, 409, "Report changed. Refresh the list.")
			return
		}
		const limit = 2 << 20
		data, err := io.ReadAll(io.LimitReader(file, limit+1))
		if err != nil {
			writeError(w, 422, "Cannot read this crash report.")
			return
		}
		writeJSON(w, 200, map[string]any{"text": string(data[:min(len(data), limit)]), "partial": len(data) > limit})
	}
}
