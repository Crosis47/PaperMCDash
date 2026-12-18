package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"time"
)

// Limit collection to numeric counters and explicitly selected, non-secret settings.
const analysisSQL = `SELECT VARIABLE_NAME, VARIABLE_VALUE FROM information_schema.GLOBAL_VARIABLES WHERE VARIABLE_NAME IN
('INNODB_ADAPTIVE_HASH_INDEX','INNODB_BUFFER_POOL_SIZE','LONG_QUERY_TIME','PERFORMANCE_SCHEMA','TABLE_OPEN_CACHE','INNODB_FLUSH_LOG_AT_TRX_COMMIT','MAX_CONNECTIONS')
UNION ALL SELECT VARIABLE_NAME, VARIABLE_VALUE FROM information_schema.GLOBAL_STATUS WHERE VARIABLE_NAME IN
('INNODB_ADAPTIVE_HASH_HASH_SEARCHES','INNODB_ADAPTIVE_HASH_NON_HASH_SEARCHES','INNODB_BUFFER_POOL_READS','INNODB_BUFFER_POOL_READ_REQUESTS','QUESTIONS','SLOW_QUERIES')`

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
	if players != nil {
		b.PlayerSamples++
		b.Players += *players
	}
	elapsed := s.at.Sub(prev.at).Seconds()
	if elapsed <= 0 || elapsed > 90 || float64(s.uptime-prev.uptime)+3 < elapsed || !maps.Equal(prev.config, s.config) {
		return
	}
	for _, pair := range [][2]string{
		{"QUESTIONS", "SLOW_QUERIES"}, {"Statements", "Timer"},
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
	previous analysisSample
	bucket   analysisBucket
}

func (n *notifier) collectAnalysis(ctx context.Context, t *analysisTracker, r mariaReport) error {
	s, err := n.maria.analysisSample(ctx, r)
	if err != nil {
		return err
	}
	var online *int
	if n.console != nil {
		h, _ := n.console.currentHealth()
		if h.Live && len(h.Samples) > 0 {
			v := int(h.Samples[len(h.Samples)-1].Online)
			online = &v
		}
	}
	t.bucket.add(t.previous, s, r, online, n.maria.schemas.Load())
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
