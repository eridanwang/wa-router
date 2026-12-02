package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	keepClickDays = 90
	pruneBatch    = 5000
	keepBackups   = 7
)

// jobStatus is the outcome of the last daily jobs, for System status.
type jobStatus struct {
	mu      sync.Mutex
	lastRun time.Time
	lastErr string
}

// runJobs runs the daily jobs at 04:00 in the configured timezone until ctx
// is cancelled.
func (a *app) runJobs(ctx context.Context) {
	for {
		now := a.now()
		t := time.NewTimer(nextDailyRun(now, a.snap.Load().tz).Sub(now))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		a.dailyJobs(ctx)
	}
}

// nextDailyRun is the first 04:00 in loc after now.
func nextDailyRun(now time.Time, loc *time.Location) time.Time {
	l := now.In(loc)
	t := time.Date(l.Year(), l.Month(), l.Day(), 4, 0, 0, 0, loc)
	if !t.After(now) {
		t = time.Date(l.Year(), l.Month(), l.Day()+1, 4, 0, 0, 0, loc)
	}
	return t
}

// dailyJobs deletes click log rows older than 90 days, then copies main.db
// to data/backups and keeps the newest seven copies.
func (a *app) dailyJobs(ctx context.Context) {
	var errs []string
	defer func() {
		if v := recover(); v != nil {
			errs = append(errs, fmt.Sprintf("panic: %v", v))
		}
		a.jobs.mu.Lock()
		a.jobs.lastRun = a.now()
		a.jobs.lastErr = strings.Join(errs, "; ")
		a.jobs.mu.Unlock()
		for _, e := range errs {
			log.Printf("daily jobs: %s", e)
		}
	}()
	now := a.now()
	if n, err := a.pruneClicks(ctx, now); err != nil {
		errs = append(errs, "deleting old click log rows: "+err.Error())
	} else if n > 0 {
		log.Printf("deleted %d click log rows older than %d days", n, keepClickDays)
	}
	if err := a.backupMain(ctx, now); err != nil {
		errs = append(errs, "backup: "+err.Error())
	}
}

// pruneClicks deletes click log rows older than 90 days in batches of 5,000,
// so the click writer never waits long for the database.
func (a *app) pruneClicks(ctx context.Context, now time.Time) (int64, error) {
	db := a.store.clicksW
	if db == nil {
		return 0, fmt.Errorf("clicks.db is not open: %v", a.store.clicksErr)
	}
	cutoff := now.Unix() - keepClickDays*86400
	var total int64
	for {
		res, err := db.ExecContext(ctx, `DELETE FROM clicks WHERE id IN (SELECT id FROM clicks WHERE ts < ? LIMIT ?)`, cutoff, pruneBatch)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < pruneBatch {
			return total, nil
		}
	}
}

// backupMain copies main.db with VACUUM INTO to backups/main-YYYY-MM-DD.db
// (the date in the configured timezone) and removes copies beyond the
// newest seven. clicks.db is not backed up: losing it loses row-level
// history only, never the statistics.
//
// The copy is written under a temporary name and renamed only when it is
// complete, so a run that fails, for example on a full disk, leaves no file
// that looks like a backup.
func (a *app) backupMain(ctx context.Context, now time.Time) error {
	dir := filepath.Join(a.dir, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := filepath.Join(dir, "main-"+now.In(a.snap.Load().tz).Format("2006-01-02")+".db")
	tmp := filepath.Join(dir, "in-progress.tmp")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, err := a.store.mainW.ExecContext(ctx, "VACUUM INTO ?", tmp)
	if err == nil {
		err = os.Chmod(tmp, 0o600)
	}
	if err == nil {
		err = os.Rename(tmp, name) // replaces an earlier copy of the same day
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	copies, err := filepath.Glob(filepath.Join(dir, "main-*.db"))
	if err != nil {
		return err
	}
	sort.Strings(copies)
	for len(copies) > keepBackups {
		if err := os.Remove(copies[0]); err != nil {
			return err
		}
		copies = copies[1:]
	}
	return nil
}

// latestBackup returns the newest backup file, if any.
func (a *app) latestBackup() (fs.FileInfo, bool) {
	copies, _ := filepath.Glob(filepath.Join(a.dir, "backups", "main-*.db"))
	if len(copies) == 0 {
		return nil, false
	}
	sort.Strings(copies)
	fi, err := os.Stat(copies[len(copies)-1])
	return fi, err == nil
}
