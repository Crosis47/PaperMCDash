package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDashboardOIDC(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const issuerPath = "/application/o/papermcdash/"
	const callback = "https://paper.example.test/auth/callback"
	const clientID = "papermcdash"
	type response struct {
		subject, nonce, challenge, audience string
		groups                              []string
		expired                             bool
	}
	var issuer string
	responses := make(chan response, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+issuerPath+".well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		base := strings.TrimSuffix(issuer, issuerPath)
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer": issuer, "authorization_endpoint": base + "/application/o/authorize/",
			"token_endpoint": base + "/application/o/token/", "jwks_uri": issuer + "jwks/",
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"token_endpoint_auth_methods_supported": []string{"client_secret_post", "client_secret_basic"},
		})
	})
	mux.HandleFunc("GET "+issuerPath+"jwks/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "test-key", "alg": "RS256", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": "AQAB",
		}}})
	})
	mux.HandleFunc("POST /application/o/token/", func(w http.ResponseWriter, r *http.Request) {
		id, secret, ok := r.BasicAuth()
		if !ok {
			id, secret = r.FormValue("client_id"), r.FormValue("client_secret")
		}
		if id != clientID || secret != "test-secret" || r.FormValue("redirect_uri") != callback || r.FormValue("grant_type") != "authorization_code" {
			t.Error("token exchange did not use the configured confidential client and callback")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		select {
		case claims := <-responses:
			digest := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(digest[:]) != claims.challenge {
				t.Error("token exchange did not present the PKCE verifier")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			issued := time.Now()
			if claims.expired {
				issued = issued.Add(-2 * time.Hour)
			}
			payload, _ := json.Marshal(map[string]any{
				"iss": issuer, "sub": claims.subject, "aud": claims.audience, "groups": claims.groups, "nonce": claims.nonce,
				"iat": issued.Unix(), "exp": issued.Add(time.Hour).Unix(),
			})
			signed := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"test-key"}`)) + "." + base64.RawURLEncoding.EncodeToString(payload)
			digest = sha256.Sum256([]byte(signed))
			sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{
				"access_token": "test-token", "token_type": "Bearer", "id_token": signed + "." + base64.RawURLEncoding.EncodeToString(sig),
			})
		default:
			t.Error("unexpected token exchange")
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	provider := httptest.NewServer(mux)
	t.Cleanup(provider.Close)
	issuer = provider.URL + issuerPath
	t.Setenv("PPU_OIDC_ISSUER", issuer)
	t.Setenv("PPU_OIDC_CLIENT_ID", clientID)
	t.Setenv("PPU_OIDC_CLIENT_SECRET", "test-secret")
	t.Setenv("PPU_OIDC_REDIRECT_URL", callback)
	t.Setenv("PPU_OIDC_ADMIN_GROUPS", "Paper Admins")
	t.Setenv("PPU_OIDC_VIEWER_GROUPS", "Paper Viewers")
	t.Setenv("PPU_OIDC_ADMIN_SUBJECTS", "")
	t.Setenv("PPU_OIDC_VIEWER_SUBJECTS", "read-only-subject")
	auth, err := loadDashboardAuth(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	data, root := t.TempDir(), t.TempDir()
	db, err := openStore(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	configured, _ := json.Marshal(map[string]string{"Server": root})
	files, err := openFileManager(t.Context(), string(configured), auth)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(files.close)
	console := &paperConsole{address: "127.0.0.1:25575", password: "test-rcon"}
	if err := console.validate(true); err != nil {
		t.Fatal(err)
	}
	app := &dashboard{branding: branding{name: "Test Paper"}, oidc: auth, db: db, files: files, console: console,
		credentials: newCredentialStore(db, data), delivery: &updateDelivery{db: db}}
	handler := app.routes("legacy-basic-password")
	send := func(method, path string, status int, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://paper.example.test"+path, strings.NewReader("test: true\n"))
		r.RemoteAddr = "127.0.0.1:12345"
		r.SetBasicAuth("admin", "legacy-basic-password")
		r.Header.Set("Content-Type", "application/octet-stream")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		return w
	}

	send("GET", "/updates", 303, nil, "")
	send("GET", "/api/inventory", 401, nil, "")
	send("PUT", "/api/files/upload", 401, nil, "")
	if page := send("GET", "/auth/sign-in?next=/updates", 200, nil, "").Body.String(); !strings.Contains(page, "Test Paper") || !strings.Contains(page, "/auth/login?next=") {
		t.Fatal("sign-in page is missing the deployment name or sign-in action")
	}
	login := func(claims response, next, want string) *http.Cookie {
		t.Helper()
		start := send("GET", "/auth/login?next="+url.QueryEscape(next), 303, nil, "")
		authorize, err := url.Parse(start.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		query := authorize.Query()
		if authorize.Path != "/application/o/authorize/" || query.Get("response_type") != "code" || query.Get("scope") != "openid profile" ||
			query.Get("redirect_uri") != callback || query.Get("code_challenge_method") != "S256" || query.Get("nonce") == "" {
			t.Fatal("invalid authorization request")
		}
		state := query.Get("state")
		loginCookie := start.Result().Cookies()[0]
		if !loginCookie.Secure || !loginCookie.HttpOnly || loginCookie.SameSite != http.SameSiteLaxMode || loginCookie.Value != state {
			t.Fatal("invalid state cookie")
		}
		if claims.nonce == "" {
			claims.nonce = query.Get("nonce")
		}
		if claims.audience == "" {
			claims.audience = clientID
		}
		claims.challenge = query.Get("code_challenge")
		responses <- claims
		path := "/auth/callback?code=test-code&state=" + url.QueryEscape(state)
		send("GET", path, 303, nil, "")
		result := send("GET", path, 303, loginCookie, "")
		if result.Header().Get("Location") != want {
			t.Fatalf("redirect = %q, want %q", result.Header().Get("Location"), want)
		}
		replay := send("GET", path, 303, loginCookie, "")
		if replay.Header().Get("Location") != "/auth/sign-in?denied=1" {
			t.Fatal("login state was not consumed")
		}
		for _, cookie := range result.Result().Cookies() {
			if cookie.Name == auth.config.sessionCookie && cookie.Secure && cookie.HttpOnly && cookie.Path == "/" && cookie.MaxAge > 0 {
				return cookie
			}
		}
		if want != "/auth/sign-in?denied=1" {
			t.Fatal("missing session cookie")
		}
		return nil
	}
	for _, denied := range []response{
		{subject: "unauthorized", groups: []string{"paper admins"}},
		{subject: "admin", groups: []string{"Paper Admins"}, nonce: "wrong"},
		{subject: "admin", groups: []string{"Paper Admins"}, audience: "wrong-client"},
		{subject: "admin", groups: []string{"Paper Admins"}, expired: true},
	} {
		if login(denied, "/", "/auth/sign-in?denied=1") != nil {
			t.Fatal("denied login created a session")
		}
	}
	viewer := login(response{subject: "read-only-subject"}, "/updates", "/updates")
	groupViewer := login(response{subject: "other-viewer", groups: []string{"Paper Viewers"}}, "/sources", "/sources")
	send("GET", "/plugins", 200, groupViewer, "")
	send("GET", "/api/updates", 200, groupViewer, "")
	send("GET", "/api/health", 200, viewer, "")
	if page := send("GET", "/updates", 200, viewer, "").Body.String(); !strings.Contains(page, "data-read-only") {
		t.Fatal("viewer did not receive the read-only dashboard")
	}
	if strings.Contains(send("GET", "/api/inventory", 200, viewer, "").Body.String(), `"canStage":true`) {
		t.Fatal("viewer received the staging capability")
	}
	for _, path := range []string{"/files", "/console", "/logs", "/errors", "/errors.js", "/api/console/crashes", "/api/console/crashes/crash-2026-12-20_11.11.11-server.txt", "/repositories", "/api/console/logs", "/api/files", "/api/files/download", "/api/console", "/api/console/terminal", "/api/console/server", "/api/console/bridge-setup", "/api/credentials", "/api/update-history"} {
		send("GET", path, 403, viewer, "")
	}
	for _, path := range []string{"/api/scan", "/api/console/command", "/api/console/server", "/api/console/bridge-install", "/api/updates/test/stage", "/api/update-history/test/queue", "/api/update-history/test/rollback", "/api/update-history/test/dismiss"} {
		send("POST", path, 403, viewer, "")
	}
	for _, path := range []string{"/api/files/upload", "/api/files/yaml", "/api/credentials/github", "/api/source", "/api/updates/test/skip"} {
		send("PUT", path, 403, viewer, "")
	}
	admin := login(response{subject: "admin", groups: []string{"Paper Viewers", "Paper Admins"}}, "//example.test", "/")
	send("GET", "/api/credentials", 200, admin, "")
	send("GET", "/api/update-history", 200, admin, "")
	send("GET", "/api/console", 200, admin, "")
	send("PUT", "/api/files/upload?root=Server&path=test.yml", 200, admin, "https://paper.example.test")
	if contents, err := os.ReadFile(filepath.Join(root, "test.yml")); err != nil || string(contents) != "test: true\n" {
		t.Fatalf("admin upload = %q, %v", contents, err)
	}
	send("POST", "/auth/logout", 403, admin, "https://other.example.test")
	send("GET", "/api/inventory", 200, admin, "")
	send("POST", "/auth/logout", 303, admin, "https://paper.example.test")
	send("GET", "/api/inventory", 401, admin, "")
	if viewer.MaxAge != int(sessionCookieLifetime/time.Second) {
		t.Fatalf("session cookie lifetime = %d seconds", viewer.MaxAge)
	}
	// Simulate returning well after both the one-hour token and old eight-hour cap.
	auth.mu.Lock()
	auth.sessions[viewer.Value] = oidcSession{role: oidcViewer, renewedAt: time.Now().Add(-48 * time.Hour)}
	auth.mu.Unlock()
	resumed := send("GET", "/api/inventory", 200, viewer, "")
	cookies := resumed.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Value != viewer.Value || cookies[0].MaxAge != viewer.MaxAge {
		t.Fatal("returning viewer did not receive a renewed session cookie")
	}
	send("GET", "/api/credentials", 403, viewer, "")
	send("POST", "/auth/logout", 303, viewer, "https://paper.example.test")
	send("GET", "/api/inventory", 401, viewer, "")
}
