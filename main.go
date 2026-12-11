package main

import (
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

var minecraftVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+(?:\.[0-9]+)?$`)

type snapshot struct {
	Plugins     []Plugin   `json:"plugins"`
	Directory   string     `json:"directory"`
	Minecraft   string     `json:"minecraft,omitempty"`
	Offline     bool       `json:"offline"`
	Scanning    bool       `json:"scanning"`
	ScannedAt   *time.Time `json:"scannedAt,omitempty"`
	ScanError   string     `json:"scanError,omitempty"`
	SourceError string     `json:"sourceError,omitempty"`
}

type dashboard struct {
	db          *sql.DB
	credentials *credentialStore
	provider    *modrinth
	catalog     *sourceCatalog
	ctx         context.Context
	worker      sync.WaitGroup
	mu          sync.Mutex
	state       snapshot
	pending     bool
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
	flag.Parse()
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
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("the plugins path must be a directory")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := openStore(ctx, *data)
	if err != nil {
		return err
	}
	defer db.Close()
	app := &dashboard{
		db: db, credentials: newCredentialStore(db, *data), ctx: ctx,
		state: snapshot{Directory: pluginsPath, Minecraft: *minecraft, Offline: *offline, Plugins: []Plugin{}},
	}
	if !*offline {
		app.provider = newModrinth()
		app.catalog = newSourceCatalog()
	}
	app.startScan()
	if *interval > 0 {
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
		Addr: *listen, Handler: app.routes(os.Getenv("PPU_PASSWORD")), ReadHeaderTimeout: 5 * time.Second,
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
	log.Printf("Paper Plugin Updater listening on %s", *listen)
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
	app.worker.Go(app.scan)
}

func (app *dashboard) scan() {
	for {
		plugins, scanError, sourceError := app.collect()
		app.mu.Lock()
		if app.pending && app.ctx.Err() == nil {
			app.pending = false
			app.mu.Unlock()
			continue
		}
		app.state.ScanError, app.state.SourceError = scanError, sourceError
		if scanError == "" {
			now := time.Now()
			app.state.Plugins, app.state.ScannedAt = plugins, &now
		}
		app.state.Scanning = false
		app.mu.Unlock()
		return
	}
}

func (app *dashboard) collect() ([]Plugin, string, string) {
	plugins, err := scanPlugins(app.ctx, app.state.Directory)
	if err != nil {
		log.Printf("Read plugin directory: %v", err)
		return nil, "Could not scan the plugins directory. Check that it is still available and readable.", ""
	}
	choices, err := sourceChoices(app.ctx, app.db, app.state.Directory)
	if err != nil {
		log.Printf("Read source choices: %v", err)
		return nil, "Could not read saved source choices.", ""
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
		return plugins, "", ""
	}
	var notices []string
	if app.credentials != nil {
		values, err := app.credentials.active(app.ctx)
		if err != nil {
			log.Printf("Read source credentials: %v", err)
			notices = append(notices, "Some saved source credentials could not be read.")
		}
		app.provider.configureAuthorization(values.authorization(modrinthAPI))
		if app.catalog != nil {
			app.catalog.configureCredentials(values)
		}
	}
	ctx, cancel := context.WithTimeout(app.ctx, 30*time.Second)
	var failed []string
	if err := app.provider.identify(ctx, plugins); err != nil {
		log.Printf("Modrinth hash lookup: %v", err)
		failed = append(failed, "Modrinth")
	}
	cancel()
	if app.catalog != nil {
		ctx, cancel := context.WithTimeout(app.ctx, 2*time.Minute)
		failed = append(failed, app.catalog.check(ctx, plugins, app.state.Minecraft)...)
		cancel()
	}
	slices.Sort(failed)
	failed = slices.Compact(failed)
	if len(failed) > 0 {
		notices = append(notices, "Source lookups were incomplete for "+strings.Join(failed, ", ")+".")
	}
	return plugins, "", strings.Join(notices, " ")
}

func (app *dashboard) routes(password string) http.Handler {
	assets, _ := fs.Sub(webFiles, "web")
	static := http.FileServerFS(assets)
	api := http.NewServeMux()
	for _, route := range []string{"GET /{$}", "GET /styles.css", "GET /app.js"} {
		api.Handle(route, static)
	}
	api.HandleFunc("GET /api/inventory", func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		state := app.state
		app.mu.Unlock()
		writeJSON(w, http.StatusOK, state)
	})
	api.HandleFunc("POST /api/scan", func(w http.ResponseWriter, r *http.Request) {
		app.startScan()
		writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
	})
	api.HandleFunc("PUT /api/source", app.updateSource)
	if app.credentials != nil {
		credentials := app.credentials.handler(password != "")
		api.Handle("GET /api/credentials", credentials)
		api.Handle("PUT /api/credentials/{provider}", credentials)
		api.Handle("DELETE /api/credentials/{provider}", credentials)
	}
	protected := http.NewCrossOriginProtection().Handler(api)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if password != "" {
			user, supplied, ok := r.BasicAuth()
			if !ok || user != "admin" || subtle.ConstantTimeCompare([]byte(supplied), []byte(password)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="Paper Plugin Updater", charset="UTF-8"`)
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
	var input struct{ Key, Kind, URL string }
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "Invalid source request")
		return
	}
	var source *Source
	switch input.Kind {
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
	writeJSON(w, http.StatusOK, map[string]bool{"saved": true})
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
