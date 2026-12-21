package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAIOptionalEvidencePreview(t *testing.T) {
	app := aiFixture(t)
	a := app.assistant
	a.cfg = aiConfig{Revision: "r", InvestigationKnowledge: true}
	q := aiQuestion{Revision: "r", Prompt: "How is the server?", Knowledge: true, Profile: true, Health: true, Plugins: true, Trend: true, Recall: "recent"}
	q.Messages = []aiMessage{{"user", q.Prompt}}
	data, _ := json.Marshal(q)
	r := httptest.NewRequest("POST", "/api/ai/preview", bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.handle(w, r)
	var review aiPreview
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &review) != nil || len(review.Messages) != 1 || len(review.Notices) != 3 {
		t.Fatal(w.Body.String())
	}
	text := review.Messages[0].Content
	for _, want := range []string{q.Prompt, "performanceTrend", "ExamplePlugin", "pluginCount"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %s: %s", want, text)
		}
	}
	for _, omit := range append(review.Notices, "serverKnowledge", "historicalInvestigations", "mainThreadProfile") {
		if strings.Contains(text, omit) {
			t.Fatalf("unexpected provider input %q", omit)
		}
	}
	if _, err := a.prepare(aiQuestion{Messages: review.Messages}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAIHistoryProjection(t *testing.T) {
	now := time.Now().UTC()
	reports := []aiReport{
		{Time: now, Incident: memoryIncident, Failed: true, Answer: "failure"},
		{Time: now, Incident: pluginIncident, Answer: "Another plugin"},
		{Time: now, Incident: performanceIncident, Resolved: &now, Resolution: "Moved backups", Answer: "Possible cause\npassword: hidden", Evidence: `{"sampleUnixMillis":123,"tps":12,"mainThreadProfile":{"name":"NeverShare"},"tickDiagnostics":{"windows":[{"seconds":60,"max":251}]}}`, Followup: `{"tps":20,"database":{"connections":5,"raw":"NeverShare"}}`},
		{Time: now, Incident: memoryIncident, Answer: "heap"},
		{Time: now, Incident: crashIncident, Answer: "crash"},
	}
	related := recallIncidents(reports, "related", "Have we seen tick spikes before?", "")
	if len(related) != 1 || related[0].Incident != performanceIncident || related[0].Before["individualTickMaxMs60s"] != float64(251) || related[0].After["tps"] != float64(20) {
		t.Fatalf("unexpected match: %+v", related)
	}
	raw, _ := json.Marshal(related)
	if bytes.Contains(raw, []byte("NeverShare")) || bytes.Contains(raw, []byte("hidden")) || !bytes.Contains(raw, []byte("Possible cause")) {
		t.Fatal(string(raw))
	}
	if got := recallIncidents(reports, "resolved", "", ""); len(got) != 1 || got[0].Resolution != "Moved backups" {
		t.Fatal(got)
	}
	if got := recallIncidents(reports, "recent", "", ""); len(got) != 3 || got[0].Incident != pluginIncident {
		t.Fatal(got)
	}
	if got := recallIncidents(reports, "related", "backups", ""); len(got) != 1 {
		t.Fatal(got)
	}
	if got := recallIncidents(reports, "related", "unrelated", ""); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAIServerMemory(t *testing.T) {
	app := aiFixture(t)
	ctx := t.Context()
	a := app.assistant
	prompts := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input []aiMessage }
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Input) != 1 {
			t.Error("invalid provider request")
			w.WriteHeader(400)
			return
		}
		prompts <- body.Input[0].Content
		w.Write([]byte(`{"output":[{"content":[{"type":"output_text","text":"prior hypothesis"}]}]}`))
	}))
	defer server.Close()
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", server.URL)
	cfg := aiConfig{Format: "responses", Model: "test", Endpoint: server.URL, Knowledge: "password: hidden", Monitor: true}
	if err := a.save(ctx, cfg, false); err == nil {
		t.Fatal("accepted sensitive notes")
	}
	cfg.Knowledge = "Scheduled backups on Sundays"
	if err := a.save(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	cfg = a.cfg
	if cfg.KnowledgeUpdated == nil || cfg.InvestigationKnowledge || cfg.InvestigationRecall {
		t.Fatal("bad defaults")
	}
	now := time.Now().UTC()
	a.investigate(ctx, cfg, now, performanceIncident, map[string]any{"tps": 12, "mainThreadProfile": "OldPlugin"})
	first := <-prompts
	if strings.Contains(first, "Sundays") || !strings.Contains(first, "detectedAt") {
		t.Fatal(first)
	}
	note := "Moved backups to Monday"
	if err := a.resolve(ctx, a.latest.ID, true, &note); err != nil {
		t.Fatal(err)
	}
	saved := a.latest
	note = "Moved backups to Tuesday"
	if err := a.resolve(ctx, a.latest.ID, true, &note); err != nil || a.latest.Followup != saved.Followup || !a.latest.Resolved.Equal(*saved.Resolved) {
		t.Fatal("note update replaced snapshot", err)
	}
	var settings, reports []byte
	if err := app.db.QueryRow("SELECT config,report FROM assistant_settings").Scan(&settings, &reports); err != nil || bytes.Contains(settings, []byte("Sundays")) || bytes.Contains(reports, []byte("Tuesday")) {
		t.Fatal("unencrypted notes", err)
	}
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	a = app.assistant
	preview := func(knowledge bool, mode string) string {
		t.Helper()
		q := aiQuestion{Prompt: "tick spikes", Messages: []aiMessage{{"user", "tick spikes"}}, Knowledge: knowledge, Recall: mode}
		messages, err := a.prepare(q, &aiPreview{})
		if err != nil {
			t.Fatal(err)
		}
		return messages[0].Content
	}
	if got := preview(false, ""); got != "tick spikes" {
		t.Fatal("implicit attachment", got)
	}
	if got := preview(true, "related"); !strings.Contains(got, "Sundays") || !strings.Contains(got, "Tuesday") || !strings.Contains(got, "prior hypothesis") || strings.Contains(got, "OldPlugin") {
		t.Fatal(got)
	}
	cfg.InvestigationKnowledge = true
	cfg.InvestigationRecall = true
	if err := a.save(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if !a.cfg.KnowledgeUpdated.Equal(*cfg.KnowledgeUpdated) {
		t.Fatal("unrelated edit changed timestamp")
	}
	a.investigate(ctx, a.cfg, now.Add(time.Hour), performanceIncident, nil)
	next := <-prompts
	if !strings.Contains(next, "Sundays") || !strings.Contains(next, "Tuesday") || strings.Contains(next, "prior hypothesis") || strings.Contains(next, "OldPlugin") || a.latest.Recalled != 1 || a.latest.KnowledgeUsed == nil || strings.Contains(a.latest.Evidence, "Tuesday") {
		t.Fatal(next)
	}
	if err := a.resolve(ctx, saved.ID, false, nil); err != nil || a.reports[1].Resolution != "" || a.reports[1].Resolved != nil {
		t.Fatal("reopen", err)
	}
	cfg = a.cfg
	cfg.Knowledge = "   "
	if err := a.save(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	a = app.assistant
	if !a.cfg.InvestigationKnowledge || a.cfg.Knowledge != "" || a.cfg.KnowledgeUpdated != nil {
		t.Fatal("clearing notes should preserve only the sharing preference")
	}
	a.investigate(ctx, a.cfg, now.Add(2*time.Hour), memoryIncident, nil)
	if got := <-prompts; strings.Contains(got, "historicalInvestigations") || strings.Contains(got, "serverKnowledge") || strings.Contains(got, "Sundays") {
		t.Fatal(got)
	}
	cfg = a.cfg
	cfg.Knowledge = "Nightly backups"
	if err := a.save(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	a.investigate(ctx, a.cfg, now.Add(3*time.Hour), performanceIncident, nil)
	if got := <-prompts; !strings.Contains(got, "Nightly backups") {
		t.Fatal("new notes missing after reload", got)
	}
}

func TestKnowledgeSuggestionReview(t *testing.T) {
	app := aiFixture(t)
	a := app.assistant
	ctx := t.Context()
	const fact = "Paper starts in Docker."
	const answer = "Check the logs."
	const raw = answer + "\nSERVER_NOTE: " + fact
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Instructions string
			Input        []aiMessage
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || !strings.Contains(body.Instructions, "SERVER_NOTE:") || len(body.Input) != 1 || strings.Contains(body.Input[0].Content+body.Instructions, "Sunday") {
			t.Error("Unexpected provider context")
		}
		calls.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"output": []any{map[string]any{"content": []aiBlock{{Type: "output_text", Text: raw}}}}})
	}))
	defer server.Close()
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", server.URL)
	cfg := aiConfig{Endpoint: server.URL, Format: "responses", Model: "m", Monitor: true, Knowledge: "Sunday backups", Key: "private-key"}
	if cfg.instructions() != aiInstructions {
		t.Fatal("opted in by default")
	}
	if got, note := cfg.splitSuggestion(raw); got != raw || note != "" {
		t.Fatal("disabled extraction")
	}
	if err := a.save(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	put := func(rev, text string, want int) {
		t.Helper()
		b, _ := json.Marshal(map[string]string{"revision": rev, "knowledge": text})
		req := httptest.NewRequest("PUT", "/api/ai/knowledge", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.handle(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), cfg.Key) {
			t.Fatalf("review result %d: %s", w.Code, w.Body.String())
		}
	}
	put(a.cfg.Revision, fact, 409)
	cfg = a.cfg
	cfg.SuggestKnowledge = true
	if err := a.save(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	cfg = a.cfg
	a.investigate(ctx, cfg, time.Now(), performanceIncident, nil)
	if a.latest.Answer != answer || a.latest.Suggestion != fact || a.cfg.Knowledge != cfg.Knowledge || a.latest.KnowledgeUsed != nil {
		t.Fatalf("unexpected report %+v", a.latest)
	}
	if got := recallIncidents(a.reports, "recent", "", ""); len(got) != 1 || strings.Contains(got[0].Findings, fact) {
		t.Fatal("leaked suggestion")
	}
	put(cfg.Revision, "password: hidden", 400)
	put(cfg.Revision, strings.Repeat("x", 4001), 400)
	updated := cfg.Knowledge + "\nPaper runs in Docker on Linux."
	put(cfg.Revision, updated, 200)
	put(cfg.Revision, "stale", 409)
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	saved := app.assistant.cfg
	if saved.Knowledge != updated || saved.Key != cfg.Key || !saved.SuggestKnowledge || saved.InvestigationKnowledge || !saved.Monitor || app.assistant.latest.Suggestion != fact || calls.Load() != 1 {
		t.Fatal("review changed unrelated settings or made another request")
	}
}

func TestKnowledgeSuggestionParsing(t *testing.T) {
	cfg := aiConfig{SuggestKnowledge: true}
	for _, invalid := range []string{"password: hidden", "[redacted]", "none", strings.Repeat("a", 301)} {
		if answer, note := cfg.splitSuggestion("Answer\nSERVER_NOTE: " + invalid); answer != "Answer" || note != "" {
			t.Fatal("accepted unsafe suggestion")
		}
	}
	for _, suffix := range []string{"\nSER", "\nSERVER_NOTE:", "\nSERVER_NOTE: Paper"} {
		if cfg.visibleAnswer("Answer"+suffix) != "Answer" {
			t.Fatal("exposed streaming marker")
		}
	}
	normal := "Example\nSERVER_NOTE: text\nmore text"
	if answer, note := cfg.splitSuggestion(normal); answer != normal || note != "" {
		t.Fatal("mistook body text for a suggestion")
	}
}
