package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestPruneOldClicks(t *testing.T) {
	e := newEnv(t, false, nil)
	now := e.now()
	tx, err := e.a.store.clicksW.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO clicks (ts, site_id, number_id, kind, device, app) VALUES (?, 1, 1, 1, 1, 1)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6000; i++ { // more than one batch of 5,000
		stmt.Exec(now.Unix() - 91*86400 - int64(i))
	}
	for i := 0; i < 10; i++ {
		stmt.Exec(now.Unix() - 86400)
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	n, err := e.a.pruneClicks(context.Background(), now)
	if err != nil || n != 6000 {
		t.Fatalf("pruned %d, %v; want 6000", n, err)
	}
	if left := len(e.clicks()); left != 10 {
		t.Fatalf("%d rows left, want 10", left)
	}
}

func TestBackupsKeepNewestSeven(t *testing.T) {
	e := newEnv(t, false, nil)
	ctx := context.Background()
	start := e.now() // 2026-06-15 20:00 in Shanghai
	for d := 0; d < 9; d++ {
		if err := e.a.backupMain(ctx, start.AddDate(0, 0, d)); err != nil {
			t.Fatal(err)
		}
	}
	// A second backup on the same day replaces the first.
	if err := e.a.backupMain(ctx, start.AddDate(0, 0, 8)); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(e.a.dir, "backups", "main-*.db"))
	if len(files) != 7 || filepath.Base(files[0]) != "main-2026-06-17.db" || filepath.Base(files[6]) != "main-2026-06-23.db" {
		t.Fatalf("backups %v", files)
	}
	fi, err := os.Stat(files[6])
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode %v, %v", fi.Mode(), err)
	}
	db, err := sql.Open("sqlite", files[6]+"?_pragma=query_only(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM settings`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("backup is not a usable copy: %d settings, %v", n, err)
	}
	if latest, ok := e.a.latestBackup(); !ok || latest.Name() != "main-2026-06-23.db" {
		t.Fatalf("latest backup %v", latest)
	}
}

func TestDailyJobsRecordTheirRun(t *testing.T) {
	e := newEnv(t, false, nil)
	e.a.dailyJobs(context.Background())
	e.a.jobs.mu.Lock()
	defer e.a.jobs.mu.Unlock()
	if !e.a.jobs.lastRun.Equal(e.now()) || e.a.jobs.lastErr != "" {
		t.Fatalf("last run %v, error %q", e.a.jobs.lastRun, e.a.jobs.lastErr)
	}
}

func TestNextDailyRun(t *testing.T) {
	sh, _ := time.LoadLocation("Asia/Shanghai")
	ny, _ := time.LoadLocation("America/New_York")
	tests := []struct {
		now  time.Time
		loc  *time.Location
		want time.Time
	}{
		{time.Date(2026, 6, 15, 20, 0, 0, 0, sh), sh, time.Date(2026, 6, 16, 4, 0, 0, 0, sh)},
		{time.Date(2026, 6, 15, 3, 0, 0, 0, sh), sh, time.Date(2026, 6, 15, 4, 0, 0, 0, sh)},
		{time.Date(2026, 6, 15, 4, 0, 0, 0, sh), sh, time.Date(2026, 6, 16, 4, 0, 0, 0, sh)},
		// Clocks spring forward at 02:00 on 8 March 2026 in New York.
		{time.Date(2026, 3, 7, 23, 0, 0, 0, ny), ny, time.Date(2026, 3, 8, 8, 0, 0, 0, time.UTC)},
	}
	for _, tt := range tests {
		if got := nextDailyRun(tt.now, tt.loc); !got.Equal(tt.want) {
			t.Errorf("after %v: %v, want %v", tt.now, got, tt.want)
		}
	}
}

func TestCloseWritesAFullQueue(t *testing.T) {
	e := newEnv(t, false, nil)
	w := newClickWriter(e.a.store, time.Hour)
	ts := e.now().Unix()
	for i := 0; i < queueSize; i++ {
		w.add(click{ts: ts, siteID: 1, numberID: 1, kind: kindNew, device: deviceAndroid, app: appBrowser, country: "NG"})
	}
	w.add(click{ts: ts}) // no room left
	if got := w.dropped.Load(); got != 1 {
		t.Fatalf("dropped %d, want 1", got)
	}
	go w.run()
	w.stop()
	if got := len(e.clicks()); got != queueSize {
		t.Fatalf("click log has %d rows, want %d", got, queueSize)
	}
	if got := e.aggTotal(); got != queueSize {
		t.Fatalf("aggregates hold %d, want %d", got, queueSize)
	}
	w.add(click{ts: ts}) // after stop: counted as dropped, never blocks
	if w.dropped.Load() != 2 || w.failures.Load() != 0 {
		t.Fatalf("dropped %d, failures %d", w.dropped.Load(), w.failures.Load())
	}
}

func TestBrokenClickLogKeepsStatistics(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "clicks.db"), []byte("this is not a database, just some bytes to fill a header"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, false, func(o *options) { o.dataDir = dir })
	if e.a.store.clicksErr == nil {
		t.Fatal("a corrupt clicks.db went unnoticed")
	}
	st := e.addSite("web1", siteInput{})
	e.addNumber(st.id, phoneA, 1, -1, -1)
	if r := e.get(e.client(), "/web1", nil); r.status != 302 {
		t.Fatalf("link with a broken click log: %d", r.status)
	}
	e.waitAgg(1)
	items, problems := e.a.systemStatus(e.snap(), e.now())
	if len(items) == 0 || len(problems) == 0 {
		t.Fatal("System status does not report the broken click log")
	}
}

func TestFailedBackupLeavesNoFile(t *testing.T) {
	e := newEnv(t, false, nil)
	tx, err := e.a.store.mainW.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3000; i++ { // make main.db larger than the limit below
		tx.Exec(`INSERT INTO agg_hourly VALUES (?, 1, 1, 1, 1)`, i)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// A file-size limit stands in for a full disk; Go ignores SIGXFSZ, so the
	// write fails with an error instead of ending the process.
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Skip(err)
	}
	limited := old
	limited.Cur = 32 << 10
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limited); err != nil {
		t.Skip(err)
	}
	err = e.a.backupMain(context.Background(), e.now())
	syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old)
	if err == nil {
		t.Fatal("a backup larger than the limit succeeded")
	}
	if files, _ := filepath.Glob(filepath.Join(e.a.dir, "backups", "*")); len(files) != 0 {
		t.Fatalf("a failed backup left %v", files)
	}
	if _, ok := e.a.latestBackup(); ok {
		t.Fatal("a failed backup counts as the latest one")
	}
	if err := e.a.backupMain(context.Background(), e.now()); err != nil {
		t.Fatalf("the next backup: %v", err)
	}
}
