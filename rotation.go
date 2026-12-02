package main

import "sync"

// rotator keeps the smooth weighted round-robin scores of every site in
// memory. A restart resets them, which shifts the rotation by at most one
// cycle.
type rotator struct {
	mu    sync.Mutex
	sites map[int64]*siteScores
}

type siteScores struct {
	mu    sync.Mutex
	score map[int64]int // number id -> running score
}

func newRotator() *rotator {
	return &rotator{sites: map[int64]*siteScores{}}
}

func (r *rotator) scores(siteID int64) *siteScores {
	r.mu.Lock()
	defer r.mu.Unlock()
	ss := r.sites[siteID]
	if ss == nil {
		ss = &siteScores{score: map[int64]int{}}
		r.sites[siteID] = ss
	}
	return ss
}

// next picks the number for a new or reassigned visitor and advances the
// rotation. It is the smooth weighted round-robin Nginx uses for upstream
// weights: every available number adds its weight to its score, the highest
// score wins (a tie goes to the lowest id, because avail is ordered by id),
// and the winner subtracts the total weight. Weights 2 and 1 give
// A, B, A, A, B, A.
func (r *rotator) next(siteID int64, avail []*number) *number {
	if len(avail) == 0 {
		return nil
	}
	ss := r.scores(siteID)
	ss.mu.Lock()
	defer ss.mu.Unlock()
	// A number that left the rotation (paused, off duty, deleted) loses its
	// score, so it starts from zero when it comes back.
	for id := range ss.score {
		if findNumber(avail, id) == nil {
			delete(ss.score, id)
		}
	}
	var best *number
	bestScore, total := 0, 0
	for _, n := range avail {
		s := ss.score[n.id] + n.weight
		ss.score[n.id] = s
		total += n.weight
		if best == nil || s > bestScore {
			best, bestScore = n, s
		}
	}
	ss.score[best.id] -= total
	return best
}

// peek returns the number next would pick, without advancing the rotation.
func (r *rotator) peek(siteID int64, avail []*number) *number {
	if len(avail) == 0 {
		return nil
	}
	ss := r.scores(siteID)
	ss.mu.Lock()
	defer ss.mu.Unlock()
	var best *number
	bestScore := 0
	for _, n := range avail {
		s := ss.score[n.id] + n.weight
		if best == nil || s > bestScore {
			best, bestScore = n, s
		}
	}
	return best
}

// onDuty reports whether the number takes visitors at the given minute of
// the day. A window whose start is later than its end crosses midnight, so
// 21:00-03:00 covers the night.
func (n *number) onDuty(minute int) bool {
	if n.hoursStart < 0 || n.hoursEnd < 0 {
		return true
	}
	if n.hoursStart < n.hoursEnd {
		return minute >= n.hoursStart && minute < n.hoursEnd
	}
	return minute >= n.hoursStart || minute < n.hoursEnd
}
