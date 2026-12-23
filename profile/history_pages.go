package profile

import "time"

// History helpers for the about:history page (engine/internalpages.go).

// VisitRange selects the visits of URL (every URL if URL is "") made in
// [From, To).
type VisitRange struct {
	URL      string
	From, To time.Time
}

// MaxVisitRanges bounds the ranges DeleteVisitRanges looks at.
const MaxVisitRanges = 1024

// DeleteVisitRanges removes the visits selected by any of rs (at most
// MaxVisitRanges are used), rewriting the journal once ("Delete
// selected" on the history page). It returns the number of visits
// removed.
func (h *History) DeleteVisitRanges(rs []VisitRange) int {
	if len(rs) > MaxVisitRanges {
		rs = rs[:MaxVisitRanges]
	}
	if len(rs) == 0 {
		return 0
	}
	byURL := map[string][]VisitRange{}
	for _, r := range rs {
		if r.To.After(r.From) {
			byURL[r.URL] = append(byURL[r.URL], r)
		}
	}
	in := func(list []VisitRange, t time.Time) bool {
		for _, r := range list {
			if !t.Before(r.From) && t.Before(r.To) {
				return true
			}
		}
		return false
	}
	all := byURL[""]
	h.mu.Lock()
	defer h.mu.Unlock()
	n := len(h.visits)
	h.deleteWhereLocked(func(v *Visit) bool {
		return in(all, v.Time) || in(byURL[v.URL], v.Time)
	})
	n -= len(h.visits)
	if n > 0 {
		h.compactLocked()
	}
	return n
}
