package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type lookupIssue struct {
	Provider    string `json:"provider"`
	Status      int    `json:"status,omitempty"`
	Reason      string `json:"reason"`
	Guidance    string `json:"guidance"`
	Credential  string `json:"credential,omitempty"`
	RateLimited bool   `json:"rateLimited,omitempty"`
	RetryAt     int64  `json:"retryAt,omitempty"`
}

func (issue lookupIssue) withoutRetryTime() lookupIssue {
	issue.RetryAt = 0
	return issue
}

type providerRateLimit struct {
	status  providerStatus
	retryAt int64 // Unix seconds. Zero means the response supplied no usable time.
}

// Keep only known signals. GitLab and intermediary error pages can include
// account details, private project names and request parameters.
type gitLabForbidden struct {
	search, authenticated, challenge, html, scope bool
}

func (e gitLabForbidden) Error() string {
	if e.search {
		return "GitLab public project search returned HTTP 403"
	}
	return "GitLab project release lookup returned HTTP 403"
}

func (e gitLabForbidden) Unwrap() error { return providerStatus(http.StatusForbidden) }

func gitLabForbiddenResponse(req *http.Request, res *http.Response) gitLabForbidden {
	e := gitLabForbidden{
		search:        req.URL.Path == "/api/v4/projects" && req.URL.Query().Get("visibility") == "public",
		authenticated: req.Header.Get("PRIVATE-TOKEN") != "",
		challenge:     strings.EqualFold(res.Header.Get("Cf-Mitigated"), "challenge"),
		html:          strings.HasPrefix(strings.ToLower(res.Header.Get("Content-Type")), "text/html"),
	}
	var body struct {
		Error string `json:"error"`
	}
	if !e.html && !e.challenge {
		_ = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&body)
		e.scope = body.Error == "insufficient_scope" || strings.Contains(res.Header.Get("WWW-Authenticate"), "insufficient_scope")
	}
	return e
}

func (e providerRateLimit) Error() string { return e.status.Error() + " (rate limited)" }
func (e providerRateLimit) Unwrap() error { return e.status }

func rateLimitRetryAt(endpoint string, headers http.Header, now time.Time) int64 {
	retryAfter := strings.TrimSpace(headers.Get("Retry-After"))
	if seconds, err := strconv.ParseUint(retryAfter, 10, 31); err == nil {
		return now.Add(time.Duration(seconds) * time.Second).Unix()
	}
	if deadline, err := http.ParseTime(retryAfter); err == nil && deadline.Unix() > 0 {
		return deadline.Unix()
	}

	var reset string
	switch {
	case strings.HasPrefix(endpoint, githubAPI+"/") && headers.Get("X-RateLimit-Remaining") == "0":
		reset = headers.Get("X-RateLimit-Reset")
	case strings.HasPrefix(endpoint, gitLabAPI+"/"):
		reset = headers.Get("RateLimit-Reset")
		if reset == "" {
			if deadline, err := http.ParseTime(headers.Get("RateLimit-ResetTime")); err == nil && deadline.Unix() > 0 {
				return deadline.Unix()
			}
		}
	}
	// Limit timestamps to values that can also be displayed by the browser.
	if timestamp, err := strconv.ParseInt(strings.TrimSpace(reset), 10, 64); err == nil && timestamp > 0 && timestamp <= 253402300799 {
		return timestamp
	}
	return 0
}

// Keep response diagnostics separate from the provider's error text. Transport
// errors can contain request URLs and some providers put credentials in URLs.
func describeLookupIssue(provider string, err error, credentials credentialValues) lookupIssue {
	issue := lookupIssue{Provider: provider}
	var credential credentialProvider
	for _, candidate := range credentialProviders {
		if strings.TrimSuffix(candidate.name, ".com") == provider {
			credential = candidate
			break
		}
	}
	configured := credentials[credential.id] != ""
	kind := strings.ToLower(credential.kind)
	var status providerStatus
	var rateLimit providerRateLimit
	var denied gitLabForbidden
	var transport net.Error
	var syntax *json.SyntaxError
	var shape *json.UnmarshalTypeError
	errors.As(err, &status)
	hasRateLimit := errors.As(err, &rateLimit)
	issue.Status = int(status)
	switch {
	case errors.Is(err, errInvalidDownload):
		issue.Reason = "The download was not a readable plugin JAR under the size limit."
		issue.Guidance = "Use a public link that serves a Paper or Bukkit JAR up to 128 MiB."
	case errors.Is(err, errDifferentPlugin):
		issue.Reason = "The downloaded plugin name or main class differs from the installed JAR."
		issue.Guidance = "Check the download URL and plugin edition."
	case status == http.StatusTooManyRequests || hasRateLimit:
		issue.Reason = "Rate limit reached."
		issue.RateLimited = true
		issue.RetryAt = rateLimit.retryAt
		issue.Guidance = "Retry after the provider’s limit resets."
		if !configured && (provider == "GitHub" || provider == "GitLab") {
			issue.Guidance = "An access token may help if the anonymous quota was exhausted. Retry after the limit resets if the request is still throttled."
			issue.Credential = credential.id
		} else if credential.id == "" {
			issue.Guidance = "The updater has no credential option for this provider. Retry after the limit resets."
		} else if configured {
			issue.Guidance = "A credential was already in use. Retry after the provider’s limit resets."
		} else {
			issue.Guidance = "Retry after the provider’s limit resets. The response does not indicate that adding a credential would help."
		}
	case errors.As(err, &denied):
		issue.Reason = "GitLab denied a project release check."
		issue.Guidance = "Check project access and whether releases are enabled. This can also affect suggested sources."
		if denied.search {
			issue.Reason = "GitLab denied public project search."
			issue.Guidance = "Discovery checks for suggestions even when no plugins track GitLab. Linked projects are checked separately."
		}
		switch {
		case denied.challenge:
			issue.Guidance = "GitLab returned a browser challenge. Check the dashboard server’s outbound network and proxy."
		case denied.html:
			issue.Guidance = "The API returned an HTML denial page. Check the server’s outbound network and proxy before replacing credentials."
		case denied.scope:
			issue.Guidance = "GitLab reported insufficient token scope. Check that the access token has read_api access."
			issue.Credential = "gitlab"
		case denied.authenticated:
			issue.Guidance += " Check that the configured token has read_api access."
			issue.Credential = "gitlab"
		case configured && denied.search:
			issue.Guidance += " The anonymous search was also denied."
		}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		issue.Reason = "The provider denied access."
		switch {
		case configured:
			issue.Guidance = "Check that the configured " + kind + " is valid and can read this source."
		case credential.id != "":
			issue.Guidance = "A " + kind + " with read access may help if the source requires sign-in."
		default:
			issue.Guidance = "The updater has no credential option for this provider."
		}
		issue.Credential = credential.id
	case status == http.StatusNotFound:
		issue.Reason = "The repository or release listing could not be found."
		issue.Guidance = "Check the repository URL."
		if credential.id != "" {
			issue.Credential = credential.id
			issue.Guidance += " If it is private, check that the " + kind + " can read it."
		}
	case status >= 500:
		issue.Reason = "The provider returned a server error."
		issue.Guidance = "Try again later. An API key does not fix a server error."
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &transport) && transport.Timeout():
		issue.Reason = "The provider did not respond before the lookup timed out."
		issue.Guidance = "Try scanning again. An API key does not fix a timeout."
	case errors.As(err, &syntax) || errors.As(err, &shape) || errors.Is(err, io.ErrUnexpectedEOF):
		issue.Reason = "The provider returned a response the updater could not read."
		issue.Guidance = "Try scanning again."
	case status != 0:
		issue.Reason = "The provider rejected the request."
		issue.Guidance = "Check the source URL or try again later."
	default:
		issue.Reason = "The request to the provider failed."
		issue.Guidance = "Check connectivity or try scanning again."
	}
	return issue
}
