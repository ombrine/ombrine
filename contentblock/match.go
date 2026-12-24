package contentblock

import "strings"

// Pattern matching for network rules. Patterns contain literal bytes,
// `*` (any run) and `^` (a separator character or the end of the URL).
// Matching is greedy leftmost per `*`-separated segment, which is exact
// for this glob language. Each segment is located by its longest literal
// run (strings.Index) and verified around it; a segment of separators
// only is found by one scan. A hostile URL can still make verification
// repeat (a short literal occurring everywhere), so every comparison is
// charged to a per-request budget (matchBudget): once it is spent the
// remaining patterns of the request do not match. Real lists against
// real URLs use a tiny fraction of it.

// matchBudget is the number of byte comparisons one request may spend
// in pattern verification (all its candidate rules together): about a
// millisecond of work.
const matchBudget = 1 << 21

// matchSegmentAt reports whether seg (no '*') matches s at i; last
// allows a final '^' of the whole pattern to match the end of s. It
// returns the end offset. Each byte compared costs one unit of *budget.
func matchSegmentAt(seg, s string, i int, last bool, budget *int) (int, bool) {
	*budget -= len(seg) + 1
	if *budget < 0 {
		return 0, false
	}
	for k := 0; k < len(seg); k++ {
		c := seg[k]
		if i >= len(s) {
			// only a trailing "^" of the whole pattern matches the end
			if c == '^' && last && k == len(seg)-1 {
				return i, true
			}
			return 0, false
		}
		if c == '^' {
			if !isSeparator(s[i]) {
				return 0, false
			}
		} else if c != s[i] {
			return 0, false
		}
		i++
	}
	return i, true
}

// longestLiteral returns the longest run of seg without '^' and its
// offset in seg ("" if seg is only separators).
func longestLiteral(seg string) (string, int) {
	best, bestAt := "", 0
	for i := 0; i < len(seg); {
		if seg[i] == '^' {
			i++
			continue
		}
		j := i
		for j < len(seg) && seg[j] != '^' {
			j++
		}
		if j-i > len(best) {
			best, bestAt = seg[i:j], i
		}
		i = j
	}
	return best, bestAt
}

// findSeparators finds the leftmost run of n separators in s at or after
// from (with last, a run cut short by the end of s by one also counts:
// the final '^' matches the end).
func findSeparators(n int, s string, from int, last bool, budget *int) (start, end int, ok bool) {
	*budget -= len(s) - from + 1
	if *budget < 0 {
		return 0, 0, false
	}
	run := 0
	for i := from; i < len(s); i++ {
		if !isSeparator(s[i]) {
			run = 0
			continue
		}
		run++
		if run == n {
			return i + 1 - n, i + 1, true
		}
	}
	if last && run == n-1 {
		return len(s) - run, len(s), true
	}
	return 0, 0, false
}

// findSegment finds the leftmost match of seg in s at or after from.
func findSegment(seg, s string, from int, last bool, budget *int) (start, end int, ok bool) {
	if seg == "" {
		return from, from, true
	}
	lit, off := longestLiteral(seg)
	if lit == "" {
		return findSeparators(len(seg), s, from, last, budget)
	}
	// candidates: occurrences of the literal at offset off
	for at := from + off; at <= len(s); {
		k := strings.Index(s[at:], lit)
		if k < 0 {
			return 0, 0, false
		}
		i := at + k - off
		if e, ok := matchSegmentAt(seg, s, i, last, budget); ok {
			return i, e, true
		}
		if *budget < 0 {
			return 0, 0, false
		}
		at += k + 1
	}
	return 0, 0, false
}

// matchGlob matches pattern p against s. anchoredStart pins the match
// to start at offset start; anchoredEnd requires it to end at len(s).
func matchGlob(p, s string, start int, anchoredStart, anchoredEnd bool, budget *int) bool {
	pos := start
	first := true
	for {
		star := strings.IndexByte(p, '*')
		seg := p
		if star >= 0 {
			seg = p[:star]
		}
		last := star < 0
		if first && anchoredStart {
			e, ok := matchSegmentAt(seg, s, pos, last, budget)
			if !ok {
				return false
			}
			pos = e
		} else if last && anchoredEnd {
			// the last segment must end exactly at len(s): it has a fixed
			// length, so only two starts can do (one more when its
			// trailing '^' matches the end of s)
			for _, st := range [2]int{len(s) - len(seg), len(s) - len(seg) + 1} {
				if st < pos || st > len(s) || st == len(s)-len(seg)+1 && seg[len(seg)-1] != '^' {
					continue
				}
				if e, ok := matchSegmentAt(seg, s, st, true, budget); ok && e == len(s) {
					return true
				}
			}
			return false
		} else {
			_, e, ok := findSegment(seg, s, pos, last, budget)
			if !ok {
				return false
			}
			pos = e
		}
		first = false
		if last {
			return !anchoredEnd || pos == len(s)
		}
		p = p[star+1:]
	}
}

// matchPattern matches a non-regex rule pattern against the URL u
// (lower-cased unless the rule is match-case). hostStart/hostEnd delimit
// the host in u.
func matchPattern(p string, flags uint16, u string, hostStart, hostEnd int) bool {
	budget := matchBudget
	return matchPatternB(p, flags, u, hostStart, hostEnd, &budget)
}

// matchPatternB is matchPattern charging the request's budget.
func matchPatternB(p string, flags uint16, u string, hostStart, hostEnd int, budget *int) bool {
	right := flags&fRightAnchor != 0
	switch {
	case flags&fHostAnchor != 0:
		// at the host start or after any '.' of the host
		for i := hostStart; i < hostEnd && *budget >= 0; i++ {
			if i != hostStart && u[i-1] != '.' {
				continue
			}
			if matchGlob(p, u, i, true, right, budget) {
				return true
			}
		}
		return false
	case flags&fLeftAnchor != 0:
		return matchGlob(p, u, 0, true, right, budget)
	}
	return matchGlob(p, u, 0, false, right, budget)
}

// hostSpan finds the host in an absolute URL: after "scheme://" and any
// userinfo, up to the port or path. ok is false for URLs without an
// authority.
func hostSpan(u string) (start, end int, ok bool) {
	i := strings.Index(u, "://")
	if i <= 0 || i > 16 {
		return 0, 0, false
	}
	start = i + 3
	end = len(u)
	for k := start; k < len(u); k++ {
		if c := u[k]; c == '/' || c == '?' || c == '#' {
			end = k
			break
		}
	}
	if at := strings.LastIndexByte(u[start:end], '@'); at >= 0 {
		start += at + 1
	}
	if start < end && u[start] == '[' {
		if rb := strings.IndexByte(u[start:end], ']'); rb >= 0 {
			return start, start + rb + 1, true
		}
		return start, end, true
	}
	if c := strings.IndexByte(u[start:end], ':'); c >= 0 {
		end = start + c
	}
	return start, end, true
}

// maxURLTokens is the token capacity of the common case; longer URLs
// use urlTokensAll.
const maxURLTokens = 256

// urlTokens stores the hashes of the [a-z0-9] runs of the lower-cased
// URL u and returns their number; overflow reports more than fit.
func urlTokens(u string, out *[maxURLTokens]uint32) (n int, overflow bool) {
	for i := 0; i < len(u); {
		if !isTokenChar(u[i]) {
			i++
			continue
		}
		j := i
		for j < len(u) && isTokenChar(u[j]) {
			j++
		}
		if n == len(out) {
			return n, true
		}
		out[n] = hash32(u[i:j])
		n++
		i = j
	}
	if n > 32 {
		n = dedupTokens(out[:n])
	}
	return n, false
}

// dedupTokens removes repeated hashes from toks in place, keeping the
// first occurrence of each, and returns the new length (a URL repeating
// one token must not make every candidate rule be tried again for each).
func dedupTokens(toks []uint32) int {
	var set [2 * maxURLTokens]uint32
	const mask = 2*maxURLTokens - 1
	n := 0
	for _, t := range toks {
		s := t & mask
		dup := false
		for set[s] != 0 {
			if set[s] == t {
				dup = true
				break
			}
			s = (s + 1) & mask
		}
		if dup {
			continue
		}
		set[s] = t
		toks[n] = t
		n++
	}
	return n
}

// maxAllTokens bounds the distinct tokens extracted from a long URL so
// a multi-megabyte URL cannot allocate unbounded maps or slices.
const maxAllTokens = 4096

// urlTokensAll returns the distinct token hashes of a long URL: rules
// indexed by a token deep in it must still be found (padding a URL with
// hundreds of tokens must not hide it from the blocker), up to
// maxAllTokens distinct tokens.
func urlTokensAll(u string) []uint32 {
	seen := make(map[uint32]bool, 512)
	out := make([]uint32, 0, 512)
	for i := 0; i < len(u) && len(out) < maxAllTokens; {
		if !isTokenChar(u[i]) {
			i++
			continue
		}
		j := i
		for j < len(u) && isTokenChar(u[j]) {
			j++
		}
		if h := hash32(u[i:j]); !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
		i = j
	}
	return out
}
