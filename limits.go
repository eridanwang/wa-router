package main

import (
	"sync"
	"time"
)

const (
	clickWindow = 10 * 60 // seconds per counting window
	loginWindow = 15 * 60 // seconds per sign-in failure window
	loginPerIP  = 5       // failures that lock one IP for the rest of the window
	loginAllIPs = 50      // failures that pause sign-in for browsers never signed in
)

// clickLimiter caps counted clicks per IP and across the system. A click over
// a limit is redirected, assigned and remembered as usual, but not counted
// or logged. Counts are kept per fixed 10-minute window, and the whole map is
// dropped when the window ends. Because a new IP entry is only made for a
// click that is counted, the map never holds more entries than the
// system-wide limit.
type clickLimiter struct {
	mu         sync.Mutex
	window     int64
	perIP      map[string]int
	total      int
	limitIP    int
	limitTotal int
}

func newClickLimiter(limitIP, limitTotal int) *clickLimiter {
	return &clickLimiter{limitIP: limitIP, limitTotal: limitTotal, perIP: map[string]int{}}
}

// allow counts one click for the IP key and reports whether it is within
// both limits. A click over a limit is not counted against either.
func (l *clickLimiter) allow(ip string, now time.Time) bool {
	w := now.Unix() / clickWindow
	l.mu.Lock()
	defer l.mu.Unlock()
	if w != l.window {
		l.window, l.total, l.perIP = w, 0, map[string]int{}
	}
	if l.total >= l.limitTotal || l.perIP[ip] >= l.limitIP {
		return false
	}
	l.perIP[ip]++
	l.total++
	return true
}

// loginLimiter counts failed sign-ins, setup attempts and password-change
// attempts per fixed 15-minute window. Five failures from one IP lock that IP
// for the rest of the window; fifty across all IPs pause sign-in for every
// browser that has never signed in successfully.
type loginLimiter struct {
	mu     sync.Mutex
	window int64
	perIP  map[string]int
	total  int
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{perIP: map[string]int{}}
}

func (l *loginLimiter) roll(now time.Time) {
	if w := now.Unix() / loginWindow; w != l.window {
		l.window, l.total, l.perIP = w, 0, map[string]int{}
	}
}

// begin reserves one attempt for the IP before the password or token is
// checked, so parallel requests cannot all pass the limit while the slow
// password hash runs. It returns how long the caller must wait, zero when
// the attempt may go ahead, and the attempts the IP has left after this one.
// pausable marks a sign-in by a browser that never signed in, the only kind
// the fifty-failure pause stops.
func (l *loginLimiter) begin(ip string, pausable bool, now time.Time) (wait time.Duration, left int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll(now)
	if l.perIP[ip] >= loginPerIP || (pausable && l.total >= loginAllIPs) {
		return loginWindowLeft(now), 0
	}
	l.perIP[ip]++
	l.total++
	return 0, loginPerIP - l.perIP[ip]
}

// succeed gives back the attempt reserved by begin, since only failures
// count. After the window has changed there is nothing to give back.
func (l *loginLimiter) succeed(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Unix()/loginWindow != l.window {
		return
	}
	if l.perIP[ip] > 0 {
		l.perIP[ip]--
		l.total--
	}
}

// loginWindowLeft is the time until the current 15-minute window ends.
func loginWindowLeft(now time.Time) time.Duration {
	return time.Unix((now.Unix()/loginWindow+1)*loginWindow, 0).Sub(now)
}
