package regexp

import (
	"sort"
	"unicode"
)

const maxCodePoint = 0x10FFFF

// rng is an inclusive range of code points (or code units).
type rng struct{ lo, hi rune }

// charSet is a sorted list of non-overlapping, non-adjacent ranges.
type charSet []rng

func singleSet(c rune) charSet     { return charSet{{c, c}} }
func rangeSet(lo, hi rune) charSet { return charSet{{lo, hi}} }
func (s charSet) isEmpty() bool    { return len(s) == 0 }
func (s charSet) clone() charSet   { return append(charSet(nil), s...) }

func (s charSet) singleChar() (rune, bool) {
	if len(s) == 1 && s[0].lo == s[0].hi {
		return s[0].lo, true
	}
	return 0, false
}

func (s charSet) has(c rune) bool {
	i := sort.Search(len(s), func(i int) bool { return s[i].hi >= c })
	return i < len(s) && s[i].lo <= c
}

// normalize sorts and merges arbitrary ranges.
func normalize(r []rng) charSet {
	if len(r) == 0 {
		return nil
	}
	sorted := true
	for i := 1; i < len(r); i++ {
		if r[i].lo <= r[i-1].hi+1 {
			sorted = false
			break
		}
	}
	if sorted {
		return charSet(r)
	}
	sort.Slice(r, func(i, j int) bool { return r[i].lo < r[j].lo })
	out := r[:1]
	for _, x := range r[1:] {
		last := &out[len(out)-1]
		if x.lo <= last.hi+1 {
			if x.hi > last.hi {
				last.hi = x.hi
			}
		} else {
			out = append(out, x)
		}
	}
	return charSet(out)
}

func union(a, b charSet) charSet {
	if len(a) == 0 {
		return b.clone()
	}
	if len(b) == 0 {
		return a.clone()
	}
	r := make([]rng, 0, len(a)+len(b))
	r = append(r, a...)
	r = append(r, b...)
	return normalize(r)
}

func complement(a charSet, max rune) charSet {
	var out charSet
	next := rune(0)
	for _, x := range a {
		if x.lo > max {
			break
		}
		if x.lo > next {
			out = append(out, rng{next, x.lo - 1})
		}
		next = x.hi + 1
	}
	if next <= max {
		out = append(out, rng{next, max})
	}
	return out
}

func intersect(a, b charSet) charSet {
	var out charSet
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		lo := a[i].lo
		if b[j].lo > lo {
			lo = b[j].lo
		}
		hi := a[i].hi
		if b[j].hi < hi {
			hi = b[j].hi
		}
		if lo <= hi {
			out = append(out, rng{lo, hi})
		}
		if a[i].hi < b[j].hi {
			i++
		} else {
			j++
		}
	}
	return out
}

func subtract(a, b charSet) charSet {
	return intersect(a, complement(b, maxCodePoint))
}

// fromTable converts a unicode.RangeTable to a charSet.
func fromTable(t *unicode.RangeTable) charSet {
	var r []rng
	for _, x := range t.R16 {
		if x.Stride == 1 {
			r = append(r, rng{rune(x.Lo), rune(x.Hi)})
		} else {
			for c := rune(x.Lo); c <= rune(x.Hi); c += rune(x.Stride) {
				r = append(r, rng{c, c})
			}
		}
	}
	for _, x := range t.R32 {
		if x.Stride == 1 {
			r = append(r, rng{rune(x.Lo), rune(x.Hi)})
		} else {
			for c := rune(x.Lo); c <= rune(x.Hi); c += rune(x.Stride) {
				r = append(r, rng{c, c})
			}
		}
	}
	return normalize(r)
}

func fromPairs(p []uint32) charSet {
	r := make([]rng, 0, len(p)/2)
	for i := 0; i+1 < len(p); i += 2 {
		r = append(r, rng{rune(p[i]), rune(p[i+1])})
	}
	return normalize(r)
}

// classMatcher is the compiled form of a character set used at match time.
type classMatcher struct {
	// asciiMask is the pre-inverted match bitmap for bytes 0..127.
	// Elements 2..3 are zero so indexing by b>>6 for any byte b is always in bounds.
	asciiMask [4]uint64
	ranges    charSet // full set (also includes ASCII part)
	invert    bool
}

func newClassMatcher(s charSet, invert bool) *classMatcher {
	m := &classMatcher{ranges: s, invert: invert}
	for _, x := range s {
		if x.lo >= 128 {
			break
		}
		hi := x.hi
		if hi > 127 {
			hi = 127
		}
		for c := x.lo; c <= hi; c++ {
			m.asciiMask[c>>6] |= 1 << (uint(c) & 63)
		}
	}
	if invert {
		m.asciiMask[0] = ^m.asciiMask[0]
		m.asciiMask[1] = ^m.asciiMask[1]
	}
	return m
}

func (m *classMatcher) match(c rune) bool {
	if uint(c) < 128 {
		return m.asciiMask[c>>6]&(1<<(uint(c)&63)) != 0
	}
	return m.ranges.has(c) != m.invert
}

func (m *classMatcher) matchASCII(b byte) bool {
	return m.asciiMask[b>>6]&(1<<(b&63)) != 0
}

var asciiWordMask = func() (m [4]uint64) {
	for c := byte('0'); c <= '9'; c++ {
		m[c>>6] |= 1 << (c & 63)
	}
	for c := byte('A'); c <= 'Z'; c++ {
		m[c>>6] |= 1 << (c & 63)
	}
	m['_'>>6] |= 1 << ('_' & 63)
	for c := byte('a'); c <= 'z'; c++ {
		m[c>>6] |= 1 << (c & 63)
	}
	return m
}()

func isWordASCII(b byte) bool {
	return asciiWordMask[b>>6]&(1<<(b&63)) != 0
}

func isLineTermASCII(b byte) bool { return b == '\n' || b == '\r' }

// Predefined sets.
var (
	digitSet = charSet{{'0', '9'}}
	wordSet  = charSet{{'0', '9'}, {'A', 'Z'}, {'_', '_'}, {'a', 'z'}}
	spaceSet = normalize([]rng{{9, 13}, {0x20, 0x20}, {0xA0, 0xA0}, {0x1680, 0x1680},
		{0x2000, 0x200A}, {0x2028, 0x2029}, {0x202F, 0x202F}, {0x205F, 0x205F},
		{0x3000, 0x3000}, {0xFEFF, 0xFEFF}})
	lineTermSet = charSet{{'\n', '\n'}, {'\r', '\r'}, {0x2028, 0x2029}}
	// word characters with u+i: adds U+017F and U+212A, which fold into
	// the basic word set.
	wordSetUI = normalize([]rng{{'0', '9'}, {'A', 'Z'}, {'_', '_'}, {'a', 'z'}, {0x17F, 0x17F}, {0x212A, 0x212A}})
)

func isLineTerm(c rune) bool { return c == '\n' || c == '\r' || c == 0x2028 || c == 0x2029 }
