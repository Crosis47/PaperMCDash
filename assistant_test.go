package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func aiFixture(t *testing.T) *dashboard {
	t.Helper()
	data := t.TempDir()
	db, err := openStore(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	app := &dashboard{ctx: t.Context(), db: db, credentials: newCredentialStore(db, data),
		state: snapshot{Directory: "private-path", Minecraft: "26.3", ScanError: "private-error", Plugins: []Plugin{{Name: "ExamplePlugin", Version: "1.2.3", Filename: "private.jar"}}}}
	app.notifications = newNotifier(app, true)
	t.Setenv("PPU_AI_ENABLED", "true")
	t.Setenv("PPU_MCP_TOKEN", "")
	if err := app.setupAssistants("test"); err != nil {
		t.Fatal(err)
	}
	return app
}

func TestAIOptIn(t *testing.T) {
	t.Setenv("PPU_AI_ENABLED", "")
	t.Setenv("PPU_MCP_TOKEN", "")
	app := &dashboard{}
	if err := app.setupAssistants(""); err != nil || app.assistant != nil || app.mcp != nil {
		t.Fatal("Features must start disabled")
	}
	routes := app.routes("")
	for _, path := range []string{"/", "/logs", "/errors", "/files", "/assistant", "/investigations", "/api/ai/settings", "/api/ai/investigations", "/api/ai/simulation", "/api/ai/progress", "/ai.js", "/mcp"} {
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if strings.Contains(w.Body.String(), "Ask AI") || path != "/" && path != "/logs" && path != "/errors" && path != "/files" && w.Code != 404 {
			t.Fatalf("AI visible at %s (%d)", path, w.Code)
		}
	}
	t.Setenv("PPU_AI_ENABLED", "true")
	if app.setupAssistants("") == nil {
		t.Fatal("anonymous AI enabled")
	}
	app = aiFixture(t)
	app.oidc = &oidcAuth{config: oidcConfig{sessionCookie: "test"}, sessions: map[string]oidcSession{"viewer": {role: oidcViewer, renewedAt: time.Now()}}}
	routes = app.routes("")
	for _, path := range []string{"/", "/logs", "/errors", "/assistant", "/investigations", "/api/ai/settings", "/api/ai/investigations", "/api/ai/simulation", "/api/ai/report", "/api/ai/progress", "/ai.js"} {
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: "test", Value: "viewer"})
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), "Ask AI") || path != "/" && w.Code != 403 {
			t.Fatalf("viewer access to %s (%d)", path, w.Code)
		}
	}
}

func TestAIPageChat(t *testing.T) {
	app := aiFixture(t)
	app.notifications.maria = &mariaMonitor{}
	routes := app.routes("")
	for _, path := range []string{"/", "/updates", "/logs", "/errors", "/assistant", "/investigations", "/plugins", "/sources", "/repositories", "/updates/history", "/console", "/notifications", "/network", "/database"} {
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		body := w.Body.String()
		if w.Code != http.StatusOK {
			t.Fatalf("%s returned %d", path, w.Code)
		}
		dialog := path != "/assistant"
		for marker, want := range map[string]bool{
			`id="ai-chat"`: true, `src="/ai.js"`: true, `<legend>Attach to this question`: true,
			`id="page-ask"`: dialog, `id="ai-dialog"`: dialog,
			`id="ai-context"`: dialog,
			`id="detail-ask"`: path == "/" || path == "/updates" || path == "/plugins" || path == "/sources",
		} {
			if n := strings.Count(body, marker); n > 1 || (n == 1) != want {
				t.Errorf("%s has %d instances of %s, expected present=%t", path, n, marker, want)
			}
		}
	}
}

func TestAISecretBlocks(t *testing.T) {
	input := "bypass: false\npassword: |\n  private1\n  private2\ntokens:\n  - private3\nrcon.password=private4\n-----BEGIN PRIVATE KEY-----\nprivate5\n-----END PRIVATE KEY-----\ncompass: true"
	got := redactAI(input)
	if strings.Contains(got, "private") || !strings.Contains(got, "bypass: false") || !strings.Contains(got, "compass: true") || redactAI(got) != got {
		t.Fatal("incorrect redaction", got)
	}
}

func TestAIConversation(t *testing.T) {
	app := aiFixture(t)
	routes := app.routes("test")
	call := func(method, path string, body any, want int) []byte {
		t.Helper()
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/api/ai/"+path, bytes.NewReader(data))
		r.SetBasicAuth("admin", "test")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		if w.Code != want || strings.Contains(w.Body.String(), "private-key-value") {
			t.Fatalf("unexpected %s status or key disclosure (%d)", path, w.Code)
		}
		return w.Body.Bytes()
	}
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer private-key-value" {
				t.Error("model discovery did not use expected credentials")
			}
			io.WriteString(w, `{"data":[{"id":"z"},{"id":"a"},{"id":"z"},{"id":"private-key-value"},
				{"id":"codex-auto-review"},{"id":"gpt-reserve"},{"id":"internal","internal":true},
				{"id":"unavailable","supported_in_api":false},{"id":"hidden","hidden":true},
				{"id":"duplicate"},{"id":"duplicate","visibility":"internal"}],
				"models":[{"slug":"private","visibility":"hide"}]}`)
			return
		}
		n := calls.Add(1)
		data, _ := io.ReadAll(r.Body)
		if n == 1 && (bytes.Contains(data, []byte(`"reasoning"`)) || !bytes.Contains(data, []byte(`"model":"test"`))) {
			t.Error("expected provider defaults")
		}
		if n == 2 && (!bytes.Contains(data, []byte(`"reasoning":{"effort":"high"}`)) || !bytes.Contains(data, []byte(`"model":"a"`))) {
			t.Error("missing chat overrides")
		}
		if r.Header.Get("Authorization") != "Bearer private-key-value" || bytes.Contains(data, []byte("private")) || !bytes.Contains(data, []byte("ExamplePlugin")) || !bytes.Contains(data, []byte(`"store":false`)) {
			t.Error("incorrect request or disclosure")
		}
		io.WriteString(w, `{"output":[{"content":[{"type":"output_text","text":"works"}]}]}`)
	}))
	defer provider.Close()
	c := aiConfig{Provider: "Codex Pooler", Endpoint: provider.URL + "/v1/responses", Format: "responses", Model: "test", Key: "private-key-value", InvestigationModel: "auto", InvestigationEffort: "low"}
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", "")
	call("PUT", "settings", c, 400)
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", c.Endpoint)
	invalid := c
	invalid.InvestigationModel = "bad\nmodel"
	call("PUT", "settings", invalid, 400)
	invalid = c
	invalid.Format, invalid.InvestigationEffort = "messages", "minimal"
	call("PUT", "settings", invalid, 400)
	invalid = c
	invalid.InvestigationEffort = "unknown"
	call("PUT", "settings", invalid, 400)
	discovery := c
	discovery.Model = ""
	if got := call("POST", "models", discovery, 200); strings.TrimSpace(string(got)) != `["a","z"]` {
		t.Fatal("expected sorted unique models", string(got))
	}
	call("PUT", "settings", c, 200)
	call("POST", "models", discovery, 409)
	discovery.Revision = app.assistant.cfg.Revision
	discovery.Key = ""
	call("POST", "models", discovery, 200)
	call("GET", "settings", nil, 200)
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	routes = app.routes("test")
	cfg := app.assistant.cfg
	if cfg.Key != c.Key || cfg.Revision == "" || cfg.InvestigationModel != "auto" || cfg.InvestigationEffort != "low" {
		t.Fatal("settings did not survive reload")
	}
	q := aiQuestion{Revision: cfg.Revision, Plugins: true, Health: true, Messages: []aiMessage{{"user", "What is wrong?\npassword: private-secret\napi_key: private-other"}}}
	call("POST", "ask", q, 400)
	data := call("POST", "preview", q, 200)
	if bytes.Contains(data, []byte("private")) || !bytes.Contains(data, []byte("[redacted]")) || calls.Load() != 0 {
		t.Fatal("preview leaked data or dispatched a request")
	}
	if err := json.Unmarshal(data, &q.Messages); err != nil {
		t.Fatal(err)
	}
	q.Image = "https://example.org/screenshot.png"
	call("POST", "ask", q, 400)
	q.Image = ""
	if !bytes.Contains(call("POST", "ask", q, 200), []byte("works")) || calls.Load() != 1 {
		t.Fatal("missing provider response")
	}
	q.Model, q.Effort = "a", "invalid"
	call("POST", "ask", q, 400)
	q.Effort = "high"
	call("POST", "preview", q, 200)
	call("POST", "ask", q, 200)
	if calls.Load() != 2 || app.assistant.cfg != cfg {
		t.Fatal("chat changed provider settings or dispatched extra requests")
	}
	q.Messages[0].Role = "system"
	call("POST", "ask", q, 400)
	cfg.Endpoint = "https://example.org/v1/responses"
	cfg.Key = ""
	call("PUT", "settings", cfg, 200)
	if app.assistant.cfg.Key != "" {
		t.Fatal("key transferred to another endpoint")
	}
	call("POST", "ask", q, 409)
	call("DELETE", "settings", map[string]string{"revision": app.assistant.cfg.Revision}, 200)
	if err := app.loadAssistant(); err != nil || app.assistant.cfg.Revision != "" {
		t.Fatal("removal failed")
	}
}

func TestChatScreenshots(t *testing.T) {
	encode := func(width int) string {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, 8)), nil); err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(buf.Bytes())
	}
	picture := encode(16)
	second := encode(24)
	for _, q := range []aiQuestion{{Image: picture}, {Images: []string{picture, second, picture, second}}} {
		if _, ok := q.chatImages(); !ok {
			t.Fatal("valid queue rejected")
		}
	}
	for _, q := range []aiQuestion{
		{Image: picture, Images: []string{second}},
		{Images: []string{picture, "https://example.com/image.jpg"}},
		{Images: []string{picture, second, picture, second, picture}},
		{Images: []string{""}},
	} {
		if _, ok := q.chatImages(); ok {
			t.Fatal("invalid queue accepted")
		}
	}
	if !validChatImage(picture) || validChatImage(encode(2049)) || validChatImage(picture[:len(picture)-16]) || validChatImage(strings.Repeat("A", maxImageEncoded+1)) {
		t.Fatal("incorrect image validation")
	}
	history := []aiMessage{{"user", "before"}, {"assistant", "answer"}, {"user", "explain this"}}
	for format, marker := range map[string]string{"responses": `"type":"input_image"`, "messages": `"media_type":"image/jpeg"`, "chat": `"image_url":{"url":"data:image/jpeg;base64,`} {
		raw, err := json.Marshal(providerMessages(format, history, []string{picture, second}))
		if err != nil || strings.Count(string(raw), marker) != 2 || strings.Count(string(raw), picture) != 1 || strings.Count(string(raw), second) != 1 || strings.Index(string(raw), picture) >= strings.Index(string(raw), second) || !strings.Contains(string(raw), `"content":"before"`) {
			t.Fatal("incorrect image format", format)
		}
		plain, _ := json.Marshal(providerMessages(format, history, nil))
		if strings.Contains(string(plain), picture) {
			t.Fatal("image retained in history")
		}
	}
}

func TestAIModelDiscovery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/prefix/v1/models" || r.Header.Get("Authorization") != "" {
			t.Error("wrong model path or leaked key")
		}
		if r.Header.Get("x-api-key") == "mock-key" {
			io.WriteString(w, `{"data":[{"id":"example"}]}`)
			return
		}
		http.Error(w, "private response", 401)
	}))
	defer server.Close()
	c := aiConfig{Format: "messages", Endpoint: server.URL + "/prefix/v1/messages", Key: "mock-key"}
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", c.Endpoint)
	if ids, err := c.models(t.Context()); err != nil || len(ids) != 1 || ids[0] != "example" {
		t.Fatal(ids, err)
	}
	other := aiConfig{Format: "chat", Endpoint: server.URL + "/prefix/v1/chat/completions"}
	other.reuseKey(c)
	if _, err := other.models(t.Context()); err == nil {
		t.Fatal("private endpoint exception applied to different URL")
	}
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", other.Endpoint)
	if _, err := other.models(t.Context()); err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
}

func TestAIProviderFormats(t *testing.T) {
	var redirects atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if json.NewDecoder(r.Body).Decode(&payload) != nil {
			t.Error("invalid payload")
		}
		switch r.URL.Path {
		case "/messages":
			if fmt.Sprint(payload["output_config"]) != "map[effort:medium]" {
				t.Error("missing Messages effort")
			}
			if r.Header.Get("x-api-key") != "test-key" || payload["system"] == nil {
				t.Error("missing Messages header or instructions")
			}
			io.WriteString(w, `{"content":[{"type":"text","text":"ok"}]}`)
		case "/chat":
			if payload["reasoning_effort"] != "medium" {
				t.Error("missing chat effort")
			}
			if r.Header.Get("Authorization") != "Bearer test-key" || payload["messages"] == nil {
				t.Error("missing Chat header or messages")
			}
			io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
		case "/redirect":
			http.Redirect(w, r, "/unexpected", 307)
		default:
			redirects.Add(1)
		}
	}))
	defer server.Close()
	for _, format := range []string{"messages", "chat", "redirect"} {
		c := aiConfig{Endpoint: server.URL + "/" + format, Model: "test", Key: "test-key", Format: format}
		t.Setenv("PPU_AI_TRUSTED_ENDPOINT", c.Endpoint)
		answer, err := c.askWithOptions(t.Context(), []aiMessage{{"user", "hi"}}, "medium", nil)
		if format == "redirect" {
			if err == nil || redirects.Load() != 0 {
				t.Fatal("followed redirect")
			}
		} else if err != nil || answer != "ok" {
			t.Fatalf("%s: %s %v", format, answer, err)
		}
	}
}

func TestAIInvestigation(t *testing.T) {
	var incident aiIncident
	h := healthReport{Live: true, Samples: []healthPoint{{TPS: 17, MSPT: 52}}}
	for i := 1; i <= 5; i++ {
		h.Samples[0].Time = int64(i) * 5000
		if incident.observe(h) != (i == 3) || incident.observe(h) {
			t.Fatal("unexpected trigger", i)
		}
	}
	app := aiFixture(t)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		data, _ := io.ReadAll(r.Body)
		var sent map[string]any
		if err := json.Unmarshal(data, &sent); err != nil {
			t.Error(err)
		}
		if n == 1 && (sent["model"] != "test" || sent["reasoning_effort"] != nil) {
			t.Error("unexpected investigation defaults")
		}
		if n == 2 && (sent["model"] != "auto" || sent["reasoning_effort"] != "high") {
			t.Error("missing investigation overrides")
		}
		if bytes.Contains(data, []byte("ExamplePlugin")) || bytes.Contains(data, []byte("private")) {
			t.Error("automatic disclosure")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"Investigate tick load"}}]}`)
	}))
	defer provider.Close()
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", provider.URL)
	c := aiConfig{Endpoint: provider.URL, Format: "chat", Model: "test"}
	a := app.assistant
	now := time.Now()
	if err := a.save(t.Context(), c, false); err != nil {
		t.Fatal(err)
	}
	a.investigate(t.Context(), a.cfg, now, performanceIncident, app.healthEvidence(h))
	if calls.Load() != 0 {
		t.Fatal("monitor disabled")
	}
	c = a.cfg
	c.Monitor = true
	if err := a.save(t.Context(), c, false); err != nil {
		t.Fatal(err)
	}
	a.investigate(t.Context(), a.cfg, now, performanceIncident, app.healthEvidence(h))
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	a = app.assistant
	a.investigate(t.Context(), a.cfg, now.Add(59*time.Minute), performanceIncident, app.healthEvidence(h))
	if calls.Load() != 1 || a.latest.Answer != "Investigate tick load" {
		t.Fatal("report or cooldown did not survive reload")
	}
	c = a.cfg
	c.InvestigationModel, c.InvestigationEffort = "auto", "high"
	if err := a.save(t.Context(), c, false); err != nil {
		t.Fatal(err)
	}
	a.investigate(t.Context(), a.cfg, now.Add(time.Hour), memoryIncident, app.healthEvidence(h))
	if calls.Load() != 2 || a.latest.Model != "auto" || a.latest.Effort != "high" || a.cfg.Model != "test" || a.reports[1].Model != "test" || a.reports[1].Effort != "" {
		t.Fatal("investigation model or effort did not remain isolated")
	}
	var raw []byte
	if err := app.db.QueryRow("SELECT report FROM assistant_settings").Scan(&raw); err != nil || bytes.Contains(raw, []byte("Investigate")) {
		t.Fatal("report missing or unencrypted")
	}
}

func TestReadOnlyMCP(t *testing.T) {
	token := strings.Repeat("a", 40)
	app := &dashboard{state: snapshot{Directory: "private", Plugins: []Plugin{{Name: "Example", Version: "1.0", Filename: "private"}}}}
	t.Setenv("PPU_AI_ENABLED", "false")
	t.Setenv("PPU_MCP_TOKEN", token)
	if err := app.setupAssistants("admin"); err != nil || app.assistant != nil {
		t.Fatal(err)
	}
	routes := app.routes("admin")
	for _, origin := range []string{"", "https://example.com"} {
		r := httptest.NewRequest("POST", "/mcp", nil)
		r.SetBasicAuth("admin", "admin")
		if origin != "" {
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		if w.Code != 401 && w.Code != 403 {
			t.Fatalf("unauthorized MCP status %d", w.Code)
		}
	}
	server := httptest.NewServer(routes)
	defer server.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1.0.0"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true, MaxRetries: -1, HTTPClient: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		r.Header.Set("Authorization", "Bearer "+token)
		return server.Client().Transport.RoundTrip(r)
	})}}
	session, err := client.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 3 {
		t.Fatal("unexpected MCP tools", err)
	}
	for _, tool := range list.Tools {
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Fatal("unexpected write tool")
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool.Name, Arguments: map[string]any{}})
		if err != nil || result.IsError {
			t.Fatal("tool failed", tool.Name, err)
		}
		data, _ := json.Marshal(result)
		if bytes.Contains(data, []byte("private")) || tool.Name == "plugin_inventory" && !bytes.Contains(data, []byte("Example")) {
			t.Fatal("wrong MCP output", string(data))
		}
	}
}
