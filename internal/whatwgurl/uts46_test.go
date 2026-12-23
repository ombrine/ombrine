package whatwgurl

import (
	"bufio"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

func TestUTS46Examples(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"faß.de", "xn--fa-hia.de"},
		{"Faß.DE", "xn--fa-hia.de"},
		{"bücher.example", "xn--bcher-kva.example"},
		{"例え.テスト", "xn--r8jz45g.xn--zckzah"},
		{"пример.рф", "xn--e1afmkfd.xn--p1ai"},
		{"ＥＸＡＭＰＬＥ。com", "example.com"},
		{"xn--zca.ß", "xn--zca.xn--zca"},
		{"a\u0300.b", "xn--0ca.b"},       // NFC composes
		{"\u00e0\u0323", "xn--ksa952l"},  // decompose, reorder, compose: U+1EA1 U+0300
		{"a\u0323\u0300", "xn--ksa952l"}, // canonical reordering
		{"ශ්\u200dරී", "xn--10cl1a0b660p"},
		{"نامه\u200cای", "xn--mgba3gch31f060k"},
		{"x..ß", "x..xn--zca"},
		{"ß.", "xn--zca."},
		{"\u3164a", "a"}, // ignored
		{"한국", "xn--3e0b707e"},
		{"\u1100\u1161\u11a8", "xn--p39a"}, // Hangul composition: 각
		{"☕.example", "xn--53h.example"},
		{"\U0003e8ac.ܩ.쯙5", "xn--t92s.xn--znb.xn--5-y88f"}, // Unicode 18
	} {
		got, ok := uts46ToASCII(tc.in)
		if !ok || got != tc.want {
			t.Errorf("uts46ToASCII(%+q) = %q, %v; want %q", tc.in, got, ok, tc.want)
		}
	}
	for _, in := range []string{
		"\u200d.example", // CONTEXTJ
		"a\u200cb",       // ZWNJ between non-joining letters
		"يa",             // Bidi rule
		"0à.\u05d0",      // B1 for the LTR label of a Bidi domain name
		"\ufffd.com",
		"xn--a.ß",
		"xn--tešla",
		"\u0301a", // V6
		"xn--.ß",  // decodes to empty
		"xn--abc-.ß",
		"xn--8i7caa.ß",       // decodes to mapped code points (ｗｗｗ)
		"xn--a\u0300-kp0a.ß", // non-ASCII in an xn-- label
		"a\xffb",
		"xn--" + punyString("xn--ß") + ".ß",   // decodes to a label starting with "xn--" (V4)
		"xn--" + punyString("a\u0300") + ".ß", // V1: decodes to a label not in NFC
		"xn--" + punyString("\u0301a") + ".ß", // V6
	} {
		if got, ok := uts46ToASCII(in); ok {
			t.Errorf("uts46ToASCII(%+q) = %q, want failure", in, got)
		}
	}
}

func punyString(s string) string {
	var b strings.Builder
	punycodeEncode(&b, []rune(s))
	return b.String()
}

func TestPunycodeRFC3492(t *testing.T) {
	// RFC 3492 section 7.1 samples (lowercased).
	for _, tc := range []struct{ u, a string }{
		{"\u0644\u064A\u0647\u0645\u0627\u0628\u062A\u0643\u0644\u0645\u0648\u0634\u0639\u0631\u0628\u064A\u061F", "egbpdaj6bu4bxfgehfvwxn"},
		{"\u4ED6\u4EEC\u4E3A\u4EC0\u4E48\u4E0D\u8BF4\u4E2D\u6587", "ihqwcrb4cv8a8dqg056pqjye"},
		{"\u05DC\u05DE\u05D4\u05D4\u05DD\u05E4\u05E9\u05D5\u05D8\u05DC\u05D0\u05DE\u05D3\u05D1\u05E8\u05D9\u05DD\u05E2\u05D1\u05E8\u05D9\u05EA", "4dbcagdahymbxekheh6e0a7fei0b"},
		{"3\u5E74b\u7D44\u91D1\u516B\u5148\u751F", "3b-ww4c5e180e575a65lsy2b"},
		{"\u30D1\u30D5\u30A3\u30FC\u0064\u0065\u30EB\u30F3\u30D0", "de-jg4avhby1noc0d"},
		{"-> $1.00 <-", "-> $1.00 <--"},
	} {
		var b strings.Builder
		if !punycodeEncode(&b, []rune(tc.u)) || b.String() != tc.a {
			t.Errorf("encode %+q = %q, want %q", tc.u, b.String(), tc.a)
		}
		d, ok := punycodeDecode([]byte(tc.a))
		if !ok || string(d) != tc.u {
			t.Errorf("decode %q = %+q %v, want %+q", tc.a, string(d), ok, tc.u)
		}
	}
	for _, bad := range []string{
		"-abc",                          // delimiter without basic code points: '-' is no digit
		"a!",                            // invalid digit
		"99999999999999",                // overflow
		strings.Repeat("a", 5000) + "!", // invalid digit at the end of a long label
	} {
		if d, ok := punycodeDecode([]byte(bad)); ok {
			t.Errorf("decode %.20q = %d code points, want failure", bad, len(d))
		}
	}
	// Surrogates and code points beyond U+10FFFF are rejected.
	for _, cp := range []rune{0xD800, 0xDFFF, 0x110000} {
		// Hand-encode a single code point with the encoder's arithmetic.
		var b strings.Builder
		punycodeEncode(&b, []rune{cp})
		if _, ok := punycodeDecode([]byte(b.String())); ok {
			t.Errorf("decode of encoded %U succeeded", cp)
		}
	}
	// Overflow on encode: delta reaches (0x10FFFF-0x80)*4001 > 2^31-1.
	long := []rune(strings.Repeat("\u0080", 4000) + "\U0010FFFF")
	var b strings.Builder
	if punycodeEncode(&b, long) {
		t.Error("encode overflow not detected")
	}
	b.Reset()
	if punyEncodeLong(&b, long, 0) {
		t.Error("encode overflow not detected (long path)")
	}
}

// TestPunycodeLongPaths checks that the n·log n encoder and decoder agree
// with the plain RFC 3492 loops.
func TestPunycodeLongPaths(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	pools := [][]rune{
		[]rune("abc-0\u00e0\u00e1\u00fc\u4e00\u4e01\u05d0\U0001F600"),
		[]rune("x\u0100\u0101\u0102\u0103"),
		[]rune("\u00e9\U0003134A"),
		[]rune("\u00e9\U0010FFFD"), // overflows from about 1900 copies of U+00E9 on
	}
	overflows := 0
	for iter := 0; iter < 300; iter++ {
		pool := pools[iter%len(pools)]
		n := 1 + r.IntN(400)
		if iter%len(pools) == 3 {
			n = 3000 + r.IntN(2000)
		}
		l := make([]rune, n)
		for i := range l {
			l[i] = pool[r.IntN(len(pool))]
		}
		b := 0
		var pre strings.Builder
		for _, c := range l {
			if c < 0x80 {
				pre.WriteByte(byte(c))
				b++
			}
		}
		if b > 0 {
			pre.WriteByte('-')
		}
		var s1, s2 strings.Builder
		s1.WriteString(pre.String())
		s2.WriteString(pre.String())
		ok1 := punyEncodeShort(&s1, l, b)
		ok2 := punyEncodeLong(&s2, l, b)
		if ok1 != ok2 || ok1 && s1.String() != s2.String() {
			t.Fatalf("encode %+q: short %q %v, long %q %v", string(l), s1.String(), ok1, s2.String(), ok2)
		}
		if !ok1 {
			overflows++
			continue
		}
		d, ok := punycodeDecode([]byte(s1.String()))
		if !ok || string(d) != string(l) {
			t.Fatalf("decode(encode(%+q)) = %+q, %v", string(l), string(d), ok)
		}
	}
	if overflows == 0 || overflows > 70 {
		t.Errorf("%d overflows: the test does not cover both outcomes", overflows)
	}
	// The placement functions agree on random insertion sequences.
	for iter := 0; iter < 200; iter++ {
		basic := []byte(strings.Repeat("ab", r.IntN(20)))
		var seq []punyInsertion
		for i := 0; i < 1+r.IntN(300); i++ {
			seq = append(seq, punyInsertion{rune(0x100 + i), r.IntN(len(basic) + i + 1)})
		}
		if a, b := punyPlaceShort(basic, seq), punyPlaceLong(basic, seq); string(a) != string(b) {
			t.Fatalf("placement differs: %+q vs %+q", string(a), string(b))
		}
	}
}

func TestDomainToUnicode(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"xn--fa-hia.de", "faß.de"},
		{"XN--FA-HIA.de", "faß.de"},
		{"xn--abc-.com", "xn--abc-.com"},
		{"xn--.com", "xn--.com"},
		{"xn--a.com", "\u0080.com"},
		{"xn--zz.com", "xn--zz.com"},
	} {
		if got := DomainToUnicode(tc.in); got != tc.want {
			t.Errorf("DomainToUnicode(%q) = %+q, want %+q", tc.in, got, tc.want)
		}
	}
}

func TestUTS46Bounds(t *testing.T) {
	// Long labels and domains finish quickly (n·log n) either way.
	start := time.Now()
	var distinct []rune
	for i := 0; i < 20000; i++ {
		distinct = append(distinct, rune(0x4E00+20000-i))
	}
	out, ok := uts46ToASCII(string(distinct))
	if !ok {
		t.Error("label of 20000 distinct code points failed")
	}
	if back, ok := uts46ToASCII(out + ".ß"); !ok || back != out+".xn--zca" {
		t.Error("label of 20000 distinct code points does not round-trip")
	}
	if _, ok := uts46ToASCII(strings.Repeat("\ufdfa", uts46MaxDomain/18+1)); ok {
		t.Error("over-long domain succeeded")
	}
	// Many combining marks: n log n reordering.
	marks := "a" + strings.Repeat("\u0301\u0323", 50000)
	if _, ok := uts46ToASCII(marks); !ok {
		t.Error("100000-mark label failed")
	}
	if _, ok := uts46ToASCII(strings.Repeat("\u0628\u200c\u064b", 100000)); ok {
		t.Error("ZWNJ label succeeded")
	}
	if _, ok := uts46ToASCII("a.xn--" + strings.Repeat("9", 1<<19) + ".ß"); ok {
		t.Error("long invalid Punycode succeeded")
	}
	ascii := strings.Repeat("ａ", 100000) + ".ß"
	if got, ok := uts46ToASCII(ascii); !ok || len(got) != 100000+len(".xn--zca") {
		t.Errorf("long ASCII label: %v", ok)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("bounds test took %v", d)
	}
}

// parseIdnaTestField unescapes an IdnaTestV2.txt column (\uXXXX and
// \x{XXXX}); ok is false if it contains a surrogate escape, which a Go
// (UTF-8) string cannot carry.
func parseIdnaTestField(s string) (string, bool) {
	if s == `""` {
		return "", true
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			i++
			continue
		}
		var hexs string
		switch {
		case s[i+1] == 'u' && i+6 <= len(s):
			hexs, i = s[i+2:i+6], i+6
		case s[i+1] == 'x' && i+2 < len(s) && s[i+2] == '{':
			j := strings.IndexByte(s[i:], '}')
			if j < 0 {
				return "", false
			}
			hexs, i = s[i+3:i+j], i+j+1
		default:
			b.WriteByte(s[i])
			i++
			continue
		}
		v, err := strconv.ParseUint(hexs, 16, 32)
		if err != nil || v >= 0xD800 && v <= 0xDFFF || v > utf8.MaxRune {
			return "", false
		}
		b.WriteRune(rune(v))
	}
	return b.String(), true
}

// TestIdnaTestV2Full checks every toAsciiN line of a full IdnaTestV2.txt
// (env BROWSER_IDNATEST) against uts46ToASCII, the UTS #46 ToASCII
// itself: unlike DomainToASCII it also processes ASCII-only input.
// Like WPT's url/tools/IdnaTestV2-parser.py, the statuses A4_1, A4_2
// (VerifyDnsLength=false), V2, V3 (CheckHyphens=false) and U1
// (UseSTD3ASCIIRules=false) are ignored. Since Unicode 16 the
// UseSTD3ASCIIRules flag only adds the U1 validity check (the mapping
// table no longer has disallowed_STD3_* statuses), so with U1 ignored the
// file's toAsciiN value is exactly the expected output for
// UseSTD3ASCIIRules=false. Lines whose source contains a surrogate escape
// are skipped: Go strings are UTF-8, and the URL parser only ever passes
// scalar value strings (a lone surrogate becomes U+FFFD before this
// point).
func TestIdnaTestV2Full(t *testing.T) {
	path := os.Getenv("BROWSER_IDNATEST")
	if path == "" {
		t.Skip("set BROWSER_IDNATEST to a full IdnaTestV2.txt")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n, skipped, fails := 0, 0, 0
	for line := 0; sc.Scan(); {
		line++
		text := sc.Text()
		if strings.HasPrefix(text, "# Version: ") {
			if v := strings.TrimSpace(text[len("# Version: "):]); v != uts46UnicodeVersion {
				t.Logf("IdnaTestV2.txt is version %s, tables are %s", v, uts46UnicodeVersion)
			}
		}
		if i := strings.Index(text, "#"); i >= 0 {
			text = text[:i]
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		cols := strings.Split(text, ";")
		if len(cols) < 5 {
			t.Fatalf("line %d: %d columns", line, len(cols))
		}
		for i := range cols {
			cols[i] = strings.TrimSpace(cols[i])
		}
		source, ok := parseIdnaTestField(cols[0])
		if !ok {
			skipped++
			continue
		}
		toUnicode := source
		if cols[1] != "" {
			toUnicode, _ = parseIdnaTestField(cols[1])
		}
		toASCII := toUnicode
		if cols[3] != "" {
			if toASCII, ok = parseIdnaTestField(cols[3]); !ok {
				skipped++
				continue
			}
		}
		st := cols[4]
		if st == "" {
			st = cols[2]
		}
		var statuses []string
		for _, s := range strings.Split(strings.Trim(st, "[]"), ",") {
			switch s = strings.TrimSpace(s); s {
			case "", "A4_1", "A4_2", "U1", "V2", "V3":
			default:
				statuses = append(statuses, s)
			}
		}
		n++
		got, ok := uts46ToASCII(source)
		switch {
		case len(statuses) > 0 && ok:
			t.Errorf("line %d: %+q: got %q, want failure %v", line, source, got, statuses)
			fails++
		case len(statuses) == 0 && !ok:
			t.Errorf("line %d: %+q: failed, want %q", line, source, toASCII)
			fails++
		case len(statuses) == 0 && got != toASCII:
			t.Errorf("line %d: %+q: got %q, want %q", line, source, got, toASCII)
			fails++
		}
		if fails > 50 {
			t.Fatal("too many failures")
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d lines checked, %d skipped (surrogates)", n, skipped)
}

// TestNFCNormalizationTest checks nfc against NormalizationTest.txt (env
// BROWSER_NORMTEST) for every test string made of valid code points, the
// only ones nfc is defined for.
func TestNFCNormalizationTest(t *testing.T) {
	path := os.Getenv("BROWSER_NORMTEST")
	if path == "" {
		t.Skip("set BROWSER_NORMTEST to NormalizationTest.txt")
	}
	uts46Init()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	parse := func(s string) ([]rune, bool) {
		var r []rune
		valid := true
		for _, h := range strings.Fields(s) {
			v, err := strconv.ParseUint(h, 16, 32)
			if err != nil {
				t.Fatal(err)
			}
			r = append(r, rune(v))
			if uts46Info(rune(v))&3 != stValid {
				valid = false
			}
		}
		return r, valid
	}
	n := 0
	for sc.Scan() {
		text := sc.Text()
		if i := strings.Index(text, "#"); i >= 0 {
			text = text[:i]
		}
		cols := strings.Split(text, ";")
		if len(cols) < 5 || strings.HasPrefix(text, "@") {
			continue
		}
		want, _ := parse(cols[1])
		wantK, _ := parse(cols[3])
		for i, c := range cols[:5] {
			src, valid := parse(c)
			if !valid {
				continue
			}
			w := want
			if i >= 3 {
				w = wantK
			}
			n++
			if got := nfcFull(src); string(got) != string(w) {
				t.Errorf("NFC(%U) = %U, want %U", src, got, w)
			}
		}
	}
	t.Logf("%d strings checked", n)
}

func FuzzDomainToASCII(f *testing.F) {
	for _, s := range []string{
		"faß.de", "例え.テスト", "xn--zca.ß", "a\u0323\u0300", "ශ්\u200dරී", "نامه\u200cای", "\U0003e8ac.ܩ.쯙5",
		"xn--a.ß", "x..ß", "Ａ。ｂ", "a\u200cb", "\u0644\u0665", "\ufdfa", "xn--ls8h.ß",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out, ok := DomainToASCII(in)
		if !ok {
			return
		}
		if out == "" {
			t.Fatalf("%+q: empty result", in)
		}
		for i := 0; i < len(out); i++ {
			if c := out[i]; c >= 0x80 || isForbiddenDomainCP(rune(c)) {
				t.Fatalf("%+q -> %q: forbidden byte %#x", in, out, c)
			}
		}
		if again, ok := DomainToASCII(out); !ok || again != out {
			t.Fatalf("%+q -> %q -> %q, %v", in, out, again, ok)
		}
		// UTS #46 processing is idempotent too.
		if !isASCIIString(in) {
			if again, ok := uts46ToASCII(out); !ok || again != out {
				t.Fatalf("%+q -> %q -> uts46 %q, %v", in, out, again, ok)
			}
		}
	})
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

var benchIDNs = []string{"bücher.example", "例え.テスト", "пример.рф", "xn--zca.faß.de", "www.مثال.إختبار"}

func BenchmarkDomainToASCII(b *testing.B) {
	xnet := idna.New(idna.MapForLookup(), idna.BidiRule(), idna.CheckJoiners(true), idna.CheckHyphens(false),
		idna.StrictDomainName(false), idna.VerifyDNSLength(false), idna.Transitional(false))
	uts46Init()
	for _, d := range benchIDNs {
		b.Run("uts46/"+d, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, ok := DomainToASCII(d); !ok {
					b.Fatal(d)
				}
			}
		})
		b.Run("xnet/"+d, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := xnet.ToASCII(d); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
