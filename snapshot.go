package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
)

const defaultTimezone = "Asia/Shanghai"

// snapshot is the immutable configuration the request handlers read. Every
// admin save builds a new snapshot from main.db and swaps it in atomically.
type snapshot struct {
	adminPath      string
	linkDomain     string // for example https://example.com; empty until set in Settings
	tzName         string
	tz             *time.Location
	memoryDays     int
	originSecret   string
	originRequired bool
	cookieKey      []byte // signs visitor memory cookies
	sessionKey     []byte // signs admin cookies
	sessionVersion int64  // raising it signs out every admin session
	passwordHash   string // empty while setup is pending
	setupTokenHash string
	// adminGen changes whenever the password changes, which voids the
	// admin-browser cookie of every browser.
	adminGen []byte

	sites      []*site // live sites ordered by id
	siteBySlug map[string]*site
	siteByID   map[int64]*site
}

type site struct {
	id          int64
	slug        string
	name        string
	enabled     bool
	message     string
	fallbackURL string
	epoch       int64
	createdAt   int64
	numbers     []*number // live numbers ordered by id
}

type number struct {
	id         int64
	siteID     int64
	phone      string
	label      string
	weight     int
	enabled    bool
	hoursStart int // minutes after midnight in the configured timezone; -1 = all day
	hoursEnd   int
	createdAt  int64
}

func newSnapshot(settings map[string]string, sites []*site) *snapshot {
	s := &snapshot{
		adminPath:      settings["admin_path"],
		linkDomain:     settings["link_domain"],
		tzName:         settings["timezone"],
		originSecret:   settings["origin_secret"],
		originRequired: settings["origin_required"] == "1",
		passwordHash:   settings["password_hash"],
		setupTokenHash: settings["setup_token_hash"],
		sites:          sites,
		siteBySlug:     make(map[string]*site, len(sites)),
		siteByID:       make(map[int64]*site, len(sites)),
	}
	tz, err := time.LoadLocation(s.tzName)
	if err != nil {
		log.Printf("timezone %q is not valid, using %s: %v", s.tzName, defaultTimezone, err)
		s.tzName = defaultTimezone
		tz, _ = time.LoadLocation(defaultTimezone)
	}
	s.tz = tz
	s.memoryDays, _ = strconv.Atoi(settings["memory_days"])
	if s.memoryDays < 1 || s.memoryDays > 400 {
		s.memoryDays = 30
	}
	s.cookieKey, _ = hex.DecodeString(settings["cookie_key"])
	s.sessionKey, _ = hex.DecodeString(settings["session_key"])
	s.sessionVersion, _ = strconv.ParseInt(settings["session_version"], 10, 64)
	gen := sha256.Sum256([]byte("wr-admin-gen:" + s.passwordHash))
	s.adminGen = gen[:8]
	for _, st := range sites {
		s.siteBySlug[st.slug] = st
		s.siteByID[st.id] = st
	}
	return s
}

// validate rejects settings that only a damaged or hand-edited main.db can
// hold. A short or empty signing key would make cookies forgeable, and an
// unusable admin path would send every link to the admin panel, so the
// program refuses to start with them.
func (s *snapshot) validate() error {
	if len(s.cookieKey) != 32 || len(s.sessionKey) != 32 {
		return errors.New("the signing keys (cookie_key, session_key) are damaged; restore main.db from a backup")
	}
	if !strings.HasPrefix(s.adminPath, "/") || !validAdminSegment(s.adminPath[1:]) {
		return fmt.Errorf("the admin path %q is not valid; restore main.db from a backup", s.adminPath)
	}
	return nil
}

// number returns the site's live number with the given id, or nil.
func (st *site) number(id int64) *number {
	return findNumber(st.numbers, id)
}

func findNumber(list []*number, id int64) *number {
	for _, n := range list {
		if n.id == id {
			return n
		}
	}
	return nil
}

// available returns the numbers that take visitors at the given minute of
// the day: the site is on, the number is enabled and inside its working hours.
func (st *site) available(minute int) []*number {
	if !st.enabled {
		return nil
	}
	var out []*number
	for _, n := range st.numbers {
		if n.enabled && n.onDuty(minute) {
			out = append(out, n)
		}
	}
	return out
}

func minuteOfDay(t time.Time) int {
	return t.Hour()*60 + t.Minute()
}
