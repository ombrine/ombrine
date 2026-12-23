package contentblock

import "strings"

// Pattern matching for network rules. Patterns contain literal bytes,
// `*` (any run) and `^` (a separator character or the end of the URL).
// Matching is greedy leftmost per `*`-separated segment, which is exact
// for this glob language and linear in the URL for each starting point.

// matchSegmentAt reports whether seg (no '*') matches s at i; atEnd
// allows a final '^' to match the end of s. It returns the end offset.
func matchSegmentAt(seg, s string, i int, last bool) (int, bool) {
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

// findSegment finds the leftmost match of seg in s at or after from.
func findSegment(seg, s string, from int, last bool) (start, end int, ok bool) {
	if seg == "" {
		return from, from, true
	}
	// fast path: a literal prefix located with strings.Index
	lit := seg
	if k := strings.IndexByte(seg, '^'); k >= 0 {
		lit = seg[:k]
	}
	for from <= len(s) {
		var i int
		if lit != "" {
			k := strings.Index(s[from:], lit)
			if k < 0 {
				return 0, 0, false
			}
			i = from + k
		} else {
			i = from
		}
		if e, ok := matchSegmentAt(seg, s, i, last); ok {
			return i, e, true
		}
		from = i + 1
	}
	return 0, 0, false
}

// matchGlob matches pattern p against s. anchoredStart pins the match
// to start at offset start; anchoredEnd requires it to end at len(s).
func matchGlob(p, s string, start int, anchoredStart, anchoredEnd bool) bool {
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
			e, ok := matchSegmentAt(seg, s, pos, last)
			if !ok {
				return false
			}
			pos = e
		} else if last && anchoredEnd {
			// the last segment must end exactly at len(s): try the
			// leftmost occurrence that does (a trailing '^' may match
			// zero characters at the end)
			for from := pos; from <= len(s); {
				st, e, ok := findSegment(seg, s, from, true)
				if !ok {
					return false
				}
				if e == len(s) {
					return true
				}
				from = st + 1
			}
			return false
		} else {
			_, e, ok := findSegment(seg, s, pos, last)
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
	right := flags&fRightAnchor != 0
	switch {
	case flags&fHostAnchor != 0:
		// at the host start or after any '.' of the host
		for i := hostStart; i < hostEnd; i++ {
			if i != hostStart && u[i-1] != '.' {
				continue
			}
			if matchGlob(p, u, i, true, right) {
				return true
			}
		}
		return false
	case flags&fLeftAnchor != 0:
		return matchGlob(p, u, 0, true, right)
	}
	return matchGlob(p, u, 0, false, right)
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
	return n, false
}

// urlTokensAll returns the distinct token hashes of a long URL: rules
// indexed by a token deep in it must still be found (padding a URL with
// hundreds of tokens must not hide it from the blocker).
func urlTokensAll(u string) []uint32 {
	seen := make(map[uint32]bool, 512)
	out := make([]uint32, 0, 512)
	for i := 0; i < len(u); {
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
