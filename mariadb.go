package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-sql-driver/mysql"
)

type mariaMonitor struct {
	db     *sql.DB
	latest atomic.Pointer[mariaReport]
}

type mariaReport struct {
	Checked                             time.Time
	State                               string
	Latency                             float64
	Connections, Limit, Running, Uptime int64
	BufferUsed                          float64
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
		return "MariaDB · " + r.State
	}
	s := fmt.Sprintf("MariaDB · %s · %.1f ms · %d/%d connected · %d running · %.1f%% buffer used · up %s", r.State, r.Latency, r.Connections, r.Limit, r.Running, r.BufferUsed, (time.Duration(r.Uptime) * time.Second).String())
	if r.Window > 0 {
		s += fmt.Sprintf("\nLast %.0fs · %.1f queries/s · %d slow · %d failed connects · %d deadlocks · %d lock waits", r.Window, r.QPS, r.Slow, r.Failed, r.Deadlocks, r.Waits)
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
	return &mariaMonitor{db: db}
}

const mariaQuery = `SELECT VARIABLE_NAME, VARIABLE_VALUE, @@global.max_connections
FROM information_schema.GLOBAL_STATUS WHERE VARIABLE_NAME IN
('UPTIME','THREADS_CONNECTED','THREADS_RUNNING','QUESTIONS','SLOW_QUERIES','ABORTED_CONNECTS',
'INNODB_BUFFER_POOL_PAGES_TOTAL','INNODB_BUFFER_POOL_PAGES_FREE','INNODB_DEADLOCKS','INNODB_ROW_LOCK_WAITS')`

type mariaSample struct {
	at     time.Time
	values map[string]int64
	limit  int64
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
		var value int64
		if err = rows.Scan(&name, &value, &s.limit); err != nil {
			return s, err
		}
		s.values[strings.ToUpper(name)] = value
	}
	if err = rows.Err(); err != nil {
		return s, err
	}
	if len(s.values) != 10 || s.limit <= 0 || s.values["INNODB_BUFFER_POOL_PAGES_TOTAL"] <= 0 {
		return s, errors.New("incomplete status")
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
		r.State = "Check failed"
		var server *mysql.MySQLError
		if errors.As(err, &server) {
			r.State = fmt.Sprintf("Check failed (MariaDB error %d)", server.Number)
		}
		h.down.check(true, "MariaDB unavailable", r.State, emit)
		return r
	}
	v := s.values
	r.Latency = s.at.Sub(start).Seconds() * 1000
	r.Connections, r.Limit, r.Running, r.Uptime = v["THREADS_CONNECTED"], s.limit, v["THREADS_RUNNING"], v["UPTIME"]
	r.BufferUsed = 100 * (1 - float64(v["INNODB_BUFFER_POOL_PAGES_FREE"])/float64(v["INNODB_BUFFER_POOL_PAGES_TOTAL"]))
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
	r.QPS = float64(delta("QUESTIONS")) / elapsed
	r.Slow, r.Failed, r.Deadlocks, r.Waits = delta("SLOW_QUERIES"), delta("ABORTED_CONNECTS"), delta("INNODB_DEADLOCKS"), delta("INNODB_ROW_LOCK_WAITS")
	check(&h.slow, r.Slow >= 5, "slow queries", fmt.Sprintf("%d in %.0fs", r.Slow, elapsed))
	check(&h.contention, r.Waits >= 10 || r.Deadlocks > 0, "lock contention", fmt.Sprintf("%d waits and %d deadlocks in %.0fs", r.Waits, r.Deadlocks, elapsed))
	return r
}

func (n *notifier) monitorMaria(ctx context.Context) {
	m := n.maria
	defer m.db.Close()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	var h mariaHealth
	for {
		start := time.Now()
		s, err := m.read(ctx)
		if ctx.Err() != nil {
			return
		}
		report := h.observe(s, start, err, func(body string) { n.emit(ctx, "database", rand.Text(), body) })
		m.latest.Store(&report)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
