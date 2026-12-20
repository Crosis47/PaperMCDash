package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"
)

type mariaMonitor struct {
	schemas  atomic.Pointer[schemaSnapshot]
	instance string
	db       *sql.DB
	latest   atomic.Pointer[mariaReport]
}

type mariaReport struct {
	Reads, Requests                     int64
	HasReads                            bool
	Checked                             time.Time
	State                               string
	Latency                             float64
	Connections, Limit, Running, Uptime int64
	BufferUsed                          float64
	HasBuffer, HasLocks                 bool
	Window                              float64
	QPS                                 float64
	Slow, Failed, Deadlocks, Waits      int64
	Issues                              []string
}

func (m *mariaMonitor) summary() string {
	if m == nil {
		return "MariaDB monitoring is disabled."
	}
	r := m.latest.Load()
	if r == nil {
		return "MariaDB · Waiting for first check"
	}
	if time.Since(r.Checked) > 45*time.Second {
		return "MariaDB · Monitoring stale"
	}
	if r.Limit == 0 {
		return strings.Join(append([]string{"MariaDB", r.State}, r.Issues...), " · ")
	}
	s := fmt.Sprintf("MariaDB · %s · %.1f ms · %d/%d connected · %d running · up %s", r.State, r.Latency, r.Connections, r.Limit, r.Running, (time.Duration(r.Uptime) * time.Second).String())
	if r.HasBuffer {
		s += fmt.Sprintf(" · %.1f%% buffer used", r.BufferUsed)
	}
	if r.Window > 0 {
		s += fmt.Sprintf("\nLast %.0fs · %.1f queries/s · %d slow · %d failed connects", r.Window, r.QPS, r.Slow, r.Failed)
		if r.HasLocks {
			s += fmt.Sprintf(" · %d deadlocks · %d lock waits", r.Deadlocks, r.Waits)
		}
	}
	return s
}

func mariaFromEnv() *mariaMonitor {
	host := strings.TrimSpace(os.Getenv("PPU_MARIADB_HOST"))
	if host == "" {
		return nil
	}
	port, err := strconv.Atoi(envOr("PPU_MARIADB_PORT", "3306"))
	c := mysql.NewConfig()
	c.User = os.Getenv("PPU_MARIADB_USERNAME")
	c.Passwd = os.Getenv("PPU_MARIADB_PASSWORD")
	tls, terr := strconv.ParseBool(envOr("PPU_MARIADB_TLS", "false"))
	if err != nil || port < 1 || port > 65535 || terr != nil || c.User == "" || c.Passwd == "" {
		log.Print("MariaDB monitoring disabled. Check PPU_MARIADB_PORT, USERNAME, PASSWORD and TLS settings.")
		return nil
	}
	c.Net = "tcp"
	c.Addr = net.JoinHostPort(host, strconv.Itoa(port))
	if tls {
		c.TLSConfig = "true"
	}
	c.Timeout = 3 * time.Second
	connector, err := mysql.NewConnector(c)
	if err != nil {
		log.Print("MariaDB monitoring disabled. Invalid connection settings.")
		return nil
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(30 * time.Minute)
	return &mariaMonitor{db: db, instance: fmt.Sprintf("%x", sha256.Sum256([]byte(c.Addr)))}
}

const mariaQuery = `SELECT VARIABLE_NAME, VARIABLE_VALUE, @@global.max_connections
FROM information_schema.GLOBAL_STATUS WHERE VARIABLE_NAME IN
('UPTIME','THREADS_CONNECTED','THREADS_RUNNING','QUESTIONS','SLOW_QUERIES','ABORTED_CONNECTS',
'INNODB_BUFFER_POOL_PAGES_TOTAL','INNODB_BUFFER_POOL_PAGES_FREE','INNODB_DEADLOCKS','INNODB_ROW_LOCK_WAITS',
'INNODB_BUFFER_POOL_READS','INNODB_BUFFER_POOL_READ_REQUESTS')`

type mariaSample struct {
	at     time.Time
	values map[string]int64
	limit  int64
}

var errMariaStatus = errors.New("required status counters missing")
var errMariaValue = errors.New("invalid status value")

// Raw driver errors can include hostnames, usernames and server messages.
func mariaFailure(err error) (string, string) {
	var server *mysql.MySQLError
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var network net.Error
	switch {
	case errors.As(err, &server):
		switch server.Number {
		case 1045, 1130, 1698:
			return fmt.Sprintf("Access denied (%d)", server.Number), "Check the monitoring credentials and allowed client host."
		case 1040, 1203:
			return fmt.Sprintf("Connection limit (%d)", server.Number), "Check server and account connection limits."
		}
		return fmt.Sprintf("MariaDB error %d", server.Number), "Check the server log for this error code."
	case errors.As(err, &dns):
		return "DNS lookup failed", "Check PPU_MARIADB_HOST and the dashboard container’s network."
	case errors.Is(err, syscall.ECONNREFUSED):
		return "Connection refused", "Check the host, port and MariaDB listener."
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return "Host unreachable", "Check container networking and routing."
	case errors.As(err, &cert):
		return "TLS verification failed", "Check the server certificate, hostname and trusted CA."
	case errors.Is(err, mysql.ErrNoTLS):
		return "TLS unsupported", "Check TLS support on the database server."
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return "Check timed out", "Check routing, firewall rules and database load."
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, mysql.ErrInvalidConn), errors.Is(err, syscall.ECONNRESET):
		return "Connection closed", "Check the database port, TLS settings and server log."
	case errors.Is(err, errMariaStatus):
		return "Status incomplete", "Check GLOBAL_STATUS availability and the MariaDB version."
	case errors.Is(err, errMariaValue):
		return "Invalid status value", "Check the MariaDB status counters."
	default:
		return "Database check failed", "Check the database endpoint, authentication method and server log."
	}
}

func (m *mariaMonitor) read(ctx context.Context) (mariaSample, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s := mariaSample{values: make(map[string]int64)}
	rows, err := m.db.QueryContext(ctx, mariaQuery)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var value sql.NullInt64
		if err = rows.Scan(&name, &value, &s.limit); err != nil {
			return s, errMariaValue
		}
		if value.Valid {
			s.values[strings.ToUpper(name)] = value.Int64
		}
	}
	if err = rows.Err(); err != nil {
		return s, err
	}
	for _, key := range []string{"UPTIME", "THREADS_CONNECTED", "THREADS_RUNNING", "QUESTIONS", "SLOW_QUERIES", "ABORTED_CONNECTS"} {
		if _, ok := s.values[key]; !ok || s.limit <= 0 {
			return s, errMariaStatus
		}
	}
	s.at = time.Now()
	return s, nil
}

type mariaHealth struct {
	prev                                      mariaSample
	down, latency, capacity, slow, contention thresholdAlert
}

// An unavailable sample breaks a streak but cannot establish recovery.
func interruptMariaChecks(checks ...*thresholdAlert) {
	for _, check := range checks {
		if !check.fired {
			check.count = 0
		}
	}
}

func (h *mariaHealth) observe(s mariaSample, start time.Time, err error, emit func(string)) mariaReport {
	r := mariaReport{Checked: time.Now(), State: "Healthy"}
	if err != nil {
		interruptMariaChecks(&h.latency, &h.capacity, &h.slow, &h.contention)
		state, hint := mariaFailure(err)
		r.State, r.Issues = state, []string{hint}
		h.down.check(true, "MariaDB availability", state+" · "+hint, emit)
		return r
	}
	v := s.values
	r.Latency = s.at.Sub(start).Seconds() * 1000
	r.Connections, r.Limit, r.Running, r.Uptime = v["THREADS_CONNECTED"], s.limit, v["THREADS_RUNNING"], v["UPTIME"]
	total := v["INNODB_BUFFER_POOL_PAGES_TOTAL"]
	if free, ok := v["INNODB_BUFFER_POOL_PAGES_FREE"]; ok && total > 0 && free <= total {
		r.HasBuffer = true
		r.BufferUsed = 100 * (1 - float64(free)/float64(total))
	} else {
		r.Issues = append(r.Issues, "Buffer pool unavailable")
		r.State = "Partial"
	}
	hasLocks := func(values map[string]int64) bool {
		_, deadlocks := values["INNODB_DEADLOCKS"]
		_, waits := values["INNODB_ROW_LOCK_WAITS"]
		return deadlocks && waits
	}
	if !hasLocks(v) {
		r.Issues = append(r.Issues, "Lock counters unavailable")
		r.State = "Partial"
		interruptMariaChecks(&h.contention)
	}
	h.down.check(false, "MariaDB availability", fmt.Sprintf("%.1f ms", r.Latency), emit)
	check := func(a *thresholdAlert, high bool, label, value string) {
		if high {
			r.Issues = append(r.Issues, label)
			r.State = "Warning"
		}
		a.check(high, "MariaDB "+label, value, emit)
	}
	check(&h.latency, r.Latency >= 200, "high latency", fmt.Sprintf("%.1f ms", r.Latency))
	check(&h.capacity, float64(r.Connections) >= 0.9*float64(s.limit), "connection pressure", fmt.Sprintf("%d/%d connections", r.Connections, s.limit))
	p := h.prev
	h.prev = s
	if p.at.IsZero() {
		return r
	}
	elapsed := s.at.Sub(p.at).Seconds()
	if r.Uptime < p.values["UPTIME"] || float64(r.Uptime-p.values["UPTIME"])+3 < elapsed {
		interruptMariaChecks(&h.slow, &h.contention)
		emit(fmt.Sprintf("MariaDB restart detected · uptime %ds", r.Uptime))
		return r
	}
	if elapsed <= 0 || elapsed > 25 {
		interruptMariaChecks(&h.slow, &h.contention)
		return r
	}
	delta := func(key string) int64 { return max(0, v[key]-p.values[key]) }
	r.Window = elapsed
	reads, ok1 := v["INNODB_BUFFER_POOL_READS"]
	requests, ok2 := v["INNODB_BUFFER_POOL_READ_REQUESTS"]
	oldReads, ok3 := p.values["INNODB_BUFFER_POOL_READS"]
	oldRequests, ok4 := p.values["INNODB_BUFFER_POOL_READ_REQUESTS"]
	if ok1 && ok2 && ok3 && ok4 && reads >= oldReads && requests >= oldRequests {
		r.HasReads = true
		r.Reads, r.Requests = reads-oldReads, requests-oldRequests
	}
	r.QPS = float64(delta("QUESTIONS")) / elapsed
	r.Slow, r.Failed, r.Deadlocks, r.Waits = delta("SLOW_QUERIES"), delta("ABORTED_CONNECTS"), delta("INNODB_DEADLOCKS"), delta("INNODB_ROW_LOCK_WAITS")
	check(&h.slow, r.Slow >= 5, "slow queries", fmt.Sprintf("%d in %.0fs", r.Slow, elapsed))
	r.HasLocks = hasLocks(v) && hasLocks(p.values)
	if !r.HasLocks {
		return r
	}
	check(&h.contention, r.Waits >= 10 || r.Deadlocks > 0, "lock contention", fmt.Sprintf("%d waits and %d deadlocks in %.0fs", r.Waits, r.Deadlocks, elapsed))
	return r
}

func (n *notifier) recordMaria(ctx context.Context, r mariaReport) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	db := n.store.db
	if _, err = db.ExecContext(ctx, "DELETE FROM maria_history WHERE checked<=?", r.Checked.Add(-24*time.Hour).UnixMilli()); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "INSERT OR REPLACE INTO maria_history(instance,checked,report) VALUES(?,?,?)", n.maria.instance, r.Checked.UnixMilli(), string(data))
	return err
}

func (n *notifier) mariaHistory(w http.ResponseWriter, r *http.Request) {
	since := time.Now().Add(-24 * time.Hour).UnixMilli()
	if raw := r.URL.Query().Get("since"); raw != "" {
		cursor, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			writeError(w, 400, "Invalid history cursor.")
			return
		}
		since = max(since, cursor)
	}
	rows, err := n.store.db.QueryContext(r.Context(), "SELECT report FROM maria_history WHERE instance=? AND checked>? ORDER BY checked", n.maria.instance, since)
	if err != nil {
		writeError(w, 500, "Database history unavailable.")
		return
	}
	defer rows.Close()
	reports := []json.RawMessage{}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil || !json.Valid(data) {
			writeError(w, 500, "Could not read database history.")
			return
		}
		reports = append(reports, data)
	}
	if rows.Err() != nil {
		writeError(w, 500, "Database history interrupted.")
		return
	}
	rows.Close()
	writeJSON(w, 200, reports)
}

func (n *notifier) monitorMaria(ctx context.Context) {
	m := n.maria
	defer m.db.Close()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	var h mariaHealth
	var schemas schemaSampler
	var analysis analysisTracker
	var lastInventory time.Time
	for {
		start := time.Now()
		s, err := m.read(ctx)
		if ctx.Err() != nil {
			return
		}
		report := h.observe(s, start, err, func(body string) { n.emit(ctx, "database", rand.Text(), body) })
		m.latest.Store(&report)
		if err := n.recordMaria(ctx, report); err != nil && ctx.Err() == nil {
			log.Print("Could not save MariaDB health history")
		}
		n.live.publish("database")
		if (n.auth != nil || n.basic) && report.Limit > 0 && start.Sub(lastInventory) >= 55*time.Second {
			lastInventory = start
			n.sampleSchemas(ctx, &schemas, report)
			if err := n.collectAnalysis(ctx, &analysis, report); err != nil && ctx.Err() == nil {
				log.Print("MariaDB performance analysis sample unavailable")
			}
			n.live.publish("schemas")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
