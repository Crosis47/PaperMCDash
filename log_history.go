package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const historyPageSize = 128 << 10

// The configured live file is exposed under a fixed alias alongside dated rotations.
var archiveName = regexp.MustCompile("^[0-9]{4}-[0-9]{2}-[0-9]{2}-[0-9]+\\.log(?:\\.gz)?$")

func (console *paperConsole) logHistory(authenticated bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if console.logPath == "" || (!authenticated && !localCredentialRequest(r)) {
			writeError(w, http.StatusForbidden, "Log history requires access to the configured console log")
			return
		}
		root, err := os.OpenRoot(filepath.Dir(console.logPath))
		if err != nil {
			writeError(w, 503, "Could not open the Paper logs directory.")
			return
		}
		defer root.Close()
		name := r.PathValue("archive")
		if name == "" {
			entries, err := os.ReadDir(filepath.Dir(console.logPath))
			if err != nil {
				writeError(w, 503, "Could not list Paper logs.")
				return
			}
			names := make([]string, 0)
			for _, entry := range entries {
				if entry.Type().IsRegular() && archiveName.MatchString(entry.Name()) && entry.Name() != filepath.Base(console.logPath) {
					names = append(names, entry.Name())
				}
			}
			slices.SortFunc(names, func(a, b string) int {
				if a[:10] != b[:10] {
					return strings.Compare(b, a)
				}
				// Rotation 10 is newer than rotation 9 on the same day.
				left, _, _ := strings.Cut(a[11:], ".")
				right, _, _ := strings.Cut(b[11:], ".")
				if len(left) != len(right) {
					return len(right) - len(left)
				}
				return strings.Compare(b, a)
			})
			if info, err := root.Lstat(filepath.Base(console.logPath)); err == nil && info.Mode().IsRegular() {
				names = append([]string{"latest.log"}, names...)
			}
			writeJSON(w, 200, names)
			return
		}
		live := name == "latest.log"
		if live {
			name = filepath.Base(console.logPath)
		} else if !archiveName.MatchString(name) || name == filepath.Base(console.logPath) {
			writeError(w, 404, "Unknown Paper log.")
			return
		}
		var offset int64
		if raw := r.URL.Query().Get("offset"); raw != "" {
			offset, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || offset < 0 {
				writeError(w, 400, "Invalid log position.")
				return
			}
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			writeError(w, 404, "Log unavailable. Refresh the archive list.")
			return
		}
		file, err := root.Open(name)
		if err != nil {
			writeError(w, 403, "Could not open this log.")
			return
		}
		defer file.Close()
		opened, err := file.Stat()
		if err != nil || !os.SameFile(info, opened) {
			writeError(w, 409, "Log changed. Refresh the archive list.")
			return
		}
		compressed := strings.HasSuffix(name, ".gz")
		if r.URL.Query().Get("errors") == "1" {
			result, err := aggregateLog(r.Context(), file, opened.Size(), compressed)
			if err != nil {
				writeError(w, 422, "Could not scan this log. It may be incomplete or damaged.")
				return
			}
			writeJSON(w, 200, result)
			return
		}
		if r.URL.Query().Get("range") == "1" {
			span, err := archiveTimes(r.Context(), file, compressed)
			if err != nil {
				writeError(w, 422, "Could not read log timestamps.")
				return
			}
			writeJSON(w, 200, span)
			return
		}
		q := r.URL.Query()
		if live && !compressed && q.Get("tail") == "1" && opened.Size() > historyPageSize {
			offset = opened.Size() - historyPageSize
			if _, err := file.Seek(offset-1, io.SeekStart); err != nil {
				writeError(w, 422, "Could not seek to the latest log lines.")
				return
			}
			if first, err := bufio.NewReaderSize(file, historyPageSize).ReadSlice('\n'); err == nil {
				offset += int64(len(first)) - 1
			}
		}
		rules, err := parseLogRules(q["rule"])
		if err != nil {
			writeError(w, 400, err.Error())
			return
		}
		filter := logFilter{search: strings.ToLower(q.Get("search")), hidden: q["hide"], exclude: q["exclude"], rules: rules, anyRule: q.Get("match") == "any"}
		filter.whitelist = q.Get("whitelist") == "1"
		for i, term := range filter.exclude {
			filter.exclude[i] = strings.ToLower(term)
		}
		if len(filter.search) > 2048 || len(filter.exclude) > 32 || len(filter.hidden) > 5 {
			writeError(w, 400, "Use a shorter search or fewer filters.")
			return
		}
		data, next, more, err := readArchivePage(r.Context(), file, offset, compressed, filter)
		if err != nil {
			writeError(w, 422, "Could not read this page. The log may be incomplete or damaged.")
			return
		}
		var players []string
		if filter.whitelist {
			for line := range bytes.Lines(data) {
				players = append(players, deniedPlayer(string(line)))
			}
		}
		writeJSON(w, 200, struct {
			Output  string   `json:"output"`
			More    bool     `json:"more"`
			Next    int64    `json:"next"`
			Players []string `json:"players,omitempty"`
		}{string(data), more, next, players})
	}
}

type logTimes struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

var paperTime = regexp.MustCompile(`^\[([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.,][0-9]+)?\]`)

// Stream the entire rotation, keeping only its first and last timestamp.
func archiveTimes(ctx context.Context, reader io.Reader, compressed bool) (logTimes, error) {
	var span logTimes
	if compressed {
		archive, err := gzip.NewReader(reader)
		if err != nil {
			return span, err
		}
		defer archive.Close()
		reader = archive
	}
	lines := bufio.NewReader(reader)
	continuation := false
	for {
		if err := ctx.Err(); err != nil {
			return logTimes{}, err
		}
		line, err := lines.ReadSlice('\n')
		if !continuation && paperTime.Match(line) {
			span.End = string(line[1:9])
			if span.Start == "" {
				span.Start = span.End
			}
		}
		continuation = err == bufio.ErrBufferFull
		if err == io.EOF {
			return span, nil
		}
		if err != nil && !continuation {
			return logTimes{}, err
		}
	}
}

type logFilter struct {
	whitelist       bool
	search          string
	hidden, exclude []string
	rules           []logRule
	anyRule         bool
}

var logLevel = regexp.MustCompile(`(?i)(?:/|\[)(INFO|WARN(?:ING)?|ERROR|FATAL|SEVERE|DEBUG|TRACE)\]`)

func (f logFilter) matches(line []byte) bool {
	if f.whitelist && deniedPlayer(string(line)) == "" {
		return false
	}
	level := "OTHER"
	if m := logLevel.FindSubmatch(line); m != nil {
		level = strings.ToUpper(string(m[1]))
		switch level {
		case "WARNING":
			level = "WARN"
		case "SEVERE", "FATAL":
			level = "ERROR"
		case "TRACE":
			level = "DEBUG"
		}
	}
	if slices.Contains(f.hidden, level) {
		return false
	}
	text := strings.ToLower(string(line))
	for _, term := range f.exclude {
		if term != "" && strings.Contains(text, term) {
			return false
		}
	}
	return strings.Contains(text, f.search) && (len(f.rules) == 0 || f.matchesRules(text, level))
}

func readArchivePage(ctx context.Context, file *os.File, offset int64, compressed bool, filter logFilter) ([]byte, int64, bool, error) {
	start := offset
	var reader io.Reader = file
	if compressed {
		archive, err := gzip.NewReader(file)
		if err != nil {
			return nil, 0, false, err
		}
		defer archive.Close()
		reader = archive
		// Seek in uncompressed bytes without retaining earlier pages.
		for offset > 0 {
			if err := ctx.Err(); err != nil {
				return nil, 0, false, err
			}
			n, err := io.CopyN(io.Discard, archive, min(offset, historyPageSize))
			if err != nil {
				return nil, 0, false, err
			}
			offset -= n
		}
	} else if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, 0, false, err
	}
	if filter.whitelist || filter.search != "" || len(filter.hidden)+len(filter.exclude)+len(filter.rules) > 0 {
		// The cursor counts uncompressed input bytes, including hidden lines.
		lines := bufio.NewReaderSize(reader, historyPageSize)
		var out []byte
		for {
			if err := ctx.Err(); err != nil {
				return nil, 0, false, err
			}
			// Peek one bounded chunk and consume complete lines, keeping any
			// partial line in the buffer for the next read.
			chunk, err := lines.Peek(historyPageSize)
			if err != nil && err != io.EOF {
				return nil, 0, false, err
			}
			if len(chunk) == 0 {
				return out, start, false, nil
			}
			n := len(chunk)
			if err == nil {
				if end := bytes.LastIndexByte(chunk, '\n'); end >= 0 {
					n = end + 1
				} else {
					// A single oversized line must be split at a rune boundary.
					n--
					for n > 0 && !utf8.RuneStart(chunk[n]) {
						n--
					}
					if n == 0 {
						return nil, 0, false, errors.New("invalid log encoding")
					}
				}
			}
			for line := range bytes.SplitAfterSeq(chunk[:n], []byte{'\n'}) {
				if len(line) == 0 {
					continue
				}
				if filter.matches(line) {
					if len(out)+len(line) > historyPageSize {
						return out, start, true, nil
					}
					out = append(out, line...)
				}
				start += int64(len(line))
			}
			lines.Discard(n)
		}
	}
	data, err := io.ReadAll(io.LimitReader(reader, historyPageSize+1))
	if err != nil {
		return nil, 0, false, err
	}
	if len(data) <= historyPageSize {
		return data, start + int64(len(data)), false, nil
	}
	end := bytes.LastIndexByte(data[:historyPageSize], '\n') + 1
	if end == 0 {
		end = historyPageSize
		for end > 0 && !utf8.RuneStart(data[end]) {
			end--
		}
		if end == 0 {
			return nil, 0, false, errors.New("invalid log encoding")
		}
	}
	return data[:end], start + int64(end), true, nil
}
