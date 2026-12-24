package pdfform

import (
	"browser/pdffont"
	"browser/pdfread"
)

// Fonts encodes and measures field text for appearance streams. The
// viewer implements it with the renderer's fonts (pdfrender), so that
// generated appearances use the widths the page is drawn with.
type Fonts interface {
	// Encode returns the character codes of s in the font resource
	// font (a /DR font, or a direct font dictionary) and the advance of
	// s at font size 1 in text space; ok is false when the font cannot
	// show a character of s.
	Encode(font pdfread.Object, s string) (codes []byte, width float64, ok bool)
	// Outline returns path construction operators that draw s at size 1
	// with its baseline origin at (0, 0) (to be filled), and its
	// advance: for text that no font resource can show (CJK input, for
	// example). nil ops: not available.
	Outline(s string) (ops []byte, width float64)
}

// OutlineMeasurer is implemented by a Fonts that can measure Outline
// text without building its path (layout measures every word).
type OutlineMeasurer interface {
	// OutlineWidth returns the advance of s at size 1 as Outline draws it.
	OutlineWidth(s string) float64
}

// BasicFonts is a Fonts for tests and for use without a renderer:
// WinAnsiEncoding codes with approximate Helvetica widths, no outlines.
type BasicFonts struct{}

var winAnsiRev = func() map[rune]byte {
	m := map[rune]byte{}
	for c := 255; c >= 32; c-- {
		name := pdffont.WinAnsiEncoding[c]
		if name == "" {
			continue
		}
		if s, ok := pdffont.GlyphToUnicode(name); ok {
			if rs := []rune(s); len(rs) == 1 {
				m[rs[0]] = byte(c)
			}
		}
	}
	return m
}()

// Encode implements Fonts.
func (BasicFonts) Encode(_ pdfread.Object, s string) ([]byte, float64, bool) {
	out := make([]byte, 0, len(s))
	w := 0.0
	ok := true
	for _, r := range s {
		c, has := winAnsiRev[r]
		if !has {
			ok = false
			c = '?'
		}
		out = append(out, c)
		w += helvWidth(c)
	}
	return out, w, ok
}

// Outline implements Fonts (none).
func (BasicFonts) Outline(string) ([]byte, float64) { return nil, 0 }

// helvWidth approximates Helvetica's advance widths (em fraction).
func helvWidth(c byte) float64 {
	switch {
	case c == ' ':
		return 0.278
	case c == 'i' || c == 'j' || c == 'l' || c == '.' || c == ',' || c == '\'' || c == ':' || c == ';' || c == '|' || c == '!':
		return 0.25
	case c == 'f' || c == 't' || c == 'r' || c == 'I' || c == '(' || c == ')' || c == '[' || c == ']' || c == '/' || c == '-':
		return 0.333
	case c == 'm' || c == 'W' || c == '@':
		return 0.9
	case c == 'w' || c == 'M':
		return 0.75
	case c >= 'A' && c <= 'Z':
		return 0.667
	}
	return 0.556
}

// fallbackFont is the font used when the default appearance names no
// usable font (standard 14, not embedded).
func fallbackFont(name pdfread.Name) pdfread.Dict {
	base := pdfread.Name("Helvetica")
	switch name {
	case "Cour":
		base = "Courier"
	case "TiRo":
		base = "Times-Roman"
	case "HeBo":
		base = "Helvetica-Bold"
	case "ZaDb":
		return pdfread.Dict{"Type": pdfread.Name("Font"), "Subtype": pdfread.Name("Type1"), "BaseFont": pdfread.Name("ZapfDingbats")}
	}
	return pdfread.Dict{"Type": pdfread.Name("Font"), "Subtype": pdfread.Name("Type1"), "BaseFont": base, "Encoding": pdfread.Name("WinAnsiEncoding")}
}
