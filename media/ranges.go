package media

import (
	"sort"
	"time"
)

// Range is a half-open time range [Start, End).
type Range struct{ Start, End time.Duration }

// Ranges is a normalized set of time ranges: sorted, non-empty,
// non-overlapping and non-adjacent (as HTML TimeRanges).
type Ranges []Range

// Normalize returns rs sorted with overlapping and touching ranges
// merged and empty ones dropped.
func (rs Ranges) Normalize() Ranges {
	var in Ranges
	for _, r := range rs {
		if r.End > r.Start {
			in = append(in, r)
		}
	}
	if len(in) == 0 {
		return nil
	}
	sort.Slice(in, func(i, j int) bool { return in[i].Start < in[j].Start })
	out := Ranges{in[0]}
	for _, r := range in[1:] {
		last := &out[len(out)-1]
		if r.Start <= last.End {
			if r.End > last.End {
				last.End = r.End
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

// Add returns rs ∪ [start, end).
func (rs Ranges) Add(start, end time.Duration) Ranges {
	if end <= start {
		return rs
	}
	return append(append(Ranges(nil), rs...), Range{start, end}).Normalize()
}

// Union returns rs ∪ o.
func (rs Ranges) Union(o Ranges) Ranges {
	return append(append(Ranges(nil), rs...), o...).Normalize()
}

// Intersect returns rs ∩ o (both normalized).
func (rs Ranges) Intersect(o Ranges) Ranges {
	var out Ranges
	i, j := 0, 0
	for i < len(rs) && j < len(o) {
		s := max(rs[i].Start, o[j].Start)
		e := min(rs[i].End, o[j].End)
		if e > s {
			out = append(out, Range{s, e})
		}
		if rs[i].End < o[j].End {
			i++
		} else {
			j++
		}
	}
	return out
}

// Subtract returns rs minus [start, end).
func (rs Ranges) Subtract(start, end time.Duration) Ranges {
	if end <= start {
		return rs
	}
	var out Ranges
	for _, r := range rs {
		if r.End <= start || r.Start >= end {
			out = append(out, r)
			continue
		}
		if r.Start < start {
			out = append(out, Range{r.Start, start})
		}
		if r.End > end {
			out = append(out, Range{end, r.End})
		}
	}
	return out
}

// Contains reports whether t lies in one of the ranges.
func (rs Ranges) Contains(t time.Duration) bool {
	for _, r := range rs {
		if t >= r.Start && t < r.End {
			return true
		}
	}
	return false
}

// Find returns the index of the range containing t, or -1.
func (rs Ranges) Find(t time.Duration) int {
	i := sort.Search(len(rs), func(i int) bool { return rs[i].End > t })
	if i < len(rs) && rs[i].Start <= t {
		return i
	}
	return -1
}

// End returns the end of the last range (0 when empty).
func (rs Ranges) End() time.Duration {
	if len(rs) == 0 {
		return 0
	}
	return rs[len(rs)-1].End
}
