package main

import (
	"testing"
	"time"
)

func testNumbers(weights ...int) []*number {
	out := make([]*number, len(weights))
	for i, w := range weights {
		out[i] = &number{id: int64(i + 1), weight: w, enabled: true, hoursStart: -1, hoursEnd: -1}
	}
	return out
}

func picks(r *rotator, siteID int64, avail []*number, n int) []int64 {
	var out []int64
	for i := 0; i < n; i++ {
		out = append(out, r.next(siteID, avail).id)
	}
	return out
}

func sameIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRotationFollowsWeights(t *testing.T) {
	// Weights 2 and 1 give A, B, A, A, B, A.
	got := picks(newRotator(), 1, testNumbers(2, 1), 6)
	if want := []int64{1, 2, 1, 1, 2, 1}; !sameIDs(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// Exactly two A for every B over many rounds.
	got = picks(newRotator(), 1, testNumbers(2, 1), 300)
	counts := map[int64]int{}
	for _, id := range got {
		counts[id]++
	}
	if counts[1] != 200 || counts[2] != 100 {
		t.Fatalf("counts %v, want 200 and 100", counts)
	}
}

func TestRotationTieGoesToLowestID(t *testing.T) {
	got := picks(newRotator(), 1, testNumbers(1, 1, 1), 6)
	if want := []int64{1, 2, 3, 1, 2, 3}; !sameIDs(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestRotationNumberBackFromPauseStartsAtZero(t *testing.T) {
	r := newRotator()
	nums := testNumbers(1, 1)
	r.next(1, nums) // A wins the tie: A -1, B 1
	r.next(1, nums[:1])
	if _, kept := r.scores(1).score[2]; kept {
		t.Fatal("a paused number kept its score")
	}
	r.next(1, nums) // A 0, B 0+1 = 1: B wins and drops to 1-2
	if s := r.scores(1).score[2]; s != -1 {
		t.Fatalf("score of the returning number = %d, want -1 (it restarted from zero)", s)
	}
}

func TestPeekDoesNotAdvance(t *testing.T) {
	r := newRotator()
	nums := testNumbers(2, 1)
	r.next(1, nums) // A
	for i := 0; i < 3; i++ {
		if got := r.peek(1, nums).id; got != 2 {
			t.Fatalf("peek = %d, want 2", got)
		}
	}
	if got := r.next(1, nums).id; got != 2 {
		t.Fatalf("next after peeks = %d, want 2", got)
	}
	if r.next(1, nil) != nil || r.peek(1, nil) != nil {
		t.Fatal("no available number must give nil")
	}
}

func TestRotationKeepsSitesApart(t *testing.T) {
	r := newRotator()
	nums := testNumbers(1, 1)
	r.next(1, nums)
	if got := r.next(2, nums).id; got != 1 {
		t.Fatalf("site 2 started at %d, want 1", got)
	}
}

func TestOnDuty(t *testing.T) {
	day := &number{hoursStart: 9 * 60, hoursEnd: 17 * 60}
	night := &number{hoursStart: 21 * 60, hoursEnd: 3 * 60}
	allDay := &number{hoursStart: -1, hoursEnd: -1}
	tests := []struct {
		n      *number
		minute int
		want   bool
	}{
		{day, 8*60 + 59, false}, {day, 9 * 60, true}, {day, 16*60 + 59, true}, {day, 17 * 60, false},
		{night, 20*60 + 59, false}, {night, 21 * 60, true}, {night, 23*60 + 59, true}, {night, 0, true},
		{night, 2*60 + 59, true}, {night, 3 * 60, false}, {night, 12 * 60, false},
		{allDay, 0, true}, {allDay, 23*60 + 59, true},
	}
	for _, tt := range tests {
		if got := tt.n.onDuty(tt.minute); got != tt.want {
			t.Errorf("%d-%d at %s: got %v", tt.n.hoursStart, tt.n.hoursEnd, formatClock(tt.minute), got)
		}
	}
}

func TestWorkingHoursFollowTimezoneAndDaylightSaving(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	n := &number{hoursStart: 9 * 60, hoursEnd: 17 * 60}
	tests := []struct {
		utc  time.Time
		want bool
	}{
		{time.Date(2026, 3, 7, 14, 30, 0, 0, time.UTC), true},  // 09:30 EST
		{time.Date(2026, 3, 7, 13, 30, 0, 0, time.UTC), false}, // 08:30 EST
		{time.Date(2026, 3, 9, 13, 30, 0, 0, time.UTC), true},  // 09:30 EDT, after the change
		{time.Date(2026, 3, 9, 21, 30, 0, 0, time.UTC), false}, // 17:30 EDT
	}
	for _, tt := range tests {
		if got := n.onDuty(minuteOfDay(tt.utc.In(ny))); got != tt.want {
			t.Errorf("%v: got %v, want %v", tt.utc.In(ny), got, tt.want)
		}
	}
	sh, _ := time.LoadLocation("Asia/Shanghai")
	if !n.onDuty(minuteOfDay(time.Date(2026, 6, 15, 1, 0, 0, 0, time.UTC).In(sh))) { // 09:00 in Shanghai
		t.Error("09:00 Shanghai should be on duty")
	}
}

func TestAvailableNumbers(t *testing.T) {
	nums := testNumbers(1, 1, 1)
	nums[1].enabled = false
	nums[2].hoursStart, nums[2].hoursEnd = 9*60, 17*60
	st := &site{enabled: true, numbers: nums}
	if got := st.available(8 * 60); len(got) != 1 || got[0].id != 1 {
		t.Fatalf("at 08:00 got %d numbers, want only id 1", len(got))
	}
	if got := st.available(10 * 60); len(got) != 2 {
		t.Fatalf("at 10:00 got %d numbers, want 2", len(got))
	}
	st.enabled = false
	if got := st.available(10 * 60); len(got) != 0 {
		t.Fatal("a site that is off has no available number")
	}
}
