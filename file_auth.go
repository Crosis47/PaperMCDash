package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	fileSessionCookie     = "ppu_file_session"
	fileLoginCookie       = "ppu_file_login"
	fileCallbackPath      = "/api/files/callback"
	sessionCookieLifetime = 365 * 24 * time.Hour
)

type fileLogin struct {
	nonce, verifier, destination string
	expires                      time.Time
}

type oidcRole uint8

const (
	oidcViewer oidcRole = iota + 1
	oidcAdmin
)

type oidcSession struct {
	subject   string
	role      oidcRole
	renewedAt time.Time
}

type oidcConfig struct {
	issuer, client, secret, redirect                 string
	callback, cookiePath, loginCookie, sessionCookie string
	scopes                                           []string
	role                                             func(subject string, groups []string) oidcRole
}

type oidcAuth struct {
	config   oidcConfig
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	client   *http.Client
	secure   bool
	mu       sync.Mutex
	pending  map[string]fileLogin
	sessions map[string]oidcSession
}

func loadFileAuth(ctx context.Context) (*oidcAuth, error) {
	issuer := os.Getenv("PPU_FILE_OIDC_ISSUER")
	client := os.Getenv("PPU_FILE_OIDC_CLIENT_ID")
	secret := os.Getenv("PPU_FILE_OIDC_CLIENT_SECRET")
	redirect := os.Getenv("PPU_FILE_OIDC_REDIRECT_URL")
	subjects := os.Getenv("PPU_FILE_OIDC_ADMIN_SUBJECTS")
	if issuer == "" && client == "" && secret == "" && redirect == "" && subjects == "" {
		return nil, nil
	}
	admins := oidcAllowlist(subjects)
	if len(admins) == 0 {
		return nil, errors.New("set PPU_FILE_OIDC_ADMIN_SUBJECTS to the allowed OIDC subject IDs")
	}
	return newOIDCAuth(ctx, oidcConfig{
		issuer: issuer, client: client, secret: secret, redirect: redirect, callback: fileCallbackPath,
		cookiePath: "/api/files", loginCookie: fileLoginCookie, sessionCookie: fileSessionCookie,
		scopes: []string{oidc.ScopeOpenID}, role: func(subject string, _ []string) oidcRole {
			if admins[subject] {
				return oidcAdmin
			}
			return 0
		},
	})
}

func oidcAllowlist(value string) map[string]bool {
	entries := make(map[string]bool)
	for _, entry := range strings.Split(value, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			entries[entry] = true
		}
	}
	return entries
}

func newOIDCAuth(ctx context.Context, config oidcConfig) (*oidcAuth, error) {
	redirect := oidcURL(config.redirect)
	if oidcURL(config.issuer) == nil || redirect == nil || redirect.EscapedPath() != config.callback || config.client == "" || config.secret == "" {
		return nil, errors.New("configure the OIDC issuer, client ID, client secret, and redirect URL ending in " + config.callback + " using HTTPS or loopback HTTP")
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx = oidc.ClientContext(ctx, client)
	provider, err := oidc.NewProvider(ctx, config.issuer)
	if err != nil {
		return nil, fmt.Errorf("discover OIDC provider: %w", err)
	}
	endpoint := provider.Endpoint()
	var metadata struct {
		JWKS string `json:"jwks_uri"`
	}
	if provider.Claims(&metadata) != nil || oidcURL(endpoint.AuthURL) == nil || oidcURL(endpoint.TokenURL) == nil || oidcURL(metadata.JWKS) == nil {
		return nil, errors.New("the OIDC provider must use HTTPS endpoints or loopback HTTP")
	}
	return &oidcAuth{
		config: config, client: client,
		oauth: oauth2.Config{ClientID: config.client, ClientSecret: config.secret, RedirectURL: config.redirect,
			Endpoint: endpoint, Scopes: config.scopes},
		verifier: provider.VerifierContext(ctx, &oidc.Config{ClientID: config.client}),
		secure:   redirect.Scheme == "https", pending: make(map[string]fileLogin), sessions: make(map[string]oidcSession),
	}, nil
}

func oidcURL(value string) *url.URL {
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(value, "#") {
		return nil
	}
	host := u.Hostname()
	if u.Scheme == "https" || (u.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback())) {
		return u
	}
	return nil
}

func (a *oidcAuth) cookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: a.config.cookiePath, MaxAge: maxAge,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
	})
}

func (a *oidcAuth) sessionRole(r *http.Request) oidcRole {
	return a.lookupSession(nil, r)
}

func (a *oidcAuth) lookupSession(w http.ResponseWriter, r *http.Request) oidcRole {
	if a == nil {
		return 0
	}
	cookie, err := r.Cookie(a.config.sessionCookie)
	if err != nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	session, ok := a.sessions[cookie.Value]
	if !ok || time.Since(session.renewedAt) >= sessionCookieLifetime {
		return 0
	}
	// Renew the browser cookie at most once a day, even with frequent polling.
	if w != nil && time.Since(session.renewedAt) >= 24*time.Hour {
		session.renewedAt = time.Now()
		a.sessions[cookie.Value] = session
		a.cookie(w, a.config.sessionCookie, cookie.Value, int(sessionCookieLifetime/time.Second))
	}
	return session.role
}

func (a *oidcAuth) login(w http.ResponseWriter, r *http.Request, destination string) {
	state, nonce, verifier := rand.Text(), rand.Text(), oauth2.GenerateVerifier()
	now := time.Now()
	a.mu.Lock()
	maps.DeleteFunc(a.pending, func(_ string, attempt fileLogin) bool { return !now.Before(attempt.expires) })
	if len(a.pending) >= 1024 {
		a.mu.Unlock()
		http.Error(w, "Too many pending sign-ins. Try again in a few minutes.", http.StatusTooManyRequests)
		return
	}
	a.pending[state] = fileLogin{nonce, verifier, destination, now.Add(5 * time.Minute)}
	a.mu.Unlock()
	a.cookie(w, a.config.loginCookie, state, 300)
	http.Redirect(w, r, a.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusSeeOther)
}

func (a *oidcAuth) createSession(w http.ResponseWriter, r *http.Request) string {
	cookie, err := r.Cookie(a.config.loginCookie)
	if err != nil || cookie.Value != r.URL.Query().Get("state") {
		return ""
	}
	a.cookie(w, a.config.loginCookie, "", -1)
	a.mu.Lock()
	attempt := a.pending[cookie.Value]
	delete(a.pending, cookie.Value)
	a.mu.Unlock()
	code := r.URL.Query().Get("code")
	if code == "" || r.URL.Query().Has("error") || !time.Now().Before(attempt.expires) {
		return ""
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	token, err := a.oauth.Exchange(oidc.ClientContext(ctx, a.client), code, oauth2.VerifierOption(attempt.verifier))
	if err != nil {
		return ""
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := a.verifier.Verify(ctx, raw)
	if err != nil || id.Nonce != attempt.nonce || id.Subject == "" {
		return ""
	}
	var claims struct {
		AuthorizedParty string `json:"azp"`
	}
	if id.Claims(&claims) != nil || ((claims.AuthorizedParty != "" || len(id.Audience) > 1) && claims.AuthorizedParty != a.oauth.ClientID) {
		return ""
	}
	if id.AccessTokenHash != "" && id.VerifyAccessToken(token.AccessToken) != nil {
		return ""
	}
	var profile struct {
		Groups []string `json:"groups"`
	}
	// Providers may omit groups. Subject allowlists remain usable independently.
	if id.Claims(&profile) != nil {
		profile.Groups = nil
	}
	role := a.config.role(id.Subject, profile.Groups)
	if role == 0 {
		return ""
	}
	now := time.Now()
	if !now.Before(id.Expiry) {
		return ""
	}
	session := rand.Text()
	a.mu.Lock()
	// Discard abandoned sessions once their browser cookies have aged out.
	maps.DeleteFunc(a.sessions, func(_ string, session oidcSession) bool {
		return now.Sub(session.renewedAt) >= sessionCookieLifetime
	})
	if old, err := r.Cookie(a.config.sessionCookie); err == nil {
		delete(a.sessions, old.Value)
	}
	a.sessions[session] = oidcSession{subject: id.Subject, role: role, renewedAt: now}
	a.mu.Unlock()
	a.cookie(w, a.config.sessionCookie, session, int(sessionCookieLifetime/time.Second))
	return attempt.destination
}

func (a *oidcAuth) clearSession(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(a.config.sessionCookie); err == nil {
		a.mu.Lock()
		delete(a.sessions, cookie.Value)
		a.mu.Unlock()
	}
	a.cookie(w, a.config.sessionCookie, "", -1)
}
