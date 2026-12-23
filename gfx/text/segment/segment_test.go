package segment

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// breakStrings splits s at the given break positions.
func splitAt(s string, pos []int) []string {
	var out []string
	last := 0
	for _, p := range pos {
		out = append(out, s[last:p])
		last = p
	}
	return out
}

func lbSplit(s string, opts LineBreakOptions) []string {
	var pos []int
	for _, b := range LineBreaks(s, opts) {
		pos = append(pos, b.Pos)
	}
	return splitAt(s, pos)
}

func TestLineBreaks(t *testing.T) {
	tests := []struct {
		name string
		in   string
		opts LineBreakOptions
		want []string
	}{
		{"english", "Hello, world! How are you?", LineBreakOptions{}, []string{"Hello, ", "world! ", "How ", "are ", "you?"}},
		{"hyphen", "well-known state-of-the-art", LineBreakOptions{}, []string{"well-", "known ", "state-", "of-", "the-", "art"}},
		{"numbers", "costs $12.50 or 50% (approx.)", LineBreakOptions{}, []string{"costs ", "$12.50 ", "or ", "50% ", "(approx.)"}},
		{"nbsp", "10\u00a0km away", LineBreakOptions{}, []string{"10\u00a0km ", "away"}},
		{"cjk", "日本語の文章、です。", LineBreakOptions{}, []string{"日", "本", "語", "の", "文", "章、", "で", "す。"}},
		{"cjk-brackets", "「こんにちは」と言った", LineBreakOptions{}, []string{"「こ", "ん", "に", "ち", "は」", "と", "言", "っ", "た"}},
		{"small-kana-strict", "ちょっと", LineBreakOptions{Strict: true}, []string{"ちょっ", "と"}},
		{"small-kana-normal", "ちょっと", LineBreakOptions{}, []string{"ち", "ょ", "っ", "と"}},
		{"korean", "한국어 문장입니다", LineBreakOptions{}, []string{"한", "국", "어 ", "문", "장", "입", "니", "다"}},
		{"korean-keepall", "한국어 문장입니다", LineBreakOptions{WordBreak: WordBreakKeepAll}, []string{"한국어 ", "문장입니다"}},
		{"breakall", "abc def", LineBreakOptions{WordBreak: WordBreakBreakAll}, []string{"a", "b", "c ", "d", "e", "f"}},
		{"anywhere", "ab, c", LineBreakOptions{Anywhere: true}, []string{"a", "b", ",", " ", "c"}},
		{"mandatory", "a\r\nb\nc", LineBreakOptions{}, []string{"a\r\n", "b\n", "c"}},
		{"emoji-zwj", "hi 👩‍👩‍👧 ok", LineBreakOptions{}, []string{"hi ", "👩‍👩‍👧 ", "ok"}},
		{"emoji-modifier", "👍🏽👍", LineBreakOptions{}, []string{"👍🏽", "👍"}},
		{"flags", "🇺🇸🇫🇷", LineBreakOptions{}, []string{"🇺🇸", "🇫🇷"}},
		{"combining", "e\u0301te\u0301 x", LineBreakOptions{}, []string{"e\u0301te\u0301 ", "x"}},
		{"quotes", "He said \"hi there\" today", LineBreakOptions{}, []string{"He ", "said ", "\"hi ", "there\" ", "today"}},
		{"zwsp", "foo\u200bbar", LineBreakOptions{}, []string{"foo\u200b", "bar"}},
		{"wj", "foo\u2060bar baz", LineBreakOptions{}, []string{"foo\u2060bar ", "baz"}},
	}
	for _, tc := range tests {
		got := lbSplit(tc.in, tc.opts)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestLineBreakFlags(t *testing.T) {
	s := "hyphen\u00adation\nnext"
	bs := LineBreaks(s, LineBreakOptions{})
	want := []Break{
		{Pos: strings.Index(s, "ation"), Hyphen: true},
		{Pos: strings.Index(s, "next"), Mandatory: true},
		{Pos: len(s), Mandatory: true},
	}
	if !reflect.DeepEqual(bs, want) {
		t.Errorf("got %+v want %+v", bs, want)
	}
	if LineBreaks("", LineBreakOptions{}) != nil {
		t.Error("empty input should give no breaks")
	}
	if got := BreakOpportunities("a b"); !reflect.DeepEqual(got, []int{2, 3}) {
		t.Errorf("BreakOpportunities: %v", got)
	}
}

func TestGraphemes(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"abc", []string{"a", "b", "c"}},
		{"e\u0301\u0302x", []string{"e\u0301\u0302", "x"}},
		{"\r\n\n", []string{"\r\n", "\n"}},
		{"👩‍👩‍👧x", []string{"👩‍👩‍👧", "x"}},
		{"👍🏽👍", []string{"👍🏽", "👍"}},
		{"🇺🇸🇫🇷🇩", []string{"🇺🇸", "🇫🇷", "🇩"}},
		{"\u1100\u1161\u11a8가", []string{"\u1100\u1161\u11a8", "가"}}, // jamo L V T, then precomposed
		{"क्षि", []string{"क्षि"}},                                   // Devanagari conjunct (GB9c)
		{"\u0e01\u0e33", []string{"\u0e01\u0e33"}},                   // Thai SARA AM is SpacingMark
		{"a\xffb", []string{"a", "\xff", "b"}},
	}
	for _, tc := range tests {
		got := splitAt(tc.in, GraphemeBoundaries(tc.in)[1:])
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: got %q want %q", tc.in, got, tc.want)
		}
		if FirstGrapheme(tc.in) != len(tc.want[0]) {
			t.Errorf("%q: FirstGrapheme=%d", tc.in, FirstGrapheme(tc.in))
		}
		if GraphemeCount(tc.in) != len(tc.want) {
			t.Errorf("%q: GraphemeCount=%d", tc.in, GraphemeCount(tc.in))
		}
	}
	if got := GraphemeBoundaries(""); !reflect.DeepEqual(got, []int{0}) {
		t.Errorf("empty: %v", got)
	}
	if FirstGrapheme("") != 0 {
		t.Error("FirstGrapheme empty")
	}
}

func TestWords(t *testing.T) {
	s := "Don't stop, 3.14 is π! e-mail_addr"
	got := splitAt(s, WordBoundaries(s)[1:])
	want := []string{"Don't", " ", "stop", ",", " ", "3.14", " ", "is", " ", "π", "!", " ", "e", "-", "mail_addr"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q want %q", got, want)
	}
	var words []string
	for _, w := range got {
		if IsWordLike(w) {
			words = append(words, w)
		}
	}
	if !reflect.DeepEqual(words, []string{"Don't", "stop", "3.14", "is", "π", "e", "mail_addr"}) {
		t.Errorf("words: %q", words)
	}
	if got := WordBoundaries(""); !reflect.DeepEqual(got, []int{0}) {
		t.Errorf("empty: %v", got)
	}
}

func TestBidi(t *testing.T) {
	type run struct {
		text  string
		level uint8
	}
	tests := []struct {
		name string
		in   string
		dir  Direction
		base uint8
		want []run
	}{
		{"ltr", "hello", Auto, 0, []run{{"hello", 0}}},
		{"rtl-auto", "שלום world", Auto, 1, []run{{"שלום ", 1}, {"world", 2}}},
		{"mixed-ltr", "abc אבג def", LTR, 0, []run{{"abc ", 0}, {"אבג", 1}, {" def", 0}}},
		{"numbers-in-rtl", "אבג 123 דה", RTL, 1, []run{{"אבג ", 1}, {"123", 2}, {" דה", 1}}},
		{"arabic-digits", "عدد ٣٤٥", Auto, 1, []run{{"عدد ", 1}, {"٣٤٥", 2}}},
		{"isolate", "abc \u2067אבג\u2069 def", LTR, 0, []run{{"abc \u2067", 0}, {"אבג", 1}, {"\u2069 def", 0}}},
		{"brackets", "אב (cd) הו", RTL, 1, []run{{"אב (", 1}, {"cd", 2}, {") הו", 1}}},
		{"brackets-ltr-ctx", "ab (אב) cd", LTR, 0, []run{{"ab (", 0}, {"אב", 1}, {") cd", 0}}},
		{"rlo", "\u202eabc\u202c", LTR, 0, []run{{"\u202eabc\u202c", 1}}},
		{"empty-auto", "123", Auto, 0, []run{{"123", 0}}},
	}
	for _, tc := range tests {
		runs, base := BidiParagraph(tc.in, tc.dir)
		var got []run
		for _, r := range runs {
			got = append(got, run{tc.in[r.Start:r.End], r.Level})
		}
		if base != tc.base || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: base %d runs %q; want base %d %q", tc.name, base, got, tc.base, tc.want)
		}
	}
	// visual order
	runs, _ := BidiParagraph("abc אבג 12 דה def", LTR)
	order := ReorderRuns(runs)
	var vis []string
	s := "abc אבג 12 דה def"
	for _, o := range order {
		vis = append(vis, s[runs[o].Start:runs[o].End])
	}
	want := []string{"abc ", " דה", "12", "אבג ", " def"} // RTL runs are themselves displayed reversed
	if !reflect.DeepEqual(vis, want) {
		t.Errorf("visual order %q want %q", vis, want)
	}
	if r, ok := MirrorRune('('); !ok || r != ')' {
		t.Error("MirrorRune('(')")
	}
	if _, ok := MirrorRune('a'); ok {
		t.Error("MirrorRune('a')")
	}
	if _, b := BidiParagraph("", RTL); b != 1 {
		t.Error("empty RTL base")
	}
	lv, b := BidiLevels("aא", LTR)
	if b != 0 || !reflect.DeepEqual(lv, []uint8{0, 1}) {
		t.Errorf("BidiLevels %v %d", lv, b)
	}
}

// TestLinearTime guards against quadratic behaviour on adversarial input.
func TestLinearTime(t *testing.T) {
	inputs := []string{
		strings.Repeat("\u2068", 50000) + "a",
		strings.Repeat("\u2067(", 30000),
		strings.Repeat("(", 30000) + strings.Repeat(")", 30000),
		strings.Repeat("א(a)", 20000),
		strings.Repeat("\u202b", 50000) + strings.Repeat("\u202c", 50000),
		strings.Repeat("\u0301", 100000),
		strings.Repeat("🇺", 50000),
		strings.Repeat(" ", 100000) + "a",
		strings.Repeat("1,", 50000),
		strings.Repeat("\u0915\u094d", 50000),
	}
	start := time.Now()
	for _, s := range inputs {
		LineBreaks(s, LineBreakOptions{})
		LineBreaks(s, LineBreakOptions{Anywhere: true})
		GraphemeBoundaries(s)
		WordBoundaries(s)
		BidiParagraph(s, Auto)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("too slow: %v", d)
	}
}

func FuzzSegment(f *testing.F) {
	for _, s := range []string{"", "Hello, world!", "日本語、です。", "שלום (abc) 123", "\u2067\u202e)\u2069", "👩‍👩‍👧🇺🇸", "a\r\n\u00ad b", "\xff\xfe"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		check := func(name string, pos []int, wantZero bool) {
			last := -1
			for i, p := range pos {
				if p < 0 || p > len(s) || p <= last && !(i == 0 && p == 0) {
					t.Fatalf("%s: bad positions %v for %q", name, pos, s)
				}
				last = p
			}
			if len(pos) == 0 || pos[len(pos)-1] != len(s) {
				if !(s == "" && !wantZero) {
					t.Fatalf("%s: does not end at len(s): %v", name, pos)
				}
			}
		}
		for _, o := range []LineBreakOptions{{}, {Strict: true}, {Anywhere: true}, {WordBreak: WordBreakBreakAll}, {WordBreak: WordBreakKeepAll}} {
			var pos []int
			for _, b := range LineBreaks(s, o) {
				pos = append(pos, b.Pos)
				if b.Pos == 0 {
					t.Fatalf("break at 0")
				}
			}
			check("line", pos, false)
		}
		gb := GraphemeBoundaries(s)
		check("grapheme", gb, true)
		check("word", WordBoundaries(s), true)
		if gb[0] != 0 {
			t.Fatal("grapheme does not start at 0")
		}
		runs, _ := BidiParagraph(s, Auto)
		end := 0
		for _, r := range runs {
			if r.Start != end || r.End <= r.Start || r.Level > maxBidiDepth+1 {
				t.Fatalf("bad runs %v", runs)
			}
			end = r.End
		}
		if end != len(s) {
			t.Fatalf("runs do not cover input")
		}
		ord := ReorderRuns(runs)
		seen := make([]bool, len(runs))
		for _, o := range ord {
			seen[o] = true
		}
		for _, v := range seen {
			if !v {
				t.Fatal("ReorderRuns not a permutation")
			}
		}
		_ = utf8.ValidString(s)
	})
}

// Unicode 16 number rules (as ICU/Chromium): IS × NU keeps "doi:10.1016"
// and "ISBN:978" together, PR × OP IS NU keeps "$(.5)", and LB15c breaks
// before a decimal mark after a space ("subtract .5").
func TestLineBreakISNumber(t *testing.T) {
	for _, tc := range []struct {
		s    string
		want []int
	}{
		{"x doi:10.1016/0315", []int{2, 18}},
		{"ISBN:978-0", []int{10}},
		{"a.2 b", []int{4, 5}},
		{"$(.5)", []int{5}},
		{"equals .35 cents", []int{7, 11, 16}},
		{"( .5", []int{4}},
		{"a: b", []int{3, 4}},
		{"10:30", []int{5}},
	} {
		if got := BreakOpportunities(tc.s); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("BreakOpportunities(%q) = %v, want %v", tc.s, got, tc.want)
		}
	}
}
