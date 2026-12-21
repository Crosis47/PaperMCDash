package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSimulateLag(t *testing.T) {
	app := aiFixture(t)
	a := app.assistant
	ctx := t.Context()
	request := func(method, body string, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/ai/simulation", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.handle(w, req)
		if w.Code != status || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	request("GET", "", 409)
	var calls atomic.Int32
	var preview struct{ Revision, Prompt, Model, Effort string }
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input               []aiMessage
			Model, Instructions string
			Reasoning           struct{ Effort string }
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Input) != 1 || body.Input[0].Content != preview.Prompt || body.Model != "investigator" || body.Reasoning.Effort != "medium" || strings.Contains(body.Instructions, "SERVER_NOTE:") {
			t.Error("wrong simulation payload")
		}
		if calls.Add(1) == 2 {
			http.Error(w, "private error", 503)
			return
		}
		w.Write([]byte(`{"output":[{"content":[{"type":"output_text","text":"Test findings"}]}]}`))
	}))
	defer provider.Close()
	t.Setenv("PPU_AI_TRUSTED_ENDPOINT", provider.URL)
	cfg := aiConfig{Endpoint: provider.URL, Key: "private key", Format: "responses", Model: "chat", InvestigationModel: "investigator", InvestigationEffort: "medium", Knowledge: "private notes", InvestigationKnowledge: true, InvestigationProfile: true, InvestigationRecall: true, SuggestKnowledge: true}
	if err := a.save(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-20 * time.Minute)
	a.lastAttempt = now.Unix()
	if _, err := app.db.Exec("UPDATE assistant_settings SET last_attempt=?", a.lastAttempt); err != nil {
		t.Fatal(err)
	}
	if err := a.storeReports(ctx, []aiReport{{ID: "original", Time: now, Incident: performanceIncident, Answer: "private report"}}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(request("GET", "", 200)), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Model != "investigator" || preview.Effort != "medium" || !strings.Contains(preview.Prompt, performanceIncident) || !strings.Contains(preview.Prompt, `"simulation":true`) || strings.Count(preview.Prompt, `"tps":`) != 3 || strings.Contains(preview.Prompt, "ExamplePlugin") {
		t.Fatal("invalid preview", preview)
	}
	request("POST", `{"revision":"stale"}`, 409)
	request("POST", `{"revision":"bad","prompt":"override"}`, 400)
	if calls.Load() != 0 {
		t.Fatal("preview or rejected request reached provider")
	}
	post := `{"revision":"` + preview.Revision + `"}`
	if result := request("POST", post, 200); !strings.Contains(result, `"done":true`) || !strings.Contains(result, "Test findings") {
		t.Fatal(result)
	}
	if result := request("POST", post, 200); !strings.Contains(result, "503") || strings.Contains(result, `"done":true`) {
		t.Fatal(result)
	}
	check := func(a *assistant) {
		if calls.Load() != 2 || a.active != nil || a.lastAttempt != now.Unix() || a.latest.ID != "original" || len(a.reports) != 1 || a.cfg.monitoring() || len(a.slots) != 0 {
			t.Fatal("simulation changed monitoring, history, capacity or cooldown")
		}
	}
	check(a)
	if err := app.loadAssistant(); err != nil {
		t.Fatal(err)
	}
	check(app.assistant)
}
