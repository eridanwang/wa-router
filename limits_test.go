package main

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLoginAttemptsAreReservedBeforeTheCheck(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	l := newLoginLimiter()
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if wait, _ := l.begin("198.51.100.1", true, now); wait == 0 {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := allowed.Load(); n != loginPerIP {
		t.Fatalf("%d parallel attempts went ahead, want %d", n, loginPerIP)
	}
	// A successful attempt gives its reservation back.
	l.succeed("198.51.100.1", now)
	if wait, left := l.begin("198.51.100.1", true, now); wait != 0 || left != 0 {
		t.Fatalf("after a success: wait %v, left %d", wait, left)
	}

	// Successful sign-ins never lock an address.
	ok := newLoginLimiter()
	for i := 0; i < 20; i++ {
		if wait, _ := ok.begin("192.0.2.1", true, now); wait != 0 {
			t.Fatalf("sign-in %d refused", i+1)
		}
		ok.succeed("192.0.2.1", now)
	}

	// Fifty failures pause only attempts marked pausable.
	paused := newLoginLimiter()
	for i := 0; i < loginAllIPs; i++ {
		paused.begin(fmt.Sprintf("198.51.100.%d", i), true, now)
	}
	if wait, _ := paused.begin("192.0.2.9", true, now); wait == 0 {
		t.Fatal("a new browser signed in during the pause")
	}
	if wait, _ := paused.begin("192.0.2.9", false, now); wait != 0 {
		t.Fatal("a browser that signed in before was paused")
	}

	// The next window starts from zero, and a late refund does nothing.
	next := now.Add(loginWindow * time.Second)
	paused.succeed("198.51.100.1", next)
	if wait, left := paused.begin("198.51.100.1", true, next); wait != 0 || left != loginPerIP-1 {
		t.Fatalf("next window: wait %v, left %d", wait, left)
	}
	if got := loginWindowLeft(now.Add(5 * time.Minute)); got != 10*time.Minute {
		t.Fatalf("window left %v, want 10m", got)
	}
}
