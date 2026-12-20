package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

// Publish only a complete, verified file. The filename carries the expected
// digest across restarts and the browser supplies it as a precondition.
var stagedPaperName = regexp.MustCompile(`^paper-([0-9]+\.[0-9]+(?:\.[0-9]+)?)-([1-9][0-9]*)-([a-f0-9]{64})\.jar$`)

func (a paperArtifact) stagedName() string {
	return "paper-" + a.Minecraft + "-" + strconv.Itoa(a.Build) + "-" + a.SHA256 + ".jar"
}

func (p *paperUpdater) staged() (*paperArtifact, error) {
	files, err := os.ReadDir(p.directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var staged *paperArtifact
	for _, entry := range files {
		match := stagedPaperName.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		info, err := entry.Info()
		build, numErr := strconv.Atoi(match[2])
		if err != nil || numErr != nil || !info.Mode().IsRegular() || staged != nil {
			return nil, errors.New("unexpected Paper staging contents")
		}
		staged = &paperArtifact{match[1], build, match[3], info.Size()}
	}
	return staged, nil
}

func (app *dashboard) paperStatus(w http.ResponseWriter, r *http.Request) {
	p := app.paper
	if p == nil {
		writeJSON(w, 200, paperStatus{})
		return
	}
	status := p.snapshot()
	status.CanManage = app.canDeliver(r) && !p.notifyOnly
	if status.CanManage {
		staged, err := p.staged()
		if err != nil {
			writeError(w, 500, "Check the Paper staging directory and its permissions.")
			return
		}
		status.Staged = staged
		if staged != nil {
			status.StagePath = filepath.Join(p.directory, staged.stagedName())
		}
	}
	writeJSON(w, 200, status)
}

func (app *dashboard) managePaper(w http.ResponseWriter, r *http.Request) bool {
	if app.paper == nil || app.paper.notifyOnly || !app.canDeliver(r) {
		writeError(w, 403, "Paper staging requires administrator access and staging enabled.")
		return false
	}
	if !app.paper.stageMu.TryLock() {
		writeError(w, 409, "Another Paper file operation is in progress.")
		return false
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(3 * time.Minute))
	return true
}

func (app *dashboard) stagePaper(w http.ResponseWriter, r *http.Request) {
	if !app.managePaper(w, r) {
		return
	}
	p := app.paper
	defer p.stageMu.Unlock()
	if existing, err := p.staged(); err != nil || existing != nil {
		writeError(w, 409, "Check the staging directory or remove the existing staged Paper build first.")
		return
	}
	reviewed := p.snapshot()
	q := r.URL.Query()
	if !reviewed.available() || q.Get("sha256") != reviewed.Latest.SHA256 || q.Get("current") != strconv.Itoa(reviewed.Current) {
		writeError(w, 409, "Refresh the dashboard and review the current Paper update first.")
		return
	}
	id := app.paperIdentity()
	fresh := p.inspect(r.Context(), id)
	if !fresh.available() || fresh.Current != reviewed.Current || *fresh.Latest != *reviewed.Latest {
		app.recordPaper(r.Context(), fresh)
		writeError(w, 409, "Paper build details changed or could not be verified. Review again before staging.")
		return
	}
	a := *fresh.Latest
	resp, err := p.get(r.Context(), a.url())
	if err != nil {
		writeError(w, 502, "Could not download the server JAR from PaperMC.")
		return
	}
	defer resp.Body.Close()
	if err := os.MkdirAll(p.directory, 0700); err != nil {
		writeError(w, 500, "Cannot create the Paper staging directory.")
		return
	}
	tmp, err := os.CreateTemp(p.directory, ".download-*")
	if err != nil {
		writeError(w, 500, "Cannot write to the Paper staging directory.")
		return
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, a.Size+1))
	closed := tmp.Close()
	if err != nil || closed != nil || n != a.Size || hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		writeError(w, 502, "Paper download failed size or SHA-256 verification. Nothing was staged.")
		return
	}
	if app.paperIdentity() != id || r.Context().Err() != nil {
		writeError(w, 409, "Server changed during download. Check for updates again.")
		return
	}
	if err := os.Link(tmp.Name(), filepath.Join(p.directory, a.stagedName())); err != nil {
		writeError(w, 500, "Cannot publish the verified JAR. Check permissions and hard link support in the data directory.")
		return
	}
	app.live.publish("paper")
	writeJSON(w, 201, a)
}

func (app *dashboard) stagedPaper(w http.ResponseWriter, r *http.Request) *paperArtifact {
	a, err := app.paper.staged()
	if err != nil || a == nil || a.SHA256 != r.URL.Query().Get("sha256") {
		writeError(w, 409, "The staged Paper JAR changed or is unavailable.")
		return nil
	}
	return a
}

func (app *dashboard) unstagePaper(w http.ResponseWriter, r *http.Request) {
	if !app.managePaper(w, r) {
		return
	}
	defer app.paper.stageMu.Unlock()
	a := app.stagedPaper(w, r)
	if a == nil {
		return
	}
	if os.Remove(filepath.Join(app.paper.directory, a.stagedName())) != nil {
		writeError(w, 500, "Could not remove the staged JAR.")
		return
	}
	app.live.publish("paper")
	writeJSON(w, 200, map[string]bool{"removed": true})
}

func (app *dashboard) downloadPaper(w http.ResponseWriter, r *http.Request) {
	if !app.managePaper(w, r) {
		return
	}
	defer app.paper.stageMu.Unlock()
	a := app.stagedPaper(w, r)
	if a == nil {
		return
	}
	f, err := os.OpenInRoot(app.paper.directory, a.stagedName())
	if err != nil {
		writeError(w, 404, "Cannot open the staged Paper JAR.")
		return
	}
	defer f.Close()
	hash, err := paperFileHash(f)
	if err != nil || hash != a.SHA256 {
		writeError(w, 409, "The staged JAR failed SHA-256 verification. Remove it and stage again.")
		return
	}
	w.Header().Set("Content-Type", "application/java-archive")
	w.Header().Set("Content-Disposition", `attachment; filename="`+a.name()+`"`)
	http.ServeContent(w, r, a.name(), time.Time{}, f)
}
