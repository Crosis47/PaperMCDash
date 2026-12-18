package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Limit collection to numeric counters and explicitly selected, non-secret settings.
const analysisSQL = `SELECT VARIABLE_NAME, VARIABLE_VALUE FROM information_schema.GLOBAL_VARIABLES WHERE VARIABLE_NAME IN
('VERSION','INNODB_ADAPTIVE_HASH_INDEX','INNODB_BUFFER_POOL_SIZE','LONG_QUERY_TIME','PERFORMANCE_SCHEMA','TABLE_OPEN_CACHE','INNODB_FLUSH_LOG_AT_TRX_COMMIT','MAX_CONNECTIONS')
UNION ALL SELECT VARIABLE_NAME, VARIABLE_VALUE FROM information_schema.GLOBAL_STATUS WHERE VARIABLE_NAME IN
('INNODB_ADAPTIVE_HASH_HASH_SEARCHES','INNODB_ADAPTIVE_HASH_NON_HASH_SEARCHES','INNODB_BUFFER_POOL_READS','INNODB_BUFFER_POOL_READ_REQUESTS','QUESTIONS','SLOW_QUERIES',
'CREATED_TMP_TABLES','CREATED_TMP_DISK_TABLES','SELECT_SCAN','SELECT_FULL_JOIN','CONNECTIONS','ABORTED_CONNECTS',
'INNODB_BUFFER_POOL_PAGES_DIRTY','INNODB_BUFFER_POOL_PAGES_TOTAL','INNODB_DEADLOCKS','INNODB_ROW_LOCK_WAITS')`

const timingSQL = `SELECT COALESCE(SUM(COUNT_STAR),0), COALESCE(SUM(SUM_TIMER_WAIT),0)
 FROM performance_schema.events_statements_summary_global_by_event_name
 WHERE EVENT_NAME LIKE 'statement/sql/%'`

type analysisSample struct {
	at     time.Time
	uptime int64
	config map[string]string
	counts map[string]uint64
}
type workload struct{ Reads, Writes float64 }
type analysisBucket struct {
	Minecraft                       *tickEvidence
	Profiles                        []sampledProfile
	SQLBySchema                     map[string]schemaTiming
	TickSamples                     int
	TPS, MSPT                       float64
	PeakPlayers, PeakConnections    int64
	Storage                         map[string]int64
	DirtyPercent                    *float64
	Time, Last                      int64
	Config                          map[string]string
	Samples, PlayerSamples, Players int
	Probe, Seconds                  float64
	Totals                          map[string]uint64
	Work                            map[string]workload
}

func (m *mariaMonitor) analysisSample(ctx context.Context, r mariaReport) (analysisSample, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s := analysisSample{at: r.Checked, uptime: r.Uptime, config: map[string]string{}, counts: map[string]uint64{}}
	rows, err := m.db.QueryContext(ctx, analysisSQL)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, v string
		if err := rows.Scan(&key, &v); err != nil {
			return s, err
		}
		switch key {
		case "VERSION":
			s.config[key], _, _ = strings.Cut(v, "-")
		case "INNODB_ADAPTIVE_HASH_INDEX", "INNODB_BUFFER_POOL_SIZE", "LONG_QUERY_TIME", "PERFORMANCE_SCHEMA", "TABLE_OPEN_CACHE", "INNODB_FLUSH_LOG_AT_TRX_COMMIT", "MAX_CONNECTIONS":
			s.config[key] = v
		default:
			if val, err := strconv.ParseUint(v, 10, 64); err == nil {
				s.counts[key] = val
			}
		}
	}
	if err := rows.Err(); err != nil {
		return s, err
	}
	if s.config["PERFORMANCE_SCHEMA"] == "ON" {
		var statements, ps uint64
		if m.db.QueryRowContext(ctx, timingSQL).Scan(&statements, &ps) == nil && ps > 0 {
			s.counts["Statements"] = statements
			s.counts["Timer"] = ps
		}
	}
	return s, nil
}

// Each bucket covers at most 15 minutes. Split at a setting change rather
// than attributing the same interval to both configurations.
func (b *analysisBucket) add(prev, s analysisSample, r mariaReport, players *int, snap *schemaSnapshot) {
	stamp := s.at.UnixMilli()
	if b.Time/900000 != stamp/900000 || !maps.Equal(b.Config, s.config) {
		*b = analysisBucket{Time: stamp, Config: s.config, Totals: map[string]uint64{}, Work: map[string]workload{}}
	}
	b.Last = stamp
	b.Samples++
	b.Probe += r.Latency
	b.PeakConnections = max(b.PeakConnections, r.Connections)
	if total := s.counts["INNODB_BUFFER_POOL_PAGES_TOTAL"]; total > 0 {
		if dirty, ok := s.counts["INNODB_BUFFER_POOL_PAGES_DIRTY"]; ok {
			percent := 100 * float64(dirty) / float64(total)
			b.DirtyPercent = &percent
		}
	}
	if snap != nil && snap.Checked.Equal(s.at) && snap.Databases != nil {
		b.Storage = make(map[string]int64, len(snap.Databases))
		for name, d := range snap.Databases {
			b.Storage[name] = d.Data + d.Index
		}
	}
	if players != nil {
		b.PeakPlayers = max(b.PeakPlayers, int64(*players))
		b.PlayerSamples++
		b.Players += *players
	}
	elapsed := s.at.Sub(prev.at).Seconds()
	if elapsed <= 0 || elapsed > 90 || float64(s.uptime-prev.uptime)+3 < elapsed || !maps.Equal(prev.config, s.config) {
		return
	}
	for _, pair := range [][2]string{
		{"QUESTIONS", "SLOW_QUERIES"}, {"Statements", "Timer"},
		{"CREATED_TMP_TABLES", "CREATED_TMP_DISK_TABLES"}, {"SELECT_SCAN", "SELECT_FULL_JOIN"},
		{"CONNECTIONS", "ABORTED_CONNECTS"}, {"INNODB_DEADLOCKS", "INNODB_ROW_LOCK_WAITS"},
		{"INNODB_BUFFER_POOL_READS", "INNODB_BUFFER_POOL_READ_REQUESTS"},
		{"INNODB_ADAPTIVE_HASH_HASH_SEARCHES", "INNODB_ADAPTIVE_HASH_NON_HASH_SEARCHES"},
	} {
		a, z := pair[0], pair[1]
		x, ok1 := s.counts[a]
		y, ok2 := s.counts[z]
		p, ok3 := prev.counts[a]
		q, ok4 := prev.counts[z]
		if !ok1 || !ok2 || !ok3 || !ok4 || x < p || y < q {
			continue
		}
		if a == "QUESTIONS" {
			b.Seconds += elapsed
		}
		if a == "Statements" && y == q {
			continue
		}
		if a == "Statements" {
			b.Totals["TimedSeconds"] += uint64(elapsed + 0.5)
		}
		b.Totals[a] += x - p
		b.Totals[z] += y - q
	}
	if snap != nil && snap.Checked.Equal(s.at) {
		for name, d := range snap.Databases {
			if d.Reads == nil || d.Writes == nil {
				continue
			}
			w := b.Work[name]
			w.Reads += *d.Reads * elapsed
			w.Writes += *d.Writes * elapsed
			b.Work[name] = w
		}
	}
}

type analysisTracker struct {
	lastTimings map[string]schemaTiming
	previous    analysisSample
	bucket      analysisBucket
}

func (n *notifier) collectAnalysis(ctx context.Context, t *analysisTracker, r mariaReport) error {
	s, err := n.maria.analysisSample(ctx, r)
	if err != nil {
		return err
	}
	var online *int
	var live healthReport
	var tps, mspt float64
	if n.console != nil {
		h, _ := n.console.currentHealth()
		if h.Live && len(h.Samples) > 0 {
			live = h
			v := int(h.Samples[len(h.Samples)-1].Online)
			tps, mspt = h.Samples[len(h.Samples)-1].TPS, h.Samples[len(h.Samples)-1].MSPT
			online = &v
		}
	}
	t.bucket.add(t.previous, s, r, online, n.maria.schemas.Load())
	if online != nil {
		t.bucket.addMinecraft(live)
		t.bucket.TickSamples++
		t.bucket.TPS += tps
		t.bucket.MSPT += mspt
	}
	n.addSchemaTimes(ctx, t, s)
	t.previous = s
	data, err := json.Marshal(t.bucket)
	if err != nil {
		return err
	}
	db := n.store.db
	if _, err = db.ExecContext(ctx, "DELETE FROM maria_analysis WHERE checked<=?", s.at.Add(-30*24*time.Hour).UnixMilli()); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "INSERT OR REPLACE INTO maria_analysis(instance,checked,report) VALUES(?,?,?)", n.maria.instance, t.bucket.Time, string(data))
	return err
}

type schemaTiming struct{ Statements, Timer uint64 }

// Only the digest's default schema and aggregate counters. Never query SQL text.
func (n *notifier) addSchemaTimes(ctx context.Context, t *analysisTracker, s analysisSample) {
	old := t.lastTimings
	t.lastTimings = nil
	snap := n.maria.schemas.Load()
	if snap == nil || !snap.Checked.Equal(s.at) || len(snap.Databases) == 0 || s.config["PERFORMANCE_SCHEMA"] != "ON" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := n.maria.db.QueryContext(ctx, `SELECT SCHEMA_NAME,SUM(COUNT_STAR),SUM(SUM_TIMER_WAIT)
 FROM performance_schema.events_statements_summary_by_digest WHERE SCHEMA_NAME IS NOT NULL
 GROUP BY BINARY SCHEMA_NAME,SCHEMA_NAME`)
	if err != nil {
		return
	}
	defer rows.Close()
	totals := map[string]schemaTiming{}
	for rows.Next() {
		var name string
		var v schemaTiming
		if rows.Scan(&name, &v.Statements, &v.Timer) != nil {
			return
		}
		if snap.Databases[name] != nil {
			totals[name] = v
		}
	}
	if rows.Err() != nil {
		return
	}
	t.lastTimings = totals
	elapsed := s.at.Sub(t.previous.at).Seconds()
	if elapsed <= 0 || elapsed > 90 || float64(s.uptime-t.previous.uptime)+3 < elapsed || !maps.Equal(s.config, t.previous.config) {
		return
	}
	if t.bucket.SQLBySchema == nil {
		t.bucket.SQLBySchema = map[string]schemaTiming{}
	}
	for name, v := range totals {
		prev, ok := old[name]
		if !ok || v.Statements <= prev.Statements || v.Timer <= prev.Timer {
			continue
		}
		delta := t.bucket.SQLBySchema[name]
		delta.Statements += v.Statements - prev.Statements
		delta.Timer += v.Timer - prev.Timer
		t.bucket.SQLBySchema[name] = delta
	}
}

func (n *notifier) handleAnalysis(w http.ResponseWriter, r *http.Request) {
	since := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	if raw := r.URL.Query().Get("since"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			writeError(w, 400, "Invalid history cursor.")
			return
		}
		since = max(since, v)
	}
	rows, err := n.store.db.QueryContext(r.Context(), "SELECT report FROM maria_analysis WHERE instance=? AND checked>=? ORDER BY checked", n.maria.instance, since)
	if err != nil {
		writeError(w, 500, "Analysis unavailable.")
		return
	}
	defer rows.Close()
	result := []json.RawMessage{}
	for rows.Next() {
		var data []byte
		if rows.Scan(&data) != nil || !json.Valid(data) {
			writeError(w, 500, "Unreadable analysis.")
			return
		}
		result = append(result, data)
	}
	if rows.Err() != nil {
		writeError(w, 500, "Incomplete analysis.")
		return
	}
	rows.Close()
	writeJSON(w, 200, result)
}
