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

// Only Paper's dated rotations are available through these endpoints.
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
			writeJSON(w, 200, names)
			return
		}
		if !archiveName.MatchString(name) || name == filepath.Base(console.logPath) {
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
		if r.URL.Query().Get("range") == "1" {
			span, err := archiveTimes(r.Context(), file, compressed)
			if err != nil {
				writeError(w, 422, "Could not read log timestamps.")
				return
			}
			writeJSON(w, 200, span)
			return
		}
		data, more, err := readArchivePage(r.Context(), file, offset, compressed)
		if err != nil {
			writeError(w, 422, "Could not read this page. The log may be incomplete or damaged.")
			return
		}
		writeJSON(w, 200, struct {
			Output string `json:"output"`
			More   bool   `json:"more"`
			Next   int64  `json:"next"`
		}{string(data), more, offset + int64(len(data))})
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

func readArchivePage(ctx context.Context, file *os.File, offset int64, compressed bool) ([]byte, bool, error) {
	var reader io.Reader = file
	if compressed {
		archive, err := gzip.NewReader(file)
		if err != nil {
			return nil, false, err
		}
		defer archive.Close()
		reader = archive
		// Seek in uncompressed bytes without retaining earlier pages.
		for offset > 0 {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			n, err := io.CopyN(io.Discard, archive, min(offset, historyPageSize))
			if err != nil {
				return nil, false, err
			}
			offset -= n
		}
	} else if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, false, err
	}
	data, err := io.ReadAll(io.LimitReader(reader, historyPageSize+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) <= historyPageSize {
		return data, false, nil
	}
	end := bytes.LastIndexByte(data[:historyPageSize], '\n') + 1
	if end == 0 {
		end = historyPageSize
		for end > 0 && !utf8.RuneStart(data[end]) {
			end--
		}
		if end == 0 {
			return nil, false, errors.New("invalid log encoding")
		}
	}
	return data[:end], true, nil
}
