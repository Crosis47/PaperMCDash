package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Crosis47/PaperMCDash/internal/control"
)

type paperUpdater struct {
	client         *http.Client
	directory, jar string
	notifyOnly     bool
	check          chan struct{}
	mu             sync.RWMutex
	status         paperStatus
	stageMu        sync.Mutex
}

type paperCommit struct {
	SHA     string `json:"sha"`
	Message string `json:"message"`
}

type paperBuild struct {
	ID        int           `json:"id"`
	Time      time.Time     `json:"time"`
	Channel   string        `json:"channel"`
	Commits   []paperCommit `json:"commits"`
	Downloads map[string]struct {
		Name      string
		Size      int64
		URL       string
		Checksums struct{ SHA256 string }
	} `json:"downloads,omitempty"`
}

type paperArtifact struct {
	Minecraft string `json:"minecraft"`
	Build     int    `json:"build"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
}

func (a paperArtifact) name() string {
	return fmt.Sprintf("paper-%s-%d.jar", a.Minecraft, a.Build)
}

func (a paperArtifact) url() string {
	return "https://fill-data.papermc.io/v1/objects/" + a.SHA256 + "/" + a.name()
}

type paperStatus struct {
	Minecraft  string         `json:"minecraft,omitempty"`
	Current    int            `json:"current,omitempty"`
	Source     string         `json:"source,omitempty"`
	Latest     *paperArtifact `json:"latest,omitempty"`
	Changes    []paperBuild   `json:"changes,omitempty"`
	Checked    time.Time      `json:"checked"`
	Problem    string         `json:"problem,omitempty"`
	NotifyOnly bool           `json:"notifyOnly,omitempty"`
	CanManage  bool           `json:"canManage,omitempty"`
	Staged     *paperArtifact `json:"staged,omitempty"`
	StagePath  string         `json:"stagePath,omitempty"`
}

func (s paperStatus) available() bool {
	return s.Current > 0 && s.Latest != nil && s.Latest.Build > s.Current && s.Problem == ""
}

func newPaperUpdater(data, plugins, mode, jar string) (*paperUpdater, error) {
	switch mode {
	case "off":
		return nil, nil
	case "stage", "notify":
	default:
		return nil, errors.New("PPU_PAPER_UPDATES must be stage, notify or off")
	}
	// Keep each installation's server JAR separate from plugin staging and the restart queue.
	key := sha256.Sum256([]byte(plugins))
	return &paperUpdater{
		directory: filepath.Join(data, "paper", hex.EncodeToString(key[:8])), jar: jar, notifyOnly: mode == "notify",
		check:  make(chan struct{}, 1),
		client: &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

func (p *paperUpdater) get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "PaperMCDash/"+strings.TrimPrefix(control.Version, "v")+" (https://github.com/Crosis47/PaperMCDash)")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("PaperMC returned HTTP %d", resp.StatusCode)
	}
	return resp, nil
}

var paperDigest = regexp.MustCompile("^[0-9a-f]{64}$")

func (p *paperUpdater) builds(ctx context.Context, mc string) ([]paperBuild, error) {
	if !minecraftVersion.MatchString(mc) || len(mc) > 32 {
		return nil, errors.New("invalid Minecraft version")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	resp, err := p.get(ctx, "https://fill.papermc.io/v3/projects/paper/versions/"+mc+"/builds")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	const limit = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var builds []paperBuild
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &builds) != nil {
		return nil, errors.New("invalid PaperMC build list")
	}
	slices.SortFunc(builds, func(a, b paperBuild) int { return cmp.Compare(b.ID, a.ID) })
	return builds, nil
}

func (b paperBuild) artifact(mc string) *paperArtifact {
	d := b.Downloads["server:default"]
	a := paperArtifact{mc, b.ID, d.Checksums.SHA256, d.Size}
	if b.ID <= 0 || a.Size <= 0 || a.Size > maxJarBytes || !paperDigest.MatchString(a.SHA256) || d.Name != a.name() || d.URL != a.url() {
		return nil
	}
	return &a
}

// A zero reported build explicitly identifies an unsupported server. Older
// companion releases omit the field, so an operator can supply a read-only JAR.
type paperIdentity struct {
	mc          string
	build       int
	unsupported bool
	jarSize     int64
	jarModified int64
}

func (app *dashboard) paperIdentity() paperIdentity {
	report, _ := app.console.currentHealth()
	id := paperIdentity{mc: app.state.Minecraft}
	if report.Live {
		id.mc = report.Minecraft
		if report.PaperBuild != nil {
			id.build = *report.PaperBuild
			id.unsupported = id.build <= 0
		}
	}
	// Detect an external downloader replacing the fallback JAR, including
	// during staging, without hashing the entire file on every timer tick.
	if id.build == 0 && !id.unsupported && app.paper != nil && app.paper.jar != "" {
		if info, err := os.Stat(app.paper.jar); err == nil && info.Mode().IsRegular() {
			id.jarSize, id.jarModified = info.Size(), info.ModTime().UnixNano()
		}
	}
	return id
}

func paperFileHash(f *os.File) (string, error) {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxJarBytes {
		return "", errors.New("invalid server JAR")
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxJarBytes+1))
	if err != nil || n != info.Size() {
		return "", errors.New("could not read the server JAR")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (p *paperUpdater) inspect(ctx context.Context, id paperIdentity) paperStatus {
	s := paperStatus{Minecraft: id.mc, Current: id.build, Checked: time.Now().UTC(), NotifyOnly: p.notifyOnly}
	if id.unsupported {
		s.Problem = "This server did not report an official Paper build. Updates are disabled for forks and custom builds."
		return s
	}
	if id.mc == "" {
		return s
	}
	builds, err := p.builds(ctx, id.mc)
	if err != nil {
		s.Problem = "Could not check PaperMC for this Minecraft version. Try again later."
		return s
	}
	if id.build > 0 {
		s.Source = "Running"
	} else if p.jar != "" {
		s.Source = "Server JAR"
		if id.jarSize <= 0 || id.jarSize > maxJarBytes {
			s.Problem = "Check that PPU_PAPER_JAR points to a readable server JAR."
			return s
		}
		f, err := os.Open(p.jar)
		if err != nil {
			s.Problem = "Cannot read PPU_PAPER_JAR. Check the path and read permissions."
			return s
		}
		defer f.Close()
		hash, err := paperFileHash(f)
		if err == nil {
			for _, b := range builds {
				if a := b.artifact(id.mc); a != nil && hash == a.SHA256 {
					s.Current = b.ID
					break
				}
			}
		}
		if s.Current == 0 {
			s.Problem = "The configured JAR does not match a published Paper build for this version."
			return s
		}
	}
	for _, b := range builds {
		if s.Latest == nil {
			if b.Channel != "STABLE" {
				continue
			}
			s.Latest = b.artifact(id.mc)
			if s.Latest == nil {
				s.Problem = "PaperMC returned incomplete or unexpected server download details."
				return s
			}
		}
		// Include commits from intervening builds, even when not release candidates.
		if b.ID <= s.Current && b.ID != s.Latest.Build {
			break
		}
		b.Downloads = nil
		s.Changes = append(s.Changes, b)
		if s.Current == 0 || s.Current >= s.Latest.Build {
			break
		}
	}
	if s.Latest == nil {
		s.Problem = "No stable Paper build is available for this Minecraft version."
	}
	return s
}

// Keep the build paired with its own Minecraft version. The configured
// compatibility target may differ from the version currently running.
type installedPaper struct {
	Minecraft string `json:"minecraft"`
	Build     int    `json:"build"`
}

func (app *dashboard) setInstalledPaper(mc string, build int) {
	app.mu.Lock()
	defer app.mu.Unlock()
	if build > 0 && minecraftVersion.MatchString(mc) {
		current := installedPaper{mc, build}
		if app.state.Paper != nil && *app.state.Paper == current {
			return
		}
		app.state.Paper = &current
	} else {
		if app.state.Paper == nil {
			return
		}
		app.state.Paper = nil
	}
	app.live.publish("inventory")
	app.live.publish("sidebar")
}

func (app *dashboard) monitorPaper() {
	p := app.paper
	var check <-chan struct{}
	if p != nil {
		check = p.check
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	var last paperIdentity
	var checked time.Time
	scan := true
	for {
		id := app.paperIdentity()
		if checked.IsZero() || id != last || (scan && time.Since(checked) >= time.Minute) {
			// A live build remains useful even offline or if PaperMC is unreachable.
			if id != last || checked.IsZero() {
				app.setInstalledPaper(id.mc, id.build)
			}
			last, checked = id, time.Now()
			if p != nil {
				app.recordPaper(app.ctx, p.inspect(app.ctx, id))
			}
		}
		scan = false
		select {
		case <-app.ctx.Done():
			return
		case <-check:
			scan = true
		case <-ticker.C:
		}
	}
}

func (app *dashboard) recordPaper(ctx context.Context, status paperStatus) {
	p := app.paper
	p.mu.Lock()
	if ctx.Err() != nil || status.Checked.Before(p.status.Checked) {
		p.mu.Unlock()
		return
	}
	p.status = status
	app.setInstalledPaper(status.Minecraft, status.Current)
	p.mu.Unlock()
	if status.available() {
		key := fmt.Sprintf("%s-%d", status.Minecraft, status.Latest.Build)
		app.notifications.emit(ctx, "paper", key, fmt.Sprintf("Paper %s · Build #%d → #%d available. Review changes on the dashboard.", status.Minecraft, status.Current, status.Latest.Build))
	}
	app.live.publish("paper")
}

func (p *paperUpdater) snapshot() paperStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.status
}
