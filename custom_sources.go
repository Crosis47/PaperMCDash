package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
)

func publicSourceURL(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Port() != "" && u.Port() != "443" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		return publicAddress(ip)
	}
	return strings.Contains(host, ".") && !strings.HasSuffix(host, ".localhost") && !strings.HasSuffix(host, ".local")
}

func customSource(raw string, direct bool) (Source, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || len(raw) > 2048 || !publicSourceURL(u) {
		return Source{}, false
	}
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	if !direct {
		// Jenkins may be mounted under a context path and jobs may be in folders.
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		start := slices.Index(parts, "job")
		if start >= 0 && start+1 < len(parts) {
			end := start
			for end+1 < len(parts) && parts[end] == "job" {
				end += 2
			}
			for i, part := range parts[:end] {
				if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "\\?#%") {
					return Source{}, false
				}
				parts[i] = url.PathEscape(part)
			}
			job := strings.Join(parts[:end], "/")
			return Source{Provider: "Jenkins", Project: job, URL: "https://" + u.Host + "/" + job + "/"}, true
		}
		if !strings.HasSuffix(strings.ToLower(u.Path), ".jar") && !strings.HasSuffix(strings.ToLower(u.Query().Get("file")), ".jar") {
			return Source{}, false
		}
	}
	return Source{Provider: "Direct JAR", Project: u.Host, URL: u.String()}, true
}

var globalIPv6 = netip.MustParsePrefix("2000::/3")

var nonPublicRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

func publicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || ip.Is6() && !globalIPv6.Contains(ip) {
		return false
	}
	return !slices.ContainsFunc(nonPublicRanges, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// Check the resolved IP at connect time for every hop. Custom links never
// receive repository credentials or use a proxy that resolves hosts for us.
func newPublicSourceClient() *http.Client {
	blocked := errors.New("public HTTPS source required")
	dialer := &net.Dialer{Timeout: 8 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		addr, err := netip.ParseAddrPort(address)
		if err != nil || addr.Port() != 443 || !publicAddress(addr.Addr()) {
			return blocked
		}
		return nil
	}}
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{DialContext: dialer.DialContext, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 || !publicSourceURL(r.URL) {
				return blocked
			}
			r.Header.Del("Referer")
			return nil
		},
	}
}

type directJar struct {
	name, main, version, digest string
}

func (c *sourceCatalog) readDirectJar(ctx context.Context, endpoint string) (directJar, error) {
	c.mu.Lock()
	entry, ok := c.directJars[endpoint]
	c.mu.Unlock()
	if ok && time.Now().Before(entry.expires) {
		return entry.value, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil || !publicSourceURL(req.URL) {
		return directJar{}, errors.New("invalid download URL")
	}
	req.Header.Set("User-Agent", appName)
	resp, err := c.publicClient.Do(req)
	if err != nil {
		return directJar{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return directJar{}, providerStatus(resp.StatusCode)
	}
	const limit = 128 << 20
	if resp.ContentLength > limit {
		return directJar{}, errInvalidDownload
	}
	f, err := os.CreateTemp("", "papermcdash-check-*")
	if err != nil {
		return directJar{}, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return directJar{}, err
	}
	var p Plugin
	if n > limit || inspectJarMetadata(f, n, &p) != nil {
		return directJar{}, errInvalidDownload
	}
	result := directJar{p.Name, p.Main, p.Version, hex.EncodeToString(hash.Sum(nil))}
	c.mu.Lock()
	c.directJars[endpoint] = cacheEntry[directJar]{result, time.Now().Add(providerCacheTTL)}
	c.mu.Unlock()
	return result, nil
}

var errInvalidDownload = errors.New("expected a plugin JAR up to 128 MiB")
var errDifferentPlugin = errors.New("downloaded plugin identity differs")

func (c *sourceCatalog) directRelease(ctx context.Context, source Source, p Plugin) (*Release, string, error) {
	jar, err := c.readDirectJar(ctx, source.URL)
	if err != nil {
		return nil, "", err
	}
	if !strings.EqualFold(jar.name, p.Name) || jar.main != p.Main {
		return nil, "", errDifferentPlugin
	}
	r := &Release{URL: source.URL, Version: jar.version, Artifact: p.Filename, DownloadNote: "Download the checked JAR from the source and upload it for review."}
	switch {
	case strings.EqualFold(jar.digest, p.SHA256):
		return r, "current", nil
	case sameVersion(p.Name, p.Version, jar.version):
		r.Version += " (SHA-256 " + jar.digest[:12] + ")"
		return r, "changed-jar", nil
	case compareReleaseVersion(p.Name, p.Version, jar.version) > 0:
		return r, "installed-newer", nil
	default:
		return r, "compatibility-unknown", nil
	}
}
