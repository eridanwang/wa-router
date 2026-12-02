package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestMemoryCookieRoundTrip(t *testing.T) {
	key := randomBytes(32)
	m := memory{visitor: newVisitorID(), numberID: 7, epoch: 3, lastSeen: 1781510400}
	got, ok := decodeMemory(key, 5, encodeMemory(key, 5, m))
	if !ok || got != m {
		t.Fatalf("got %+v, %v; want %+v", got, ok, m)
	}
}

func TestMemoryCookieRejectsTampering(t *testing.T) {
	key := randomBytes(32)
	v := encodeMemory(key, 5, memory{visitor: 1, numberID: 7, epoch: 3, lastSeen: 1})
	flipped := []byte(v)
	flipped[10] ^= 1
	cases := map[string]bool{
		"altered byte":  isMemory(key, 5, string(flipped)),
		"other site":    isMemory(key, 6, v),
		"other key":     isMemory(randomBytes(32), 5, v),
		"truncated":     isMemory(key, 5, v[:len(v)-2]),
		"garbage":       isMemory(key, 5, "not-a-cookie"),
		"empty":         isMemory(key, 5, ""),
		"other purpose": isMemory(key, 5, signValue(key, "session", make([]byte, memoryPayloadLen))),
	}
	for name, accepted := range cases {
		if accepted {
			t.Errorf("%s: accepted", name)
		}
	}
}

func isMemory(key []byte, siteID int64, v string) bool {
	_, ok := decodeMemory(key, siteID, v)
	return ok
}

func TestReadMemoryChecksEpochAndAge(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	s := &snapshot{cookieKey: randomBytes(32), memoryDays: 30}
	st := &site{id: 2, epoch: 3}
	read := func(m memory) bool {
		r := httptest.NewRequest(http.MethodGet, "/web1", nil)
		r.AddCookie(&http.Cookie{Name: memoryCookieName(st.id), Value: encodeMemory(s.cookieKey, st.id, m)})
		_, ok := readMemory(r, s, st, now)
		return ok
	}
	day := int64(86400)
	if !read(memory{visitor: 1, numberID: 1, epoch: 3, lastSeen: now.Unix() - 29*day}) {
		t.Error("a 29-day-old memory was rejected")
	}
	if read(memory{visitor: 1, numberID: 1, epoch: 3, lastSeen: now.Unix() - 31*day}) {
		t.Error("a 31-day-old memory was accepted")
	}
	if read(memory{visitor: 1, numberID: 1, epoch: 2, lastSeen: now.Unix()}) {
		t.Error("a memory from before a reset was accepted")
	}
	r := httptest.NewRequest(http.MethodGet, "/web1", nil)
	if _, ok := readMemory(r, s, st, now); ok {
		t.Error("no cookie gave a memory")
	}
}

func TestRandomString(t *testing.T) {
	s := randomString(500, "ab")
	for _, c := range s {
		if c != 'a' && c != 'b' {
			t.Fatalf("unexpected character %q", c)
		}
	}
	if len(randomString(8, lowerAlnum)) != 8 {
		t.Fatal("wrong length")
	}
	if newVisitorID() <= 0 {
		t.Fatal("visitor ids are positive")
	}
}
