package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
)

type pluginUpdate struct {
	plugin      Plugin
	ID          string   `json:"id"`
	Filename    string   `json:"filename"`
	Name        string   `json:"name"`
	Current     string   `json:"current"`
	Release     *Release `json:"release"`
	Latest      *Release `json:"latest,omitempty"`
	Status      string   `json:"status"`
	Reason      string   `json:"reason"`
	Match       *Match   `json:"match,omitempty"`
	Confirmed   bool     `json:"confirmed,omitempty"`
	Required    []string `json:"required,omitempty"`
	Skipped     bool     `json:"skipped,omitempty"`
	CanStage    bool     `json:"canStage,omitempty"`
	CanDownload bool     `json:"canDownload,omitempty"`
	Destination string   `json:"destination,omitempty"`
}

func availableUpdates(plugins []Plugin) []pluginUpdate {
	updates := make([]pluginUpdate, 0)
	for _, plugin := range plugins {
		if plugin.Key == "" || plugin.Duplicate {
			continue
		}
		index := slices.IndexFunc(plugin.Sources, func(source SourceListing) bool { return source.Tracked })
		if index < 0 {
			continue
		}
		source := plugin.Sources[index]
		release, latest, status := source.Release, source.LatestRelease, source.ReleaseState
		switch status {
		case "newer-release":
		case "compatibility-unknown", "comparison-unknown", "version-required", "no-release", "build-channel":
			if release == nil {
				release, latest = latest, nil
			}
			if release == nil || strings.EqualFold(strings.TrimSpace(release.Version), strings.TrimSpace(plugin.Version)) ||
				source.Match != nil && (release.Version == source.Match.Version ||
					!source.Match.Date.IsZero() && !release.Published.IsZero() && !release.Published.After(source.Match.Date)) {
				continue
			}
			status = "review"
		default:
			// A newer published release can require review even when the compatible
			// release is already installed.
			if status != "current" || latest == nil || strings.EqualFold(latest.Version, plugin.Version) {
				continue
			}
			release, latest, status = latest, nil, "review"
		}
		if release == nil {
			continue
		}
		identity, _ := json.Marshal([]string{plugin.Key, sourceID(source.Source, nil), release.Version, release.URL})
		digest := sha256.Sum256(identity)
		updates = append(updates, pluginUpdate{
			plugin: plugin,
			ID:     hex.EncodeToString(digest[:]), Filename: plugin.Filename, Name: plugin.Name,
			Current: plugin.Version, Release: release, Latest: latest, Status: status,
			Reason: source.ReleaseState, Match: source.Match, Confirmed: source.Confirmed, Required: plugin.Required,
		})
	}
	return updates
}

func (app *dashboard) updateCandidates() ([]pluginUpdate, string) {
	app.mu.Lock()
	plugins, directory := app.state.Plugins, app.state.Directory
	app.mu.Unlock()
	return availableUpdates(plugins), directory
}

func (app *dashboard) listUpdates(w http.ResponseWriter, r *http.Request) {
	updates, directory := app.updateCandidates()
	rows, err := app.db.QueryContext(r.Context(), "SELECT update_id FROM skipped_updates WHERE server_path = ?", directory)
	if err != nil {
		log.Printf("Read skipped updates: %v", err)
		writeError(w, http.StatusInternalServerError, "Could not read skipped updates")
		return
	}
	defer rows.Close()
	skipped := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			log.Printf("Read skipped update ID: %v", err)
			writeError(w, http.StatusInternalServerError, "Could not read skipped updates")
			return
		}
		skipped[id] = true
	}
	if err := rows.Err(); err != nil {
		log.Printf("Read skipped updates: %v", err)
		writeError(w, http.StatusInternalServerError, "Could not read skipped updates")
		return
	}
	for i := range updates {
		updates[i].Skipped = skipped[updates[i].ID]
		if app.delivery != nil && validUpdateFilename(updates[i].Filename) {
			updates[i].CanStage = app.canDeliver(r)
			if updates[i].CanStage {
				updates[i].CanDownload = canDownloadUpdate(updates[i].Release) || len(updates[i].Release.Artifacts) > 0
				updates[i].Destination = filepath.Join(app.delivery.updateDir, updates[i].Filename)
			}
		}
	}
	writeJSON(w, http.StatusOK, updates)
}

func (app *dashboard) setUpdateSkipped(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	updates, directory := app.updateCandidates()
	if !slices.ContainsFunc(updates, func(update pluginUpdate) bool { return update.ID == id }) {
		writeError(w, http.StatusNotFound, "This release is no longer in the update list")
		return
	}
	query := "DELETE FROM skipped_updates WHERE server_path = ? AND update_id = ?"
	if r.Method == http.MethodPut {
		query = "INSERT OR IGNORE INTO skipped_updates (server_path, update_id) VALUES (?, ?)"
	}
	if _, err := app.db.ExecContext(r.Context(), query, directory, id); err != nil {
		log.Printf("Save skipped update: %v", err)
		writeError(w, http.StatusInternalServerError, "Could not save the update preference")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"saved": true})
}
