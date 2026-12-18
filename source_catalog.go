package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	spigetAPI     = "https://api.spiget.org/v2"
	bukkitAPI     = "https://api.curseforge.com/servermods"
	curseForgeAPI = "https://api.curseforge.com/v1"
	gitLabAPI     = "https://gitlab.com/api/v4"
	codebergAPI   = "https://codeberg.org/api/v1"
	geyserAPI     = "https://download.geysermc.org/v2"
	hangarAPI     = "https://hangar.papermc.io/api/v1"
	githubAPI     = "https://api.github.com"
)

type sourceCatalog struct {
	client                *http.Client
	publicClient          *http.Client
	directJars            map[string]cacheEntry[directJar]
	credentials           credentialValues
	hangarSession         cacheEntry[string]
	mu                    sync.Mutex
	gitLabSearch          sync.Mutex
	anonymousGitLabSearch bool
	responses             map[string]cacheEntry[json.RawMessage]
	jenkinsHashes         map[string]cacheEntry[string]
	unavailable           map[string]error
	transientFailures     map[string]int
	failed                map[lookupIssue]lookupIssue
}

func newSourceCatalog() *sourceCatalog {
	return &sourceCatalog{
		client:        newProviderClient(),
		publicClient:  newPublicSourceClient(),
		directJars:    make(map[string]cacheEntry[directJar]),
		responses:     make(map[string]cacheEntry[json.RawMessage]),
		jenkinsHashes: make(map[string]cacheEntry[string]),
	}
}

func (c *sourceCatalog) configureCredentials(values credentialValues) {
	if !maps.Equal(c.credentials, values) {
		c.credentials = values
		clear(c.responses)
		c.hangarSession = cacheEntry[string]{}
	}
}

func (c *sourceCatalog) authenticateHangar(ctx context.Context) error {
	key := c.credentials["hangar"]
	if key == "" || time.Now().Before(c.hangarSession.expires) {
		return nil
	}
	var session struct {
		Token     string `json:"token"`
		ExpiresIn int64  `json:"expiresIn"`
	}
	query := url.Values{"apiKey": {key}}
	if err := requestProvider(ctx, c.client, http.MethodPost, hangarAPI+"/authenticate?"+query.Encode(), providerAuthorization{}, nil, &session); err != nil {
		// A transport error can include the API key in its request URL.
		var status providerStatus
		if errors.As(err, &status) {
			return fmt.Errorf("API key exchange: %w", err)
		}
		return errors.New("Hangar API key exchange failed")
	}
	if !validCredential(session.Token) || session.ExpiresIn <= 0 {
		return errors.New("Hangar returned an invalid API session")
	}
	lifetime := time.Duration(min(session.ExpiresIn, (24*time.Hour).Milliseconds())) * time.Millisecond
	c.hangarSession = cacheEntry[string]{session.Token, time.Now().Add(lifetime - min(30*time.Second, lifetime/2))}
	return nil
}

func (c *sourceCatalog) beginScan() {
	c.anonymousGitLabSearch = false
	c.unavailable = make(map[string]error)
	c.transientFailures = make(map[string]int)
	c.failed = make(map[lookupIssue]lookupIssue)
	now := time.Now()
	maps.DeleteFunc(c.directJars, func(_ string, entry cacheEntry[directJar]) bool { return !now.Before(entry.expires) })
	maps.DeleteFunc(c.jenkinsHashes, func(_ string, entry cacheEntry[string]) bool { return !now.Before(entry.expires) })
	for key, cached := range c.responses {
		if !now.Before(cached.expires) {
			delete(c.responses, key)
		}
	}
}

func (c *sourceCatalog) get(ctx context.Context, provider, base, path string, result any) error {
	endpoint := base + path
	requestPath, query, _ := strings.Cut(path, "?")
	bucket := base
	if base == githubAPI && requestPath == "/search/repositories" {
		// GitHub search has a separate, smaller allowance than release checks.
		bucket += requestPath
	}
	search := base == gitLabAPI && requestPath == "/projects" && strings.Contains("&"+query+"&", "&visibility=public&")
	if search {
		// Avoid sending a burst of denied searches before we know which
		// credentials work. Release checks do not share this lock.
		c.gitLabSearch.Lock()
		defer c.gitLabSearch.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	c.mu.Lock()
	cached, known := c.responses[endpoint]
	unavailable := c.unavailable[bucket]
	if base == gitLabAPI && unavailable == nil {
		unavailable = c.unavailable[base+requestPath]
	}
	c.mu.Unlock()
	if known {
		return json.Unmarshal(cached.value, result)
	}
	if unavailable != nil {
		return unavailable
	}
	auth := c.credentials.authorization(base)
	if search && c.anonymousGitLabSearch {
		auth = providerAuthorization{}
	}
	if base == hangarAPI && c.hangarSession.value != "" {
		auth = providerAuthorization{hangarAPI, "Authorization", "HangarAuth " + c.hangarSession.value}
	}
	client := c.client
	if base == geyserAPI && strings.HasSuffix(path, "/builds/latest") {
		redirecting := *client
		redirecting.CheckRedirect = geyserLatestRedirect
		client = &redirecting
	} else if base == githubAPI {
		redirecting := *client
		redirecting.CheckRedirect = githubReleaseRedirect
		client = &redirecting
	}
	var raw json.RawMessage
	var err error
	switch base {
	case spigotVersionAPI:
		var version string
		err = requestProvider(ctx, client, http.MethodGet, endpoint, auth, nil, &version)
		raw, _ = json.Marshal(version)
	case mavenCentralAPI, essentialsMavenAPI:
		var version mavenMetadata
		err = requestProvider(ctx, client, http.MethodGet, endpoint, auth, nil, &version)
		raw, _ = json.Marshal(version)
	default:
		err = requestProvider(ctx, client, http.MethodGet, endpoint, auth, nil, &raw)
	}
	var denied gitLabForbidden
	if search && errors.As(err, &denied) && denied.search && denied.authenticated && !denied.challenge && !denied.html {
		// Only the public discovery endpoint can fall back. Never send a
		// private project path anonymously after a rejected access token.
		c.anonymousGitLabSearch = true
		err = requestProvider(ctx, client, http.MethodGet, endpoint, providerAuthorization{}, nil, &raw)
	}
	repositoryRelease := (base == githubAPI || base == gitLabAPI || base == codebergAPI) && strings.HasSuffix(requestPath, "/releases")
	if !repositoryRelease && errors.Is(err, providerStatus(http.StatusNotFound)) {
		raw, err = json.RawMessage("null"), nil
	}
	if err == nil {
		err = json.Unmarshal(raw, result)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.reportFailure(provider, err)
		switch {
		case errors.As(err, &denied) && !denied.challenge && !denied.html:
			c.unavailable[base+requestPath] = err
		case errors.Is(err, providerStatus(http.StatusForbidden)), errors.Is(err, providerStatus(http.StatusUnauthorized)), errors.Is(err, providerStatus(http.StatusTooManyRequests)):
			c.unavailable[bucket] = err
		case isProviderUnavailable(err):
			c.transientFailures[bucket]++
			if c.transientFailures[bucket] >= 2 {
				c.unavailable[bucket] = err
			}
		}
		return err
	}
	delete(c.transientFailures, bucket)
	c.responses[endpoint] = cacheEntry[json.RawMessage]{value: raw, expires: time.Now().Add(providerCacheTTL)}
	return nil
}

func githubReleaseRedirect(request *http.Request, previous []*http.Request) error {
	target := request.URL
	if len(previous) != 1 || target.Scheme != "https" || target.Host != "api.github.com" || target.User != nil ||
		target.RawQuery != previous[0].URL.RawQuery || !strings.HasSuffix(previous[0].URL.Path, "/releases") {
		return http.ErrUseLastResponse
	}
	path, isRepository := strings.CutPrefix(target.Path, "/repositories/")
	id, isRelease := strings.CutSuffix(path, "/releases")
	number, err := strconv.ParseUint(id, 10, 64)
	if !isRepository || !isRelease || err != nil || number == 0 {
		return http.ErrUseLastResponse
	}
	return nil
}

func (c *sourceCatalog) reportFailure(provider string, err error) {
	issue := describeLookupIssue(provider, err, c.credentials)
	key := issue.withoutRetryTime()
	previous, reported := c.failed[key]
	if !reported {
		log.Printf("%s lookup: %v", provider, err)
	}
	if !reported || issue.RetryAt > previous.RetryAt {
		c.failed[key] = issue
	}
}

func (c *sourceCatalog) check(ctx context.Context, plugins []Plugin, minecraft string) []lookupIssue {
	c.beginScan()
	if len(plugins) > 0 {
		if err := c.authenticateHangar(ctx); err != nil {
			c.unavailable[hangarAPI] = err
			c.reportFailure("Hangar", err)
		}
	}
	parallel := func(work func(int)) {
		var workers sync.WaitGroup
		const concurrency = 8
		for worker := range min(concurrency, len(plugins)) {
			workers.Go(func() {
				for i := worker; i < len(plugins); i += concurrency {
					work(i)
				}
			})
		}
		workers.Wait()
	}
	// Resolve explicit links (including Modrinth source links) before guessing.
	discovered := make([]pluginDiscovery, len(plugins))
	parallel(func(i int) { discovered[i] = c.discoverPlugin(ctx, &plugins[i]) })
	c.discoverGitHub(ctx, plugins)
	parallel(func(i int) { c.checkPlugin(ctx, &plugins[i], discovered[i], minecraft) })
	failed := make([]lookupIssue, 0, len(c.failed))
	for _, issue := range c.failed {
		failed = append(failed, issue)
	}
	return failed
}

func (c *sourceCatalog) discover(ctx context.Context, plugin *Plugin, mirror *Match) {
	name := normalizedName(plugin.Name)
	if len(name) < 2 || len(name) > 80 {
		return
	}
	if (mirror == nil || mirror.Source.Provider != "Modrinth") && !hasSuggestion(*plugin, "Modrinth") {
		c.discoverModrinth(ctx, plugin, name)
	}
	if !hasSuggestion(*plugin, "Hangar") {
		c.discoverHangar(ctx, plugin, name)
	}
	if !hasSuggestion(*plugin, "Voxel") {
		c.discoverVoxel(ctx, plugin, name)
	}
	if !hasSuggestion(*plugin, "Guizhan Resources") {
		c.discoverGuizhan(ctx, plugin, name)
	}
	if !hasSuggestion(*plugin, "SpigotMC") {
		c.discoverSpigot(ctx, plugin, name)
	}
	if !hasSuggestion(*plugin, "BukkitDev", "CurseForge") {
		projects, err := c.bukkitProjects(ctx, name)
		if err == nil {
			for _, project := range projects {
				if project.ID > 0 && sourceSegment.MatchString(project.Slug) && (normalizedName(project.Slug) == name || normalizedName(project.Name) == name) {
					addEvidence(plugin, bukkitSource(project.Slug), "BukkitDev project name or slug matches the plugin name")
				}
			}
		}
	}
	if c.credentials["curseforge"] != "" && !hasSuggestion(*plugin, "CurseForge") {
		projects, err := c.curseProjects(ctx, url.Values{"searchFilter": {strings.TrimSpace(plugin.Name)}})
		if err == nil {
			for _, project := range projects {
				if source, ok := projectSource(project.Links.Website); ok && source.Provider == "CurseForge" &&
					strings.HasPrefix(source.Project, "bukkit-plugins/") && (normalizedName(project.Slug) == name || normalizedName(project.Name) == name) {
					addEvidence(plugin, source, "CurseForge Bukkit project name or slug matches the plugin name")
				}
			}
		}
	}
	if len(plugin.Authors) != 0 {
		c.discoverRepositories(ctx, plugin, name)
	}
}

func (c *sourceCatalog) discoverModrinth(ctx context.Context, plugin *Plugin, name string) {
	query := url.Values{"query": {plugin.Name}, "facets": {`[["categories:paper","categories:spigot","categories:bukkit"]]`}, "limit": {"10"}}
	var results struct {
		Hits []struct {
			ID    string `json:"project_id"`
			Title string `json:"title"`
			Slug  string `json:"slug"`
		} `json:"hits"`
	}
	if c.get(ctx, "Modrinth", modrinthAPI, "/search?"+query.Encode(), &results) != nil {
		return
	}
	for _, hit := range results.Hits {
		if sourceSegment.MatchString(hit.ID) && (normalizedName(hit.Title) == name || normalizedName(hit.Slug) == name) {
			addEvidence(plugin, modrinthSource(hit.ID), "Modrinth project name or slug matches the plugin name")
		}
	}
}

type hangarProject struct {
	Name      string `json:"name"`
	Namespace struct {
		Owner string `json:"owner"`
		Slug  string `json:"slug"`
	} `json:"namespace"`
}

func (c *sourceCatalog) discoverHangar(ctx context.Context, plugin *Plugin, name string) {
	query := url.Values{"query": {plugin.Name}, "limit": {"10"}, "platform": {"PAPER"}}
	var results struct {
		Projects []hangarProject `json:"result"`
	}
	if c.get(ctx, "Hangar", hangarAPI, "/projects?"+query.Encode(), &results) != nil {
		return
	}
	for _, project := range results.Projects {
		owner, slug := project.Namespace.Owner, project.Namespace.Slug
		if sourceSegment.MatchString(owner) && sourceSegment.MatchString(slug) && (normalizedName(project.Name) == name || normalizedName(slug) == name) {
			addEvidence(plugin, newSource("Hangar", owner+"/"+slug, "https://hangar.papermc.io/"), "Hangar project name or slug matches the plugin name")
		}
	}
}

func hasSuggestion(plugin Plugin, providers ...string) bool {
	if source := trackedSource(plugin); source != nil && slices.Contains(providers, source.Provider) {
		return true
	}
	return slices.ContainsFunc(plugin.Suggestions, func(source Source) bool { return slices.Contains(providers, source.Provider) })
}

func addEvidence(plugin *Plugin, source Source, evidence string) {
	source.Evidence = evidence
	plugin.Suggestions = appendSuggestion(plugin.Suggestions, source)
}

func (c *sourceCatalog) discoverRepositories(ctx context.Context, plugin *Plugin, name string) {
	type repository struct {
		GitLab   string `json:"web_url"`
		Codeberg string `json:"html_url"`
	}
	var repositories []repository
	if !hasSuggestion(*plugin, "GitLab") {
		query := url.Values{"search": {plugin.Name}, "visibility": {"public"}, "simple": {"true"}, "per_page": {"15"}}
		_ = c.get(ctx, "GitLab", gitLabAPI, "/projects?"+query.Encode(), &repositories)
	}
	if !hasSuggestion(*plugin, "Codeberg") {
		// Codeberg's public search is sometimes throttled independently of repository lookups.
		repo := strings.TrimSpace(plugin.Name)
		if !sourceSegment.MatchString(repo) {
			repo = name
		}
		for _, owner := range plugin.Authors[:min(3, len(plugin.Authors))] {
			owner = strings.TrimSpace(owner)
			if !sourceSegment.MatchString(owner) || !sourceSegment.MatchString(repo) {
				continue
			}
			var candidate repository
			path := "/repos/" + strings.ToLower(owner) + "/" + strings.ToLower(repo)
			if c.get(ctx, "Codeberg", codebergAPI, path, &candidate) == nil && candidate.Codeberg != "" {
				repositories = append(repositories, candidate)
			}
		}
	}
	for _, repository := range repositories {
		link := repository.GitLab
		if link == "" {
			link = repository.Codeberg
		}
		source, ok := projectSource(link)
		if !ok || (source.Provider != "GitLab" && source.Provider != "Codeberg") {
			continue
		}
		parts := strings.Split(source.Project, "/")
		if normalizedName(parts[len(parts)-1]) == name && slices.ContainsFunc(plugin.Authors, func(author string) bool {
			return slices.ContainsFunc(parts[:len(parts)-1], func(owner string) bool { return normalizedName(owner) == normalizedName(author) })
		}) {
			addEvidence(plugin, source, "Repository name and owner match the plugin name and declared author")
		}
	}
}

type bukkitProject struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

func (c *sourceCatalog) bukkitProjects(ctx context.Context, term string) ([]bukkitProject, error) {
	var projects []bukkitProject
	query := url.Values{"search": {strings.ToLower(term)}}
	err := c.get(ctx, "BukkitDev", bukkitAPI, "/projects?"+query.Encode(), &projects)
	return projects, err
}

type curseProject struct {
	ID    int64  `json:"id"`
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	Links struct {
		Website string `json:"websiteUrl"`
	} `json:"links"`
}

func (c *sourceCatalog) curseProjects(ctx context.Context, query url.Values) ([]curseProject, error) {
	var response struct {
		Data []curseProject `json:"data"`
	}
	query.Set("gameId", "432")
	query.Set("pageSize", "20")
	err := c.get(ctx, "CurseForge", curseForgeAPI, "/mods/search?"+query.Encode(), &response)
	return response.Data, err
}

type geyserBuild struct {
	Project string    `json:"project_id"`
	Version string    `json:"version"`
	Number  int       `json:"build"`
	Date    time.Time `json:"time"`
	Files   map[string]struct {
		Name   string `json:"name"`
		SHA256 string `json:"sha256"`
	} `json:"downloads"`
}

func (c *sourceCatalog) geyserBuild(ctx context.Context, project, version, build string) (geyserBuild, error) {
	var result geyserBuild
	path := "/projects/" + project + "/versions/" + version + "/builds/" + build
	err := c.get(ctx, "GeyserMC", geyserAPI, path, &result)
	return result, err
}

func geyserLatestRedirect(request *http.Request, previous []*http.Request) error {
	target := request.URL
	if len(previous) != 1 || target.Scheme != "https" || target.Host != "download.geysermc.org" || target.User != nil || target.RawQuery != "" {
		return http.ErrUseLastResponse
	}
	projectPath, _, _ := strings.Cut(previous[0].URL.Path, "/versions/")
	buildPath, sameProject := strings.CutPrefix(target.Path, projectPath+"/versions/")
	version, build, isBuildPath := strings.Cut(buildPath, "/builds/")
	number, err := strconv.Atoi(build)
	if !sameProject || !isBuildPath || !sourceSegment.MatchString(version) || err != nil || number <= 0 {
		return http.ErrUseLastResponse
	}
	return nil
}

func (c *sourceCatalog) identifyGeyser(ctx context.Context, plugin *Plugin) {
	project := geyserHint(*plugin)
	if project == "" || plugin.SHA256 == "" || (plugin.Choice != nil && plugin.Choice.Provider == "Local") {
		return
	}
	version, build, found := strings.Cut(plugin.Version, " (b")
	version = strings.TrimSuffix(version, "-SNAPSHOT")
	build, _, _ = strings.Cut(build, "-")
	number, numberError := strconv.Atoi(build)
	var published geyserBuild
	var err error
	if found && minecraftVersion.MatchString(version) && numberError == nil && number > 0 {
		published, err = c.geyserBuild(ctx, project, version, strconv.Itoa(number))
		if err == nil && published.Number == 0 {
			published, err = c.geyserBuild(ctx, project, version+"-SNAPSHOT", strconv.Itoa(number))
		}
	} else {
		published, err = c.geyserBuild(ctx, project, "latest", "latest")
	}
	file := published.Files["spigot"]
	if err == nil && published.Project == project && published.Number > 0 && file.Name != "" && strings.EqualFold(file.SHA256, plugin.SHA256) {
		plugin.Match = &Match{Source: geyserSource(project), Version: numericBuild(published.Version, published.Number), Asset: file.Name, Digest: "SHA-256", Date: published.Date}
	}
}

func numericBuild(version string, build int) string {
	return fmt.Sprintf("%s build %d", version, build)
}
