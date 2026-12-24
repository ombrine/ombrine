package pdffont

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Glyph name ↔ Unicode mapping (Adobe Glyph List Specification), for text
// extraction and for finding glyphs in name-keyed fonts.

var (
	aglOnce  sync.Once
	aglLines []string // "name hex[+hex...]", sorted by name
	aglRev   []aglRevEntry
)

type aglRevEntry struct {
	r    rune
	line int32
}

func loadAGL() {
	aglOnce.Do(func() {
		lines := strings.Split(aglData, "\n")
		// Merge the TeX names (texnames.go); they replace only
		// private-use Adobe values.
		idx := make(map[string]int, len(lines))
		for i, l := range lines {
			idx[aglName(l)] = i
		}
		for name, s := range texGlyphNames {
			var b strings.Builder
			b.WriteString(name)
			b.WriteByte(' ')
			for j, r := range s {
				if j > 0 {
					b.WriteByte('+')
				}
				b.WriteString(strconv.FormatInt(int64(r), 16))
			}
			if i, ok := idx[name]; ok {
				if r, err := strconv.ParseUint(lines[i][len(name)+1:], 16, 32); err == nil && r >= 0xE000 && r <= 0xF8FF {
					lines[i] = b.String()
				}
				continue
			}
			lines = append(lines, b.String())
		}
		sort.Slice(lines, func(i, j int) bool { return aglName(lines[i]) < aglName(lines[j]) })
		aglLines = lines
	})
}

// aglLookup returns the value field of name, or "".
func aglLookup(name string) string {
	loadAGL()
	i := sort.Search(len(aglLines), func(i int) bool { return aglName(aglLines[i]) >= name })
	if i < len(aglLines) && aglName(aglLines[i]) == name {
		return aglLines[i][len(name)+1:]
	}
	return ""
}

func aglName(line string) string {
	n, _, _ := strings.Cut(line, " ")
	return n
}

// decodeAGLValue decodes "hex[+hex...]".
func decodeAGLValue(v string, out []byte) []byte {
	for _, h := range strings.Split(v, "+") {
		r, err := strconv.ParseUint(h, 16, 32)
		if err == nil {
			out = utf8.AppendRune(out, rune(r))
		}
	}
	return out
}

// GlyphToUnicode maps a glyph name to Unicode text following the Adobe
// Glyph List Specification: the name is cut at the first period, split
// into components at underscores (ligatures such as "f_f_i"), and each
// component is looked up in the Adobe Glyph List (with the ZapfDingbats
// names a1..a206 and the TeX names of texnames.go such as "dotlessj" or
// "angbracketleft", and their size variants such as "parenleftbig"), or
// decoded as "uniXXXX[XXXX...]" (groups of four hex digits) or
// "uXXXX[X[X]]". Hex digits of either case are accepted.
// ok is false when no component maps (".notdef", "g123", ...); components
// that do not map contribute nothing.
func GlyphToUnicode(name string) (s string, ok bool) {
	defer func() {
		if recover() != nil {
			s, ok = "", false
		}
	}()
	if len(name) > MaxNameLen {
		return "", false
	}
	if i := strings.IndexByte(name, '.'); i >= 0 {
		name = name[:i]
	}
	if name == "" {
		return "", false
	}
	var buf []byte
	for _, comp := range strings.Split(name, "_") {
		buf = appendComponent(buf, comp)
	}
	if len(buf) == 0 {
		return "", false
	}
	return string(buf), true
}

func appendComponent(buf []byte, c string) []byte {
	if c == "" {
		return buf
	}
	if v := aglLookup(c); v != "" {
		return decodeAGLValue(v, buf)
	}
	if s := texVariant(c); s != "" {
		return append(buf, s...)
	}
	if strings.HasPrefix(c, "uni") && len(c) > 3 && (len(c)-3)%4 == 0 {
		hex := c[3:]
		var rs []rune
		for i := 0; i < len(hex); i += 4 {
			r, ok := parseHexRune(hex[i : i+4])
			if !ok || r > 0xFFFF {
				return buf
			}
			rs = append(rs, r)
		}
		for _, r := range rs {
			buf = utf8.AppendRune(buf, r)
		}
		return buf
	}
	if c[0] == 'u' && len(c) >= 5 && len(c) <= 7 {
		if r, ok := parseHexRune(c[1:]); ok {
			return utf8.AppendRune(buf, r)
		}
	}
	return buf
}

// parseHexRune parses hex digits as a Unicode scalar value (surrogates
// excluded).
func parseHexRune(h string) (rune, bool) {
	var v rune
	for i := 0; i < len(h); i++ {
		d := hexVal(h[i])
		if d < 0 {
			return 0, false
		}
		v = v<<4 | rune(d)
	}
	if v > 0x10FFFF || (v >= 0xD800 && v <= 0xDFFF) {
		return 0, false
	}
	return v, true
}

func loadAGLRev() {
	loadAGL()
	aglRevOnce.Do(func() {
		rev := make([]aglRevEntry, 0, len(aglLines))
		for i, l := range aglLines {
			v := l[strings.IndexByte(l, ' ')+1:]
			if strings.IndexByte(v, '+') >= 0 {
				continue // multi-character values are not reversed
			}
			r, err := strconv.ParseUint(v, 16, 32)
			if err != nil {
				continue
			}
			rev = append(rev, aglRevEntry{rune(r), int32(i)})
		}
		// By code point, then preferred name first.
		sort.SliceStable(rev, func(i, j int) bool {
			if rev[i].r != rev[j].r {
				return rev[i].r < rev[j].r
			}
			return preferName(aglName(aglLines[rev[i].line]), aglName(aglLines[rev[j].line]))
		})
		aglRev = rev
	})
}

var (
	aglRevOnce sync.Once
	encNames   map[string]bool
	encOnce    sync.Once
)

// preferName orders candidate names for a code point: names used by the
// standard encodings first, then shorter, then alphabetical.
func preferName(a, b string) bool {
	encOnce.Do(func() {
		encNames = map[string]bool{}
		for _, e := range []*[256]string{&StandardEncoding, &WinAnsiEncoding, &MacRomanEncoding,
			&SymbolEncoding, &MacExpertEncoding, &ZapfDingbatsEncoding} {
			for _, n := range e {
				if n != "" {
					encNames[n] = true
				}
			}
		}
	})
	if ea, eb := encNames[a], encNames[b]; ea != eb {
		return ea
	}
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// UnicodeToGlyphName returns the preferred glyph name of r: the name the
// standard encodings use when there is one, otherwise the shortest
// Adobe Glyph List (or TeX table) name. ok is false when no list names r;
// callers may then try "uniXXXX" or "uXXXXX".
func UnicodeToGlyphName(r rune) (string, bool) {
	names := unicodeNames(r, 1)
	if len(names) == 0 {
		return "", false
	}
	return names[0], true
}

// UnicodeToGlyphNames returns every glyph name that maps to r alone, the
// preferred one first (a new slice; nil if none).
func UnicodeToGlyphNames(r rune) []string {
	return unicodeNames(r, -1)
}

func unicodeNames(r rune, limit int) (out []string) {
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	loadAGLRev()
	i := sort.Search(len(aglRev), func(i int) bool { return aglRev[i].r >= r })
	for ; i < len(aglRev) && aglRev[i].r == r && limit != 0; i++ {
		out = append(out, aglName(aglLines[aglRev[i].line]))
		limit--
	}
	return out
}
