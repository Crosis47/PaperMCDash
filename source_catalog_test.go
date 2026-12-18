package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestJenkinsSnapshotTracking(t *testing.T) {
	ctx := t.Context()
	db, err := openStore(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const job = "ci.lucko.me/job/extracontexts/"
	legacy := Source{Provider: "Publisher website", Project: "ci.lucko.me", URL: "https://" + job + "21/artifact/target/"}
	if err := saveChoice(ctx, db, "server", "extracontexts", &legacy); err != nil {
		t.Fatal(err)
	}
	choices, err := sourceChoices(ctx, db, "server")
	source := choices["extracontexts"]
	if err != nil || source.Provider != "Jenkins" || source.URL != "https://"+job {
		t.Fatalf("saved choice: %+v, %v", source, err)
	}
	hash, err := fileSHA256(ctx, strings.NewReader("old"))
	if err != nil {
		t.Fatal(err)
	}
	p := Plugin{Key: "extracontexts", Name: "ExtraContexts", Main: "me.lucko.extracontexts.ExtraContextsPlugin", Filename: "ExtraContexts.jar", Version: "2.0-SNAPSHOT", Size: 3, SHA256: hash}
	p.Suggestions = suggestedSources(p)
	p.Sources = sourceListings(p, nil, nil)
	if len(p.Sources) != 1 || p.Sources[0].URL != source.URL {
		t.Fatalf("suggestions: %+v", p.Sources)
	}
	fixtures := map[string]string{}
	c := fakeCatalog(t, "", fixtures)
	c.beginScan()
	c.checkRelease(ctx, p, &p.Sources[0], "")
	if p.Sources[0].ReleaseState != "listing-only" {
		t.Fatal("unconfirmed job was checked")
	}
	p.Choice = &source
	const api = job + "lastSuccessfulBuild/api/json"
	const artifact = "/artifact/target/ExtraContexts.jar"
	fixtures[api] = `{"number":21,"result":"SUCCESS","timestamp":1710534139831,"artifacts":[{"fileName":"ExtraContexts.jar","relativePath":"target/ExtraContexts.jar"}]}`
	fixtures[job+"21"+artifact] = "old"
	check := func() SourceListing {
		p.Sources = sourceListings(p, nil, nil)
		c.checkRelease(ctx, p, &p.Sources[0], "")
		return p.Sources[0]
	}
	if l := check(); l.ReleaseState != "current" || l.Match == nil || l.Match.Version != "Build #21" || len(availableUpdates([]Plugin{p})) != 0 {
		t.Fatalf("matching JAR: %+v", l)
	}
	delete(fixtures, job+"21"+artifact)
	if check().ReleaseState != "current" {
		t.Fatal("cached build was lost")
	}
	clear(c.responses)
	fixtures[api] = strings.Replace(fixtures[api], "21,", "22,", 1)
	fixtures[job+"22"+artifact] = "new"
	check()
	if updates := availableUpdates([]Plugin{p}); len(updates) != 1 || updates[0].Status != "review" || updates[0].Release.Version != "Build #22" {
		t.Fatalf("changed snapshot: %+v", updates)
	}
}

func TestSupportedSourceLinks(t *testing.T) {
	for _, test := range []struct{ input, provider, project string }{
		{"https://www.spigotmc.org/resources/luckperms.28140/updates", "SpigotMC", "28140"},
		{"https://spigotmc.org/resources/28140/", "SpigotMC", "28140"},
		{"http://dev.bukkit.org/server-mods/WorldEdit", "BukkitDev", "worldedit"},
		{"https://dev.curseforge.com/projects/worldedit/files/1122", "BukkitDev", "worldedit"},
		{"https://curseforge.com/minecraft/bukkit-plugins/worldedit/files/1122", "CurseForge", "bukkit-plugins/worldedit"},
		{"https://www.curseforge.com/minecraft/mc-mods/example", "CurseForge", "mc-mods/example"},
		{"https://gitlab.com/group/subgroup/project.git", "GitLab", "group/subgroup/project"},
		{"https://gitlab.com/group/subgroup/project/-/releases/v1", "GitLab", "group/subgroup/project"},
		{"https://codeberg.org/user/project/releases/tag/1", "Codeberg", "user/project"},
		{"https://geysermc.org/download/?project=floodgate", "GeyserMC", "floodgate"},
		{"https://download.geysermc.org/v2/projects/geyser/versions/latest", "GeyserMC", "geyser"},
		{"https://polymart.org/resource/item-bridge.4/updates", "Voxel", "4"},
		{"https://voxel.shop/product/4/item-bridge", "Voxel", "4"},
		{"https://resources.guizhanss.com/plugin/GuizhanLibPlugin", "Guizhan Resources", "GuizhanLibPlugin"},
		{"https://blob.build/dl/Slimefun4/Dev/latest", "Blob Builds", "Slimefun4/Dev"},
		{"https://luckperms.net", "LuckPerms", "luckperms"},
		{"https://ci.ender.zone/job/EssentialsX/lastSuccessfulBuild/", "Jenkins", "job/EssentialsX"},
		{"https://repo1.maven.org/maven2/net/dmulloy2/ProtocolLib/maven-metadata.xml", "Maven", "net.dmulloy2:ProtocolLib"},
		{"https://www.builtbybit.com/resources/example.12/", "BuiltByBit", "example.12"},
	} {
		source, ok := projectSource(test.input)
		if !ok || source.Provider != test.provider || source.Project != test.project || !strings.HasPrefix(source.URL, "https://") {
			t.Errorf("projectSource(%q) = %+v, %v", test.input, source, ok)
		}
		if again, ok := projectSource(source.URL); !ok || again != source {
			t.Errorf("canonical URL fails round trip: %+v", source)
		}
	}
	for _, input := range []string{
		"https://spigotmc.org/resources/latest", "https://dev.bukkit.org/projects", "https://gitlab.com/group/a/../project",
		"https://gitlab.com.example.org/group/project", "https://codeberg.org@internal.example/user/repo", "https://codeberg.org:444/user/repo",
		"https://www.curseforge.com/minecraft/modpacks/example", "https://geysermc.org", "https://geysermc.org/download/?project=../other",
	} {
		if _, ok := projectSource(input); ok {
			t.Errorf("accepted unsupported project URL %q", input)
		}
	}
}

func TestExtendedSourcesDiscoverAndCompare(t *testing.T) {
	sum := strings.Repeat("f", 128)
	catalog := fakeCatalog(t, "", map[string]string{
		"api.modrinth.com/v2/search":                                 `{"hits":[]}`,
		"hangar.papermc.io/api/v1/projects":                          `{"result":[]}`,
		"api.spiget.org/v2/search/resources/Example":                 `[]`,
		"api.curseforge.com/servermods/projects":                     `[]`,
		"api.voxel.shop/v1/search":                                   `{"response":{"success":true,"result":[{"id":4,"title":"Example","supportedServerSoftware":"Spigot, Paper"},{"id":5,"title":"Example","supportedServerSoftware":"Velocity"}]}}`,
		"api.voxel.shop/v1/getResourceUpdates":                       `{"response":{"success":true,"updates":[{"id":29,"version":"4.0-beta","time":1700100001,"beta":true},{"id":28,"version":"3.2","time":1700100000}]}}`,
		"resources.guizhanss.com/api/v1/projects":                    `{"data":[{"name":"Example","slug":"example","type":"plugin","platforms":["paper"]}]}`,
		"resources.guizhanss.com/api/v1/projects/example/versions":   `{"data":[{"id":"n","version":"3.0","created_at":"2025-01-03T00:00:00Z","platforms":["paper"],"minecraft_versions":["26.3"],"channel":{"slug":"release"}},{"id":"i","version":"2.0","created_at":"2025-01-02T00:00:00Z","platforms":["paper"],"minecraft_versions":["26.3"],"channel":{"slug":"release"}}]}`,
		"resources.guizhanss.com/api/v1/projects/example/versions/n": `{"data":{"files":[{"id":"primary","name":"example.jar","size":1,"is_primary":true}]}}`,
		"resources.guizhanss.com/api/v1/projects/example/versions/i": `{"data":{"files":[{"id":"original","name":"example.jar","checksum":{"sha512":"` + sum + `"}}]}}`,
	})
	plugins := []Plugin{{Key: "example", Name: "Example", SHA512: sum}}
	if failed := catalog.check(t.Context(), plugins, "26.3"); len(failed) != 0 {
		t.Fatal(failed)
	}
	plugin := plugins[0]
	if len(plugin.Sources) != 2 || plugin.Match == nil || plugin.Match.Digest != "SHA-512" || plugin.ReleaseState != "newer-release" {
		t.Fatalf("unexpected source checks: %+v", plugin)
	}
	if row := plugin.Sources[0]; !row.Tracked || row.Release.Version != "3.0" || !strings.HasSuffix(row.Release.Download, "/download/primary") {
		t.Fatalf("unexpected Guizhan result: %+v", row)
	}
	if row := plugin.Sources[1]; row.Provider != "Voxel" || row.Release.Version != "3.2" || row.Release.Download != "" {
		t.Fatalf("unexpected Voxel result: %+v", row)
	}
}

func TestConfirmedBuildAndPublisherSources(t *testing.T) {
	catalog := fakeCatalog(t, "", map[string]string{
		"blob.build/api/builds/Slimefun4/Dev/latest":                               `{"success":true,"data":{"projectName":"Slimefun4","releaseChannel":"Dev","buildId":1160}}`,
		"metadata.luckperms.net/data/version":                                      `{"version":"5.5.93","versionTimestamp":1700000000000}`,
		"metadata.luckperms.net/data/downloads":                                    `{"downloads":{"bukkit":"https://download.luckperms.net/1680/bukkit/loader/LuckPerms-Bukkit-5.5.93.jar"}}`,
		"ci.ender.zone/job/EssentialsX/lastSuccessfulBuild/api/json":               `{"number":5,"result":"SUCCESS","timestamp":1700000000000,"artifacts":[{"fileName":"EssentialsX-1.0.jar","relativePath":"jars/EssentialsX-1.0.jar"},{"fileName":"EssentialsXSpawn-1.0.jar","relativePath":"jars/EssentialsXSpawn-1.0.jar"}]}`,
		"repo.maven.apache.org/maven2/net/dmulloy2/ProtocolLib/maven-metadata.xml": `<metadata><groupId>net.dmulloy2</groupId><artifactId>ProtocolLib</artifactId><versioning><release>5.4.0</release></versioning></metadata>`,
		"api.spiget.org/v2/resources/42/versions/latest":                           `{}`,
		"api.spigotmc.org/legacy/update.php":                                       "5.12.2\n",
	})
	catalog.beginScan()
	for _, test := range []struct {
		url, version, status, downloadSuffix string
	}{
		{"https://blob.build/project/Slimefun4/Dev", "Dev #1160", "build-channel", "/Dev/1160"},
		{"https://luckperms.net", "5.5.93", "compatibility-unknown", "LuckPerms-Bukkit-5.5.93.jar"},
		{"https://ci.ender.zone/job/EssentialsX/", "Build #5", "build-channel", "/5/artifact/jars/EssentialsX-1.0.jar"},
		{"https://repo.maven.apache.org/maven2/net/dmulloy2/ProtocolLib/", "5.4.0", "compatibility-unknown", ""},
		{"https://spigotmc.org/resources/42", "5.12.2", "compatibility-unknown", ""},
		{"https://example.org/plugin/releases", "", "listing-only", ""},
	} {
		source, ok := confirmedProjectSource(test.url)
		if !ok {
			t.Fatal(test.url)
		}
		listing := SourceListing{Source: source, Confirmed: true}
		catalog.checkRelease(t.Context(), Plugin{Name: "Essentials", Filename: "EssentialsX-0.9.jar"}, &listing, "26.3")
		if listing.ReleaseState != test.status {
			t.Errorf("%s got state %s, want %s", test.url, listing.ReleaseState, test.status)
		}
		if test.version != "" && (listing.Release == nil || listing.Release.Version != test.version ||
			!strings.HasSuffix(listing.Release.Download, test.downloadSuffix)) {
			t.Errorf("%s got release %+v", test.url, listing.Release)
		}
	}
}

func TestCatalogSearchKeepsNameMatchesAsSuggestions(t *testing.T) {
	catalog := fakeCatalog(t, "test-key", map[string]string{
		"api.github.com/search/repositories":                          `{"items":[{"full_name":"Publisher/Example"}]}`,
		"api.github.com/repos/Publisher/Example/releases":             `[]`,
		"api.modrinth.com/v2/search":                                  `{"hits":[]}`,
		"hangar.papermc.io/api/v1/projects":                           `{"result":[]}`,
		"api.spiget.org/v2/search/resources/Example":                  `[{"id":24,"name":"Example Addon"},{"id":25,"name":"Example"}]`,
		"api.spiget.org/v2/resources/25/versions/latest":              `{"name":"2.0","releaseDate":1700000000}`,
		"api.curseforge.com/servermods/projects":                      `[{"id":1,"slug":"example","name":"Example for Bukkit"},{"id":2,"slug":"example-add-on","name":"Example add-on"}]`,
		"api.curseforge.com/servermods/files":                         `[]`,
		"api.curseforge.com/v1/mods/search":                           `{"data":[{"id":1,"slug":"example","links":{"websiteUrl":"https://www.curseforge.com/minecraft/bukkit-plugins/example"}},{"id":2,"slug":"example","links":{"websiteUrl":"https://www.curseforge.com/minecraft/mc-mods/example"}}]}`,
		"api.curseforge.com/v1/mods/1/files":                          `{"data":[]}`,
		"gitlab.com/api/v4/projects":                                  `[{"web_url":"https://gitlab.com/publisher/group/example"},{"web_url":"https://gitlab.com/publisher/example-addon"},{"web_url":"https://gitlab.com/unrelated/example"}]`,
		"gitlab.com/api/v4/projects/publisher/group/example/releases": `[]`,
		"codeberg.org/api/v1/repos/publisher/example":                 `{"html_url":"https://codeberg.org/publisher/example"}`,
		"codeberg.org/api/v1/repos/publisher/example/releases":        `[]`,
	})
	plugins := []Plugin{{Key: "example", Name: "Example", Authors: []string{"Publisher"}}}
	if failed := catalog.check(context.Background(), plugins, "1.21.11"); len(failed) != 0 {
		t.Fatalf("failed providers: %v", failed)
	}
	plugin := plugins[0]
	if plugin.Choice != nil || plugin.Match != nil || plugin.Release != nil || len(plugin.Suggestions) != 6 || len(plugin.Sources) != 6 {
		t.Fatalf("unexpected source evidence: %+v", plugin)
	}
	for _, provider := range []string{"SpigotMC", "BukkitDev", "CurseForge", "GitLab", "Codeberg", "GitHub"} {
		if !slices.ContainsFunc(plugin.Suggestions, func(source Source) bool { return source.Provider == provider && source.Evidence != "" }) {
			t.Errorf("missing %s evidence", provider)
		}
	}
}

func TestCatalogReleasePreviewsAndGeyserArtifactVerification(t *testing.T) {
	checksum := strings.Repeat("b", 64)
	build := `{"project_id":"floodgate","version":"2.2.5","build":141,"time":"2025-01-02T00:00:00Z","downloads":{"spigot":{"name":"floodgate-spigot.jar","sha256":"` + checksum + `"}}}`
	fixtures := map[string]string{
		"api.modrinth.com/v2/projects":                                              `[]`,
		"api.modrinth.com/v2/project/mirror/version":                                `[]`,
		"hangar.papermc.io/api/v1/projects":                                         `{"result":[]}`,
		"api.spiget.org/v2/search/resources/floodgate":                              `[]`,
		"download.geysermc.org/v2/projects/floodgate/versions/2.2.5/builds/141":     build,
		"download.geysermc.org/v2/projects/floodgate/versions/latest/builds/latest": build,
		"api.spiget.org/v2/resources/25/versions/latest":                            `{"name":"2.0","releaseDate":1700000000}`,
		"api.curseforge.com/servermods/projects":                                    `[{"id":1,"slug":"example"}]`,
		"api.curseforge.com/servermods/files":                                       `[{"name":"1.0","fileName":"example.jar","releaseType":"release","dateReleased":"/Date(1700000000000)/"},{"name":"2.0 beta","fileName":"example.jar","releaseType":"beta","dateReleased":"/Date(1800000000000)/"}]`,
		"gitlab.com/api/v4/projects/publisher/group/example/releases":               `[{"tag_name":"v3.0","released_at":"2025-01-03T00:00:00Z","assets":{"links":[{"name":"source.zip"}]}},{"tag_name":"v2.0","released_at":"2025-01-01T00:00:00Z","assets":{"links":[{"name":"Paper build","direct_asset_url":"https://gitlab.com/files/plugin.jar"}]}}]`,
		"codeberg.org/api/v1/repos/publisher/example/releases":                      `[{"tag_name":"v2.0-rc1","published_at":"2025-01-02T00:00:00Z","prerelease":true,"assets":[{"name":"plugin.jar"}]},{"tag_name":"v1.0","published_at":"2025-01-01T00:00:00Z","assets":[{"name":"plugin.jar"}]}]`,
	}
	catalog := fakeCatalog(t, "", fixtures)
	urls := []string{
		"https://spigotmc.org/resources/25", "https://dev.bukkit.org/projects/example", "https://www.curseforge.com/minecraft/bukkit-plugins/example",
		"https://gitlab.com/publisher/group/example", "https://codeberg.org/publisher/example", "https://www.curseforge.com/minecraft/mc-mods/example",
	}
	floodgate := Plugin{Key: "floodgate", Name: "floodgate", Main: "org.geysermc.floodgate.SpigotPlugin", Version: "2.2.5-SNAPSHOT (b141-81b65cc)", SHA256: checksum}
	plugins := []Plugin{floodgate}
	plugins[0].Match = &Match{Source: modrinthSource("mirror"), Version: "2.2.5-b141"}
	plugins[0].ReleaseState = "no-release"
	for _, link := range urls {
		source, ok := projectSource(link)
		if !ok {
			t.Fatal(link)
		}
		plugins = append(plugins, Plugin{Key: link, Choice: &source})
	}
	if failed := catalog.check(context.Background(), plugins, ""); len(failed) != 0 {
		t.Fatalf("failed providers: %v", failed)
	}
	if verified := plugins[0]; verified.Match == nil || verified.Match.Source.Provider != "GeyserMC" || verified.Match.Digest != "SHA-256" || verified.Match.Version != "2.2.5 build 141" || verified.ReleaseState != "current" {
		t.Fatalf("published Floodgate artifact was not confirmed: %+v", verified)
	}
	if sources := plugins[0].Sources; len(sources) != 2 || !sources[0].Tracked || sources[1].Provider != "Modrinth" || sources[1].Match == nil {
		t.Fatalf("independent source match was lost: %+v", sources)
	}
	for i, want := range []string{"2.0", "1.0", "1.0", "v2.0", "v1.0"} {
		plugin := plugins[i+1]
		if plugin.Release == nil || plugin.Release.Version != want || plugin.Release.Provider != plugin.Choice.Provider || plugin.ReleaseState != "compatibility-unknown" {
			t.Errorf("unexpected release for %s: %+v / %s", plugin.Choice.Provider, plugin.Release, plugin.ReleaseState)
		}
	}
	if state := plugins[len(plugins)-1].ReleaseState; state != "api-key-required" {
		t.Errorf("CurseForge Mods listing should advertise its API requirement: %s", state)
	}
	floodgate.SHA256 = strings.Repeat("a", 64)
	catalog.beginScan()
	catalog.identifyGeyser(context.Background(), &floodgate)
	if floodgate.Match != nil {
		t.Fatal("modified JAR passed the provider checksum check")
	}
}

func TestCatalogShowsDifferentVersionsAlongsideTrackedSource(t *testing.T) {
	sha256 := strings.Repeat("a", 64)
	sha512 := strings.Repeat("b", 128)
	catalog := fakeCatalog(t, "", map[string]string{
		"api.modrinth.com/v2/projects":                       `[{"id":"projectABC","slug":"example","source_url":"https://github.com/publisher/example","issues_url":"https://github.com/publisher/example/issues"}]`,
		"api.modrinth.com/v2/project/projectABC/version":     `[{"id":"installed","project_id":"projectABC","version_number":"1.0","date_published":"2025-01-01T00:00:00Z","version_type":"release","status":"listed","loaders":["paper"],"game_versions":["26.3"],"files":[{"filename":"example.jar","hashes":{"sha512":"` + sha512 + `"}}]}]`,
		"api.spiget.org/v2/search/resources/Example":         `[{"id":25,"name":"Example"}]`,
		"api.spiget.org/v2/resources/25/versions/latest":     `{"name":"4.0","releaseDate":1700000000}`,
		"api.curseforge.com/servermods/projects":             `[]`,
		"hangar.papermc.io/api/v1/projects":                  `{"result":[{"name":"Example","namespace":{"owner":"publisher","slug":"Example"}}]}`,
		"hangar.papermc.io/api/v1/projects/Example":          `{"namespace":{"owner":"publisher","slug":"Example"}}`,
		"hangar.papermc.io/api/v1/projects/Example/versions": `{"result":[{"name":"2.0","createdAt":"2025-01-03T00:00:00Z","channel":{"name":"Release"},"platformDependencies":{"PAPER":["26.3"]},"downloads":{"PAPER":{"fileInfo":{"name":"example.jar"}}}},{"name":"1.0","createdAt":"2025-01-01T00:00:00Z","channel":{"name":"Release"},"platformDependencies":{"PAPER":["26.3"]},"downloads":{"PAPER":{"fileInfo":{"name":"example.jar","sha256Hash":"` + sha256 + `"}}}}]}`,
		"api.github.com/repos/publisher/example/releases":    `[{"tag_name":"v3.0","published_at":"2025-01-02T00:00:00Z","assets":[{"name":"example.jar"}]}]`,
	})
	plugin := Plugin{Key: "example", Name: "Example", SHA256: sha256, SHA512: sha512,
		Match:       &Match{Source: modrinthSource("projectABC"), ID: "installed", Version: "1.0", SHA512: sha512},
		Suggestions: []Source{modrinthSource("example")},
	}
	plugins := []Plugin{plugin}
	if failed := catalog.check(context.Background(), plugins, "26.3"); len(failed) != 0 {
		t.Fatalf("failed providers: %v", failed)
	}
	result := plugins[0]
	if len(result.Sources) != 4 || result.Release == nil || result.Release.Version != "1.0" || result.ReleaseState != "current" {
		t.Fatalf("expected four distinct sources and original tracked release: %+v", result)
	}
	want := map[string]string{"Modrinth": "1.0", "Hangar": "2.0", "GitHub": "v3.0", "SpigotMC": "4.0"}
	for _, source := range result.Sources {
		if source.Release == nil || source.Release.Version != want[source.Provider] || source.Tracked != (source.Provider == "Modrinth") {
			t.Errorf("unexpected source listing: %+v", source)
		}
		if source.Provider == "Hangar" && (source.Match == nil || source.ReleaseState != "newer-release") {
			t.Errorf("Hangar checksum or release comparison not preserved: %+v", source)
		}
	}
}

func TestCurseForgeSelectsConfirmedProjectAndTargetVersion(t *testing.T) {
	source, _ := projectSource("https://www.curseforge.com/minecraft/bukkit-plugins/example")
	catalog := fakeCatalog(t, "test-key", map[string]string{
		"api.curseforge.com/v1/mods/search":  `{"data":[{"id":2,"links":{"websiteUrl":"https://www.curseforge.com/minecraft/mc-mods/example"}},{"id":9,"links":{"websiteUrl":"https://www.curseforge.com/minecraft/bukkit-plugins/example"}}]}`,
		"api.curseforge.com/v1/mods/9/files": `{"data":[{"id":10,"displayName":"1.1","fileName":"example.jar","fileDate":"2025-01-01T00:00:00Z","releaseType":1,"isAvailable":true,"gameVersions":["1.21.11"]},{"id":11,"displayName":"2.0","fileName":"example.jar","fileDate":"2025-01-03T00:00:00Z","releaseType":1,"isAvailable":true,"gameVersions":["26.3"]}]}`,
	})
	plugins := []Plugin{{Key: "a", Choice: &source}}
	if err := catalog.check(context.Background(), plugins, "1.21.11"); len(err) != 0 || plugins[0].Release == nil || plugins[0].Release.Version != "1.1" || plugins[0].ReleaseState != "comparison-unknown" {
		t.Fatalf("unexpected result: %+v (%v)", plugins[0], err)
	}
}

func TestCatalogKeepsCheckingAfterOneTransientError(t *testing.T) {
	catalog := newSourceCatalog()
	catalog.beginScan()
	catalog.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "slow") {
			return nil, errors.New("temporary provider failure")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":28140}`))}, nil
	})
	var result struct {
		ID int64 `json:"id"`
	}
	if err := catalog.get(context.Background(), "SpigotMC", spigetAPI, "/slow", &result); err == nil {
		t.Fatal("expected a transient error")
	}
	if err := catalog.get(context.Background(), "SpigotMC", spigetAPI, "/resources/28140", &result); err != nil || result.ID != 28140 {
		t.Fatalf("later request was skipped after one transient failure: %+v (%v)", result, err)
	}
}

func TestModrinthShowsOnlyPrereleaseWithoutPromotingIt(t *testing.T) {
	source := modrinthSource("geyserFixture")
	choice := source
	catalog := fakeCatalog(t, "", map[string]string{
		"api.modrinth.com/v2/projects":                      `[]`,
		"api.modrinth.com/v2/project/geyserFixture/version": `[{"id":"latestBeta","project_id":"geyserFixture","version_number":"2.12.1-b1317","date_published":"2026-11-30T00:00:00Z","version_type":"beta","status":"listed","loaders":["paper","spigot"],"game_versions":["26.3"],"files":[{"filename":"Geyser-Spigot.jar"}]}]`,
	})
	plugins := []Plugin{{Key: "geyserFixture", Choice: &choice}}
	catalog.check(context.Background(), plugins, "26.3")
	plugin := plugins[0]
	if plugin.Release != nil || plugin.ReleaseState != "prerelease-only" || len(plugin.Sources) != 1 ||
		plugin.Sources[0].Release == nil || plugin.Sources[0].Release.Version != "2.12.1-b1317" {
		t.Fatalf("prerelease was hidden from details or promoted as an update: %+v", plugin)
	}
}

func TestCatalogShowsNewestReleaseAlongsideCompatibleRelease(t *testing.T) {
	catalog := fakeCatalog(t, "test-key", map[string]string{
		"api.modrinth.com/v2/project/example/version": `[
			{"id":"new","project_id":"example","version_number":"3.0","date_published":"2025-01-03T00:00:00Z","version_type":"release","status":"listed","loaders":["paper"],"game_versions":[],"files":[{"filename":"example.jar"}]},
			{"id":"old","project_id":"example","version_number":"2.0","date_published":"2025-01-02T00:00:00Z","version_type":"release","status":"listed","loaders":["paper"],"game_versions":["26.3"],"files":[{"filename":"example.jar"}]}]`,
		"hangar.papermc.io/api/v1/projects/Example": `{"namespace":{"owner":"publisher","slug":"Example"}}`,
		"hangar.papermc.io/api/v1/projects/Example/versions": `{"result":[
			{"name":"3.0","createdAt":"2025-01-03T00:00:00Z","channel":{"name":"Release"},"platformDependencies":{"PAPER":["26.4"]},"downloads":{"PAPER":{"fileInfo":{"name":"example.jar"}}}},
			{"name":"2.0","createdAt":"2025-01-02T00:00:00Z","channel":{"name":"Release"},"platformDependencies":{"PAPER":["26.3"]},"downloads":{"PAPER":{"fileInfo":{"name":"example.jar"}}}}]}`,
		"api.curseforge.com/v1/mods/search": `{"data":[{"id":9,"links":{"websiteUrl":"https://www.curseforge.com/minecraft/bukkit-plugins/example"}}]}`,
		"api.curseforge.com/v1/mods/9/files": `{"data":[
			{"id":11,"displayName":"3.0","fileName":"example.jar","fileDate":"2025-01-03T00:00:00Z","releaseType":1,"isAvailable":true},
			{"id":10,"displayName":"2.0","fileName":"example.jar","fileDate":"2025-01-02T00:00:00Z","releaseType":1,"isAvailable":true,"gameVersions":["26.3"]}]}`,
		"resources.guizhanss.com/api/v1/projects/example/versions": `{"data":[
			{"id":"new","version":"3.0","created_at":"2025-01-03T00:00:00Z","platforms":["paper"],"channel":{"slug":"release"}},
			{"id":"old","version":"2.0","created_at":"2025-01-02T00:00:00Z","platforms":["paper"],"minecraft_versions":["26.3"],"channel":{"slug":"release"}}]}`,
		"resources.guizhanss.com/api/v1/projects/example/versions/new": `{"data":{"files":[{"id":"newJar","name":"example.jar"}]}}`,
		"resources.guizhanss.com/api/v1/projects/example/versions/old": `{"data":{"files":[{"id":"oldJar","name":"example.jar"}]}}`,
	})
	catalog.beginScan()
	for _, test := range []struct {
		url, compatibility, notes string
	}{
		{"https://modrinth.com/plugin/example", "unknown", "/version/old"},
		{"https://hangar.papermc.io/publisher/Example", "not-listed", "/versions/2.0"},
		{"https://curseforge.com/minecraft/bukkit-plugins/example", "unknown", ""},
		{"https://resources.guizhanss.com/plugin/example", "unknown", ""},
	} {
		source, ok := projectSource(test.url)
		if !ok {
			t.Fatal(test.url)
		}
		t.Run(source.Provider, func(t *testing.T) {
			listing := SourceListing{Source: source}
			catalog.checkRelease(t.Context(), Plugin{}, &listing, "26.3")
			if listing.Release == nil || listing.Release.Version != "2.0" || listing.Release.Compatibility != "compatible" {
				t.Fatalf("latest compatible release missing: %+v", listing.Release)
			}
			notesURL := listing.Release.NotesURL
			if test.notes == "" && notesURL != "" || test.notes != "" && (notesURL != listing.Release.URL || !strings.HasSuffix(notesURL, test.notes)) {
				t.Fatalf("unexpected release notes link: %q", notesURL)
			}
			if listing.LatestRelease == nil || listing.LatestRelease.Version != "3.0" || listing.LatestRelease.Compatibility != test.compatibility {
				t.Fatalf("newest release missing or mislabeled: %+v", listing.LatestRelease)
			}
			listing = SourceListing{Source: source}
			catalog.checkRelease(t.Context(), Plugin{}, &listing, "99.99")
			if listing.Release == nil || listing.Release.Version != "3.0" || listing.Release.Compatibility != test.compatibility || listing.ReleaseState == "newer-release" {
				t.Fatalf("newest release should still be shown for an unsupported target: %+v, %s", listing.Release, listing.ReleaseState)
			}
		})
	}
}

func TestGitHubFollowsRenamedRepositoryReleaseEndpoint(t *testing.T) {
	for _, test := range []struct {
		name, location string
		allowed        bool
	}{
		{"repository ID", "https://api.github.com/repositories/123/releases?per_page=20", true},
		{"other host", "https://example.com/repositories/123/releases?per_page=20", false},
		{"other endpoint", "https://api.github.com/repositories/123/issues?per_page=20", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			catalog := newSourceCatalog()
			catalog.beginScan()
			requests := 0
			catalog.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				if requests == 1 {
					return &http.Response{StatusCode: 301, Header: http.Header{"Location": {test.location}}, Body: http.NoBody}, nil
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`[{"tag_name":"v2.0","published_at":"2025-01-01T00:00:00Z","assets":[{"name":"plugin.jar"}]}]`))}, nil
			})
			source, _ := projectSource("https://github.com/old/plugin")
			release, _, err := catalog.githubRelease(context.Background(), source, "")
			if test.allowed && (err != nil || release == nil || release.Version != "v2.0" || release.NotesURL != "https://github.com/old/plugin/releases/tag/v2.0" || requests != 2) {
				t.Fatalf("renamed repository release not found: %+v, %v, %d requests", release, err, requests)
			}
			if !test.allowed && (!errors.Is(err, providerStatus(301)) || requests != 1) {
				t.Fatalf("unsafe redirect outcome: %v, %d requests", err, requests)
			}
		})
	}
}

func TestGeyserLatestFollowsOnlyItsOwnBuildRedirect(t *testing.T) {
	for _, test := range []struct {
		name     string
		location string
		allowed  bool
	}{
		{"published build", "/v2/projects/floodgate/versions/2.2.5/builds/141", true},
		{"different provider", "https://example.com/v2/projects/floodgate/versions/2.2.5/builds/141", false},
		{"different project", "/v2/projects/geyser/versions/2.2.5/builds/141", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			catalog := newSourceCatalog()
			catalog.beginScan()
			requests := 0
			catalog.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				if strings.HasSuffix(r.URL.Path, "/builds/latest") {
					return &http.Response{StatusCode: 302, Header: http.Header{"Location": {test.location}}, Body: http.NoBody}, nil
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"project_id":"floodgate","version":"2.2.5","build":141}`))}, nil
			})
			build, err := catalog.geyserBuild(context.Background(), "floodgate", "latest", "latest")
			if test.allowed && (err != nil || build.Number != 141 || requests != 2) {
				t.Fatalf("did not follow official build redirect: %+v, %v, %d requests", build, err, requests)
			}
			if !test.allowed && (!errors.Is(err, providerStatus(302)) || requests != 1) {
				t.Fatalf("unsafe redirect outcome: %v, %d requests", err, requests)
			}
		})
	}
}

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fakeCatalog(t *testing.T, key string, fixtures map[string]string) *sourceCatalog {
	t.Helper()
	catalog := newSourceCatalog()
	catalog.configureCredentials(credentialValues{"curseforge": key})
	catalog.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/v1/mods/") && r.URL.Host == "api.curseforge.com" {
			if r.Header.Get("x-api-key") != key || key == "" {
				t.Errorf("expected a key on the official CurseForge API request")
			}
		} else if r.Header.Get("x-api-key") != "" {
			t.Errorf("provider key sent to %s", r.URL.Host)
		}
		if strings.HasPrefix(r.URL.Path, "/api/v4/projects/publisher/") && !strings.Contains(r.URL.EscapedPath(), "publisher%2Fgroup%2Fexample/releases") {
			t.Errorf("GitLab repository ID was not path escaped: %s", r.URL)
		}
		body, found := fixtures[r.URL.Host+r.URL.Path]
		if !found {
			switch r.URL.Host + r.URL.Path {
			case "api.github.com/search/repositories":
				body, found = `{"items":[]}`, true
			case "api.voxel.shop/v1/search":
				body, found = `{"response":{"success":true,"result":[]}}`, true
			case "resources.guizhanss.com/api/v1/projects":
				body, found = `{"data":[]}`, true
			}
		}
		status := http.StatusOK
		if !found {
			t.Errorf("unexpected provider request: %s", r.URL)
			status, body = http.StatusNotFound, `{}`
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	return catalog
}
