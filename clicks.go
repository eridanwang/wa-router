package main

import (
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// click is one row of the click log. Clicks that are not tests also feed
// the hourly aggregates behind every chart.
type click struct {
	ts       int64 // Unix seconds
	siteID   int64
	numberID int64 // 0 when Unavailable
	kind     int
	test     bool
	visitor  int64
	country  string
	device   int
	app      int
	channel  string
	referrer string
}

const (
	queueSize  = 65536
	batchSize  = 500
	flushEvery = time.Second
	// capPerDay is how many distinct channel tags, and separately how many
	// referring hosts, each site stores by name per UTC day; later new
	// values count as otherValue. This bounds what one day adds to main.db,
	// but the hourly rows are kept forever, so main.db still grows with
	// traffic and with the variety of tags and referrers.
	capPerDay  = 200
	otherValue = "(other)"
)

// Dimensions of agg_dim.
const (
	dimCountry  = 1
	dimDevice   = 2
	dimApp      = 3
	dimChannel  = 4
	dimReferrer = 5
)

// clickWriter takes clicks from the link handler without ever blocking it
// and writes them in batches, every second or every 500 clicks: rows to
// clicks.db and aggregate increments to main.db, one transaction each.
type clickWriter struct {
	st       *store
	every    time.Duration
	queue    chan click
	quit     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
	stopped  atomic.Bool
	dropped  atomic.Int64 // clicks lost because the queue was full
	failures atomic.Int64 // failed batch writes since start
	lastErr  atomic.Pointer[writeError]
	loggedAt time.Time // last failure written to the log; only the writer goroutine uses it
	caps     map[capKey]map[string]struct{}
	capsDay  int64
}

type writeError struct {
	at  time.Time
	msg string
}

type capKey struct {
	siteID int64
	day    int64 // UTC day number
	dim    int
}

type hourlyKey struct {
	hour, siteID, numberID int64
	kind                   int
}

type dimKey struct {
	dim                    int
	hour, siteID, numberID int64
	value                  string
}

func newClickWriter(st *store, every time.Duration) *clickWriter {
	if every <= 0 {
		every = flushEvery
	}
	return &clickWriter{
		st:    st,
		every: every,
		queue: make(chan click, queueSize),
		quit:  make(chan struct{}),
		done:  make(chan struct{}),
		caps:  map[capKey]map[string]struct{}{},
	}
}

// add queues a click. It never blocks: when the queue is full the click is
// dropped and counted.
func (w *clickWriter) add(c click) {
	if w.stopped.Load() {
		w.dropped.Add(1)
		return
	}
	select {
	case w.queue <- c:
	default:
		w.dropped.Add(1)
	}
}

func (w *clickWriter) run() {
	defer close(w.done)
	t := time.NewTicker(w.every)
	defer t.Stop()
	batch := make([]click, 0, batchSize)
	flush := func() {
		if len(batch) > 0 {
			w.flush(batch)
			batch = batch[:0]
		}
	}
	for {
		select {
		case c := <-w.queue:
			batch = append(batch, c)
			if len(batch) >= batchSize {
				flush()
			}
		case <-t.C:
			flush()
		case <-w.quit:
			for {
				select {
				case c := <-w.queue:
					batch = append(batch, c)
					if len(batch) >= batchSize {
						flush()
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

// stop writes every queued click and returns once the writer has finished.
func (w *clickWriter) stop() {
	w.stopOnce.Do(func() {
		w.stopped.Store(true)
		close(w.quit)
	})
	<-w.done
}

// flush writes one batch. A failure loses that batch only; the click log and
// the aggregates are written independently, so one database failing does
// not cost the other its data.
func (w *clickWriter) flush(batch []click) {
	defer func() {
		if v := recover(); v != nil {
			w.fail(fmt.Errorf("panic while writing clicks: %v", v))
		}
	}()
	if err := w.writeLog(batch); err != nil {
		w.fail(fmt.Errorf("click log: %w", err))
	}
	if err := w.writeAggregates(batch); err != nil {
		w.fail(fmt.Errorf("statistics: %w", err))
	}
}

func (w *clickWriter) fail(err error) {
	w.failures.Add(1)
	now := time.Now()
	w.lastErr.Store(&writeError{at: now, msg: err.Error()})
	if now.Sub(w.loggedAt) >= time.Minute { // at most one log line per minute
		w.loggedAt = now
		log.Printf("write failed (%d failures since start): %v", w.failures.Load(), err)
	}
}

func (w *clickWriter) writeLog(batch []click) error {
	if w.st.clicksW == nil {
		return fmt.Errorf("clicks.db is not open: %v", w.st.clicksErr)
	}
	tx, err := w.st.clicksW.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() // does nothing after Commit
	stmt, err := tx.Prepare(`INSERT INTO clicks (ts, site_id, number_id, kind, test, visitor, country, device, app, channel, referrer)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, c := range batch {
		var num any
		if c.numberID != 0 {
			num = c.numberID
		}
		if _, err := stmt.Exec(c.ts, c.siteID, num, c.kind, c.test, c.visitor, c.country, c.device, c.app, c.channel, c.referrer); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (w *clickWriter) writeAggregates(batch []click) error {
	hourly := map[hourlyKey]int64{}
	dims := map[dimKey]int64{}
	for _, c := range batch {
		if c.test {
			continue
		}
		hour, day := c.ts/3600, c.ts/86400
		hourly[hourlyKey{hour, c.siteID, c.numberID, c.kind}]++
		for _, d := range [...]struct {
			dim   int
			value string
		}{
			{dimCountry, c.country},
			{dimDevice, deviceNames[c.device]},
			{dimApp, appNames[c.app]},
			{dimChannel, w.capped(c.siteID, day, dimChannel, c.channel)},
			{dimReferrer, w.capped(c.siteID, day, dimReferrer, c.referrer)},
		} {
			dims[dimKey{d.dim, hour, c.siteID, c.numberID, d.value}]++
		}
	}
	if len(hourly) == 0 {
		return nil
	}
	tx, err := w.st.mainW.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	hs, err := tx.Prepare(`INSERT INTO agg_hourly (hour, site_id, number_id, kind, n) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (hour, site_id, number_id, kind) DO UPDATE SET n = n + excluded.n`)
	if err != nil {
		return err
	}
	defer hs.Close()
	for k, n := range hourly {
		if _, err := hs.Exec(k.hour, k.siteID, k.numberID, k.kind, n); err != nil {
			return err
		}
	}
	ds, err := tx.Prepare(`INSERT INTO agg_dim (dim, hour, site_id, number_id, value, n) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (dim, hour, site_id, number_id, value) DO UPDATE SET n = n + excluded.n`)
	if err != nil {
		return err
	}
	defer ds.Close()
	for k, n := range dims {
		if _, err := ds.Exec(k.dim, k.hour, k.siteID, k.numberID, k.value, n); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// capped returns the value to aggregate for a channel tag or referring host:
// the value itself while the site has fewer than capPerDay distinct values
// for that dimension on that UTC day, otherValue for any later new one.
func (w *clickWriter) capped(siteID, day int64, dim int, v string) string {
	if v == "" {
		return ""
	}
	if day > w.capsDay {
		for k := range w.caps {
			if k.day < day-1 {
				delete(w.caps, k)
			}
		}
		w.capsDay = day
	}
	k := capKey{siteID, day, dim}
	set, ok := w.caps[k]
	if !ok {
		set = w.storedValues(k)
		w.caps[k] = set
	}
	if _, ok := set[v]; ok {
		return v
	}
	if len(set) >= capPerDay {
		return otherValue
	}
	set[v] = struct{}{}
	return v
}

// storedValues reads the values main.db already holds for a site, dimension
// and UTC day, so the cap survives a restart.
func (w *clickWriter) storedValues(k capKey) map[string]struct{} {
	set := map[string]struct{}{}
	rows, err := w.st.mainR.Query(`SELECT DISTINCT value FROM agg_dim
		WHERE dim = ? AND hour >= ? AND hour < ? AND site_id = ? AND value NOT IN ('', ?)`,
		k.dim, k.day*24, (k.day+1)*24, k.siteID, otherValue)
	if err != nil {
		return set
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		if rows.Scan(&v) == nil {
			set[v] = struct{}{}
		}
	}
	return set
}
