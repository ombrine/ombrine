package whatwgurl

import (
	"strings"
	"unicode/utf8"
)

// EncodeSet is a percent-encode set over ASCII; every code point above
// U+007E is in every set (they all contain the C0 control set).
type EncodeSet struct{ lo, hi uint64 }

// Has reports whether c is in the set.
func (s *EncodeSet) Has(c rune) bool {
	switch {
	case c < 0:
		return false
	case c < 64:
		return s.lo&(1<<uint(c)) != 0
	case c < 128:
		return s.hi&(1<<uint(c-64)) != 0
	}
	return true
}

func (s EncodeSet) with(cs ...rune) EncodeSet {
	for _, c := range cs {
		if c < 64 {
			s.lo |= 1 << uint(c)
		} else {
			s.hi |= 1 << uint(c-64)
		}
	}
	return s
}

func c0Set() EncodeSet {
	var s EncodeSet
	s.lo = 1<<32 - 1 // U+0000..U+001F
	s.hi = 1 << 63   // U+007F
	return s
}

// The percent-encode sets of the URL Standard (section 1.3).
var (
	C0ControlSet    = c0Set()
	FragmentSet     = C0ControlSet.with(' ', '"', '<', '>', '`')
	QuerySet        = C0ControlSet.with(' ', '"', '#', '<', '>')
	SpecialQuerySet = QuerySet.with('\'')
	PathSet         = QuerySet.with('?', '^', '`', '{', '}')
	UserinfoSet     = PathSet.with('/', ':', ';', '=', '@', '[', '\\', ']', '|')
	ComponentSet    = UserinfoSet.with('$', '%', '&', '+', ',')
	FormSet         = ComponentSet.with('!', '\'', '(', ')', '~')
)

const upperHex = "0123456789ABCDEF"

// appendPct appends the UTF-8 percent-encoding of c to b when c is in set,
// else c itself.
func appendPct(b []byte, c rune, set *EncodeSet) []byte {
	if !set.Has(c) {
		if c < utf8.RuneSelf {
			return append(b, byte(c))
		}
		return utf8.AppendRune(b, c)
	}
	var tmp [4]byte
	n := utf8.EncodeRune(tmp[:], c)
	for _, x := range tmp[:n] {
		b = append(b, '%', upperHex[x>>4], upperHex[x&15])
	}
	return b
}

// PercentEncode UTF-8 percent-encodes s with set ("UTF-8 percent-encode a
// string"). Invalid UTF-8 in s is encoded as U+FFFD.
func PercentEncode(s string, set *EncodeSet) string {
	i := 0
	for i < len(s) {
		c := s[i]
		if c >= utf8.RuneSelf || set.Has(rune(c)) {
			break
		}
		i++
	}
	if i == len(s) {
		return s
	}
	b := make([]byte, 0, len(s)+16)
	b = append(b, s[:i]...)
	for _, c := range s[i:] {
		b = appendPct(b, c, set)
	}
	return string(b)
}

// PercentEncodeBytes percent-encodes the bytes of b (already encoded with
// some encoding) that are in set or not ASCII ("percent-encode after
// encoding" without the encoder step). spaceAsPlus maps ' ' to '+'.
func PercentEncodeBytes(b []byte, set *EncodeSet, spaceAsPlus bool) string {
	out := make([]byte, 0, len(b))
	for _, x := range b {
		if spaceAsPlus && x == ' ' {
			out = append(out, '+')
			continue
		}
		if x >= 0x80 || set.Has(rune(x)) {
			out = append(out, '%', upperHex[x>>4], upperHex[x&15])
			continue
		}
		out = append(out, x)
	}
	return string(out)
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// PercentDecode implements "percent-decode" on the UTF-8 bytes of s.
func PercentDecode(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) && hexVal(s[i+1]) >= 0 && hexVal(s[i+2]) >= 0 {
			out = append(out, byte(hexVal(s[i+1])<<4|hexVal(s[i+2])))
			i += 2
			continue
		}
		out = append(out, c)
	}
	return out
}

// DecodeUTF8 implements "UTF-8 decode without BOM": each maximal invalid
// subpart becomes one U+FFFD (Encoding Standard UTF-8 decoder).
func DecodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	sb.Grow(len(b) + 8)
	for i := 0; i < len(b); {
		c := b[i]
		if c < 0x80 {
			sb.WriteByte(c)
			i++
			continue
		}
		r, n := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || n > 1 {
			sb.WriteRune(r)
			i += n
			continue
		}
		// Invalid: skip the maximal subpart of a well-formed sequence.
		need, lo, hi := 0, byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			need = 1
		case c == 0xE0:
			need, lo = 2, 0xA0
		case c >= 0xE1 && c <= 0xEC, c == 0xEE, c == 0xEF:
			need = 2
		case c == 0xED:
			need, hi = 2, 0x9F
		case c == 0xF0:
			need, lo = 3, 0x90
		case c >= 0xF1 && c <= 0xF3:
			need = 3
		case c == 0xF4:
			need, hi = 3, 0x8F
		}
		j := i + 1
		for k := 0; k < need && j < len(b); k++ {
			if b[j] < lo || b[j] > hi {
				break
			}
			lo, hi = 0x80, 0xBF
			j++
		}
		sb.WriteRune(utf8.RuneError)
		i = j
	}
	return sb.String()
}
