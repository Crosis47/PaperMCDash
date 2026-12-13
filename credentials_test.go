package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestCredentialSettings(t *testing.T) {
	for _, provider := range credentialProviders {
		t.Setenv(provider.environment, "")
	}
	const environmentSecret = "test-environment-credential"
	const firstSecret = "test-saved-credential"
	const replacement = "test-replacement-credential"
	t.Setenv("PPU_GITHUB_TOKEN", environmentSecret)
	directory := t.TempDir()
	db, err := openStore(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := newCredentialStore(db, directory)
	app := &dashboard{credentials: store}
	handler := app.routes("")

	request := func(method, path, body string, configure func(*http.Request), expected int) []credentialStatus {
		t.Helper()
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Content-Type", "application/json")
		if configure != nil {
			configure(r)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		for _, secret := range []string{environmentSecret, firstSecret, replacement} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("credential was returned in an API response")
			}
		}
		if w.Code != expected {
			t.Fatalf("%s %s returned %d, want %d", method, path, w.Code, expected)
		}
		if expected != http.StatusOK {
			return nil
		}
		var result struct{ Providers []credentialStatus }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.Providers
	}
	checkGitHub := func(statuses []credentialStatus, expected string) {
		t.Helper()
		if len(statuses) != len(credentialProviders) {
			t.Fatal("settings did not return all supported providers")
		}
		for _, status := range statuses {
			if status.WithoutCredential == "" || status.WithCredential == "" {
				t.Errorf("%s is missing its credential comparison", status.ID)
			}
			creation, err := url.Parse(status.CreationURL)
			if err != nil || creation.Scheme != "https" || creation.Host == "" || creation.User != nil {
				t.Errorf("%s is missing an HTTPS credential creation link", status.ID)
			}
		}
		for _, status := range statuses {
			if status.ID == "github" && status.State == expected {
				return
			}
		}
		t.Fatalf("GitHub state should be %s", expected)
	}
	const path = "/api/credentials/github"
	const input = `{"secret":"` + firstSecret + `"}`
	checkGitHub(request("GET", "/api/credentials", "", nil, 200), "environment")
	request("PUT", path, input, func(r *http.Request) { r.Header.Set("Origin", "https://example.net") }, 403)
	request("PUT", path, input, func(r *http.Request) { r.Host = "example.net" }, 403)
	request("PUT", path, input, func(r *http.Request) { r.RemoteAddr = "192.0.2.1:12345" }, 403)
	request("PUT", "/api/credentials/spigot", input, nil, 404)
	request("PUT", path, `{"secret":"invalid token"}`, nil, 400)
	checkGitHub(request("PUT", path, input, nil, 200), "saved")
	checkGitHub(request("PUT", path, `{"secret":"`+replacement+`"}`, nil, 200), "saved")

	records, err := store.records(t.Context())
	if err != nil || len(records["github"]) <= len(replacement) || bytes.Contains(records["github"], []byte(replacement)) {
		t.Fatal("saved credential was not encrypted")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStore(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	app.credentials = newCredentialStore(reopened, directory)
	handler = app.routes("")
	values, err := app.credentials.active(t.Context())
	if err != nil || values["github"] != replacement {
		t.Fatal("saved credential did not survive restart or override the environment")
	}
	checkGitHub(request("DELETE", path, "", nil, 200), "environment")
	values, err = app.credentials.active(t.Context())
	if err != nil || values["github"] != environmentSecret {
		t.Fatal("removing the saved credential did not restore the environment value")
	}
	handler = app.routes("test-dashboard-password")
	request("GET", "/api/credentials", "", nil, 401)
	checkGitHub(request("GET", "/api/credentials", "", func(r *http.Request) {
		r.Host, r.RemoteAddr = "dashboard.example.net", "192.0.2.1:12345"
		r.SetBasicAuth("admin", "test-dashboard-password")
	}, 200), "environment")
}

func TestProviderCredentials(t *testing.T) {
	values := credentialValues{
		"modrinth": "test-modrinth", "hangar": "test-hangar", "github": "test-github",
		"gitlab": "test-gitlab", "codeberg": "test-codeberg", "curseforge": "test-curseforge",
	}
	catalog := newSourceCatalog()
	catalog.configureCredentials(values)
	type expectedRequest struct {
		method, endpoint, authorization, privateToken, apiKey string
	}
	expected := []expectedRequest{
		{"POST", hangarAPI + "/authenticate?apiKey=test-hangar", "", "", ""},
		{"GET", hangarAPI + "/fixture", "HangarAuth test-session", "", ""},
		{"GET", githubAPI + "/fixture", "Bearer test-github", "", ""},
		{"GET", gitLabAPI + "/fixture", "", "test-gitlab", ""},
		{"GET", codebergAPI + "/fixture", "token test-codeberg", "", ""},
		{"GET", curseForgeAPI + "/fixture", "", "", "test-curseforge"},
		{"GET", bukkitAPI + "/fixture", "", "", ""},
		{"GET", spigetAPI + "/fixture", "", "", ""},
		{"GET", geyserAPI + "/fixture", "", "", ""},
		{"GET", modrinthAPI + "/fixture", "test-modrinth", "", ""},
		{"POST", modrinthAPI + "/version_files", "test-modrinth", "", ""},
	}
	var requests int
	catalog.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		got := expectedRequest{r.Method, r.URL.String(), r.Header.Get("Authorization"), r.Header.Get("PRIVATE-TOKEN"), r.Header.Get("x-api-key")}
		if requests >= len(expected) || got != expected[requests] {
			t.Fatalf("unexpected provider request %d", requests+1)
		}
		requests++
		body := "{}"
		if r.Method == "POST" && r.URL.Host == "hangar.papermc.io" {
			body = `{"token":"test-session","expiresIn":3600000}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	catalog.beginScan()
	for range 2 {
		if err := catalog.authenticateHangar(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, base := range []string{hangarAPI, githubAPI, gitLabAPI, codebergAPI, curseForgeAPI, bukkitAPI, spigetAPI, geyserAPI, modrinthAPI} {
		var result json.RawMessage
		if err := catalog.get(t.Context(), "Test", base, "/fixture", &result); err != nil {
			t.Fatal(err)
		}
	}
	modrinth := newModrinth()
	modrinth.client = catalog.client
	modrinth.configureAuthorization(values.authorization(modrinthAPI))
	if err := modrinth.identify(t.Context(), []Plugin{{SHA512: "test-hash"}}); err != nil {
		t.Fatal(err)
	}
	if requests != len(expected) {
		t.Fatalf("sent %d provider requests, want %d", requests, len(expected))
	}
	catalog.configureCredentials(credentialValues{"hangar": "test-hangar-replacement"})
	if len(catalog.responses) != 0 || catalog.hangarSession.value != "" {
		t.Fatal("credential change left authenticated results cached")
	}
	catalog.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("failed to request " + r.URL.String())
	})
	if err := catalog.authenticateHangar(t.Context()); err == nil || strings.Contains(err.Error(), "test-hangar-replacement") {
		t.Fatal("failed Hangar exchange did not return a redacted error")
	}
}
