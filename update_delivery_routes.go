package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (app *dashboard) canDeliver(r *http.Request) bool {
	if app.delivery == nil {
		return false
	}
	if app.oidc != nil {
		return app.oidc.sessionRole(r) == oidcAdmin
	}
	return app.delivery.allowed(r)
}

func (app *dashboard) registerDeliveryRoutes(mux *http.ServeMux) {
	d := app.delivery
	for pattern, handler := range map[string]http.HandlerFunc{
		"GET /api/update-history":                d.listHistory,
		"POST /api/updates/{id}/stage":           app.stageUpdate,
		"POST /api/plugins/{key}/stage":          app.stageManualUpdate,
		"POST /api/update-history/{id}/queue":    d.queueUpdate,
		"POST /api/update-history/{id}/unstage":  d.finishUpdate(false),
		"POST /api/update-history/{id}/dismiss":  d.finishUpdate(true),
		"POST /api/update-history/{id}/rollback": d.queueRollback,
	} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !app.canDeliver(r) {
				writeError(w, http.StatusForbidden, "Update delivery requires a local connection or a dashboard password")
				return
			}
			handler(w, r)
		})
	}
}

func (app *dashboard) stageUpdate(w http.ResponseWriter, r *http.Request) {
	d := app.delivery
	updates, _ := app.updateCandidates()
	index := slices.IndexFunc(updates, func(update pluginUpdate) bool { return update.ID == r.PathValue("id") })
	if index < 0 || !validUpdateFilename(updates[index].Filename) {
		writeError(w, http.StatusNotFound, "This release is no longer eligible for staging")
		return
	}
	update := updates[index]
	var skipped bool
	err := d.db.QueryRowContext(r.Context(), "SELECT EXISTS (SELECT 1 FROM skipped_updates WHERE server_path = ? AND update_id = ?)", d.pluginsDir, update.ID).Scan(&skipped)
	if err != nil || skipped {
		writeError(w, http.StatusConflict, "Restore the skipped version before staging")
		return
	}
	app.writeStagedUpdate(w, r, update)
}

func (app *dashboard) stageManualUpdate(w http.ResponseWriter, r *http.Request) {
	app.mu.Lock()
	plugins := app.state.Plugins
	app.mu.Unlock()
	index := slices.IndexFunc(plugins, func(plugin Plugin) bool { return plugin.Key == r.PathValue("key") && !plugin.Duplicate })
	if index < 0 || !validUpdateFilename(plugins[index].Filename) {
		writeError(w, http.StatusNotFound, "This plugin is no longer eligible for staging")
		return
	}
	plugin := plugins[index]
	app.writeStagedUpdate(w, r, pluginUpdate{plugin: plugin, Filename: plugin.Filename, Status: "review"})
}

func (app *dashboard) writeStagedUpdate(w http.ResponseWriter, r *http.Request, update pluginUpdate) {
	controller := http.NewResponseController(w)
	deadline := time.Now().Add(2 * time.Minute)
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline)
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var artifact string
	var source io.ReadCloser
	var err error
	switch {
	case contentType == "application/java-archive":
		artifact, err = url.PathUnescape(r.Header.Get("X-Artifact-Filename"))
		if err != nil || !validUpdateFilename(artifact) || r.ContentLength > maxJarBytes {
			writeError(w, http.StatusBadRequest, "Select a .jar file no larger than 512 MiB")
			return
		}
		source = r.Body
	case r.ContentLength == 0:
		if update.Release != nil && len(update.Release.Artifacts) > 0 {
			id := r.URL.Query().Get("artifact")
			index := slices.IndexFunc(update.Release.Artifacts, func(artifact repositoryDownload) bool { return artifact.ID == id })
			if index < 0 {
				writeError(w, http.StatusConflict, "Select a current release artifact before staging")
				return
			}
			release := *update.Release
			update.Release.Artifacts[index].apply(&release)
			update.Release = &release
		}
		if !canDownloadUpdate(update.Release) {
			writeError(w, http.StatusBadRequest, "This release needs a manually supplied JAR")
			return
		}
		artifact = update.Release.Artifact
		var auth providerAuthorization
		if update.Release.githubAsset != "" && app.credentials != nil {
			values, _ := app.credentials.active(r.Context())
			auth = values.authorization(githubAPI)
		}
		source, err = app.downloadUpdate(r.Context(), update.Release, auth)
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
	default:
		writeError(w, http.StatusUnsupportedMediaType, "Expected a JAR upload or a request without a body")
		return
	}
	defer source.Close()
	attempt, err := app.delivery.stage(r.Context(), update, artifact, source)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	// Existing API clients can still stage without publishing to Paper.
	if r.Header.Get("X-Queue-For-Restart") == "true" && !attempt.NeedsReview {
		app.delivery.handleQueue(w, r, attempt.ID, false, false)
		return
	}
	writeJSON(w, http.StatusCreated, attempt)
}

const confirmationDate = `julianday(coalesce(json_extract(CAST(record AS TEXT), '$.verifiedAt'),
	json_extract(CAST(record AS TEXT), '$.observedAt')))`

func (d *updateDelivery) listHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cutoff := time.Now().UTC().Add(-14 * 24 * time.Hour).Format(time.RFC3339Nano)
	clause := "ORDER BY created DESC"
	var args []any
	switch q.Get("view") {
	case "": // Preserve the full history API for existing clients.
	case "pending":
		clause = "AND status NOT IN ('unstaged', 'verified', 'dismissed') ORDER BY created DESC"
	case "recent":
		clause = "AND status NOT IN ('unstaged', 'dismissed') AND (status <> 'verified' OR coalesce(" + confirmationDate + " > julianday(?), 1)) ORDER BY created DESC"
		args = append(args, cutoff)
	case "installs", "archive", "dismissed":
		offset, err := strconv.Atoi(q.Get("offset"))
		if q.Has("offset") && (err != nil || offset < 0) {
			writeError(w, http.StatusBadRequest, "Invalid history offset")
			return
		}
		clause = "AND status = 'verified'"
		sortDate := confirmationDate
		if q.Get("view") == "dismissed" {
			clause = "AND status = 'dismissed'"
			sortDate = "julianday(json_extract(CAST(record AS TEXT), '$.dismissedAt'))"
		} else if q.Get("view") == "archive" {
			clause += " AND " + confirmationDate + " <= julianday(?)"
			args = append(args, cutoff)
		}
		if term := strings.TrimSpace(q.Get("search")); term != "" {
			clause += ` AND instr(lower(plugin || ' ' || json_extract(CAST(record AS TEXT),
				'$.filename', '$.artifact', '$.originalVersion', '$.replacementVersion', '$.release.provider')), lower(?)) > 0`
			args = append(args, term)
		}
		order := " DESC"
		if q.Get("order") == "oldest" {
			order = " ASC"
		}
		clause += " ORDER BY " + sortDate + order + ", created" + order + ", id LIMIT 21 OFFSET ?"
		args = append(args, offset)
	default:
		writeError(w, http.StatusBadRequest, "Unknown history view")
		return
	}
	attempts, err := d.attempts(r.Context(), clause, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not read update history")
		return
	}
	if slices.Contains([]string{"installs", "archive", "dismissed"}, q.Get("view")) {
		writeJSON(w, http.StatusOK, map[string]any{"items": attempts[:min(20, len(attempts))], "more": len(attempts) > 20})
		return
	}
	writeJSON(w, http.StatusOK, attempts)
}

func (d *updateDelivery) finishUpdate(dismiss bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		attempt, err := d.attempt(r.Context(), r.PathValue("id"))
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "Update attempt not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Could not read the update attempt")
			return
		}
		if dismiss {
			switch attempt.Status {
			case "installed-unconfirmed", "startup-failed", "installed-changed":
				now := time.Now().UTC()
				attempt.DismissedAt = &now
				attempt.DismissedFrom = attempt.Status
				attempt.Status = "dismissed"
				if err := d.save(r.Context(), attempt); err != nil {
					writeError(w, http.StatusInternalServerError, "Could not dismiss the update attempt")
					return
				}
			default:
				writeError(w, http.StatusConflict, "Only unconfirmed, failed or externally changed installs can be dismissed")
				return
			}
		} else if err := d.unstage(r.Context(), &attempt); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, attempt)
	}
}

func (d *updateDelivery) queueUpdate(w http.ResponseWriter, r *http.Request) {
	var approval struct {
		ApproveReview bool `json:"approveReview"`
	}
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if contentType != "application/json" || decoder.Decode(&approval) != nil || decoder.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "Expected a JSON queue request")
		return
	}
	d.handleQueue(w, r, r.PathValue("id"), false, approval.ApproveReview)
}

func (d *updateDelivery) queueRollback(w http.ResponseWriter, r *http.Request) {
	d.handleQueue(w, r, r.PathValue("id"), true, false)
}

func (d *updateDelivery) handleQueue(w http.ResponseWriter, r *http.Request, id string, rollback, approved bool) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * time.Minute))
	d.mu.Lock()
	defer d.mu.Unlock()
	attempt, err := d.attempt(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "Update attempt not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not read the update attempt")
		return
	}
	if rollback {
		status := attempt.Status
		if status == "dismissed" {
			status = attempt.DismissedFrom
		}
		if status != "verified" && status != "startup-failed" && status != "installed-unconfirmed" {
			writeError(w, http.StatusConflict, "Rollback requires the replacement JAR to be installed")
			return
		}
		attempt = updateAttempt{
			ID: rand.Text(), Plugin: attempt.Plugin, Filename: attempt.Filename, Artifact: attempt.Filename,
			OriginalVersion: attempt.ReplacementVersion, ReplacementVersion: attempt.OriginalVersion,
			OriginalHash: attempt.ReplacementHash, ReplacementHash: attempt.OriginalHash,
			RollbackOf: attempt.ID, Destination: filepath.Join(d.updateDir, attempt.Filename), Created: time.Now(),
		}
	} else {
		if attempt.Status != "staged" && attempt.Status != "publication-interrupted" {
			writeError(w, http.StatusConflict, "This attempt is already queued or has finished")
			return
		}
		if attempt.NeedsReview && !approved {
			writeError(w, http.StatusConflict, "Confirm the staged JAR and acknowledge the release review before queuing")
			return
		}
	}
	replacement := filepath.Join(d.stagingDir, attempt.ID+".jar")
	if attempt.RollbackOf != "" {
		replacement = filepath.Join(d.backupsDir, attempt.RollbackOf+".jar")
	}
	attempt, err = d.queue(r.Context(), attempt, replacement)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, attempt)
}
