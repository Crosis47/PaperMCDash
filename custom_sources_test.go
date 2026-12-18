package main

import (
	"bytes"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

func TestDirectJarVersions(t *testing.T) {
	ctx := t.Context()
	jar := jarBytes(t, map[string]string{"plugin.yml": bukkitFixture})
	hash, _ := fileSHA256(ctx, bytes.NewReader(jar))
	source, ok := confirmedProjectSource("https://builds.example.org/files/latest.JAR?edition=paper")
	if !ok || source.Provider != "Direct JAR" || !strings.HasSuffix(source.URL, "?edition=paper") {
		t.Fatalf("JAR link: %+v", source)
	}
	download, ok := customSource("https://builds.example.org/latest?plugin=Example", true)
	if !ok || download.Provider != "Direct JAR" || sourceID(download, nil) == sourceID(source, nil) {
		t.Fatalf("extensionless download: %+v", download)
	}
	fixtures := map[string]string{"builds.example.org/files/latest.JAR": string(jar)}
	c := fakeCatalog(t, "", fixtures)
	c.publicClient.Transport = c.client.Transport
	c.beginScan()
	p := Plugin{Key: "example", Name: "Example", Main: "example.Main", Filename: "Example.jar", Choice: &source}
	check := func(state string, count int) {
		t.Helper()
		p.Sources = sourceListings(p, nil, nil)
		c.checkRelease(ctx, p, &p.Sources[0], "")
		got := p.Sources[0]
		updates := availableUpdates([]Plugin{p})
		if got.ReleaseState != state || len(updates) != count || count > 0 && updates[0].Status != "review" || canDownloadUpdate(got.Release) {
			t.Fatalf("expected %s and %d reviews, got %+v %+v", state, count, got, updates)
		}
	}
	p.Version, p.SHA256 = "1.12", hash
	check("current", 0)
	if p.Sources[0].Match == nil || p.Sources[0].Release.Version != "1.12" {
		t.Fatal("missing match")
	}
	clear(fixtures)
	p.SHA256 = strings.Repeat("f", 64)
	check("changed-jar", 1)
	p.Version = "1.11"
	check("compatibility-unknown", 1)
	p.Version = "1.13"
	check("installed-newer", 0)
	p.Main = "different.Main"
	check("check-failed", 0)
	clear(c.directJars)
	fixtures["builds.example.org/files/latest.JAR"] = "<html>login</html>"
	check("check-failed", 0)
}

func TestCustomJenkinsJob(t *testing.T) {
	const job = "builds.example.org/jenkins/job/Paper plugins/job/Example/"
	source, ok := confirmedProjectSource("https://" + job + "41/artifact/target/Example.jar")
	if !ok || source.Provider != "Jenkins" || source.URL != "https://builds.example.org/jenkins/job/Paper%20plugins/job/Example/" {
		t.Fatalf("job: %+v", source)
	}
	c := fakeCatalog(t, "", map[string]string{
		job + "lastSuccessfulBuild/api/json":   `{"number":42,"timestamp":1710534139831,"result":"SUCCESS","artifacts":[{"fileName":"Example.jar","relativePath":"target/Example.jar"}]}`,
		job + "42/artifact/target/Example.jar": "jar",
	})
	c.publicClient.Transport = c.client.Transport
	c.beginScan()
	hash, _ := fileSHA256(t.Context(), strings.NewReader("jar"))
	p := Plugin{Name: "Example", Size: 3, SHA256: hash}
	l := SourceListing{Source: source, Confirmed: true}
	c.checkRelease(t.Context(), p, &l, "")
	if l.ReleaseState != "current" || l.Release.Version != "Build #42" || canDownloadUpdate(l.Release) {
		t.Fatalf("custom job: %+v", l)
	}
}

func TestJenkinsProtocolLibVariants(t *testing.T) {
	const job = "ci.dmulloy2.net/job/ProtocolLib/"
	source, ok := confirmedProjectSource("https://" + job)
	if !ok || source.Provider != "Jenkins" {
		t.Fatal(source)
	}
	const artifacts = `{"number":779,"timestamp":1796774400000,"result":"SUCCESS","artifacts":[
		{"fileName":"ProtocolLib-Spigot.jar","relativePath":"build/libs/ProtocolLib-Spigot.jar"},
		{"fileName":"ProtocolLib.jar","relativePath":"build/libs/ProtocolLib.jar"}]}`
	for _, tc := range []struct {
		name, filename, installed, metadata string
		current                             bool
	}{
		{"paper", "ProtocolLib.jar", "paper", artifacts, true},
		{"spigot", "ProtocolLib-Spigot.jar", "other", artifacts, true},
		{"different digest", "ProtocolLib.jar", "older", artifacts, false},
		{"ambiguous", "ProtocolLib-custom.jar", "paper", artifacts, false},
		{"duplicate filename", "ProtocolLib.jar", "paper", strings.ReplaceAll(artifacts, "ProtocolLib-Spigot.jar", "ProtocolLib.jar"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fakeCatalog(t, "", map[string]string{
				job + "lastSuccessfulBuild/api/json":                   tc.metadata,
				job + "779/artifact/build/libs/ProtocolLib.jar":        "paper",
				job + "779/artifact/build/libs/ProtocolLib-Spigot.jar": "other",
			})
			c.publicClient.Transport = c.client.Transport
			c.beginScan()
			hash, err := fileSHA256(t.Context(), strings.NewReader(tc.installed))
			if err != nil {
				t.Fatal(err)
			}
			p := Plugin{Key: "protocollib", Name: "ProtocolLib", Filename: tc.filename, Version: "5.5.0-SNAPSHOT", Size: 5, SHA256: hash, Choice: &source}
			p.Sources = sourceListings(p, nil, nil)
			c.checkRelease(t.Context(), p, &p.Sources[0], "26.3")
			l := p.Sources[0]
			updates := availableUpdates([]Plugin{p})
			if tc.current {
				if l.ReleaseState != "current" || l.Match == nil || l.Match.Version != "Build #779" || l.Match.Asset != tc.filename || l.Match.Digest != "SHA-256" || len(updates) != 0 {
					t.Fatalf("expected verified installed build, got %+v, updates: %v", l, updates)
				}
			} else if l.ReleaseState != "build-channel" || l.Match != nil || len(updates) != 1 || updates[0].Status != "review" {
				t.Fatalf("expected unverified build, got %+v, updates: %v", l, updates)
			}
		})
	}
}

func TestPublicSourceBoundaries(t *testing.T) {
	client := newPublicSourceClient()
	for _, raw := range []string{"http://example.org/a.jar", "https://user:pass@example.org/a.jar", "https://example.org:8443/a.jar", "https://127.0.0.1/a.jar", "https://[::ffff:10.1.1.2]/a.jar", "https://169.254.169.254/a.jar", "https://[::1]/a.jar"} {
		u, _ := url.Parse(raw)
		if _, ok := customSource(raw, true); ok || client.CheckRedirect(&http.Request{URL: u}, nil) == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, ip := range []string{"10.1.2.3", "100.64.1.1", "192.168.1.1", "172.16.1.1", "fd00::1", "fe80::1", "::ffff:127.0.0.1"} {
		if publicAddress(netip.MustParseAddr(ip)) {
			t.Errorf("accepted %s", ip)
		}
	}
}
