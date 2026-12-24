package pdfrender

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"browser/pdffont"
)

// Standard font metrics for simple fonts that are not embedded and have
// no /Widths (allowed for the standard 14, common in generated files and
// form /DR fonts). Without them, text is laid out with the advances of
// whatever system face substitutes the font, which differ by up to ~10%
// (DejaVu vs Helvetica): words overlap or overflow and the text layer is
// misplaced. The ASCII widths are the Adobe core font metrics; accented
// letters take their base letter's width, and the common punctuation
// outside ASCII is listed. Anything else keeps the substitute's advance.

type stdFamily uint8

const (
	stdNone stdFamily = iota
	stdHelv
	stdHelvBold
	stdTimes
	stdTimesBold
	stdTimesItalic
	stdTimesBoldItalic
	stdCourier
)

// stdASCII holds the widths of U+0020..U+007E; the entries for ' and `
// are those of quoteright and quoteleft (StandardEncoding's codes 39 and
// 96); quotesingle and grave are in stdQuoteGrave.
var stdASCII = [...][95]uint16{
	stdHelv: {
		278, 278, 355, 556, 556, 889, 667, 222, 333, 333, 389, 584, 278, 333, 278, 278,
		556, 556, 556, 556, 556, 556, 556, 556, 556, 556, 278, 278, 584, 584, 584, 556,
		1015, 667, 667, 722, 722, 667, 611, 778, 722, 278, 500, 667, 556, 833, 722, 778,
		667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 278, 278, 278, 469, 556,
		222, 556, 556, 500, 556, 556, 278, 556, 556, 222, 222, 500, 222, 833, 556, 556,
		556, 556, 333, 500, 278, 556, 500, 722, 500, 500, 500, 334, 260, 334, 584},
	stdHelvBold: {
		278, 333, 474, 556, 556, 889, 722, 278, 333, 333, 389, 584, 278, 333, 278, 278,
		556, 556, 556, 556, 556, 556, 556, 556, 556, 556, 333, 333, 584, 584, 584, 611,
		975, 722, 722, 722, 722, 667, 611, 778, 722, 278, 556, 722, 611, 833, 722, 778,
		667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 333, 278, 333, 584, 556,
		278, 556, 611, 556, 611, 556, 333, 611, 611, 278, 278, 556, 278, 889, 611, 611,
		611, 611, 389, 556, 333, 611, 556, 778, 556, 556, 500, 389, 280, 389, 584},
	stdTimes: {
		250, 333, 408, 500, 500, 833, 778, 333, 333, 333, 500, 564, 250, 333, 250, 278,
		500, 500, 500, 500, 500, 500, 500, 500, 500, 500, 278, 278, 564, 564, 564, 444,
		921, 722, 667, 667, 722, 611, 556, 722, 722, 333, 389, 722, 611, 889, 722, 722,
		556, 722, 667, 556, 611, 722, 722, 944, 722, 722, 611, 333, 278, 333, 469, 500,
		333, 444, 500, 444, 500, 444, 333, 500, 500, 278, 278, 500, 278, 778, 500, 500,
		500, 500, 333, 389, 278, 500, 500, 722, 500, 500, 444, 480, 200, 480, 541},
	stdTimesBold: {
		250, 333, 555, 500, 500, 1000, 833, 333, 333, 333, 500, 570, 250, 333, 250, 278,
		500, 500, 500, 500, 500, 500, 500, 500, 500, 500, 333, 333, 570, 570, 570, 500,
		930, 722, 667, 722, 722, 667, 611, 778, 778, 389, 500, 778, 667, 944, 722, 778,
		611, 778, 722, 556, 667, 722, 722, 1000, 722, 722, 667, 333, 278, 333, 581, 500,
		333, 500, 556, 444, 556, 444, 333, 500, 556, 278, 333, 556, 278, 833, 556, 500,
		556, 556, 444, 389, 333, 556, 500, 722, 500, 500, 444, 394, 220, 394, 520},
	stdTimesItalic: {
		250, 333, 420, 500, 500, 833, 778, 333, 333, 333, 500, 675, 250, 333, 250, 278,
		500, 500, 500, 500, 500, 500, 500, 500, 500, 500, 333, 333, 675, 675, 675, 500,
		920, 611, 611, 667, 722, 611, 611, 722, 722, 333, 444, 667, 556, 833, 667, 722,
		611, 722, 611, 500, 556, 722, 611, 833, 611, 556, 556, 389, 278, 389, 422, 500,
		333, 500, 500, 444, 500, 444, 278, 500, 500, 278, 278, 444, 278, 722, 500, 500,
		500, 500, 389, 389, 278, 500, 444, 667, 444, 444, 389, 400, 275, 400, 541},
	stdTimesBoldItalic: {
		250, 389, 555, 500, 500, 833, 778, 333, 333, 333, 500, 570, 250, 333, 250, 278,
		500, 500, 500, 500, 500, 500, 500, 500, 500, 500, 333, 333, 570, 570, 570, 500,
		832, 667, 667, 667, 722, 667, 667, 722, 778, 389, 500, 667, 611, 889, 722, 722,
		611, 722, 667, 556, 611, 722, 667, 889, 667, 611, 611, 333, 278, 333, 570, 500,
		333, 500, 500, 444, 500, 444, 333, 500, 556, 278, 278, 500, 278, 778, 556, 500,
		500, 500, 389, 389, 278, 556, 444, 667, 500, 444, 389, 348, 220, 348, 570},
}

// stdExtra are widths outside ASCII that do not follow from a base
// letter: quotesingle, grave, quotedblleft/right, endash, emdash, bullet,
// ellipsis, fi, fl, dotless i.
var stdExtra = map[rune][6]uint16{
	// helv, helvB, times, timesB, timesI, timesBI (index = family-1)
	'\'':   {191, 238, 180, 278, 214, 278},
	'`':    {333, 333, 333, 333, 333, 333},
	0x201C: {333, 500, 444, 500, 556, 500},
	0x201D: {333, 500, 444, 500, 556, 500},
	0x2013: {556, 556, 500, 500, 500, 500},
	0x2014: {1000, 1000, 1000, 1000, 889, 1000},
	0x2022: {350, 350, 350, 350, 350, 350},
	0x2026: {1000, 1000, 1000, 1000, 889, 1000},
	0xFB01: {500, 611, 556, 556, 500, 556},
	0xFB02: {500, 611, 556, 556, 500, 556},
	0x0131: {278, 278, 278, 278, 278, 278},
}

// standardFamily maps a (subset-stripped) base font name to its standard
// metrics, including the usual metric-compatible aliases.
func standardFamily(name string) stdFamily {
	n := strings.ToLower(name)
	n = strings.NewReplacer(" ", "", "-", "", ",", "", "_", "").Replace(n)
	n = strings.TrimSuffix(strings.TrimSuffix(n, "mt"), "ps")
	bold := strings.Contains(n, "bold")
	italic := strings.Contains(n, "italic") || strings.Contains(n, "oblique")
	switch {
	case strings.HasPrefix(n, "helvetica") || strings.HasPrefix(n, "arial"):
		for _, w := range [...]string{"narrow", "condensed", "black", "rounded", "light", "unicode"} {
			if strings.Contains(n, w) {
				return stdNone // other metrics
			}
		}
		if bold {
			return stdHelvBold
		}
		return stdHelv
	case strings.HasPrefix(n, "times"):
		switch {
		case bold && italic:
			return stdTimesBoldItalic
		case bold:
			return stdTimesBold
		case italic:
			return stdTimesItalic
		}
		return stdTimes
	case strings.HasPrefix(n, "courier"):
		return stdCourier
	}
	return stdNone
}

// standardWidth returns the width (thousandths of an em) of a glyph name
// in a standard family.
func standardWidth(fam stdFamily, name string) (float64, bool) {
	if fam == stdNone || name == "" || name == ".notdef" {
		return 0, false
	}
	if fam == stdCourier {
		return 600, true
	}
	r, ok := glyphRune(name)
	if !ok {
		return 0, false
	}
	tab := &stdASCII[fam]
	switch r {
	case 0x2019: // quoteright: StandardEncoding's code 39
		return float64(tab['\''-32]), true
	case 0x2018: // quoteleft: code 96
		return float64(tab['`'-32]), true
	}
	if a := glyphAlias(r); a != 0 {
		r = a
	}
	if e, ok := stdExtra[r]; ok {
		return float64(e[fam-1]), true
	}
	if r >= 32 && r < 127 {
		return float64(tab[r-32]), true
	}
	if fam == stdHelv && baseLetter(r) == 'i' {
		return 278, true // Helvetica's accented i is wider than its i
	}
	// accented Latin letters: the base letter's width
	if base := baseLetter(r); base != 0 {
		return float64(tab[base-32]), true
	}
	return 0, false
}

// baseLetter returns the ASCII letter a precomposed Latin letter
// decomposes to, or 0.
func baseLetter(r rune) rune {
	if r < 0xC0 || r > 0x24F || !unicode.IsLetter(r) {
		return 0
	}
	var buf [utf8.UTFMax]byte
	n := utf8.EncodeRune(buf[:], r)
	d := norm.NFD.Bytes(buf[:n])
	b, k := utf8.DecodeRune(d)
	if b < 'A' || b > 'z' || (b > 'Z' && b < 'a') {
		return 0
	}
	for _, m := range string(d[k:]) {
		if !unicode.Is(unicode.Mn, m) {
			return 0 // a ligature or digraph (dž), not an accented letter
		}
	}
	return b
}

// applyStandardWidths fills the widths of a non-embedded simple font
// without /Widths from the standard metrics of its family.
func (f *pdfFont) applyStandardWidths() {
	fam := standardFamily(f.name)
	if fam == stdNone {
		return
	}
	for c := 0; c < 256; c++ {
		if w, ok := standardWidth(fam, f.enc[c]); ok {
			f.widths[c] = w
		}
	}
}

// glyphRune returns the single code point a glyph name stands for: its
// glyph-list text when that is one code point, else the ligature its
// joined parts name (f_f_i -> ffi -> U+FB03).
func glyphRune(name string) (rune, bool) {
	u, ok := glyphNameUnicode(name)
	if ok && utf8.RuneCountInString(u) == 1 {
		r, _ := utf8.DecodeRuneInString(u)
		return r, true
	}
	if !strings.Contains(name, "_") {
		return 0, false
	}
	base := name
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	j, ok := glyphNameUnicode(strings.ReplaceAll(base, "_", ""))
	if ok && utf8.RuneCountInString(j) == 1 {
		r, _ := utf8.DecodeRuneInString(j)
		return r, true
	}
	return 0, false
}

// glyphAlias is the code point drawn for r when a font lacks it: soft
// hyphen as hyphen, no-break space as space.
func glyphAlias(r rune) rune {
	switch r {
	case 0x00AD:
		return '-'
	case 0x00A0:
		return ' '
	}
	return 0
}

// expertText maps the private-use code points the glyph list gives an
// expert font's small capitals, old-style figures, superiors and
// inferiors (Asmall U+F761, oneoldstyle U+F731) to their letter or
// figure, so that extracted text can be found and copied: small capitals
// in lower case, as typed.
func expertText(name, s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n != len(s) || r < 0xE000 || r > 0xF8FF {
		return s
	}
	if i := strings.IndexByte(name, '.'); i >= 0 {
		name = name[:i]
	}
	for _, suf := range [...]string{"small", "oldstyle", "superior", "inferior"} {
		base, ok := strings.CutSuffix(name, suf)
		if !ok || base == "" {
			continue
		}
		b, ok := glyphNameUnicode(base)
		if !ok || b == "" {
			continue
		}
		if br, _ := utf8.DecodeRuneInString(b); br >= 0xE000 && br <= 0xF8FF {
			continue
		}
		if suf == "small" {
			return strings.ToLower(b)
		}
		return b
	}
	return s
}

// altGlyphNames returns other names a font program may use for a glyph
// name it lacks: the standard name of its code point (uni0041 -> A), a
// ligature's name without separators (f_f_i -> ffi), hyphen and space for
// soft hyphen and no-break space.
func altGlyphNames(name string) []string {
	r, ok := glyphRune(name)
	if !ok {
		return nil
	}
	var out []string
	if alt, ok := pdffont.UnicodeToGlyphName(r); ok && alt != name {
		out = append(out, alt)
	}
	if a := glyphAlias(r); a != 0 {
		if alt, ok := pdffont.UnicodeToGlyphName(a); ok {
			out = append(out, alt)
		}
	}
	return out
}
