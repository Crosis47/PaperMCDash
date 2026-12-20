package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
)

const dashboardCallback = "/auth/callback"

var signInPage = themedPage("login.html")

func loadDashboardAuth(ctx context.Context) (*oidcAuth, error) {
	config := oidcConfig{
		issuer: os.Getenv("PPU_OIDC_ISSUER"), client: os.Getenv("PPU_OIDC_CLIENT_ID"),
		secret: os.Getenv("PPU_OIDC_CLIENT_SECRET"), redirect: os.Getenv("PPU_OIDC_REDIRECT_URL"),
		callback: dashboardCallback, cookiePath: "/", loginCookie: "ppu_login", sessionCookie: "ppu_session",
		scopes: []string{oidc.ScopeOpenID, "profile"},
	}
	adminSubjects, adminGroups := os.Getenv("PPU_OIDC_ADMIN_SUBJECTS"), os.Getenv("PPU_OIDC_ADMIN_GROUPS")
	viewerSubjects, viewerGroups := os.Getenv("PPU_OIDC_VIEWER_SUBJECTS"), os.Getenv("PPU_OIDC_VIEWER_GROUPS")
	if config.issuer == "" && config.client == "" && config.secret == "" && config.redirect == "" &&
		adminSubjects == "" && adminGroups == "" && viewerSubjects == "" && viewerGroups == "" {
		return nil, nil
	}
	admins, administrativeGroups := oidcAllowlist(adminSubjects), oidcAllowlist(adminGroups)
	viewers, viewingGroups := oidcAllowlist(viewerSubjects), oidcAllowlist(viewerGroups)
	if len(admins)+len(administrativeGroups)+len(viewers)+len(viewingGroups) == 0 {
		return nil, errors.New("configure at least one PPU_OIDC_ADMIN or PPU_OIDC_VIEWER subject or group")
	}
	config.role = func(subject string, groups []string) oidcRole {
		if admins[subject] || slices.ContainsFunc(groups, func(group string) bool { return administrativeGroups[group] }) {
			return oidcAdmin
		}
		if viewers[subject] || slices.ContainsFunc(groups, func(group string) bool { return viewingGroups[group] }) {
			return oidcViewer
		}
		return 0
	}
	if redirect := oidcURL(config.redirect); redirect != nil && redirect.Scheme == "https" {
		config.loginCookie = "__Host-" + config.loginCookie
		config.sessionCookie = "__Host-" + config.sessionCookie
	}
	return newOIDCAuth(ctx, config)
}

func dashboardDestination(path string) string {
	switch path {
	case "/", "/updates", "/plugins", "/updates/history", "/repositories", "/logs", "/errors", "/sources", "/console", "/files", "/notifications", "/database", "/network", "/assistant", "/investigations":
		return path
	default:
		return "/"
	}
}

func (app *dashboard) registerAuthRoutes(mux *http.ServeMux) {
	auth := app.oidc
	mux.HandleFunc("GET /auth/sign-in", func(w http.ResponseWriter, r *http.Request) {
		destination := dashboardDestination(r.URL.Query().Get("next"))
		if auth.sessionRole(r) != 0 && r.URL.Query().Get("denied") == "" {
			http.Redirect(w, r, destination, http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = signInPage.Execute(w, struct {
			Name, Next                       string
			CustomAccent, CustomLogo, Denied bool
		}{app.branding.displayName(), destination, app.branding.stylesheet != "", len(app.branding.logo) > 0, r.URL.Query().Has("denied")})
	})
	mux.HandleFunc("GET /auth/login", func(w http.ResponseWriter, r *http.Request) {
		auth.login(w, r, dashboardDestination(r.URL.Query().Get("next")))
	})
	mux.HandleFunc("GET "+dashboardCallback, func(w http.ResponseWriter, r *http.Request) {
		destination := auth.createSession(w, r)
		if destination == "" {
			destination = "/auth/sign-in?denied=1"
		}
		http.Redirect(w, r, destination, http.StatusSeeOther)
	})
	mux.HandleFunc("POST /auth/logout", func(w http.ResponseWriter, r *http.Request) {
		auth.clearSession(w, r)
		http.Redirect(w, r, "/auth/sign-in", http.StatusSeeOther)
	})
}

func (auth *oidcAuth) authorize(w http.ResponseWriter, r *http.Request) bool {
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if read {
		switch r.URL.Path {
		case "/auth/sign-in", "/auth/login", dashboardCallback, "/styles.css", "/branding.css", "/branding-logo", "/icon.png":
			return true
		}
	}
	if r.Method == http.MethodPost && r.URL.Path == "/auth/logout" {
		return true
	}
	api := r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/")
	switch auth.lookupSession(w, r) {
	case oidcAdmin:
		return true
	case oidcViewer:
		if r.URL.Path == "/api/notifications" || r.URL.Path == "/api/notifications/test" || r.URL.Path == "/api/discord/link" || read && r.URL.Path == "/notifications" {
			return true
		}
		if read {
			switch r.URL.Path {
			case "/api/paper":
				return true
			case "/", "/updates", "/plugins", "/sources", "/live.js", "/api/live", "/app.js", "/files.js", "/console.js", "/api/inventory", "/api/updates", "/api/health", "/api/health/live", "/api/mariadb", "/database", "/api/mariadb/history", "/network", "/network.js":
				return true
			}
		}
		if api {
			writeError(w, http.StatusForbidden, "Dashboard administrator access is required")
		} else {
			http.Error(w, "Dashboard administrator access is required", http.StatusForbidden)
		}
	default:
		if api {
			writeError(w, http.StatusUnauthorized, "Sign in to the dashboard")
		} else if read {
			http.Redirect(w, r, "/auth/sign-in?next="+url.QueryEscape(dashboardDestination(r.URL.Path)), http.StatusSeeOther)
		} else {
			http.Error(w, "Sign in to the dashboard", http.StatusUnauthorized)
		}
	}
	return false
}
