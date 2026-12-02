package main

import (
	"fmt"
	"testing"
	"time"
)

func TestPeriodsAreWholeLocalDays(t *testing.T) {
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 6, 15, 12, 30, 0, 0, time.UTC) // 20:30 in Shanghai
	p, msg := resolvePeriod("7d", "", "", now, sh)
	if msg != "" || p.days != 7 {
		t.Fatalf("7d: %+v %q", p, msg)
	}
	if want := time.Date(2026, 6, 9, 0, 0, 0, 0, sh); !p.from.Equal(want) {
		t.Errorf("from %v, want %v", p.from, want)
	}
	if want := time.Date(2026, 6, 16, 0, 0, 0, 0, sh); !p.to.Equal(want) {
		t.Errorf("to %v, want %v", p.to, want)
	}
	// A local midnight in a whole-hour zone is a whole UTC hour.
	if p.from.Unix()%3600 != 0 || p.to.Unix()%3600 != 0 {
		t.Error("range does not fall on whole UTC hours")
	}
	if !p.prevTo.Equal(p.from) || !p.prevFrom.Equal(p.from.AddDate(0, 0, -7)) {
		t.Errorf("previous period %v-%v", p.prevFrom, p.prevTo)
	}

	p, _ = resolvePeriod("today", "", "", now, sh)
	if want := time.Date(2026, 6, 14, 21, 0, 0, 0, sh); !p.prevTo.Equal(want) {
		t.Errorf("today compares with yesterday until %v, want %v", p.prevTo, want)
	}

	p, msg = resolvePeriod("custom", "2026-06-10", "2026-06-01", now, sh)
	if msg != "" || p.days != 10 || p.from.Day() != 1 || p.to.Day() != 11 {
		t.Errorf("custom range: %+v %q", p, msg)
	}
	if _, msg = resolvePeriod("custom", "2025-01-01", "2026-06-01", now, sh); msg == "" {
		t.Error("a range over 366 days was accepted")
	}
	if p, msg = resolvePeriod("custom", "", "", now, sh); msg == "" || p.key != "7d" {
		t.Error("an empty custom range must fall back to 7 days with a message")
	}
	if p, _ = resolvePeriod("anything", "", "", now, sh); p.key != "7d" {
		t.Error("unknown periods mean 7 days")
	}
}

func TestPeriodAcrossDaylightSaving(t *testing.T) {
	london, _ := time.LoadLocation("Europe/London")
	now := time.Date(2026, 3, 30, 12, 0, 0, 0, time.UTC)
	p, _ := resolvePeriod("custom", "2026-03-29", "2026-03-29", now, london)
	if hours := (p.to.Unix() - p.from.Unix()) / 3600; hours != 23 {
		t.Fatalf("29 March 2026 in London has %d hours, want 23", hours)
	}
}

func TestChannelAndReferrerCaps(t *testing.T) {
	e := newEnv(t, false, nil)
	w := newClickWriter(e.a.store, 0)
	day := int64(20619)
	for i := 0; i < capPerDay; i++ {
		if got := w.capped(1, day, dimChannel, fmt.Sprintf("tag%d", i)); got != fmt.Sprintf("tag%d", i) {
			t.Fatalf("value %d was capped early: %q", i, got)
		}
	}
	if got := w.capped(1, day, dimChannel, "one-too-many"); got != otherValue {
		t.Errorf("value over the cap = %q, want %q", got, otherValue)
	}
	if got := w.capped(1, day, dimChannel, "tag5"); got != "tag5" {
		t.Errorf("a stored value must keep its name, got %q", got)
	}
	if got := w.capped(2, day, dimChannel, "x"); got != "x" {
		t.Error("the cap is per site")
	}
	if got := w.capped(1, day, dimReferrer, "x.com"); got != "x.com" {
		t.Error("the cap is per dimension")
	}
	if got := w.capped(1, day+1, dimChannel, "fresh"); got != "fresh" {
		t.Error("the cap is per UTC day")
	}
	if got := w.capped(1, day, dimChannel, ""); got != "" {
		t.Error("an empty tag stays empty")
	}
}

func TestCapSurvivesRestart(t *testing.T) {
	e := newEnv(t, false, nil)
	day := int64(20619)
	for i := 0; i < capPerDay; i++ {
		if _, err := e.a.store.mainW.Exec(`INSERT INTO agg_dim (dim, hour, site_id, number_id, value, n) VALUES (?, ?, 1, 1, ?, 1)`,
			dimChannel, day*24+int64(i%24), fmt.Sprintf("tag%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	w := newClickWriter(e.a.store, 0)
	if got := w.capped(1, day, dimChannel, "new"); got != otherValue {
		t.Errorf("after a restart a new value = %q, want %q", got, otherValue)
	}
}

func TestFormatting(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 12486: "12,486", 1234567: "1,234,567", -1500: "-1,500"} {
		if got := formatCount(n); got != want {
			t.Errorf("formatCount(%d) = %q, want %q", n, got, want)
		}
	}
	tests := []struct {
		cur, prev int64
		want      string
	}{
		{115, 100, "比前 7 天 +15%"},
		{92, 100, "比前 7 天 −8%"},
		{100, 100, "和前 7 天持平"},
		{5, 0, "前 7 天没有数据"},
		{0, 0, ""},
	}
	for _, tt := range tests {
		if got := changeText(tt.cur, tt.prev, "前 7 天"); got != tt.want {
			t.Errorf("changeText(%d, %d) = %q, want %q", tt.cur, tt.prev, got, tt.want)
		}
	}
	if countryName("NG") != "尼日利亚" || countryName("") != "未知" || countryName("ZZ") != "ZZ" {
		t.Error("country names")
	}
	if len(countryNames) < 240 {
		t.Errorf("only %d country names", len(countryNames))
	}
}
