package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestInstallHistory(t *testing.T) {
	ctx, data := t.Context(), t.TempDir()
	db, err := openStore(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	d := &updateDelivery{db: db, pluginsDir: t.TempDir()}
	now := time.Now().UTC()
	old := now.Add(-30 * 24 * time.Hour)
	save := func(id, status string, verified *time.Time) {
		t.Helper()
		err := d.save(ctx, updateAttempt{ID: id, Plugin: id, Filename: id + ".jar", Artifact: "custom.jar",
			Created: old, QueuedAt: &old, VerifiedAt: verified, Status: status, OriginalVersion: "2.3.9", ReplacementVersion: "2.4.0",
			Release: &Release{Provider: "Modrinth"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	before, after := now.Add(-14*24*time.Hour-time.Minute), now.Add(-14*24*time.Hour+time.Minute)
	save("VoidGen", "verified", &before)
	save("Recent", "verified", &after)
	save("Legacy", "verified", nil)
	for _, status := range []string{"staged", "queued", "installed-unconfirmed", "startup-failed"} {
		save(status, status, nil)
	}
	for i := 0; i < 20; i++ {
		save(fmt.Sprintf("Test%d", i), "verified", &old)
	}
	d.authenticated = true
	mux := http.NewServeMux()
	app := &dashboard{delivery: d}
	app.registerDeliveryRoutes(mux)
	dismiss := func(id string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/update-history/"+id+"/dismiss", nil))
		if w.Code != want {
			t.Fatalf("dismiss %s: %d %s", id, w.Code, w.Body.String())
		}
	}
	dismiss("VoidGen", 409)
	dismiss("staged", 409)
	dismiss("queued", 409)
	dismiss("missing", 404)
	for _, status := range []string{"installed-unconfirmed", "startup-failed", "installed-changed"} {
		id := "old-" + status
		save(id, status, nil)
		dismiss(id, 200)
		dismiss(id, 409)
	}
	// Opening an existing database initializes only the missing legacy clock.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = openStore(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d.db = db
	get := func(query string, result any) {
		t.Helper()
		w := httptest.NewRecorder()
		d.listHistory(w, httptest.NewRequest("GET", "/api/update-history?"+query, nil))
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), result) != nil {
			t.Fatalf("%s: %d %s", query, w.Code, w.Body.String())
		}
	}
	var pending []updateAttempt
	get("view=pending", &pending)
	if len(pending) != 4 {
		t.Fatalf("pending count %d", len(pending))
	}
	var recent []updateAttempt
	get("view=recent", &recent)
	if len(recent) != 6 {
		t.Fatalf("recent count %d", len(recent))
	}
	for _, a := range recent {
		if a.Status == "verified" && a.ID != "Recent" && (a.ID != "Legacy" || a.ObservedAt == nil || a.VerifiedAt != nil) {
			t.Fatalf("unexpected recent install %+v", a)
		}
	}
	var page struct {
		Items []updateAttempt
		More  bool
	}
	get("view=dismissed&search=old-", &page)
	if len(page.Items) != 3 {
		t.Fatal("dismissed attempts missing after reopen")
	}
	for _, a := range page.Items {
		if a.Status != "dismissed" || a.DismissedAt == nil || a.VerifiedAt != nil || a.ID != "old-"+a.DismissedFrom {
			t.Fatalf("incorrect dismissed record %+v", a)
		}
	}
	get("view=archive", &page)
	if len(page.Items) != 20 || !page.More || page.Items[0].ID != "VoidGen" {
		t.Fatal("wrong archive page")
	}
	get("view=archive&offset=20&order=oldest", &page)
	if len(page.Items) != 1 || page.More || page.Items[0].ID != "VoidGen" {
		t.Fatal("wrong last page")
	}
	for _, term := range []string{"voidgen", "VOIDGEN.jar"} {
		get("view=archive&search="+term, &page)
		if len(page.Items) != 1 || page.Items[0].ID != "VoidGen" {
			t.Fatalf("search %s", term)
		}
	}
	for _, term := range []string{"2.3.9", "2.4.0", "modrinth", "custom.jar"} {
		get("view=installs&offset=20&search="+term, &page)
		if len(page.Items) != 3 {
			t.Fatalf("search %s", term)
		}
	}
	var all []updateAttempt
	get("", &all)
	if len(all) != 30 {
		t.Fatal("history records lost")
	}
}
