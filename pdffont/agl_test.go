package pdffont

import (
	"strings"
	"testing"
)

func TestGlyphToUnicode(t *testing.T) {
	cases := []struct {
		name string
		want string
		ok   bool
	}{
		{"A", "A", true},
		{"Aacute", "Á", true},
		{"space", " ", true},
		{"a1", "\u2701", true},       // ZapfDingbats
		{"a206", "\u2770", true},     // ZapfDingbats
		{"f_f_i", "ffi", true},       // ligature components
		{"ff", "\uFB00", true},       // AGL ligature
		{"fi", "\uFB01", true},       //
		{"dotlessi", "ı", true},      //
		{"dotlessj", "\u0237", true}, // TeX table, replaces the private-use AGL value
		{"nbspace", "\u00A0", true},
		{"angbracketleft", "\u27E8", true}, // TeX table
		{"parenleftbig", "(", true},        // TeX math extension size variants
		{"parenleftBigg", "(", true},
		{"angbracketrightBig", "\u27E9", true},
		{"summationdisplay", "\u2211", true},
		{"uniondisplay", "\u22C3", true}, // n-ary form
		{"unionsqtext", "\u2A06", true},  // not a "uni" hex name
		{"radicalbt", "\u221A", true},
		{"hatwider", "\u0302", true},
		{"tildewide", "\u02DC", true},
		{"FFIsmall", "ffi", true}, // TeX small capitals
		{"Germandblssmall", "ss", true},
		{"lessorsimilar", "\u2272", true},
		{"notsubsetordbleql", "\u2AC5\u0338", true},
		{"parenleftbt", "\uF8ED", true}, // AGL wins over the variant rules
		{"foosmall", "", false},
		{"nonamebig", "", false},
		{"uni20AC", "€", true},
		{"uni20ac", "€", true},
		{"uni0041030A", "A\u030A", true},
		{"u1F600", "\U0001F600", true},
		{"u20AC", "€", true},
		{"uniD800", "", false},
		{"uni20A", "", false},
		{"u110000", "", false},
		{"A.sc", "A", true},
		{"a.alt01", "a", true},
		{"T_h.liga", "Th", true},
		{".notdef", "", false},
		{"", "", false},
		{"g123", "", false},
		{"glyph42", "", false},
		{"dalethatafpatah", "\u05D3\u05B2", true},
		{"Lcommaaccent", "Ļ", true},
		{"Euro", "€", true},
		{"foo_A", "A", true},
		{strings.Repeat("A", 300), "", false},
	}
	for _, c := range cases {
		got, ok := GlyphToUnicode(c.name)
		if got != c.want || ok != c.ok {
			t.Errorf("GlyphToUnicode(%q) = %q %v, want %q %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestUnicodeToGlyphName(t *testing.T) {
	cases := map[rune]string{
		'A': "A", ' ': "space", 0x20AC: "Euro", 0xA0: "nbspace", 0x2206: "Delta",
		0x03A9: "Omegagreek", 0xFB01: "fi", 0x2701: "a1", 0x00E9: "eacute", '\'': "quotesingle",
		0x2019: "quoteright", 0x2212: "minus",
	}
	for r, want := range cases {
		if got, ok := UnicodeToGlyphName(r); !ok || got != want {
			t.Errorf("UnicodeToGlyphName(%U) = %q %v, want %q", r, got, ok, want)
		}
	}
	if _, ok := UnicodeToGlyphName(0x10FFFD); ok {
		t.Error("unexpected name")
	}
	names := UnicodeToGlyphNames(0xA0)
	if len(names) < 2 || names[0] != "nbspace" {
		t.Errorf("UnicodeToGlyphNames(U+00A0) = %v", names)
	}
}

func TestEncodings(t *testing.T) {
	count := func(e *[256]string) int {
		n := 0
		for _, s := range e {
			if s != "" {
				n++
			}
		}
		return n
	}
	if n := count(&StandardEncoding); n != 149 {
		t.Errorf("StandardEncoding has %d names", n)
	}
	checks := []struct {
		enc  *[256]string
		code int
		want string
	}{
		{&StandardEncoding, 0x27, "quoteright"}, {&StandardEncoding, 0x60, "quoteleft"}, {&StandardEncoding, 0xA4, "fraction"},
		{&StandardEncoding, 0xFB, "germandbls"}, {&StandardEncoding, 0x80, ""},
		{&WinAnsiEncoding, 0x80, "Euro"}, {&WinAnsiEncoding, 0xA0, "space"}, {&WinAnsiEncoding, 0xAD, "hyphen"},
		{&WinAnsiEncoding, 0x7F, "bullet"}, {&WinAnsiEncoding, 0x27, "quotesingle"}, {&WinAnsiEncoding, 0xFF, "ydieresis"},
		{&MacRomanEncoding, 0xDB, "currency"}, {&MacRomanEncoding, 0xCA, "space"}, {&MacRomanEncoding, 0x80, "Adieresis"},
		{&MacExpertEncoding, 0x21, "exclamsmall"}, {&MacExpertEncoding, 0x56, "ff"},
		{&SymbolEncoding, 0x41, "Alpha"}, {&SymbolEncoding, 0xF0, ""}, {&SymbolEncoding, 0xA0, "Euro"},
		{&ZapfDingbatsEncoding, 0x21, "a1"}, {&ZapfDingbatsEncoding, 0x80, "a89"}, {&ZapfDingbatsEncoding, 0xFE, "a191"},
		{&PDFDocEncoding, 0x18, "breve"}, {&PDFDocEncoding, 0x8A, "minus"}, {&PDFDocEncoding, 0xA0, "Euro"},
		{&PDFDocEncoding, 0xAD, ""}, {&PDFDocEncoding, 0x41, "A"}, {&PDFDocEncoding, 0x9F, ""},
		{&cffExpertEncoding, 0x21, "exclamsmall"}, {&cffExpertEncoding, 0xFF, "Ydieresissmall"},
	}
	for _, c := range checks {
		if got := c.enc[c.code]; got != c.want {
			t.Errorf("code %#x: %q, want %q", c.code, got, c.want)
		}
	}
	// Every encoding name maps to Unicode, and back to a name of the
	// same character.
	for _, e := range []*[256]string{&StandardEncoding, &WinAnsiEncoding, &MacRomanEncoding, &MacExpertEncoding,
		&SymbolEncoding, &ZapfDingbatsEncoding, &PDFDocEncoding, &cffExpertEncoding} {
		for code, n := range e {
			if n == "" {
				continue
			}
			u, ok := GlyphToUnicode(n)
			if !ok {
				t.Errorf("code %#x: %q has no Unicode value", code, n)
				continue
			}
			r := []rune(u)
			if len(r) != 1 {
				continue
			}
			back, ok := UnicodeToGlyphName(r[0])
			if u2, _ := GlyphToUnicode(back); !ok || u2 != u {
				t.Errorf("%q → %U → %q", n, r[0], back)
			}
		}
	}
	if len(cffStandardStrings) != 391 || cffStandardStrings[390] != "Semibold" {
		t.Errorf("standard strings: %d", len(cffStandardStrings))
	}
	if len(macGlyphNames) != 258 {
		t.Errorf("mac glyph names: %d", len(macGlyphNames))
	}
}
