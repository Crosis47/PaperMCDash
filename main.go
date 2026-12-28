package main

import (
	"cmp"
	"context"
	"crypto/subtle"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web/*
var webFiles embed.FS

const appName = "PaperMCDash"

var minecraftVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+(?:\.[0-9]+)?$`)

type snapshot struct {
	HasControl   bool            `json:"hasControl,omitempty"`
	Plugins      []Plugin        `json:"plugins"`
	Directory    string          `json:"directory"`
	Minecraft    string          `json:"minecraft,omitempty"`
	Paper        *installedPaper `json:"paper,omitempty"`
	Offline      bool            `json:"offline"`
	Scanning     bool            `json:"scanning"`
	ScannedAt    *time.Time      `json:"scannedAt,omitempty"`
	ScanError    string          `json:"scanError,omitempty"`
	SourceError  string          `json:"sourceError,omitempty"`
	LookupIssues []lookupIssue   `json:"lookupIssues,omitempty"`
	CanStage     bool            `json:"canStage,omitempty"`
}

type dashboard struct {
	tickHistoryDays int
	assistant       *assistant
	mcp             http.Handler
	live            liveBus
	branding        branding
	oidc            *oidcAuth
	db              *sql.DB
	credentials     *credentialStore
	notifications   *notifier
	console         *paperConsole
	files           *fileManager
	delivery        *updateDelivery
	paper           *paperUpdater
	provider        *modrinth
	catalog         *sourceCatalog
	ctx             context.Context
	worker          sync.WaitGroup
	mu              sync.Mutex
	state           snapshot
	pending         bool
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	directory := flag.String("plugins", envOr("PPU_PLUGINS", ""), "path to the Paper plugins directory")
	data := flag.String("data", envOr("PPU_DATA", "data"), "directory for updater state")
	listen := flag.String("listen", envOr("PPU_LISTEN", "127.0.0.1:8080"), "HTTP listen address")
	minecraft := flag.String("minecraft", envOr("PPU_MINECRAFT", ""), "Minecraft version for release checks, e.g. 1.21.11 or 26.3")
	interval := flag.Duration("interval", 30*time.Minute, "automatic scan interval (0 disables)")
	offline := flag.Bool("offline", false, "scan JARs without contacting source providers")
	consoleLog := flag.String("console-log", envOr("PPU_CONSOLE_LOG", ""), "path to Paper's latest.log")
	crashDir := flag.String("crash-reports", envOr("PPU_CRASH_REPORTS", ""), "Paper crash-reports directory (defaults to the sibling of logs)")
	updateDir := flag.String("update-dir", envOr("PPU_UPDATE_DIR", ""), "Paper update directory (defaults to the update subdirectory under plugins)")
	flag.Parse()
	password := os.Getenv("PPU_PASSWORD")
	console := &paperConsole{logPath: *consoleLog, address: os.Getenv("PPU_RCON_ADDRESS"), password: os.Getenv("PPU_RCON_PASSWORD")}
	console.terminalSocket = os.Getenv("PPU_TERMINAL_SOCKET")
	console.crashDir = *crashDir
	if console.crashDir == "" && *consoleLog != "" {
		logDir := filepath.Dir(*consoleLog)
		if filepath.Base(logDir) == "logs" {
			console.crashDir = filepath.Join(filepath.Dir(logDir), "crash-reports")
		}
	}
	if *directory == "" {
		return errors.New("set -plugins or PPU_PLUGINS to the Paper plugins directory")
	}
	if *minecraft != "" && !minecraftVersion.MatchString(*minecraft) {
		return errors.New("-minecraft must be an exact Minecraft release version")
	}
	if *interval < 0 {
		return errors.New("-interval cannot be negative")
	}
	pluginsPath, err := filepath.Abs(*directory)
	if err != nil {
		return err
	}
	info, err := os.Stat(pluginsPath)
	console.pluginsDir = pluginsPath
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("the plugins path must be a directory")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	auth, err := loadDashboardAuth(ctx)
	if err != nil {
		return err
	}
	if err := console.validate(password != "" || auth != nil); err != nil {
		return err
	}
	files, err := openFileManager(ctx, os.Getenv("PPU_FILE_ROOTS"), auth)
	if err != nil {
		return err
	}
	defer files.close()
	db, err := openStore(ctx, *data)
	if err != nil {
		return err
	}
	defer db.Close()
	files.db = db
	delivery, err := newUpdateDelivery(db, pluginsPath, *data, *updateDir, *consoleLog, password != "")
	if err != nil {
		return err
	}
	app := &dashboard{
		branding: loadBranding(), oidc: auth, db: db, credentials: newCredentialStore(db, *data), console: console, files: files, delivery: delivery, ctx: ctx,
		state: snapshot{Directory: pluginsPath, Minecraft: *minecraft, Offline: *offline, Plugins: []Plugin{}},
	}
	if !*offline {
		app.provider = newModrinth()
		app.catalog = newSourceCatalog()
		app.paper, err = newPaperUpdater(*data, pluginsPath, envOr("PPU_PAPER_UPDATES", "stage"), os.Getenv("PPU_PAPER_JAR"))
		if err != nil {
			return err
		}
	}
	app.credentials.live = &app.live
	app.notifications = newNotifier(app, password != "")
	if err := app.setupAssistants(password); err != nil {
		return err
	}
	app.notifications.assistant = app.assistant != nil
	gateway, err := newDiscordGateway(app)
	if err != nil {
		return err
	}
	app.notifications.maria = mariaFromEnv()
	if app.notifications.maria != nil {
		app.worker.Go(func() { app.notifications.monitorMaria(ctx) })
	}
	if gateway != nil {
		app.notifications.gateway = gateway
		app.worker.Go(func() { gateway.run(ctx) })
	}
	delivery.notify = func(ctx context.Context, attempt updateAttempt) {
		app.live.publish("history")
		app.notifications.attempt(ctx, attempt)
	}
	app.worker.Go(func() { app.expireChats(ctx) })
	app.worker.Go(func() { app.notifications.run(ctx) })
	app.worker.Go(func() { app.notifications.monitorHealth(ctx) })
	if app.assistant != nil {
		app.worker.Go(func() { app.assistant.monitor(ctx) })
		if app.console != nil {
			app.worker.Go(func() { app.assistant.recordTickHistory(ctx) })
		}
	}
	app.worker.Go(func() { app.monitorUpdates(ctx) })
	app.worker.Go(app.monitorPaper)
	app.startScan()
	if *interval > 0 {
		app.worker.Go(func() { app.watchPlugins(ctx) })
		go func() {
			ticker := time.NewTicker(*interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					app.startScan()
				}
			}
		}()
	}
	server := &http.Server{
		Addr: *listen, Handler: app.routes(password), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: time.Minute,
	}
	shutdown := make(chan struct{})
	go func() {
		<-ctx.Done()
		deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(deadline)
		close(shutdown)
	}()
	log.Printf("%s listening on %s", appName, *listen)
	err = server.ListenAndServe()
	stop()
	<-shutdown
	app.mu.Lock()
	app.mu.Unlock()
	app.worker.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func (app *dashboard) startScan() {
	app.mu.Lock()
	defer app.mu.Unlock()
	app.startScanLocked(false)
}

func (app *dashboard) startScanLocked(queueIfRunning bool) {
	if app.ctx.Err() != nil {
		return
	}
	if app.state.Scanning {
		app.pending = app.pending || queueIfRunning
		return
	}
	app.state.Scanning = true
	if app.paper != nil {
		select {
		case app.paper.check <- struct{}{}:
		default:
		}
	}
	app.live.publish("inventory")
	app.worker.Go(app.scan)
}

func (app *dashboard) scan() {
	for {
		plugins, scanError, sourceError, lookupIssues := app.collect()
		app.mu.Lock()
		if app.pending && app.ctx.Err() == nil {
			app.pending = false
			app.mu.Unlock()
			continue
		}
		app.state.ScanError, app.state.SourceError = scanError, sourceError
		app.state.LookupIssues = lookupIssues
		if scanError == "" {
			now := time.Now()
			if app.state.ScannedAt == nil || len(app.state.Plugins) != len(plugins) {
				app.live.publish("sidebar")
			}
			app.state.Plugins, app.state.ScannedAt = plugins, &now
		}
		app.state.Scanning = false
		app.live.publish("inventory")
		app.mu.Unlock()
		if app.notifications != nil {
			app.notifications.scan(app.ctx, plugins, scanError != "" || sourceError != "" || len(lookupIssues) > 0)
		}
		return
	}
}

func (app *dashboard) collect() ([]Plugin, string, string, []lookupIssue) {
	plugins, err := scanPlugins(app.ctx, app.state.Directory)
	if err != nil {
		log.Printf("Read plugin directory: %v", err)
		return nil, "Could not scan the plugins directory. Check that it is still available and readable.", "", nil
	}
	choices, err := sourceChoices(app.ctx, app.db, app.state.Directory)
	if err != nil {
		log.Printf("Read source choices: %v", err)
		return nil, "Could not read saved source choices.", "", nil
	}
	for i := range plugins {
		plugin := &plugins[i]
		plugin.Suggestions = suggestedSources(*plugin)
		if choice, ok := choices[plugin.Key]; ok {
			plugin.Choice = &choice
		}
	}
	if app.provider == nil {
		for i := range plugins {
			plugins[i].Sources = sourceListings(plugins[i], nil, nil)
		}
		return plugins, "", "", nil
	}
	var sourceError string
	var values credentialValues
	if app.credentials != nil {
		values, err = app.credentials.active(app.ctx)
		if err != nil {
			log.Printf("Read source credentials: %v", err)
			sourceError = "Some saved source credentials could not be read."
		}
		app.provider.configureAuthorization(values.authorization(modrinthAPI))
		if app.catalog != nil {
			app.catalog.configureCredentials(values)
		}
	}
	ctx, cancel := context.WithTimeout(app.ctx, 30*time.Second)
	var issues []lookupIssue
	if err := app.provider.identify(ctx, plugins); err != nil {
		log.Printf("Modrinth hash lookup: %v", err)
		issues = append(issues, describeLookupIssue("Modrinth", err, values))
	}
	cancel()
	if app.catalog != nil {
		ctx, cancel := context.WithTimeout(app.ctx, 2*time.Minute)
		issues = append(issues, app.catalog.check(ctx, plugins, app.state.Minecraft)...)
		cancel()
	}
	slices.SortFunc(issues, func(a, b lookupIssue) int {
		return cmp.Or(cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Status, b.Status),
			cmp.Compare(a.Reason, b.Reason), cmp.Compare(a.Guidance, b.Guidance), cmp.Compare(b.RetryAt, a.RetryAt))
	})
	return plugins, "", sourceError, slices.CompactFunc(issues, func(a, b lookupIssue) bool {
		return a.withoutRetryTime() == b.withoutRetryTime()
	})
}

func (app *dashboard) routes(password string) http.Handler {
	authenticated := password != "" || app.oidc != nil
	assets, _ := fs.Sub(webFiles, "web")
	static := http.FileServerFS(assets)
	api := http.NewServeMux()
	api.Handle("GET /live.js", static)
	api.HandleFunc("GET /api/live", app.liveStream(authenticated))
	api.HandleFunc("GET /api/files/live", app.liveStream(authenticated))
	api.Handle("GET /network.js", static)
	api.Handle("GET /errors.js", static)
	for _, route := range []string{"GET /styles.css", "GET /console.js", "GET /files.js", "GET /yaml-editor.js", "GET /yaml-editor.js.LEGAL.txt", "GET /app.js", "GET /icon.png"} {
		api.Handle(route, static)
	}
	app.branding.registerRoutes(api, app.oidc, app.notifications, app.assistant != nil)
	if app.assistant != nil {
		api.Handle("GET /ai.js", static)
		api.Handle("GET /ai-markdown.js", static)
		api.Handle("GET /ai-markdown.js.LEGAL.txt", static)
		api.HandleFunc("/api/ai/", app.assistant.handle)
	}
	if app.oidc != nil {
		app.registerAuthRoutes(api)
	}
	app.files.registerRoutes(api, authenticated)
	api.HandleFunc("GET /api/inventory", func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		state := app.state
		app.mu.Unlock()
		if r.URL.Query().Get("view") == "sidebar" {
			summary := map[string]any{
				"minecraft": state.Minecraft, "scannedAt": state.ScannedAt, "pluginCount": len(state.Plugins),
			}
			if state.Paper != nil {
				summary["paper"] = state.Paper
			}
			writeJSON(w, http.StatusOK, summary)
			return
		}
		state.CanStage = app.canDeliver(r)
		state.HasControl = authenticated && app.console != nil && app.console.terminalSocket != ""
		writeJSON(w, http.StatusOK, state)
	})
	api.HandleFunc("POST /api/scan", func(w http.ResponseWriter, r *http.Request) {
		app.startScan()
		writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
	})
	api.HandleFunc("PUT /api/source", app.updateSource)
	api.HandleFunc("GET /api/paper", app.paperStatus)
	api.HandleFunc("POST /api/paper/stage", app.stagePaper)
	api.HandleFunc("DELETE /api/paper/stage", app.unstagePaper)
	api.HandleFunc("GET /api/paper/stage", app.downloadPaper)
	api.HandleFunc("POST /api/source/jenkins", app.listJenkinsJars)
	if app.notifications != nil {
		if monitor := app.notifications.maria; monitor != nil {
			if authenticated {
				api.Handle("GET /database-report.js", static)
				api.HandleFunc("GET /api/mariadb/report-context", app.diagnosticContext)
				api.HandleFunc("GET /api/mariadb/schemas", app.notifications.handleSchemas)
				api.HandleFunc("GET /api/mariadb/analysis", app.notifications.handleAnalysis)
			}
			api.HandleFunc("GET /api/mariadb/history", app.notifications.mariaHistory)
			api.HandleFunc("GET /api/mariadb", func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, 200, monitor.latest.Load())
			})
		}
		if gateway := app.notifications.gateway; gateway != nil {
			api.HandleFunc("GET /api/discord/link", gateway.handleLink)
			api.HandleFunc("POST /api/discord/link", gateway.handleLink)
		}
		for _, route := range []string{"GET /api/notifications", "PUT /api/notifications", "DELETE /api/notifications", "POST /api/notifications/test"} {
			api.HandleFunc(route, app.notifications.handle)
		}
	}
	if app.db != nil {
		api.HandleFunc("GET /api/updates", app.listUpdates)
		api.HandleFunc("PUT /api/updates/{id}/skip", app.setUpdateSkipped)
		api.HandleFunc("DELETE /api/updates/{id}/skip", app.setUpdateSkipped)
	}
	if app.delivery != nil {
		app.registerDeliveryRoutes(api)
	}
	if app.console != nil {
		api.HandleFunc("GET /api/console/terminal", app.terminal(authenticated))
		api.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
			app.console.health(w, r, app.canSeePlayers(r, authenticated))
		})
		api.HandleFunc("GET /api/health/spikes", app.spikeHandler(authenticated))
		api.HandleFunc("GET /api/health/live", app.healthStream(authenticated))
		api.HandleFunc("GET /api/console/server", app.console.serverControl(authenticated))
		api.HandleFunc("GET /api/console/bridge-setup", app.console.bridgeSetup(authenticated))
		api.HandleFunc("POST /api/console/bridge-install", app.console.installBridge(authenticated))
		api.HandleFunc("POST /api/console/server", app.console.serverControl(authenticated))
		for _, route := range []string{"GET /terminal.js", "GET /xterm.js", "GET /xterm.css", "GET /xterm.LICENSE.txt"} {
			api.Handle(route, static)
		}
		api.HandleFunc("GET /api/console", app.console.readLog(authenticated))
		api.HandleFunc("GET /api/console/logs", app.console.logHistory(authenticated))
		api.HandleFunc("GET /api/console/logs/{archive}", app.console.logHistory(authenticated))
		api.HandleFunc("GET /api/console/crashes", app.console.crashReports(authenticated))
		api.HandleFunc("GET /api/console/crashes/{report}", app.console.crashReports(authenticated))
		api.HandleFunc("GET /api/console/completions", app.console.commandCompletions(authenticated))
		api.HandleFunc("POST /api/console/command", app.console.command(authenticated))
	}
	if app.credentials != nil {
		credentials := app.credentials.handler(authenticated)
		api.Handle("GET /api/credentials", credentials)
		api.Handle("PUT /api/credentials/{provider}", credentials)
		api.Handle("DELETE /api/credentials/{provider}", credentials)
	}
	protected := http.NewCrossOriginProtection().Handler(api)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"+appearancePolicy)
		if r.URL.Path == "/console" && app.console != nil && app.console.terminalSocket != "" {
			// xterm uses stylesheets for indexed colors and per-cell style attributes for 24-bit RGB.
			w.Header().Set("Content-Security-Policy", w.Header().Get("Content-Security-Policy")+
				"; style-src-elem 'self' 'unsafe-inline'; style-src-attr 'unsafe-inline'")
		}
		w.Header().Set("Referrer-Policy", "no-referrer")
		if app.mcp != nil && r.URL.Path == "/mcp" {
			app.mcp.ServeHTTP(w, r)
			return
		}
		// The companion authenticates independently. This endpoint is write-only.
		if app.console != nil && r.Method == "GET" && r.URL.Path == "/api/health/push" {
			app.console.pushHealth(w, r)
			return
		}
		if app.oidc != nil {
			if !app.oidc.authorize(w, r) {
				return
			}
		} else if password != "" {
			user, supplied, ok := r.BasicAuth()
			if !ok || user != "admin" || subtle.ConstantTimeCompare([]byte(supplied), []byte(password)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="`+appName+`", charset="UTF-8"`)
				http.Error(w, "Authentication required", http.StatusUnauthorized)
				return
			}
		}
		protected.ServeHTTP(w, r)
	})
}

func (app *dashboard) updateSource(w http.ResponseWriter, r *http.Request) {
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "Expected a JSON request")
		return
	}
	var input struct{ Key, Kind, URL, JenkinsJar string }
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "Invalid source request")
		return
	}
	var source *Source
	switch input.Kind {
	case "download":
		download, ok := customSource(input.URL, true)
		if !ok {
			writeError(w, http.StatusBadRequest, "Enter a public HTTPS download URL without credentials")
			return
		}
		source = &download
	case "project":
		project, ok := confirmedProjectSource(input.URL)
		if !ok {
			writeError(w, http.StatusBadRequest, "Enter a recognized project link or an HTTPS publisher URL")
			return
		}
		source = &project
	case "local":
		source = &Source{Provider: "Local"}
	case "auto":
	default:
		writeError(w, http.StatusBadRequest, "Choose a project, local management, or automatic discovery")
		return
	}
	if jar := strings.TrimSpace(input.JenkinsJar); jar != "" {
		if source == nil || source.Provider != "Jenkins" || !validJenkinsJar(jar) {
			writeError(w, http.StatusBadRequest, "Use a Jenkins job and an exact JAR filename or relative artifact path.")
			return
		}
		source.JenkinsJar = jar
	}
	app.mu.Lock()
	var found bool
	for i, plugin := range app.state.Plugins {
		if plugin.Key == "" || plugin.Key != input.Key || plugin.Duplicate {
			continue
		}
		if err := saveChoice(r.Context(), app.db, app.state.Directory, plugin.Key, source); err != nil {
			app.mu.Unlock()
			log.Printf("Save source choice: %v", err)
			writeError(w, http.StatusInternalServerError, "Could not save the source choice")
			return
		}
		plugins := append([]Plugin(nil), app.state.Plugins...)
		plugins[i].Choice, plugins[i].Release, plugins[i].ReleaseState = source, nil, ""
		plugins[i].Sources = slices.Clone(plugin.Sources)
		for j := range plugins[i].Sources {
			listing := &plugins[i].Sources[j]
			listing.Confirmed = source != nil && sourceID(listing.Source, nil) == sourceID(*source, nil)
			if listing.Confirmed && listing.JenkinsJar != source.JenkinsJar {
				// Never offer the previous variant while the replacement scan runs.
				*listing = SourceListing{Source: *source, Confirmed: true, JenkinsJars: listing.JenkinsJars}
				if plugins[i].Match != nil && plugins[i].Match.Source.Provider == "Jenkins" {
					plugins[i].Match = nil
				}
			}
		}
		markTracked(plugins[i].Sources, trackedSource(plugins[i]), nil)
		app.state.Plugins = plugins
		app.startScanLocked(true)
		found = true
		break
	}
	app.mu.Unlock()
	if !found {
		writeError(w, http.StatusNotFound, "Scan for a single valid JAR for this plugin before saving a source")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true, "source": source})
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil && !strings.Contains(err.Error(), "closed") {
		log.Printf("Write API response: %v", err)
	}
}
