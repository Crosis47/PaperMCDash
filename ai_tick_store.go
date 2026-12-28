package main

import (
	"context"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"time"
)

const (
	defaultTickDays        = 90
	timingBatch            = 0
	capturedProfile        = 1
	profileCapacity        = 2048 // newest profiles retained without thinning
	profilesPerQuarterHour = 64
	compactTickBatch       = math.MaxUint32 - 1 // reserved marker, outside possible roster sizes
)

func (app *dashboard) tickDays() int {
	if app.tickHistoryDays == 0 {
		return defaultTickDays
	}
	return app.tickHistoryDays
}

func (app *dashboard) tickCutoff(now time.Time) int64 {
	return now.Add(-time.Duration(app.tickDays()) * 24 * time.Hour).UnixMilli()
}

type tickRecorder struct {
	last     tickReading
	updated  int64
	profiles map[int64]bool // true if a delayed spark window has arrived
}

func (a *assistant) tickAAD(kind int, stamp int64) []byte {
	return a.aad(fmt.Sprintf("ticks:%d:%d", kind, stamp))
}

// Match names inside encrypted samples. Do not persist a plaintext roster,
// player addresses or a reusable player index in the database.
func (a *assistant) playerMarker(name string) uint64 {
	digest := sha256.Sum256(a.aad("presence:" + strings.ToLower(name)))
	return binary.LittleEndian.Uint64(digest[:])
}

// Delta encode tick numbers and end times. Keep the original float64 duration
// so even ticks just above 50 ms remain distinguishable from those at budget.
func (a *assistant) packTicks(h healthReport, ticks []tickReading) []byte {
	b := make([]byte, 0, 32+10*len(ticks))
	b = binary.LittleEndian.AppendUint32(b, compactTickBatch)
	if h.Players == nil {
		b = binary.LittleEndian.AppendUint32(b, math.MaxUint32)
	} else {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(*h.Players)))
		for _, p := range *h.Players {
			b = binary.LittleEndian.AppendUint64(b, a.playerMarker(p.Name))
		}
	}
	var previous tickReading
	for _, t := range ticks {
		b = binary.AppendVarint(b, t.Number-previous.Number)
		b = binary.AppendVarint(b, t.Time-previous.Time)
		previous = t
		b = binary.LittleEndian.AppendUint64(b, math.Float64bits(t.MS))
	}
	return b
}

var errTickBatch = errors.New("invalid tick history")

func unpackTicks(b []byte, player *uint64, visit func(tickReading)) error {
	if len(b) < 4 {
		return errTickBatch
	}
	n := binary.LittleEndian.Uint32(b)
	b = b[4:]
	compact := n == compactTickBatch
	if compact {
		if len(b) < 4 {
			return errTickBatch
		}
		n = binary.LittleEndian.Uint32(b)
		b = b[4:]
	}
	match := player == nil
	if n != math.MaxUint32 {
		if uint64(n)*8 > uint64(len(b)) {
			return errTickBatch
		}
		for range n {
			if player != nil && binary.LittleEndian.Uint64(b) == *player {
				match = true
			}
			b = b[8:]
		}
	}
	if compact {
		if len(b) == 0 {
			return errTickBatch
		}
		if !match {
			return nil
		}
		var t tickReading
		for len(b) > 0 {
			dn, i := binary.Varint(b)
			if i <= 0 || dn <= 0 {
				return errTickBatch
			}
			dt, j := binary.Varint(b[i:])
			if j <= 0 || dt < 0 || len(b) < i+j+8 {
				return errTickBatch
			}
			t.Number += dn
			t.Time += dt
			t.MS = math.Float64frombits(binary.LittleEndian.Uint64(b[i+j:]))
			visit(t)
			b = b[i+j+8:]
		}
		return nil
	}
	// Earlier local builds used fixed-width triples with no format marker.
	if len(b) == 0 || len(b)%24 != 0 {
		return errTickBatch
	}
	if match {
		for len(b) > 0 {
			visit(tickReading{int64(binary.LittleEndian.Uint64(b)), int64(binary.LittleEndian.Uint64(b[8:])), math.Float64frombits(binary.LittleEndian.Uint64(b[16:]))})
			b = b[24:]
		}
	}
	return nil
}

// The live feed usually sends just two seconds of overlapping timings.
// Keep enough to bridge the five-second file cadence on a disconnect.
// Called with feed.mu held. These readings never change the browser feed.
func (feed *healthFeed) retainTicks(h healthReport) {
	ticks := h.Stats.Ticks
	if len(ticks) == 0 {
		return
	}
	prior := feed.historyTicks
	last := ticks[len(ticks)-1]
	if len(prior) > 0 && (h.Uptime < feed.direct.Uptime || last.Number < prior[len(prior)-1].Number) {
		prior = nil
	}
	for len(prior) > 0 && last.Time-prior[0].Time >= 12000 {
		prior = prior[1:]
	}
	for _, tick := range ticks {
		if len(prior) == 0 || tick.Number > prior[len(prior)-1].Number {
			prior = append(prior, tick)
		}
	}
	feed.historyTicks = prior[max(0, len(prior)-512):]
}

func (a *assistant) recordTickHistory(ctx context.Context) {
	c := a.app.console
	wake := make(chan struct{}, 1)
	c.feed.mu.Lock()
	c.feed.historyWake = wake
	c.feed.mu.Unlock()
	defer func() {
		c.feed.mu.Lock()
		c.feed.historyWake = nil
		c.feed.historyTicks = nil
		c.feed.mu.Unlock()
	}()
	timer := time.NewTimer(0)
	defer timer.Stop()
	var rec tickRecorder
	var revision string
	var failed bool
	collect := func(ctx context.Context, flush bool) error {
		a.mu.Lock()
		rev := a.cfg.Revision
		a.mu.Unlock()
		if rev != revision {
			rec = tickRecorder{}
			revision = rev
		}
		if rev == "" {
			return nil
		}
		// File reports normally span 12 seconds. Save them first so an
		// overlapping socket report cannot replace a longer file snapshot.
		file, _ := readHealth(c.pluginsDir)
		archive, _ := c.spikeArchive(time.Now())
		if err := a.saveTickBatch(ctx, &rec, rev, file, archive); err != nil {
			return err
		}
		// Drain the newest live readings before a restart or if files are unavailable.
		if !flush && file.Live && file.Stats != nil && len(file.Stats.Ticks) > 0 {
			return nil
		}
		c.feed.mu.Lock()
		direct := c.feed.direct
		if direct.Stats != nil && len(c.feed.historyTicks) > 0 {
			direct.Stats = &tickStats{Ticks: append([]tickReading(nil), c.feed.historyTicks...)}
		}
		c.feed.mu.Unlock()
		if direct.Stats == nil || len(direct.Samples) == 0 {
			return nil
		}
		// Socket timeout can occur after the 15s live indicator expires.
		age := time.Since(time.UnixMilli(direct.Samples[len(direct.Samples)-1].Time))
		if !direct.fresh() && (!flush || age < 0 || age > time.Minute) {
			return nil
		}
		return a.saveTickBatch(ctx, &rec, rev, direct, spikeArchive{})
	}
	for {
		flush := false
		select {
		case <-ctx.Done():
			// main waits for workers before closing SQLite. The request context is
			// already cancelled, so give the last transaction its own short deadline.
			final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			if err := collect(final, true); err != nil {
				log.Print("Cannot flush Ask AI tick history on shutdown.")
			}
			cancel()
			return
		case <-wake:
			flush = true
		case <-timer.C:
		}
		err := collect(ctx, flush)
		if err != nil && !failed && ctx.Err() == nil {
			log.Print("Cannot save Ask AI tick history. Check dashboard storage and encryption key.")
		}
		failed = err != nil
		timer.Reset(5 * time.Second)
	}
}

func (a *assistant) saveTickBatch(ctx context.Context, rec *tickRecorder, rev string, h healthReport, archive spikeArchive) error {
	var ticks []tickReading
	if h.Live && h.Stats != nil {
		ticks = h.Stats.Ticks
	}
	if len(ticks) == 0 && archive.Updated <= rec.updated {
		return nil
	}
	key, err := a.app.credentials.protector(ctx, false)
	if err != nil {
		return err
	}
	if rec.last.Time == 0 && len(ticks) > 0 {
		var stamp int64
		var payload []byte
		err = a.app.db.QueryRowContext(ctx, "SELECT stamp,payload FROM assistant_ticks WHERE scope=? AND kind=? ORDER BY stamp DESC LIMIT 1", a.scope, timingBatch).Scan(&stamp, &payload)
		if err == nil {
			plain, err := key.Open(nil, nil, payload, a.tickAAD(timingBatch, stamp))
			if err != nil {
				return err
			}
			if err = unpackTicks(plain, nil, func(t tickReading) { rec.last = t }); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	// Reconstructed tick wall times can drift a millisecond between overlapping
	// snapshots. Match sequence numbers as well, but allow a new server run.
	for len(ticks) > 0 && (ticks[0].Time <= rec.last.Time || ticks[0].Number == rec.last.Number && ticks[0].Time-rec.last.Time <= 5) {
		ticks = ticks[1:]
	}
	if len(ticks) == 0 && archive.Updated <= rec.updated {
		return nil
	}
	// Settings removal clears the archive. Never race it by writing old data back.
	a.mu.Lock()
	defer a.mu.Unlock()
	if rev == "" || rev != a.cfg.Revision {
		return nil
	}
	tx, err := a.app.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	put := func(kind int, stamp int64, plain []byte) error {
		payload := key.Seal(nil, nil, plain, a.tickAAD(kind, stamp))
		_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO assistant_ticks(scope,kind,stamp,payload) VALUES(?,?,?,?)", a.scope, kind, stamp, payload)
		return err
	}
	if len(ticks) > 0 {
		if err := put(timingBatch, ticks[len(ticks)-1].Time, a.packTicks(h, ticks)); err != nil {
			return err
		}
	}
	var seen map[int64]bool
	if archive.Updated > rec.updated {
		seen = map[int64]bool{}
		for _, s := range archive.Spikes {
			ready := s.Spark != nil && s.Spark.Background != nil
			seen[s.Time] = ready
			if previous, ok := rec.profiles[s.Time]; ok && previous == ready {
				continue
			}
			bounded := spikeEvidence([]spikeTick{s}, true)["ticks"].([]spikeTick)[0]
			raw, err := json.Marshal(bounded)
			if err != nil {
				return err
			}
			if err = put(capturedProfile, s.Time, raw); err != nil {
				return err
			}
		}

	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if len(ticks) > 0 {
		rec.last = ticks[len(ticks)-1]
	}
	if seen != nil {
		rec.updated = archive.Updated
		rec.profiles = seen
	}
	return nil
}

// Page through SQLite to release the single dashboard connection between
// batches, including when a provider searches the full retention window.
func (a *assistant) walkTicks(ctx context.Context, key cipher.AEAD, kind int, start, end int64, visit func([]byte) error) error {
	for start <= end {
		rows, err := a.app.db.QueryContext(ctx, "SELECT stamp,payload FROM assistant_ticks WHERE scope=? AND kind=? AND stamp BETWEEN ? AND ? ORDER BY stamp LIMIT 128", a.scope, kind, start, end)
		if err != nil {
			return err
		}
		count := 0
		for rows.Next() {
			var stamp int64
			var payload []byte
			if err = rows.Scan(&stamp, &payload); err != nil {
				break
			}
			var plain []byte
			if plain, err = key.Open(nil, nil, payload, a.tickAAD(kind, stamp)); err != nil {
				break
			}
			if err = visit(plain); err != nil {
				break
			}
			count++
			start = stamp + 1
		}
		rows.Close()
		if err != nil {
			return err
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if count < 128 {
			return nil
		}
	}
	return nil
}

// Bound stack storage independently of the timing series. Rank each
// 15-second slice first so a burst at the end of a quarter-hour cannot
// evict every earlier capture. Always keep the newest profiles per server.
func (app *dashboard) purgeTickHistory(ctx context.Context, now time.Time) error {
	// Keep transactions short on the shared SQLite connection, even if the
	// operator shortens retention by months or the dashboard was offline.
	for {
		result, err := app.db.ExecContext(ctx, `DELETE FROM assistant_ticks WHERE rowid IN (
     SELECT rowid FROM assistant_ticks WHERE stamp<? ORDER BY stamp LIMIT 2048
 )`, app.tickCutoff(now))
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected < 2048 {
			break
		}
	}
	// The partial index covers this grouping without reading profile payloads.
	// Re-rank only crowded intervals, not every stored profile, on each pass.
	rows, err := app.db.QueryContext(ctx, `SELECT scope, stamp / 900000
     FROM assistant_ticks WHERE kind=1
     GROUP BY scope, stamp / 900000 HAVING count(*)>?`, profilesPerQuarterHour)
	if err != nil {
		return err
	}
	type interval struct {
		scope  string
		number int64
	}
	var crowded []interval
	for rows.Next() {
		var b interval
		if err := rows.Scan(&b.scope, &b.number); err != nil {
			rows.Close()
			return err
		}
		crowded = append(crowded, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, b := range crowded {
		_, err = app.db.ExecContext(ctx, `WITH samples AS (
     SELECT rowid AS id, stamp,
         row_number() OVER (PARTITION BY stamp / 15000 ORDER BY stamp DESC) AS slice_rank
     FROM assistant_ticks WHERE scope=? AND kind=? AND stamp>=? AND stamp<?
 ), ranked AS (
     SELECT id, stamp, row_number() OVER (ORDER BY slice_rank, stamp DESC) AS bucket_rank
     FROM samples
 )
 DELETE FROM assistant_ticks WHERE rowid IN (
     SELECT id FROM ranked WHERE bucket_rank>? AND stamp<(
         SELECT stamp FROM assistant_ticks WHERE scope=? AND kind=?
         ORDER BY stamp DESC LIMIT 1 OFFSET ?
     )
 )`, b.scope, capturedProfile, b.number*900000, (b.number+1)*900000, profilesPerQuarterHour, b.scope, capturedProfile, profileCapacity-1)
		if err != nil {
			return err
		}
	}
	return nil
}
