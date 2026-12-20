package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type errorGroup struct {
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
	reader := bufio.NewReaderSize(io.LimitReader(input, limit+1), 64<<10)
	seen := make(map[string]*errorGroup)
	var current *errorGroup
	var cause string
	flush := func() {
		if current == nil {
			return
		}
		key := current.Level + "\n" + current.Source + "\n" + variableID.ReplaceAllString(current.Message+"\n"+cause, "<id>")
		if prior := seen[key]; prior != nil {
			prior.Count++
			prior.Last, prior.Example, prior.Message = current.Last, current.Example, current.Message
		} else if len(seen) < 500 {
			seen[key] = current
			result.Groups = append(result.Groups, current)
		} else {
			result.Partial = true
		}
		current, cause = nil, ""
	}
	skip := result.Partial
	for consumed := 0; ; {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		raw, err := reader.ReadSlice('\n')
		consumed += len(raw)
		if err == bufio.ErrBufferFull {
			result.Partial, skip = true, true
			flush()
			continue
		}
		if err != nil && err != io.EOF {
			return result, err
		}
		if skip {
			skip = false
			if err == io.EOF {
				break
			}
			continue
		}
		if consumed > limit && compressed {
			result.Partial = true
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
			if current == nil || parts[2] != current.Level || !frame {
				flush()
				switch parts[2] {
				case "ERROR", "FATAL", "SEVERE", "WARN", "WARNING":
					source := parts[3]
					if hint := pluginHint.FindStringSubmatch(body); hint != nil {
						source = hint[1] + hint[2]
					}
					if source == "" {
						source = "Unknown"
					}
					current = &errorGroup{Level: parts[2], Source: source, Message: body, First: parts[1], Last: parts[1], Count: 1}
				}
			}
		} else if paperTime.MatchString(line) {
			flush()
		}
		if current != nil {
			if strings.HasPrefix(body, "Caused by: ") || (cause == "" && exceptionLine.MatchString(body)) {
				cause = body
			}
			if len(current.Example) < 8192 && line != "" {
				current.Example += line + "\n"
				if len(current.Example) > 8192 {
					current.Example = current.Example[:8192] + "\n… [example shortened]"
				}
			}
		}
		if err == io.EOF {
			break
		}
	}
	flush()
	slices.SortStableFunc(result.Groups, func(a, b *errorGroup) int { return b.Count - a.Count })
	return result, nil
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
