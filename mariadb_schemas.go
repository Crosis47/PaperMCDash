package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"time"
)

// Only enumerate schemas visible through the monitor account's grants.
// Performance Schema can expose other names, so never add entries from it.
const schemaSizes = `SELECT s.SCHEMA_NAME, COUNT(t.TABLE_NAME),
 COALESCE(SUM(t.TABLE_ROWS),0), COALESCE(SUM(t.DATA_LENGTH),0), COALESCE(SUM(t.INDEX_LENGTH),0)
 FROM information_schema.SCHEMATA s LEFT JOIN information_schema.TABLES t
 ON BINARY s.SCHEMA_NAME=BINARY t.TABLE_SCHEMA AND t.TABLE_TYPE IN ('BASE TABLE','SYSTEM VERSIONED')
 WHERE LOWER(s.SCHEMA_NAME) NOT IN ('mysql','information_schema','performance_schema','sys')
 GROUP BY BINARY s.SCHEMA_NAME,s.SCHEMA_NAME`

const schemaIO = `SELECT OBJECT_SCHEMA,SUM(COUNT_READ),SUM(COUNT_WRITE)
 FROM performance_schema.table_io_waits_summary_by_table
 WHERE OBJECT_TYPE='TABLE' GROUP BY BINARY OBJECT_SCHEMA,OBJECT_SCHEMA`

type schemaStats struct {
	Tables, Rows, Data, Index int64
	Reads, Writes             *float64
}
type schemaSnapshot struct {
	Checked   time.Time
	Databases map[string]*schemaStats
	Notice    string
}
type ioTotals struct{ reads, writes int64 }
type schemaSampler struct {
	checked  time.Time
	uptime   int64
	counters map[string]ioTotals
}

func (m *mariaMonitor) schemaSnapshot(ctx context.Context, tracker *schemaSampler, report mariaReport) schemaSnapshot {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	snap := schemaSnapshot{Checked: report.Checked, Databases: make(map[string]*schemaStats)}
	if err := m.sizes(ctx, snap.Databases); err != nil {
		state, _ := mariaFailure(err)
		return schemaSnapshot{Checked: report.Checked, Notice: "Database inventory unavailable. " + state}
	}
	if len(snap.Databases) == 0 {
		snap.Notice = "No application databases visible. Check the monitoring account’s per-database grants."
		*tracker = schemaSampler{}
		return snap
	}
	counters, err := m.ioCounters(ctx, snap.Databases)
	if err != nil {
		snap.Notice = "Activity unavailable. Check Performance Schema and SELECT on its table I/O summary."
		*tracker = schemaSampler{}
		return snap
	}
	if len(counters) == 0 {
		snap.Notice = "No table I/O counters reported. Check Performance Schema instrumentation or wait for table activity."
	}
	tracker.apply(snap, report.Uptime, counters)
	return snap
}

func (m *mariaMonitor) sizes(ctx context.Context, result map[string]*schemaStats) error {
	rows, err := m.db.QueryContext(ctx, schemaSizes)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var stat schemaStats
		if err := rows.Scan(&name, &stat.Tables, &stat.Rows, &stat.Data, &stat.Index); err != nil {
			return err
		}
		result[name] = &stat
	}
	return rows.Err()
}

func (m *mariaMonitor) ioCounters(ctx context.Context, visible map[string]*schemaStats) (map[string]ioTotals, error) {
	rows, err := m.db.QueryContext(ctx, schemaIO)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := make(map[string]ioTotals)
	for rows.Next() {
		var name string
		var t ioTotals
		if err := rows.Scan(&name, &t.reads, &t.writes); err != nil {
			return nil, err
		}
		if visible[name] != nil {
			totals[name] = t
		}
	}
	return totals, rows.Err()
}

func (s *schemaSampler) apply(snap schemaSnapshot, uptime int64, totals map[string]ioTotals) {
	seconds := snap.Checked.Sub(s.checked).Seconds()
	if seconds > 0 && seconds < 90 && float64(uptime-s.uptime)+3 >= seconds {
		for name, t := range totals {
			old, ok := s.counters[name]
			if !ok || t.reads < old.reads || t.writes < old.writes {
				continue
			}
			reads, writes := float64(t.reads-old.reads)/seconds, float64(t.writes-old.writes)/seconds
			snap.Databases[name].Reads = &reads
			snap.Databases[name].Writes = &writes
		}
	}
	*s = schemaSampler{snap.Checked, uptime, totals}
}

func (n *notifier) saveSchemas(ctx context.Context, snap schemaSnapshot) error {
	tx, err := n.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM maria_schemas WHERE checked<=?", snap.Checked.Add(-24*time.Hour).UnixMilli()); err != nil {
		return err
	}
	for name, s := range snap.Databases {
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO maria_schemas(instance,name,checked,stats) VALUES(?,?,?,?)", n.maria.instance, name, snap.Checked.UnixMilli(), string(data)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (n *notifier) sampleSchemas(ctx context.Context, t *schemaSampler, r mariaReport) {
	snap := n.maria.schemaSnapshot(ctx, t, r)
	if err := n.saveSchemas(ctx, snap); err != nil {
		log.Print("Could not save per-database history")
		snap.Notice += " History storage unavailable."
	}
	n.maria.schemas.Store(&snap)
}

func (n *notifier) handleSchemas(w http.ResponseWriter, r *http.Request) {
	snap := n.maria.schemas.Load()
	name := r.URL.Query().Get("name")
	if name == "" {
		writeJSON(w, 200, snap)
		return
	}
	if snap == nil || snap.Databases[name] == nil {
		writeError(w, 404, "Database unavailable.")
		return
	}
	rows, err := n.store.db.QueryContext(r.Context(), "SELECT checked,stats FROM maria_schemas WHERE instance=? AND name=? AND checked>? ORDER BY checked", n.maria.instance, name, time.Now().Add(-24*time.Hour).UnixMilli())
	if err != nil {
		writeError(w, 500, "Database history unavailable.")
		return
	}
	defer rows.Close()
	type point struct {
		Time int64
		schemaStats
	}
	result := []point{}
	for rows.Next() {
		var p point
		var data []byte
		if rows.Scan(&p.Time, &data) != nil || json.Unmarshal(data, &p.schemaStats) != nil {
			writeError(w, 500, "Unreadable database history.")
			return
		}
		result = append(result, p)
	}
	if rows.Err() != nil {
		writeError(w, 500, "Database history interrupted.")
		return
	}
	rows.Close()
	writeJSON(w, 200, result)
}
