package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestGitLabPublicDiscoveryFallback(t *testing.T) {
	c := newSourceCatalog()
	c.configureCredentials(credentialValues{"gitlab": "test-token"})
	c.beginScan()
	var calls int
	c.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		auth := r.Header.Get("PRIVATE-TOKEN")
		status, body := 200, "[]"
		if r.URL.Path == "/api/v4/projects" {
			if auth != "" {
				if calls != 1 {
					t.Error("repeated denied token during discovery")
				}
				status, body = 403, `{"error":"insufficient_scope"}`
			}
		} else if auth != "test-token" {
			t.Fatal("release lookup lost credentials")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	for _, path := range []string{"/projects?visibility=public&search=Example", "/projects?visibility=public&search=Another", "/projects/private%2Fexample/releases"} {
		var out []any
		if err := c.get(t.Context(), "GitLab", gitLabAPI, path, &out); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 4 || len(c.failed) != 0 {
		t.Fatalf("calls %d, issues %v", calls, c.failed)
	}
}

func TestGitLabDeniedLookupScope(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		header     http.Header
		body       string
		calls      int
		message    string
	}{
		{"project", "/projects/group%2Fdenied/releases", nil, "{}", 1, "project release"},
		{"search", "/projects?visibility=public&search=Example", nil, "{}", 2, "public project search"},
		{"scope", "/projects/group%2Fdenied/releases", nil, `{"error":"insufficient_scope","message":"sensitive-value"}`, 1, "read_api"},
		{"limit", "/projects?visibility=public", http.Header{"Ratelimit-Remaining": {"0"}, "Retry-After": {"90"}}, "{}", 1, "Rate limit"},
		{"challenge", "/projects?visibility=public", http.Header{"Cf-Mitigated": {"challenge"}}, "", 1, "browser challenge"},
		{"html", "/projects?visibility=public", http.Header{"Content-Type": {"text/html; charset=utf-8"}}, "", 1, "HTML"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newSourceCatalog()
			c.configureCredentials(credentialValues{"gitlab": "test-token"})
			c.beginScan()
			calls := 0
			c.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if strings.Contains(r.URL.Path, "allowed") {
					if r.Header.Get("PRIVATE-TOKEN") != "test-token" {
						t.Fatal("missing token")
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]"))}, nil
				}
				return &http.Response{StatusCode: 403, Header: tc.header, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			var out []any
			for range 2 {
				err := c.get(t.Context(), "GitLab", gitLabAPI, tc.path, &out)
				if err == nil {
					t.Fatal("expected denial")
				}
				issue := describeLookupIssue("GitLab", err, c.credentials)
				diagnostic := issue.Reason + " " + issue.Guidance + " " + err.Error()
				if issue.Status != 403 || !strings.Contains(diagnostic, tc.message) || strings.Contains(diagnostic, "sensitive-value") || strings.Contains(diagnostic, "test-token") {
					t.Fatal(diagnostic)
				}
				if tc.name == "limit" && (!issue.RateLimited || issue.RetryAt == 0) {
					t.Fatal(issue)
				}
			}
			if calls != tc.calls {
				t.Fatalf("got %d requests, want %d", calls, tc.calls)
			}
			err := c.get(t.Context(), "GitLab", gitLabAPI, "/projects/group%2Fallowed/releases", &out)
			blocked := tc.name == "limit" || tc.name == "challenge" || tc.name == "html"
			if (err != nil) != blocked {
				t.Fatalf("unexpected effect on other project: %v", err)
			}
		})
	}
}
