package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"strconv"
	"time"
)

// memory is what a site's memory cookie records about one browser.
type memory struct {
	visitor  int64 // random id, also written to the click log
	numberID int64
	epoch    int64 // the site's epoch when the cookie was issued
	lastSeen int64 // Unix seconds of the last counted click
}

const memoryPayloadLen = 1 + 4*8 // format byte and four 64-bit fields

func memoryCookieName(siteID int64) string {
	return "wr_s" + strconv.FormatInt(siteID, 10)
}

// The purpose names the site, so a cookie copied to another site's name is
// rejected.
func memoryPurpose(siteID int64) string {
	return "memory/" + strconv.FormatInt(siteID, 10)
}

func encodeMemory(key []byte, siteID int64, m memory) string {
	p := make([]byte, memoryPayloadLen)
	p[0] = 1 // format
	binary.BigEndian.PutUint64(p[1:], uint64(m.visitor))
	binary.BigEndian.PutUint64(p[9:], uint64(m.numberID))
	binary.BigEndian.PutUint64(p[17:], uint64(m.epoch))
	binary.BigEndian.PutUint64(p[25:], uint64(m.lastSeen))
	return signValue(key, memoryPurpose(siteID), p)
}

func decodeMemory(key []byte, siteID int64, v string) (memory, bool) {
	p, ok := verifyValue(key, memoryPurpose(siteID), v)
	if !ok || len(p) != memoryPayloadLen || p[0] != 1 {
		return memory{}, false
	}
	return memory{
		visitor:  int64(binary.BigEndian.Uint64(p[1:])),
		numberID: int64(binary.BigEndian.Uint64(p[9:])),
		epoch:    int64(binary.BigEndian.Uint64(p[17:])),
		lastSeen: int64(binary.BigEndian.Uint64(p[25:])),
	}, true
}

// readMemory returns the browser's memory for the site when the cookie is
// authentic, belongs to the site's current epoch and was renewed within the
// memory days. Whether the remembered number is still available is the
// caller's question.
func readMemory(r *http.Request, s *snapshot, st *site, now time.Time) (memory, bool) {
	c, err := r.Cookie(memoryCookieName(st.id))
	if err != nil {
		return memory{}, false
	}
	m, ok := decodeMemory(s.cookieKey, st.id, c.Value)
	if !ok || m.epoch != st.epoch || now.Unix()-m.lastSeen > int64(s.memoryDays)*86400 {
		return memory{}, false
	}
	return m, true
}

func setMemory(w http.ResponseWriter, s *snapshot, st *site, m memory, dev bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     memoryCookieName(st.id),
		Value:    encodeMemory(s.cookieKey, st.id, m),
		Path:     "/",
		MaxAge:   s.memoryDays * 86400,
		HttpOnly: true,
		Secure:   !dev,
		SameSite: http.SameSiteLaxMode,
	})
}

// signValue returns base64url(payload || HMAC-SHA256 over purpose and
// payload). The purpose keeps a value signed for one use from being accepted
// for another.
func signValue(key []byte, purpose string, payload []byte) string {
	out := make([]byte, 0, len(payload)+sha256.Size)
	out = append(out, payload...)
	out = append(out, valueMAC(key, purpose, payload)...)
	return base64.RawURLEncoding.EncodeToString(out)
}

// verifyValue returns the payload of a value made by signValue with the same
// key and purpose.
func verifyValue(key []byte, purpose, v string) ([]byte, bool) {
	if len(v) > 512 {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil || len(raw) < sha256.Size {
		return nil, false
	}
	p, mac := raw[:len(raw)-sha256.Size], raw[len(raw)-sha256.Size:]
	if !hmac.Equal(mac, valueMAC(key, purpose, p)) {
		return nil, false
	}
	return p, true
}

func valueMAC(key []byte, purpose string, payload []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(purpose))
	h.Write([]byte{0})
	h.Write(payload)
	return h.Sum(nil)
}

// ---- randomness ----

const lowerAlnum = "abcdefghijklmnopqrstuvwxyz0123456789"

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b) // never fails: the runtime aborts if the system source is broken
	return b
}

func randomHex(n int) string {
	return hex.EncodeToString(randomBytes(n))
}

// randomString draws n characters uniformly from alphabet.
func randomString(n int, alphabet string) string {
	limit := 256 - 256%len(alphabet) // reject bytes that would bias the result
	out := make([]byte, 0, n)
	for len(out) < n {
		for _, c := range randomBytes(n) {
			if int(c) < limit && len(out) < n {
				out = append(out, alphabet[int(c)%len(alphabet)])
			}
		}
	}
	return string(out)
}

// newVisitorID returns a random positive id for a browser's memory.
func newVisitorID() int64 {
	for {
		if v := int64(binary.BigEndian.Uint64(randomBytes(8)) >> 1); v != 0 {
			return v
		}
	}
}
