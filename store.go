package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, registered as "sqlite"
)

// store owns the two SQLite files. Each has one writer connection, so writes
// never wait on each other inside the process, and a small read-only pool.
type store struct {
	mainW, mainR     *sql.DB
	clicksW, clicksR *sql.DB
	mainPath         string
	clicksPath       string
	// clicksErr is set when clicks.db could not be opened. Links and the
	// hourly statistics keep working; only the click log is missing.
	clicksErr error
}

// Schema steps, applied in order; PRAGMA user_version records how many have
// run. New steps are appended; a published step never changes.
var mainMigrations = []string{`
CREATE TABLE settings (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE sites (
  id           INTEGER PRIMARY KEY,
  slug         TEXT    NOT NULL,             -- lowercase
  name         TEXT    NOT NULL,
  enabled      INTEGER NOT NULL DEFAULT 1,
  message      TEXT    NOT NULL DEFAULT '',  -- preset message
  fallback_url TEXT    NOT NULL DEFAULT '',
  epoch        INTEGER NOT NULL DEFAULT 1,   -- +1 forgets every visitor of the site
  created_at   INTEGER NOT NULL,
  deleted_at   INTEGER                       -- soft delete keeps statistics labelled
);
CREATE UNIQUE INDEX sites_live_slug ON sites(slug) WHERE deleted_at IS NULL;

CREATE TABLE numbers (
  id          INTEGER PRIMARY KEY,
  site_id     INTEGER NOT NULL REFERENCES sites(id),
  phone       TEXT    NOT NULL,              -- digits with country code, 8-15
  label       TEXT    NOT NULL,
  weight      INTEGER NOT NULL DEFAULT 1,    -- 1-100
  enabled     INTEGER NOT NULL DEFAULT 1,
  hours_start INTEGER,                       -- minutes after midnight; NULL = all day
  hours_end   INTEGER,
  created_at  INTEGER NOT NULL,
  deleted_at  INTEGER
);
CREATE UNIQUE INDEX numbers_live_phone ON numbers(site_id, phone) WHERE deleted_at IS NULL;

CREATE TABLE agg_hourly (
  hour      INTEGER NOT NULL,                -- Unix time / 3600 (UTC)
  site_id   INTEGER NOT NULL,
  number_id INTEGER NOT NULL,                -- 0 = no number (Unavailable)
  kind      INTEGER NOT NULL,                -- 1 new, 2 returning, 3 reassigned, 4 unavailable
  n         INTEGER NOT NULL,
  PRIMARY KEY (hour, site_id, number_id, kind)
) WITHOUT ROWID;

CREATE TABLE agg_dim (
  dim       INTEGER NOT NULL,                -- 1 country, 2 device, 3 app, 4 channel, 5 referrer
  hour      INTEGER NOT NULL,
  site_id   INTEGER NOT NULL,
  number_id INTEGER NOT NULL,
  value     TEXT    NOT NULL,
  n         INTEGER NOT NULL,
  PRIMARY KEY (dim, hour, site_id, number_id, value)
) WITHOUT ROWID;
`}

var clicksMigrations = []string{`
CREATE TABLE clicks (
  id        INTEGER PRIMARY KEY,
  ts        INTEGER NOT NULL,                -- Unix seconds (UTC)
  site_id   INTEGER NOT NULL,
  number_id INTEGER,                         -- NULL when Unavailable
  kind      INTEGER NOT NULL,
  test      INTEGER NOT NULL DEFAULT 0,
  visitor   INTEGER NOT NULL DEFAULT 0,      -- random id from the memory cookie; 0 = none
  country   TEXT    NOT NULL DEFAULT '',
  device    INTEGER NOT NULL,
  app       INTEGER NOT NULL,
  channel   TEXT    NOT NULL DEFAULT '',
  referrer  TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX clicks_ts ON clicks(ts);
CREATE INDEX clicks_site_ts ON clicks(site_id, ts);
`}

// openStore opens main.db, which must work, and clicks.db, whose failure is
// recorded in clicksErr instead of stopping the program.
func openStore(dir string) (*store, error) {
	s := &store{
		mainPath:   filepath.Join(dir, "main.db"),
		clicksPath: filepath.Join(dir, "clicks.db"),
	}
	var err error
	if s.mainW, s.mainR, err = openDatabase(s.mainPath, mainMigrations); err != nil {
		return nil, fmt.Errorf("main.db: %w", err)
	}
	if s.clicksW, s.clicksR, err = openDatabase(s.clicksPath, clicksMigrations); err != nil {
		s.clicksErr = err
	}
	return s, nil
}

// openDatabase returns the single writer connection and the read pool of one
// database file, after applying its pending migrations.
func openDatabase(path string, migrations []string) (w, r *sql.DB, err error) {
	// Create the file first so SQLite gives the -wal and -shm files the same
	// owner-only mode.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, nil, err
	}
	f.Close()
	w, err = sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"+
		"&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		return nil, nil, err
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	if err = migrate(w, migrations); err != nil {
		w.Close()
		return nil, nil, err
	}
	r, err = sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=query_only(1)")
	if err == nil {
		r.SetMaxOpenConns(4)
		r.SetMaxIdleConns(4)
		err = r.Ping()
	}
	if err != nil {
		w.Close()
		return nil, nil, err
	}
	return w, r, nil
}

func migrate(db *sql.DB, steps []string) error {
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v > len(steps) {
		return fmt.Errorf("written by a newer wa-router (schema %d, this version knows %d); install the newer version", v, len(steps))
	}
	for i := v; i < len(steps); i++ {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(steps[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("schema step %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) close() {
	for _, db := range []*sql.DB{s.mainR, s.clicksR, s.clicksW, s.mainW} {
		if db != nil {
			db.Close()
		}
	}
}

// tx runs fn in one write transaction on main.db.
func (s *store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.mainW.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// ---- settings ----

func (s *store) loadSettings(ctx context.Context) (map[string]string, error) {
	rows, err := s.mainR.QueryContext(ctx, "SELECT key, value FROM settings")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		m[k] = v
	}
	return m, rows.Err()
}

func (s *store) saveSettings(ctx context.Context, kv map[string]string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for k, v := range kv {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value",
				k, v); err != nil {
				return err
			}
		}
		return nil
	})
}

// initSettings adds every missing setting with its default. On first start
// that creates the signing keys, the origin secret and a random admin path.
func initSettings(ctx context.Context, s *store) error {
	cur, err := s.loadSettings(ctx)
	if err != nil {
		return err
	}
	defaults := map[string]func() string{
		"admin_path":       func() string { return "/a-" + randomString(8, lowerAlnum) },
		"password_hash":    func() string { return "" },
		"setup_token_hash": func() string { return "" },
		"link_domain":      func() string { return "" },
		"timezone":         func() string { return defaultTimezone },
		"memory_days":      func() string { return "30" },
		"origin_secret":    func() string { return randomHex(24) },
		"origin_required":  func() string { return "0" },
		"cookie_key":       func() string { return randomHex(32) },
		"session_key":      func() string { return randomHex(32) },
		"session_version":  func() string { return "1" },
	}
	add := map[string]string{}
	for k, value := range defaults {
		if _, ok := cur[k]; !ok {
			add[k] = value()
		}
	}
	if len(add) == 0 {
		return nil
	}
	return s.saveSettings(ctx, add)
}

// ---- sites and numbers ----

var (
	errNotFound   = errors.New("not found")
	errSlugTaken  = errors.New("slug is used by another site")
	errPhoneTaken = errors.New("number already exists in this site")
)

type siteInput struct {
	name, slug, message, fallbackURL string
	enabled                          bool
}

type numberInput struct {
	phone, label         string
	weight               int
	hoursStart, hoursEnd int // minutes after midnight; -1 = all day
}

// liveSites returns every site and number that is not deleted, ordered by id.
func (s *store) liveSites(ctx context.Context) ([]*site, error) {
	rows, err := s.mainR.QueryContext(ctx, `SELECT id, slug, name, enabled, message, fallback_url, epoch, created_at
		FROM sites WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sites []*site
	byID := map[int64]*site{}
	for rows.Next() {
		st := &site{}
		if err := rows.Scan(&st.id, &st.slug, &st.name, &st.enabled, &st.message, &st.fallbackURL, &st.epoch, &st.createdAt); err != nil {
			return nil, err
		}
		sites = append(sites, st)
		byID[st.id] = st
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	nrows, err := s.mainR.QueryContext(ctx, `SELECT id, site_id, phone, label, weight, enabled, hours_start, hours_end, created_at
		FROM numbers WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer nrows.Close()
	for nrows.Next() {
		n := &number{}
		var hs, he sql.NullInt64
		if err := nrows.Scan(&n.id, &n.siteID, &n.phone, &n.label, &n.weight, &n.enabled, &hs, &he, &n.createdAt); err != nil {
			return nil, err
		}
		n.hoursStart, n.hoursEnd = -1, -1
		if hs.Valid && he.Valid {
			n.hoursStart, n.hoursEnd = int(hs.Int64), int(he.Int64)
		}
		if st := byID[n.siteID]; st != nil {
			st.numbers = append(st.numbers, n)
		}
	}
	return sites, nrows.Err()
}

func (s *store) createSite(ctx context.Context, in siteInput, now int64) (int64, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := slugFree(ctx, tx, in.slug, 0); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO sites (slug, name, enabled, message, fallback_url, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, in.slug, in.name, in.enabled, in.message, in.fallbackURL, now)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

func (s *store) updateSite(ctx context.Context, id int64, in siteInput) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := slugFree(ctx, tx, in.slug, id); err != nil {
			return err
		}
		return affected(tx.ExecContext(ctx, `UPDATE sites SET slug = ?, name = ?, enabled = ?, message = ?, fallback_url = ?
			WHERE id = ? AND deleted_at IS NULL`, in.slug, in.name, in.enabled, in.message, in.fallbackURL, id))
	})
}

// deleteSite soft-deletes a site and its numbers; statistics keep their names
// and the slug becomes free for a new site.
func (s *store) deleteSite(ctx context.Context, id, now int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := affected(tx.ExecContext(ctx, `UPDATE sites SET deleted_at = ? WHERE id = ? AND deleted_at IS NULL`, now, id)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE numbers SET deleted_at = ? WHERE site_id = ? AND deleted_at IS NULL`, now, id)
		return err
	})
}

// resetSiteMemory raises the site's epoch, which voids every memory cookie
// issued for it, so each visitor's next click counts as New.
func (s *store) resetSiteMemory(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		return affected(tx.ExecContext(ctx, `UPDATE sites SET epoch = epoch + 1 WHERE id = ? AND deleted_at IS NULL`, id))
	})
}

func (s *store) createNumber(ctx context.Context, siteID int64, in numberInput, now int64) (int64, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var live int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sites WHERE id = ? AND deleted_at IS NULL`, siteID).Scan(&live); err != nil {
			return err
		}
		if live == 0 {
			return errNotFound
		}
		if err := phoneFree(ctx, tx, siteID, in.phone, 0); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO numbers (site_id, phone, label, weight, hours_start, hours_end, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, siteID, in.phone, in.label, in.weight, minutesOrNull(in.hoursStart), minutesOrNull(in.hoursEnd), now)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

func (s *store) updateNumber(ctx context.Context, siteID, id int64, in numberInput) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := phoneFree(ctx, tx, siteID, in.phone, id); err != nil {
			return err
		}
		return affected(tx.ExecContext(ctx, `UPDATE numbers SET phone = ?, label = ?, weight = ?, hours_start = ?, hours_end = ?
			WHERE id = ? AND site_id = ? AND deleted_at IS NULL`,
			in.phone, in.label, in.weight, minutesOrNull(in.hoursStart), minutesOrNull(in.hoursEnd), id, siteID))
	})
}

func (s *store) setNumberEnabled(ctx context.Context, siteID, id int64, enabled bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		return affected(tx.ExecContext(ctx, `UPDATE numbers SET enabled = ? WHERE id = ? AND site_id = ? AND deleted_at IS NULL`,
			enabled, id, siteID))
	})
}

func (s *store) deleteNumber(ctx context.Context, siteID, id, now int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		return affected(tx.ExecContext(ctx, `UPDATE numbers SET deleted_at = ? WHERE id = ? AND site_id = ? AND deleted_at IS NULL`,
			now, id, siteID))
	})
}

func slugFree(ctx context.Context, tx *sql.Tx, slug string, exceptID int64) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sites WHERE slug = ? AND deleted_at IS NULL AND id <> ?`,
		slug, exceptID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return errSlugTaken
	}
	return nil
}

func phoneFree(ctx context.Context, tx *sql.Tx, siteID int64, phone string, exceptID int64) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM numbers WHERE site_id = ? AND phone = ? AND deleted_at IS NULL AND id <> ?`,
		siteID, phone, exceptID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return errPhoneTaken
	}
	return nil
}

func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errNotFound
	}
	return nil
}

func minutesOrNull(m int) any {
	if m < 0 {
		return nil
	}
	return m
}

// ---- names for statistics, deleted entries included ----

type siteInfo struct {
	id         int64
	name, slug string
	deleted    bool
}

type numberInfo struct {
	id, siteID   int64
	label, phone string
	deleted      bool
}

func (s *store) allSites(ctx context.Context) ([]siteInfo, error) {
	rows, err := s.mainR.QueryContext(ctx, `SELECT id, name, slug, deleted_at IS NOT NULL FROM sites ORDER BY deleted_at IS NOT NULL, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []siteInfo
	for rows.Next() {
		var si siteInfo
		if err := rows.Scan(&si.id, &si.name, &si.slug, &si.deleted); err != nil {
			return nil, err
		}
		out = append(out, si)
	}
	return out, rows.Err()
}

func (s *store) allNumbers(ctx context.Context) ([]numberInfo, error) {
	rows, err := s.mainR.QueryContext(ctx, `SELECT id, site_id, label, phone, deleted_at IS NOT NULL FROM numbers ORDER BY deleted_at IS NOT NULL, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []numberInfo
	for rows.Next() {
		var ni numberInfo
		if err := rows.Scan(&ni.id, &ni.siteID, &ni.label, &ni.phone, &ni.deleted); err != nil {
			return nil, err
		}
		out = append(out, ni)
	}
	return out, rows.Err()
}
