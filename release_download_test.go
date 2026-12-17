package main

import (
	"strings"
	"testing"
)

func TestRepositoryDownloadChoices(t *testing.T) {
	source := Source{Provider: "GitHub", Project: "owner/example"}
	checksum := strings.Repeat("a", 64)
	const root = "https://github.com/owner/example/releases/download/v2/"
	assets := []repositoryAsset{
		{ID: 1, Name: "example-fabric.jar", BrowserURL: root + "example-fabric.jar"},
		{ID: 2, Name: "example-paper.jar", BrowserURL: root + "example-paper.jar", Digest: "sha256:" + checksum},
		{ID: 3, Name: "example-paper-optional.jar", BrowserURL: root + "example-paper-optional.jar"},
		{ID: 4, Name: "example.jar", BrowserURL: "http://127.0.0.1/example.jar"},
	}
	release := &Release{Provider: "GitHub"}
	setRepositoryDownload(release, source, assets)
	if len(release.Artifacts) != 2 || release.Download != "" {
		t.Fatalf("expected a choice between the Paper JARs: %+v", release)
	}
	release.Artifacts[0].apply(release)
	if !canDownloadUpdate(release) || release.Artifact != "example-paper.jar" || release.SHA256 != checksum ||
		release.githubAsset != githubAPI+"/repos/owner/example/releases/assets/2" || len(release.Artifacts) != 0 {
		t.Fatalf("selected artifact lost release download metadata: %+v", release)
	}
}

func TestSpigotDirectDownloadRequiresFreeMirroredJar(t *testing.T) {
	for _, test := range []struct {
		name, resource string
		download       bool
	}{
		{"free", `{"id":25,"version":{"id":10},"file":{"type":".jar"}}`, true},
		{"premium", `{"id":25,"premium":true,"version":{"id":10},"file":{"type":".jar"}}`, false},
		{"external", `{"id":25,"external":true,"version":{"id":10},"file":{"type":".jar"}}`, false},
		{"metadata mismatch", `{"id":25,"version":{"id":9},"file":{"type":".jar"}}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			catalog := fakeCatalog(t, "", map[string]string{
				"api.spiget.org/v2/resources/25/versions/latest": `{"id":10,"name":"2.0","releaseDate":1760000000}`,
				"api.spiget.org/v2/resources/25":                 test.resource,
			})
			source := Source{Provider: "SpigotMC", Project: "25", URL: "https://www.spigotmc.org/resources/25"}
			listing := SourceListing{Source: source}
			catalog.checkRelease(t.Context(), Plugin{}, &listing, "26.3")
			if listing.Release == nil || canDownloadUpdate(listing.Release) != test.download {
				t.Fatalf("unexpected artifact: %+v", listing.Release)
			}
			if listing.Release.Premium != (test.name == "premium") {
				t.Fatalf("wrong premium status: %+v", listing.Release)
			}
			if listing.Release.Premium && (listing.Release.URL != source.URL || listing.Release.NotesURL != source.URL+"/updates" || listing.Release.Download != "") {
				t.Fatalf("premium release must link to the resource without a direct download: %+v", listing.Release)
			}
		})
	}
}
