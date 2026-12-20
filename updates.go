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

	"golang.org/x/mod/semver"
)

// Normalize only for comparison. Keep the original provider label for display,
// links, downloads and skipped release identities.
func versionLabel(name, value string) string {
	value = strings.TrimSpace(value)
	original := value
	// BukkitDev titles may start with the plugin name. Never extract a
	// version from an unrelated project name or a Minecraft compatibility note.
	if name != "" && len(value) > len(name) && strings.EqualFold(value[:len(name)], name) {
		tail := value[len(name):]
		if rest := strings.TrimLeft(tail, " \t-_:"); rest != tail {
			value = rest
		}
	}
	if len(value) > 1 && (value[0] == 'v' || value[0] == 'V') && value[1] >= '0' && value[1] <= '9' {
		if original == value {
			original = value[1:]
		}
		value = value[1:]
	}
	// mcMMO pads its patch number. Only strip zeros in the numeric core,
	// leaving prerelease labels and build identifiers intact.
	core := value
	if end := strings.IndexAny(value, "-+"); end >= 0 {
		core = value[:end]
	}
	parts := strings.SplitN(core, ".", 4)
	if len(parts) == 2 || len(parts) == 3 {
		for i, part := range parts {
			for len(part) > 1 && part[0] == '0' {
				part = part[1:]
			}
			parts[i] = part
		}
		label := strings.Join(parts, ".") + value[len(core):]
		if semver.IsValid("v" + label) {
			return label
		}
	}
	return original
}

func sameVersion(name, a, b string) bool {
	return strings.EqualFold(versionLabel(name, a), versionLabel(name, b))
}

// Compare dotted versions only. Single build numbers and custom version
// labels still need provider evidence or manual review.
func compareReleaseVersion(name, installed, candidate string) int {
	normalize := func(value string) string {
		value = versionLabel(name, value)
		if !strings.Contains(value, ".") || !semver.IsValid("v"+value) {
			return ""
		}
		return "v" + value
	}
	a, b := normalize(installed), normalize(candidate)
	if a == "" || b == "" {
		return 0
	}
	return semver.Compare(a, b)
}

func versionChange(name, installed, candidate string) string {
	a, b := "v"+versionLabel(name, installed), "v"+versionLabel(name, candidate)
	if compareReleaseVersion(name, installed, candidate) >= 0 || semver.Prerelease(a) != "" || semver.Prerelease(b) != "" {
		return ""
	}
	switch {
	case semver.Major(a) != semver.Major(b):
		return "Major"
	case semver.MajorMinor(a) != semver.MajorMinor(b):
		return "Minor"
	default:
		return "Patch"
	}
}

type pluginUpdate struct {
	plugin      Plugin
	ID          string   `json:"id"`
	Filename    string   `json:"filename"`
	Name        string   `json:"name"`
	Current     string   `json:"current"`
	Change      string   `json:"change,omitempty"`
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
		current := source.installedVersion(plugin.Version)
		release, latest, status := source.Release, source.LatestRelease, source.ReleaseState
		if release != nil && latest != nil && (sameVersion(plugin.Name, current, release.Version) || compareReleaseVersion(plugin.Name, current, release.Version) > 0) &&
			compareReleaseVersion(plugin.Name, current, latest.Version) < 0 {
			// A newer release for another Minecraft version can still be reviewed.
			release, latest, status = latest, nil, "comparison-unknown"
		}
		switch status {
		case "newer-release":
		case "compatibility-unknown", "comparison-unknown", "version-required", "no-release", "build-channel", "changed-jar":
			if release == nil {
				release, latest = latest, nil
			}
			if release == nil || source.Match != nil && (sameVersion(plugin.Name, release.Version, source.Match.Version) ||
				!source.Match.Date.IsZero() && !release.Published.IsZero() && !release.Published.After(source.Match.Date)) {
				continue
			}
			status = "review"
		default:
			// A newer published release can require review even when the compatible
			// release is already installed.
			if status != "current" || latest == nil {
				continue
			}
			release, latest, status = latest, nil, "review"
		}
		if release == nil || sameVersion(plugin.Name, current, release.Version) || compareReleaseVersion(plugin.Name, current, release.Version) > 0 {
			continue
		}
		// The candidate may have switched to LatestRelease above. Check the
		// final selection before offering, alerting on or staging it.
		if _, digest := release.installedArtifact(plugin); digest != "" {
			continue
		}
		parts := []string{plugin.Key, sourceID(source.Source, nil), release.Version, release.URL}
		if source.JenkinsJar != "" {
			// A skip or pending confirmation for one variant cannot apply to another.
			parts = append(parts, source.JenkinsJar)
		}
		identity, _ := json.Marshal(parts)
		digest := sha256.Sum256(identity)
		updates = append(updates, pluginUpdate{
			plugin: plugin,
			ID:     hex.EncodeToString(digest[:]), Filename: plugin.Filename, Name: plugin.Name,
			Current: current, Release: release, Latest: latest, Status: status,
			Change: versionChange(plugin.Name, current, release.Version),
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
	app.live.publish("updates")
	writeJSON(w, http.StatusOK, map[string]bool{"saved": true})
}
