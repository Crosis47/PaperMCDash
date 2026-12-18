package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAnalysisDiagnosticCounters(t *testing.T) {
	start := time.Now().Truncate(time.Hour)
	prev := analysisSample{start, 100, map[string]string{}, map[string]uint64{"CREATED_TMP_TABLES": 100, "CREATED_TMP_DISK_TABLES": 4}}
	now := analysisSample{start.Add(time.Minute), 160, map[string]string{}, map[string]uint64{"CREATED_TMP_TABLES": 108, "CREATED_TMP_DISK_TABLES": 6, "INNODB_BUFFER_POOL_PAGES_TOTAL": 200, "INNODB_BUFFER_POOL_PAGES_DIRTY": 4}}
	var bucket analysisBucket
	snap := schemaSnapshot{Checked: now.at, Databases: map[string]*schemaStats{"demo": {Data: 48, Index: 12}}}
	bucket.add(prev, now, mariaReport{Connections: 34}, nil, &snap)
	if bucket.PeakConnections != 34 || bucket.Storage["demo"] != 60 || bucket.DirtyPercent == nil || *bucket.DirtyPercent != 2 || bucket.Totals["CREATED_TMP_DISK_TABLES"] != 2 {
		t.Fatal(bucket)
	}
	if _, present := bucket.Totals["SELECT_SCAN"]; present {
		t.Fatal("missing counter recorded as zero")
	}
}

func TestAnalysisBuckets(t *testing.T) {
	var bucket analysisBucket
	start := time.Now().Truncate(time.Hour)
	var prev analysisSample
	add := func(minute int, mode string, counter uint64, uptime int64) {
		s := analysisSample{start.Add(time.Duration(minute) * time.Minute), uptime, map[string]string{"INNODB_ADAPTIVE_HASH_INDEX": mode}, map[string]uint64{"QUESTIONS": counter, "SLOW_QUERIES": 0, "Timer": counter * 1000000, "Statements": counter}}
		player := 4
		rate := 2.0
		snap := schemaSnapshot{Checked: s.at, Databases: map[string]*schemaStats{"test": {Reads: &rate, Writes: &rate}}}
		bucket.add(prev, s, mariaReport{Latency: 1}, &player, &snap)
		prev = s
	}
	add(0, "OFF", 100, 100)
	add(1, "OFF", 200, 160)
	if bucket.Totals["Statements"] != 100 || bucket.Totals["TimedSeconds"] != 60 || bucket.Players != 8 || bucket.Work["test"].Reads != 120 || bucket.Seconds != 60 {
		t.Fatal(bucket)
	}
	add(2, "ON", 300, 220)
	if bucket.Samples != 1 || bucket.Seconds != 0 || len(bucket.Totals) != 0 {
		t.Fatal("change", bucket)
	}
	add(3, "ON", 1, 280)
	add(4, "ON", 200, 1)
	add(7, "ON", 300, 181)
	if bucket.Seconds != 0 || len(bucket.Totals) != 0 {
		t.Fatal("reset or gap", bucket)
	}
	add(15, "ON", 400, 661)
	if bucket.Samples != 1 {
		t.Fatal("bucket boundary")
	}
}
func TestAnalysisAccess(t *testing.T) {
	g := gatewayFixture(t)
	n := g.app.notifications
	n.maria = &mariaMonitor{instance: "one"}
	_, err := n.store.db.Exec("INSERT INTO maria_analysis(instance,checked,report) VALUES('one',?,'{}'),('two',?,'{}'),('one',0,'{}')", time.Now().UnixMilli(), time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	h := g.app.routes("")
	for session, status := range map[string]int{"a": 200, "b": 403, "": 401} {
		r := httptest.NewRequest("GET", "/api/mariadb/analysis", nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: session})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || status == 200 && strings.TrimSpace(w.Body.String()) != "[{}]" {
			t.Fatal(w.Code, w.Body)
		}
	}
}
func TestAnalysisLive(t *testing.T) {
	if os.Getenv("PPU_TEST_MARIADB") != "1" {
		t.Skip("requires isolated database")
	}
	m := mariaFromEnv()
	if m == nil {
		t.Fatal("missing env")
	}
	defer m.db.Close()
	s, err := m.analysisSample(t.Context(), mariaReport{Checked: time.Now()})
	if err != nil || s.config["INNODB_ADAPTIVE_HASH_INDEX"] == "" || s.counts["QUESTIONS"] == 0 {
		t.Fatal(err, s)
	}
	if want := os.Getenv("PPU_TEST_TIMING"); want != "" && (s.counts["Timer"] > 0) != (want == "yes") {
		t.Fatal(s)
	}
	t.Log(s)
}
