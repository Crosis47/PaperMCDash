package main

import (
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type startupLog struct {
	id       string
	lines    []string
	modified time.Time
}

var paperArchiveName = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-(\d+)\.log\.gz$`)

func paperLogArchives(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	type archive struct {
		name     string
		sequence int
	}
	var archives []archive
	for _, entry := range entries {
		name := entry.Name()
		if match := paperArchiveName.FindStringSubmatch(name); match != nil && entry.Type().IsRegular() {
			sequence, err := strconv.Atoi(match[1])
			if err == nil {
				archives = append(archives, archive{name, sequence})
			}
		}
	}
	slices.SortFunc(archives, func(a, b archive) int {
		return cmp.Or(cmp.Compare(a.name[:10], b.name[:10]), cmp.Compare(a.sequence, b.sequence))
	})
	names := make([]string, 0, len(archives))
	for _, entry := range archives {
		names = append(names, entry.name)
	}
	return names, nil
}

func readStartupLog(path string) (startupLog, error) {
	if path == "" {
		return startupLog{}, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return startupLog{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return startupLog{}, err
	}
	if !info.Mode().IsRegular() {
		return startupLog{}, errors.New("console log must be a regular file")
	}
	var source io.Reader = file
	if strings.HasSuffix(path, ".gz") {
		compressed, err := gzip.NewReader(file)
		if err != nil {
			return startupLog{}, err
		}
		defer compressed.Close()
		source = compressed
	}
	data, err := io.ReadAll(io.LimitReader(source, 2<<20))
	if err != nil {
		return startupLog{}, err
	}
	complete := strings.LastIndexByte(string(data), '\n')
	if complete < 0 {
		return startupLog{}, nil
	}
	lines := strings.Split(string(data[:complete]), "\n")
	// Paper opens a new log at startup. Use the first complete line as
	// the generation marker so subsequent appends keep the same identity.
	hash := sha256.Sum256([]byte(lines[0]))
	return startupLog{hex.EncodeToString(hash[:]), lines, info.ModTime()}, nil
}

func (d *updateDelivery) firstStartup(attempt updateAttempt, current startupLog, archives []string) startupLog {
	if attempt.LogBaseline == "unavailable" {
		return startupLog{}
	}
	eligible := func(log startupLog) bool {
		if log.id == "" || log.id == attempt.LogBaseline || log.modified.Before(*attempt.QueuedAt) {
			return false
		}
		if attempt.Startup != "" {
			return log.id == attempt.Startup
		}
		// Reject log rotations that lack Paper's startup markers.
		early := strings.Join(log.lines[:min(100, len(log.lines))], "\n")
		return strings.Contains(early, "Initializing plugins...") || strings.Contains(early, "Starting minecraft server version ")
	}
	for _, name := range archives {
		if slices.Contains(attempt.LogArchives, name) {
			continue
		}
		archived, err := readStartupLog(filepath.Join(filepath.Dir(d.logPath), name))
		if err != nil {
			return startupLog{}
		}
		if eligible(archived) {
			return archived
		}
	}
	if eligible(current) {
		return current
	}
	return startupLog{}
}

func startupOutcome(lines []string, attempt updateAttempt) (string, []string) {
	var evidence []string
	enabled, stopped, done, failed := false, false, false, false
	fullName := attempt.Plugin + " v" + attempt.ReplacementVersion
	for _, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		switch {
		case strings.Contains(line, "Enabling "+fullName) && strings.HasSuffix(line, "Enabling "+fullName):
			enabled = true
		case strings.Contains(line, "Error occurred while enabling "+fullName),
			strings.Contains(line, "Error occurred while loading "+fullName),
			strings.Contains(line, "Could not load") && (strings.Contains(line, attempt.Filename) || strings.Contains(line, fullName)),
			strings.Contains(line, "Could not enable plugin") && strings.Contains(line, fullName):
			failed = true
		case strings.Contains(line, "Disabling "+fullName) && !done:
			stopped = true
		case strings.Contains(line, "/INFO]: Done (") && strings.Contains(line, "For help"):
			done = true
		default:
			continue
		}
		if len(evidence) < 12 {
			evidence = append(evidence, line)
		}
	}
	switch {
	case failed:
		return "startup-failed", evidence
	case enabled && done && !stopped:
		return "verified", evidence
	default:
		return "installed-unconfirmed", evidence
	}
}

func (d *updateDelivery) reconcile(ctx context.Context, attempt updateAttempt, current startupLog, archives []string) updateAttempt {
	if attempt.QueuedAt == nil {
		return attempt
	}
	if attempt.Status != "installed-unconfirmed" {
		if _, err := os.Lstat(attempt.Destination); err == nil {
			if attempt.Status == "publishing" {
				hash, err := updateFileHash(ctx, attempt.Destination)
				if err == nil && hash == attempt.ReplacementHash {
					attempt.Status = "queued"
				}
			}
			return attempt
		} else if !errors.Is(err, os.ErrNotExist) {
			return attempt
		}
		hash, err := updateFileHash(ctx, filepath.Join(d.pluginsDir, attempt.Filename))
		switch {
		case err == nil && hash == attempt.ReplacementHash:
			attempt.Status = "installed-unconfirmed"
		case err == nil && hash == attempt.OriginalHash:
			attempt.Status = "publication-interrupted"
			return attempt
		case err == nil || errors.Is(err, os.ErrNotExist):
			attempt.Status = "installed-changed"
			return attempt
		default:
			return attempt
		}
	}
	if startup := d.firstStartup(attempt, current, archives); startup.id != "" {
		attempt.Startup = startup.id
		attempt.Status, attempt.Evidence = startupOutcome(startup.lines, attempt)
		if attempt.Status == "verified" {
			now := time.Now().UTC()
			attempt.VerifiedAt = &now
		}
	}
	return attempt
}

func (app *dashboard) monitorUpdates(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		if err := app.refreshAttempts(ctx); err != nil && ctx.Err() == nil {
			log.Printf("Verify plugin updates: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Publish the installed descriptor immediately. Readers may still be using the
// old snapshot, and its release checks belong to the old JAR's hashes.
func (app *dashboard) refreshInstalled(ctx context.Context, attempt updateAttempt) bool {
	installed, err := inspectUpdateFile(ctx, app.delivery.pluginsDir, attempt.Filename)
	if err != nil || installed.SHA256 != attempt.ReplacementHash {
		return true // A scan can reconcile a concurrent change or removal.
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	for i, old := range app.state.Plugins {
		if old.Filename != installed.Filename {
			continue
		}
		if old.SHA256 == installed.SHA256 {
			return false
		}
		if installed.Key == old.Key {
			installed.Choice = old.Choice
		}
		installed.Duplicate = old.Duplicate
		installed.Suggestions = suggestedSources(installed)
		installed.Sources = sourceListings(installed, nil, nil)
		plugins := slices.Clone(app.state.Plugins)
		plugins[i] = installed
		app.state.Plugins = plugins
		break
	}
	return true
}

func (app *dashboard) refreshAttempts(ctx context.Context) error {
	d := app.delivery
	if !d.mu.TryLock() {
		return nil
	}
	defer d.mu.Unlock()
	attempts, err := d.attempts(ctx, "AND status IN ('publishing', 'queued', 'installed-unconfirmed') ORDER BY created DESC")
	if err != nil || len(attempts) == 0 {
		return err
	}
	current, _ := readStartupLog(d.logPath)
	archives, archiveErr := paperLogArchives(d.logPath)
	if archiveErr != nil {
		current = startupLog{}
	}
	// Batch installations from the same restart. A scan already in progress
	// may have read the old JARs, so discard its result and scan again.
	rescan := false
	defer func() {
		if rescan {
			app.mu.Lock()
			app.startScanLocked(true)
			app.mu.Unlock()
		}
	}()
	for _, attempt := range attempts {
		next := d.reconcile(ctx, attempt, current, archives)
		if next.Status != attempt.Status || next.Startup != attempt.Startup || len(next.Evidence) != len(attempt.Evidence) {
			if next.Status != attempt.Status {
				switch next.Status {
				case "installed-unconfirmed", "verified", "startup-failed":
					if app.refreshInstalled(ctx, next) {
						rescan = true
					}
				case "installed-changed":
					rescan = true
				}
			}
			if err := d.save(ctx, next); err != nil {
				return err
			}
		}
	}
	return nil
}
