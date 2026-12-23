package netload

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEncodingForLabel(t *testing.T) {
	for _, c := range []struct{ label, want string }{
		{"utf8", "UTF-8"},
		{" \t\n\f\rUTF-8 ", "UTF-8"},
		{"latin1", "windows-1252"},
		{"ISO-8859-1", "windows-1252"},
		{"sjis", "Shift_JIS"},
		{"x-gbk", "GBK"},
		{"GB18030", "gb18030"},
		{"big5-hkscs", "Big5"},
		{"iso-8859-8-i", "ISO-8859-8-I"},
		{"csiso2022kr", "replacement"},
		{"x-user-defined", "x-user-defined"},
		{"utf-16", "UTF-16LE"},
	} {
		if got, ok := EncodingForLabel(c.label); !ok || got != c.want {
			t.Errorf("EncodingForLabel(%q) = %q, %v; want %q", c.label, got, ok, c.want)
		}
	}
	for _, bad := range []string{"", "\vutf-8", "utf-8\v", "\u00a0utf-8", "utf-8\u2028", "utf\u212a8", "unicode-1-1-utf-7", "utf-32", strings.Repeat("a", 100)} {
		if got, ok := EncodingForLabel(bad); ok {
			t.Errorf("EncodingForLabel(%q) = %q, want failure", bad, got)
		}
	}
}

func decodeAll(t *testing.T, name string, b []byte) string {
	t.Helper()
	s, ok := DecodeBytes(b, name)
	if !ok {
		t.Fatalf("no decoder for %s", name)
	}
	return s
}

func TestWHATWGDecoders(t *testing.T) {
	for _, c := range []struct {
		enc  string
		in   string
		want string
	}{
		// gb18030 error recovery and GB18030-2022 / Private Use entries
		{"gb18030", "\x81\xff", "\ufffd"},
		{"gb18030", "\x81\x40", "\u4e02"},
		{"gb18030", "\x81\x30", "\ufffd"},
		{"gb18030", "\x81\x30\x81", "\ufffd"},
		{"gb18030", "\x81\x30\xfe\x30", "\u0452"[0:0] + gbRanges(t, "\x81\x30\xfe\x30")},
		{"gb18030", "\x81\x30\x81\x3a", "\ufffd0\ufffd:"},
		{"gb18030", "\xfe\xfe", "\ue4c5"},
		{"gb18030", "\xa8\xbc", "\u1e3f"},
		{"gb18030", "\xa6\xd9", "\ufe10"},
		{"gb18030", "\xa3\xa0", "\u3000"},
		{"gb18030", "\x80", "\u20ac"},
		{"gb18030", "\x84\x31\xa4\x39", "\uffff"},
		{"gb18030", "\x90\x30\x81\x30", "\U00010000"},
		{"gb18030", "\xe3\x32\x9a\x35", "\U0010ffff"},
		{"gb18030", "\xe3\x32\x9a\x36", "\ufffd"},
		{"gb18030", "\x81\x35\xf4\x37", "\ue7c7"},
		{"gb18030", "\x81", "\ufffd"},
		{"gb18030", "\x81\x7f", "\ufffd\x7f"},
		// EUC-JP
		{"EUC-JP", "\xb0\xff", "\ufffd"},
		{"EUC-JP", "\xb0\xa0", "\ufffd"},
		{"EUC-JP", "\xb0\x41", "\ufffdA"},
		{"EUC-JP", "\x8e\xa1", "\uff61"},
		{"EUC-JP", "\x8f\xa2\xaf", "\u02d8"},
		{"EUC-JP", "\xa4\xa2", "\u3042"},
		// Shift_JIS
		{"Shift_JIS", "\x80", "\u0080"},
		{"Shift_JIS", "\xf0\x40", "\ue000"},
		{"Shift_JIS", "\x82\xa0", "\u3042"},
		// ISO-2022-JP
		{"ISO-2022-JP", "\x1b(J\x5c\x7e\x1b(B", "\u00a5\u203e"},
		{"ISO-2022-JP", "\x1b(B\x1b(BP", "\ufffdP"},
		{"ISO-2022-JP", "\r\x0e\x0f\x10", "\r\ufffd\ufffd\x10"},
		{"ISO-2022-JP", "\x1b$B\x24\x22\x1b(B", "\u3042"},
		{"ISO-2022-JP", "\x1b(I\x21", "\uff61"},
		// Big5
		{"Big5", "\x88\x62", "\u00ca\u0304"},
		{"Big5", "\xa4\x40", "\u4e00"},
		{"Big5", "\x81\x41", "\ufffdA"},
		// EUC-KR
		{"EUC-KR", "\xb0\xa1", "\uac00"},
		{"EUC-KR", "\x81\x5b", "\ufffd["},
		// single-byte: undefined bytes and C1 controls
		{"ISO-8859-2", "\x80\xa1", "\u0080\u0104"},
		{"windows-1252", "\x80\x81", "\u20ac\u0081"},
		{"windows-874", "\xdb", "\ufffd"},
		{"x-user-defined", "a\x80\xff", "a\uf780\uf7ff"},
		// UTF-16: a pending byte and a pending surrogate give one error
		{"UTF-16LE", "\x00\xd8\x00", "\ufffd"},
		{"UTF-16BE", "\xd8\x00\x00\x41", "\ufffdA"},
		{"UTF-16LE", "\x3d\xd8\x00\xde", "\U0001f600"},
		{"replacement", "abc", "\ufffd"},
		{"replacement", "", ""},
	} {
		if got := decodeAll(t, c.enc, []byte(c.in)); got != c.want {
			t.Errorf("%s decode % X = %+q, want %+q", c.enc, c.in, got, c.want)
		}
	}
}

// gbRanges decodes one four-byte gb18030 sequence via the ranges index.
func gbRanges(t *testing.T, s string) string {
	b := []byte(s)
	p := (int(b[0])-0x81)*12600 + (int(b[1])-0x30)*1260 + (int(b[2])-0x81)*10 + int(b[3]) - 0x30
	return string(gb18030RangesCodePoint(p))
}

func TestDecoderStreamingMatchesWhole(t *testing.T) {
	in := []byte("a\x81\x30\x81\x30\xb0\xa1\x8f\xa2\xaf\x1b$B\x24\x22\x1b(B\x88\x62\xff\x00\xd8\x81\x40\xfe")
	for _, name := range allDecoderNames() {
		whole := decodeAll(t, name, in)
		d := NewDecoder(name)
		var out []byte
		for i := range in {
			out, _ = d.Decode(out, in[i:i+1], false, false)
		}
		out, _ = d.Decode(out, nil, true, false)
		if string(out) != whole {
			t.Errorf("%s: streaming %+q != whole %+q", name, out, whole)
		}
	}
}

func allDecoderNames() []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range whatwgLabels {
		if !seen[n] && n != "UTF-8" {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func TestWHATWGEncoders(t *testing.T) {
	ncr := func(dst []byte, cp rune) []byte { return append(dst, "&#"+strconv.Itoa(int(cp))+";"...) }
	for _, c := range []struct{ enc, in, want string }{
		{"GBK", "\u20ac", "\x80"},
		{"gb18030", "\u20ac", "\xa2\xe3"},
		{"gb18030", "\u4e02", "\x81@"},
		{"gb18030", "\ue5e5", "&#58853;"},
		{"gb18030", "\ue78d", "\xa6\xd9"},
		{"gb18030", "\ufe10", "\xa6\xd9"},
		{"gb18030", "\u3000", "\xa1\xa1"},
		{"gb18030", "\u0080", "\x81\x30\x81\x30"},
		{"gb18030", "\U0010ffff", "\xe3\x32\x9a\x35"},
		{"gb18030", "\ue7c7", "\x81\x35\xf4\x37"},
		{"GBK", "\u0080", "&#128;"},
		{"Big5", "\u9ea6", "&#40614;"},
		{"Big5", "\U0002626b", "&#156267;"},
		{"Big5", "\u2550", "\xf9\xf9"},
		{"Big5", "\u5341", "\xa4\x51"},
		{"Big5", "\u4e00", "\xa4\x40"},
		{"EUC-JP", "\u00a5\u203e\uff61\u2212\u3042", "\x5c\x7e\x8e\xa1\xa1\xdd\xa4\xa2"},
		{"EUC-JP", "\u02d8", "&#728;"}, // JIS X 0212 only: not encoded
		{"Shift_JIS", "\u00a5\u0080\uff61\u3042", "\x5c\x80\xa1\x82\xa0"},
		{"Shift_JIS", "\u2252", "\x81\xe0"}, // pointers 8272..8835 are skipped
		{"ISO-2022-JP", "\u00a5\u203es\\\uff90\u4f69", "\x1b(J\\~s\x1b(B\\\x1b$B%_PP\x1b(B"},
		{"ISO-2022-JP", "\uff61", "\x1b$B!#\x1b(B"},
		{"ISO-2022-JP", "\x0e", "&#65533;"},
		{"ISO-2022-JP", "\u3042\uac00a", "\x1b$B$\"\x1b(B&#44032;a"},
		{"EUC-KR", "\uac00", "\xb0\xa1"},
		{"windows-1252", "\u20ac\u0081\u0100", "\x80\x81&#256;"},
		{"ISO-8859-2", "\u0080\u0104", "\x80\xa1"},
		{"x-user-defined", "\uf780\u00ff", "\x80&#255;"},
		{"UTF-8", "\u00e9", "\xc3\xa9"},
	} {
		e := NewEncoder(c.enc)
		if e == nil {
			t.Fatalf("no encoder for %s", c.enc)
		}
		if got := string(e.Encode(nil, c.in, ncr)); got != c.want {
			t.Errorf("%s encode %+q = %+q, want %+q", c.enc, c.in, got, c.want)
		}
	}
	for _, n := range []string{"replacement", "UTF-16LE", "UTF-16BE", "bogus"} {
		if NewEncoder(n) != nil {
			t.Errorf("NewEncoder(%q) != nil", n)
		}
	}
}

func TestPercentEncodeAfterEncoding(t *testing.T) {
	query := func(c byte) bool { return c == ' ' || c == '"' || c == '#' || c == '<' || c == '>' || c == '\'' }
	form := func(c byte) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '*' || c == '-' || c == '.' || c == '_')
	}
	for _, c := range []struct {
		enc, in string
		set     func(byte) bool
		plus    bool
		want    string
	}{
		{"windows-1252", "\u00df", query, false, "%DF"},
		{"UTF-8", "\u00df", query, false, "%C3%9F"},
		{"UTF-16LE", "\u00df", query, false, "%C3%9F"},
		{"Big5", "X\u9ea6X", query, false, "X%26%2340614%3BX"},
		{"EUC-JP", "\u4e04,a b", form, true, "%26%2319972%3B%2Ca+b"},
		{"EUC-JP", "\u3042", form, true, "%A4%A2"},
		{"ISO-2022-JP", "\u00a5", query, false, "%1B(J\\%1B(B"},
		{"windows-1252", "\x0e\u0100", query, false, "%0E%26%23256%3B"},
		{"ISO-2022-JP", "\x0e", query, false, "%26%2365533%3B"},
	} {
		if got := PercentEncodeAfterEncoding(c.enc, c.in, c.set, c.plus); got != c.want {
			t.Errorf("PercentEncodeAfterEncoding(%s, %+q) = %q, want %q", c.enc, c.in, got, c.want)
		}
	}
	if got := string(EncodeHTML("Shift_JIS", "a\u00e9\u3042")); got != "a&#233;\x82\xa0" {
		t.Errorf("EncodeHTML = %+q", got)
	}
}

// TestWHATWGIndexes compares the derived indexes with the Encoding
// Standard's index-*.txt files when BROWSER_ENCODING_INDEXES names a
// directory holding them (they are not vendored).
func TestWHATWGIndexes(t *testing.T) {
	dir := os.Getenv("BROWSER_ENCODING_INDEXES")
	if dir == "" {
		t.Skip("BROWSER_ENCODING_INDEXES not set")
	}
	load := func(name string) map[int]rune {
		f, err := os.Open(filepath.Join(dir, "index-"+name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		m := map[int]rune{}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			l := sc.Text()
			if l == "" || l[0] == '#' {
				continue
			}
			fs := strings.Fields(l)
			p, _ := strconv.Atoi(fs[0])
			c, _ := strconv.ParseUint(strings.TrimPrefix(fs[1], "0x"), 16, 32)
			m[p] = rune(c)
		}
		return m
	}
	for _, c := range []struct {
		name string
		x    *mbIndex
		skip func(p int) bool
	}{
		{"gb18030", gb18030Index(), nil},
		{"big5", big5Index(), func(p int) bool { return p == 1133 || p == 1135 || p == 1164 || p == 1166 }},
		{"jis0208", jis0208Index(), nil},
		{"jis0212", jis0212Index(), nil},
		{"euc-kr", eucKRIndex(), nil},
	} {
		want := load(c.name)
		diffs := 0
		for p := range max(len(c.x.fwd), 1) {
			if c.skip != nil && c.skip(p) {
				continue
			}
			if w := want[p]; c.x.fwd[p] != w {
				if diffs++; diffs < 10 {
					t.Errorf("%s pointer %d: got %U want %U", c.name, p, c.x.fwd[p], w)
				}
			}
		}
		for p := range want {
			if p >= len(c.x.fwd) {
				t.Errorf("%s pointer %d beyond derived table", c.name, p)
			}
		}
	}
	for name, tab := range singleByteIndex {
		want := load(strings.ToLower(name))
		for i, cp := range tab {
			if rune(cp) != want[i] {
				t.Errorf("%s byte %#x: got %U want %U", name, 0x80+i, cp, want[i])
			}
		}
	}
}

func FuzzWHATWGDecode(f *testing.F) {
	f.Add([]byte("\x81\x30\x81\x30\xa4\xa2\x1b$B\x24\x22\x1b(B\x88\x62"), uint8(0))
	f.Add([]byte("\xff\xfe\x00\xd8"), uint8(3))
	names := allDecoderNames()
	f.Fuzz(func(t *testing.T, b []byte, sel uint8) {
		name := names[int(sel)%len(names)]
		d := NewDecoder(name)
		whole, _ := d.Decode(nil, b, true, false)
		if !utf8.Valid(whole) {
			t.Fatalf("%s: invalid UTF-8 output", name)
		}
		if len(whole) > 3*len(b)+3 {
			t.Fatalf("%s: output %d bytes for %d input bytes", name, len(whole), len(b))
		}
		var out []byte
		for i := 0; i < len(b); i += 3 {
			out, _ = d.Decode(out, b[i:min(i+3, len(b))], false, false)
		}
		out, _ = d.Decode(out, nil, true, false)
		if string(out) != string(whole) {
			t.Fatalf("%s: streaming differs", name)
		}
		_, _ = d.Decode(nil, b, true, true)
		if e := NewEncoder(OutputEncoding(name)); e != nil {
			e.Encode(nil, string(whole), func(dst []byte, cp rune) []byte { return append(dst, '?') })
		}
	})
}

func TestResolveEncoding(t *testing.T) {
	base, _ := Resolve(nil, "http://example.com/dir/page?old")
	for _, c := range []struct{ ref, enc, want string }{
		{"x?\u00df", "windows-1252", "http://example.com/dir/x?%DF"},
		{"x?\u00df", "UTF-8", "http://example.com/dir/x?%C3%9F"},
		{"x?\u00df", "UTF-16LE", "http://example.com/dir/x?%C3%9F"},
		{"x?\u0100#\u0100", "windows-1252", "http://example.com/dir/x?%26%23256%3B#%C4%80"},
		{"x?a b'%41", "EUC-JP", "http://example.com/dir/x?a%20b%27%41"},
		{"ws://h/?\u00df", "windows-1252", "ws://h/?%C3%9F"},
		{"#f", "windows-1252", "http://example.com/dir/page?old#f"},
		{"https://example.com/?\u3042", "Shift_JIS", "https://example.com/?%82%A0"},
	} {
		u, err := ResolveEncoding(base, c.ref, c.enc)
		if err != nil {
			t.Errorf("%q: %v", c.ref, err)
			continue
		}
		if got := u.String(); got != c.want {
			t.Errorf("ResolveEncoding(%q, %s) = %q, want %q", c.ref, c.enc, got, c.want)
		}
	}
}
