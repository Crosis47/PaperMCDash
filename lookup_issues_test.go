package main

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRateLimitRetryTime(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	reset := now.Add(12 * time.Minute)
	epoch := strconv.FormatInt(reset.Unix(), 10)
	for _, tc := range []struct {
		name, endpoint string
		headers        map[string]string
		want           int64
	}{
		{"retry seconds before fallback", githubAPI, map[string]string{"Retry-After": "30", "X-RateLimit-Remaining": "0", "X-RateLimit-Reset": epoch}, now.Add(30 * time.Second).Unix()},
		{"retry date", gitLabAPI, map[string]string{"Retry-After": reset.Format(http.TimeFormat)}, reset.Unix()},
		{"github exhausted quota", githubAPI, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": epoch}, reset.Unix()},
		{"github secondary limit ignores primary reset", githubAPI, map[string]string{"X-RateLimit-Remaining": "42", "X-RateLimit-Reset": epoch}, 0},
		{"gitlab reset timestamp", gitLabAPI, map[string]string{"RateLimit-Reset": epoch}, reset.Unix()},
		{"gitlab reset date", gitLabAPI, map[string]string{"RateLimit-ResetTime": reset.Format(http.TimeFormat)}, reset.Unix()},
		{"invalid retry header", codebergAPI, map[string]string{"Retry-After": "-1"}, 0},
		{"no reset advertised", codebergAPI, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := make(http.Header)
			for key, value := range tc.headers {
				headers.Set(key, value)
			}
			if got := rateLimitRetryAt(tc.endpoint+"/projects", headers, now); got != tc.want {
				t.Fatalf("retryAt = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestGitHubRateLimitAndAccessDenialHaveDifferentGuidance(t *testing.T) {
	for _, tc := range []struct {
		name     string
		header   http.Header
		reason   string
		guidance string
	}{
		{"rate limited", http.Header{"X-Ratelimit-Remaining": {"0"}, "Retry-After": {"45"}}, "Rate limit reached.", "anonymous quota"},
		{"forbidden", nil, "The provider denied access.", "with read access"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newProviderClient()
			client.Transport = testTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusForbidden, Header: tc.header, Body: http.NoBody}, nil
			})
			var releases []Release
			err := requestProvider(t.Context(), client, http.MethodGet, githubAPI+"/repos/example/test/releases", providerAuthorization{}, nil, &releases)
			issue := describeLookupIssue("GitHub", err, nil)
			if issue.Status != 403 || issue.Reason != tc.reason || issue.Credential != "github" || !strings.Contains(issue.Guidance, tc.guidance) {
				t.Fatalf("unexpected diagnostic: %+v", issue)
			}
			if tc.name == "rate limited" {
				if !issue.RateLimited || time.Until(time.Unix(issue.RetryAt, 0)) < 40*time.Second {
					t.Fatalf("retry timing was lost: %+v", issue)
				}
			} else if issue.RateLimited || issue.RetryAt != 0 {
				t.Fatalf("ordinary access denial has rate-limit timing: %+v", issue)
			}
		})
	}
}

func TestLookupGuidanceUsesCredentialConfiguration(t *testing.T) {
	authenticated := describeLookupIssue("GitLab", providerStatus(429), credentialValues{"gitlab": "test-token"})
	if authenticated.Credential != "" || !strings.Contains(authenticated.Guidance, "already in use") {
		t.Fatalf("expected advice for an existing token: %+v", authenticated)
	}
	public := describeLookupIssue("Voxel", providerStatus(429), nil)
	if public.Credential != "" || !strings.Contains(public.Guidance, "no credential option") {
		t.Fatalf("expected public-provider advice: %+v", public)
	}
	timeout := describeLookupIssue("Codeberg", context.DeadlineExceeded, nil)
	if timeout.Credential != "" || !strings.Contains(timeout.Reason, "timed out") {
		t.Fatalf("expected timeout advice without a credential prompt: %+v", timeout)
	}
}

func TestRepositoryLookupDistinguishesMissingFromEmpty(t *testing.T) {
	catalog := newSourceCatalog()
	catalog.beginScan()
	catalog.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/repos/example/missing/releases" {
			return &http.Response{StatusCode: 404, Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	})
	for _, name := range []string{"missing", "empty"} {
		source, _ := projectSource("https://github.com/example/" + name)
		listing := SourceListing{Source: source}
		catalog.checkRelease(t.Context(), Plugin{}, &listing, "")
		if name == "missing" {
			if listing.ReleaseState != "check-failed" || listing.LookupIssue == nil || listing.LookupIssue.Status != 404 {
				t.Fatalf("expected repository failure: %+v", listing)
			}
		} else if listing.ReleaseState != "no-published-release" || listing.LookupIssue != nil {
			t.Fatalf("expected an empty release list: %+v", listing)
		}
	}
}
