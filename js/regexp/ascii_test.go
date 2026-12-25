package regexp

import (
	"context"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"
)

func assertASCIIMatchesUTF16(t *testing.T, pattern, flags, input string, starts ...int) {
	t.Helper()
	f, err := ParseFlags(flags)
	if err != nil {
		t.Fatalf("ParseFlags(%q): %v", flags, err)
	}
	re, err := Compile(FromString(pattern), f)
	if err != nil {
		t.Fatalf("Compile(/%s/%s): %v", pattern, flags, err)
	}
	u := FromString(input)
	var mUTF16, mASCII Match
	for _, st := range starts {
		ok1, err1 := re.ExecInto(&mUTF16, u, st)
		ok2, err2 := re.ExecASCIIInto(&mASCII, input, st)
		if ok1 != ok2 || err1 != err2 {
			t.Fatalf("/%s/%s on %q from %d: ASCII=(%v,%v), UTF16=(%v,%v)",
				pattern, flags, input, st, ok2, err2, ok1, err1)
		}
		if ok1 && !reflect.DeepEqual(mASCII.Indices, mUTF16.Indices) {
			t.Fatalf("/%s/%s on %q from %d: ASCII indices=%v, UTF16 indices=%v",
				pattern, flags, input, st, mASCII.Indices, mUTF16.Indices)
		}
		// Also verify ExecASCIIErr populates Names identically when named groups exist.
		if len(re.named) > 0 {
			r1, e1 := re.ExecErr(u, st)
			r2, e2 := re.ExecASCIIErr(input, st)
			if e1 != e2 || (r1 == nil) != (r2 == nil) {
				t.Fatalf("/%s/%s ExecASCIIErr on %q from %d: got (%v,%v), want (%v,%v)",
					pattern, flags, input, st, r2, e2, r1, e1)
			}
			if r1 != nil && (!reflect.DeepEqual(r1.Indices, r2.Indices) || !reflect.DeepEqual(r1.Names, r2.Names)) {
				t.Fatalf("/%s/%s ExecASCIIErr on %q from %d: got (%v,%v), want (%v,%v)",
					pattern, flags, input, st, r2.Indices, r2.Names, r1.Indices, r1.Names)
			}
		}
	}
}

func TestASCIIFastPathMetadata(t *testing.T) {
	// Pure ASCII literal.
	re := MustCompile("B", "g")
	if re.pureLiteral != "B" {
		t.Errorf("expected pureLiteral=%q, got %q", "B", re.pureLiteral)
	}
	re = MustCompile("agggtaaa", "")
	if re.pureLiteral != "agggtaaa" {
		t.Errorf("expected pureLiteral=%q, got %q", "agggtaaa", re.pureLiteral)
	}
	// Capturing group disables pureLiteral.
	re = MustCompile("(agggtaaa)", "")
	if re.pureLiteral != "" {
		t.Errorf("expected empty pureLiteral with capture group, got %q", re.pureLiteral)
	}
	// DNA alternation patterns must trigger pureMatch asciiFilter.
	dnaPats := []string{
		`agggtaaa|tttaccct`,
		`[cgt]gggtaaa|tttaccc[acg]`,
		`a[act]ggtaaa|tttacc[agt]t`,
		`ag[act]gtaaa|tttac[agt]ct`,
		`agg[act]taaa|ttta[agt]cct`,
		`aggg[acg]aaa|ttt[cgt]ccct`,
		`agggt[cgt]aa|tt[acg]accct`,
		`agggta[cgt]a|t[acg]taccct`,
		`agggtaa[cgt]|[acg]ttaccct`,
	}
	for _, pat := range dnaPats {
		re := MustCompile(pat, "ig")
		if re.asciiFilter == nil || !re.asciiFilter.pureMatch || re.asciiFilter.minLen != 8 {
			t.Errorf("/%s/ig: expected pureMatch asciiFilter with minLen=8, got %+v", pat, re.asciiFilter)
		}
	}
	// Non-ASCII literal must be marked asciiImpossible.
	for _, pat := range []string{"\u00e9", "\u00e9foo", "[\u0100-\u0200]", "\u00e9|\u00fc"} {
		re := MustCompile(pat, "")
		if !re.asciiImpossible {
			t.Errorf("/%s/: expected asciiImpossible=true", pat)
		}
	}
	// Kelvin sign / Long S with /iu CAN match ASCII ('k'/'K', 's'/'S'), so NOT impossible.
	for _, pat := range []string{"\u212A", "\u017F"} {
		re := MustCompile(pat, "iu")
		if re.asciiImpossible {
			t.Errorf("/%s/iu: must NOT be asciiImpossible", pat)
		}
	}
	// Header/newline cleaner uses 2-byte firstSet.
	re = MustCompile(`>.*\n|\n`, "g")
	if re.asciiFirstKind != asciiFirst2 {
		t.Errorf("expected asciiFirst2 for >.*\\n|\\n, got %d", re.asciiFirstKind)
	}
}

func TestASCIIEdgeCases(t *testing.T) {
	cases := []struct {
		pat   string
		flags string
		input string
	}{
		// Case-insensitive K/S folding (Kelvin U+212A, Long S U+017F) on ASCII.
		{"k", "iu", "abcKdef"},
		{"K", "iu", "abckdef"},
		{"\u212A", "iu", "abcKdef"},
		{"\u212A", "iu", "abckdef"},
		{"\u212A", "i", "abcKdef"},
		{"s", "iu", "abcSdef"},
		{"S", "iu", "abcsdef"},
		{"\u017F", "iu", "abcSdef"},
		{"\u017F", "iu", "abcsdef"},
		{"\u017F", "i", "abcSdef"},
		{"\u212Afoo|bar\u017F", "iu", "xxKFOOyy"},
		{"\u212Afoo|bar\u017F", "iu", "xxBARsyy"},
		// Word boundaries with /iu.
		{`\bfoo\b`, "iu", "  FOO  "},
		{`\bkey\b`, "iu", "aKey Key key_"},
		{`\Bfoo\B`, "iu", "aFOOb foo"},
		// Non-ASCII patterns on ASCII input.
		{"\u00e9", "", "abcdef"},
		{"\u00e9", "i", "abcdef"},
		{"\u00e9|foo", "", "xxfooyy"},
		{"foo|\u00e9", "", "xxfooyy"},
		{"[^\x00-\x7f]", "", "abcdef"},
		{"[\u0100-\u0200]", "", "abcdef"},
		{`\p{ASCII}`, "u", "abc"},
		{`\P{ASCII}`, "u", "abc"},
		// Left-to-right alternation priority.
		{"foo|foobar", "", "foobar"},
		{"foobar|foo", "", "foobar"},
		{"foo|foobar", "i", "FOOBAR"},
		{"ab|abc|abcd", "i", "ABCD"},
		{"[a-z]bc|abc", "", "abc"},
		{"foo|ab", "iy", "xxxab"},
		// Anchors and multiline.
		{"^foo", "", "foo\nfoo"},
		{"^foo", "m", "bar\nfoo"},
		{"^foo", "m", "bar\rfoo"},
		{"foo$", "", "foo\nbar"},
		{"foo$", "m", "foo\nbar"},
		{"foo$", "m", "foo\rbar"},
		{"^$", "", ""},
		{"^$", "m", "\n"},
		{"^foo|^bar", "i", "BAR"},
		{"^foo|bar", "i", "xxBAR"},
		// Sticky and empty matches.
		{"", "", ""},
		{"", "y", "abc"},
		{"a*", "", "bbb"},
		{"a*", "y", "bbb"},
		{"$", "y", "abc"},
		{"foo", "y", "xfoo"},
		{"foo|bar", "iy", "xFOO"},
		// Lookarounds (including backward greedy/lazy star with and without follow).
		{"(?=foo)f..", "", "xfooy"},
		{"(?!foo)f..", "", "foofab"},
		{"(?<=ab)cd", "", "xxabcdyy"},
		{"(?<!ab)cd", "", "abcdxxcd"},
		{"(?<=a+)b", "", "aaab"},
		{"(?<=a+?)b", "", "aaab"},
		{"(?<=.*(foo|bar))x", "", "zzbarx"},
		{"(?<=\\w+)@", "", "a bcd@e"},
		{"(?<=foo)bar", "i", "FOOBAR"},
		// Backreferences (case-sensitive, /i, /iu, lookbehind, duplicate named groups).
		{`(\w+)=\1`, "", "foo=foo bar=baz"},
		{`(\w+)=\1`, "i", "foo=FOO"},
		{`(\w+)=\1`, "iu", "ks=KS"},
		{`(?<=(\w)=\1)x`, "i", "aAx bBx"},
		{`(?:(?<a>x)|(?<a>y))\k<a>`, "", "yy xx"},
		{`(?<k>a+)b\k<k>`, "i", "AAbaa"},
		// Pattern modifiers (ES2025).
		{`(?i:foo)bar`, "", "FOObar FOOBAR"},
		{`(?-i:foo)bar`, "i", "fooBAR FOOBAR"},
		{`(?s:a.b)c.d`, "", "a\nbcxd a\nbc\nd"},
		{`(?m:^a)`, "", "x\na"},
		// v-mode (UnicodeSets).
		{`[[a-z]--[aeiou]]+`, "v", "aeiobcdf"},
		{`[[a-z]&&[a-f]]+`, "v", "xyzabcdef"},
		{`[\q{foo|bar}]`, "v", "xxbaryy"},
		{`[^a]`, "iv", "aAb"},
		// Quantifiers including huge bounds (no overflow).
		{`a{0}bc`, "", "xxbcyy"},
		{`a{0,3}?b`, "", "aaab"},
		{`a{2,2}?b`, "", "aaab"},
		{`a{2,5}b`, "", "aaaaab"},
		{`a{1000000}`, "", "aaaa"},
		{`a{0,2147483647}`, "", "aaaa"},
		// Fixed-length repeat filter + ISO date.
		{`[0-9]{4}-[0-9]{2}-[0-9]{2}`, "", "date: 2026-12-24 end"},
		{`a{4}|b{4}`, "i", "xxBBBByy"},
		// Leading star & email/URL/HTML patterns.
		{`\S+(@|%40)\S+\.\S+`, "", "hello user@example.com world"},
		{`\S+(@|%40)\S+\.\S+`, "", "no-at-sign-here-at-all"},
		{`<([a-z][a-z0-9]*)\b[^>]*>.*?</\1>`, "is", "<div>hello\nworld</div>"},
		{`https?://[a-z0-9.-]+(?:/[^\s]*)?`, "i", "visit HTTPS://example.com/a/b now"},
		{`\b(function|return|const|let|var)\b`, "", "x const y = 1;"},
	}

	for _, tc := range cases {
		starts := []int{-1, 0, 1, len(tc.input) / 2, len(tc.input), len(tc.input) + 1}
		assertASCIIMatchesUTF16(t, tc.pat, tc.flags, tc.input, starts...)
	}
}

func TestASCIIDifferentialFuzz(t *testing.T) {
	pats := []string{
		`agggtaaa|tttaccct`,
		`[cgt]gggtaaa|tttaccc[acg]`,
		`a[act]ggtaaa|tttacc[agt]t`,
		`ag[act]gtaaa|tttac[agt]ct`,
		`agg[act]taaa|ttta[agt]cct`,
		`aggg[acg]aaa|ttt[cgt]ccct`,
		`agggt[cgt]aa|tt[acg]accct`,
		`agggta[cgt]a|t[acg]taccct`,
		`agggtaa[cgt]|[acg]ttaccct`,
		`>.*\n|\n`,
		`B`,
		`foo`,
		`foo|bar|baz`,
		`foo|foobar`,
		`(foo|bar)baz`,
		`\b(foo|bar)\b`,
		`[a-z]{2,4}\d+`,
		`[0-9]{2}-[0-9]{2}`,
		`\S+@\S+\.\S+`,
		`\S+(@|%40)\S+\.\S+`,
		`(\S+)(@|%40)(\S+)`,
		`[ab]*c`,
		`[ab]+?c`,
		`.*x`,
		`.+x`,
		`.*?b`,
		`\S*@`,
		`[^,]+,\d`,
		`(\w+)=\1`,
		`(?:\S+x)+y`,
		`\w+?@`,
		`(\w*)\b`,
		`a*(?=b)`,
		`a*(?!b)c`,
		`\w+(?<=ab)`,
		`(?<=.*(?:a|b))c`,
		`[a-c]{2,}d`,
		`[a-c]*$`,
		`^[a-c]+`,
		`\w+(x|yz|)`,
		`(a+)(b|\1)`,
		`\S+\s?@`,
		`a*b*c`,
		`(?:a|b)*c`,
		`[^x]*x[^x]*y`,
		`\d+(\.\d+)?%`,
		`(?<n>\w+)-\k<n>`,
		`\w*(?:@|$)`,
		`[ab]+(c|d)e`,
		`(ab|a)*c`,
		`k|s`,
		`\u212A|\u017F`,
		`\u00e9|ab`,
		`(?i:ab)cd`,
	}
	flagsList := []string{"", "i", "m", "s", "u", "y", "ig", "iu", "im", "is", "iy", "imsu"}
	alpha := []string{"a", "b", "c", "d", "g", "t", "k", "s", "x", "y", "A", "B", "C", "G", "T", "K", "S",
		"0", "1", "9", "@", "%40", ".", ",", "-", "=", ">", " ", "\n", "\r", "foo", "bar", "agggtaaa", "TTTACCCT"}
	rng := rand.New(rand.NewSource(42))

	for _, fl := range flagsList {
		for _, p := range pats {
			f, err := ParseFlags(fl)
			if err != nil {
				continue
			}
			re, err := Compile(FromString(p), f)
			if err != nil {
				continue
			}
			var m1, m2 Match
			for k := 0; k < 40; k++ {
				var sb strings.Builder
				for j := rng.Intn(16); j > 0; j-- {
					sb.WriteString(alpha[rng.Intn(len(alpha))])
				}
				in := sb.String()
				u := FromString(in)
				for _, st := range []int{0, 1, len(in) / 2, len(in)} {
					ok1, e1 := re.ExecInto(&m1, u, st)
					ok2, e2 := re.ExecASCIIInto(&m2, in, st)
					if ok1 != ok2 || e1 != e2 {
						t.Fatalf("/%s/%s on %q from %d: ASCII=(%v,%v), UTF16=(%v,%v)",
							p, fl, in, st, ok2, e2, ok1, e1)
					}
					if ok1 && !reflect.DeepEqual(m2.Indices, m1.Indices) {
						t.Fatalf("/%s/%s on %q from %d: ASCII=%v, UTF16=%v",
							p, fl, in, st, m2.Indices, m1.Indices)
					}
				}
			}
		}
	}
}

func TestASCIILimitsAndInterrupts(t *testing.T) {
	// Step limit on catastrophic backtracking.
	re := MustCompile(`(a+)+b`, "")
	re.SetStepLimit(5000)
	var m Match
	if ok, err := re.ExecASCIIInto(&m, strings.Repeat("a", 30)+"c", 0); ok || err != ErrStepLimit {
		t.Fatalf("expected ErrStepLimit, got (%v, %v)", ok, err)
	}

	// Backtrack stack limit.
	re = MustCompile(`(a|a)*b`, "")
	re.SetStepLimit(0)
	re.SetStackLimit(32)
	if ok, err := re.ExecASCIIInto(&m, strings.Repeat("a", 100)+"c", 0); ok || err != ErrBacktrackLimit {
		t.Fatalf("expected ErrBacktrackLimit, got (%v, %v)", ok, err)
	}

	// Cancelled context on all ASCII execution paths: pureLiteral, pureFilter,
	// asciiImpossible, prefilter, firstSet, and general VM.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, pat := range []string{"foo", "agggtaaa|tttaccct", "\u00e9", "(agggtaaa|tttaccct)", ">.*\n|\n", ".*x"} {
		re := MustCompile(pat, "i")
		if _, err := re.ExecASCIIContext(ctx, "hello world", 0); err != ErrInterrupted {
			t.Errorf("/%s/i with cancelled ctx: got %v, want ErrInterrupted", pat, err)
		}
	}

	// Interrupt hook during long pureLiteral, pureFilter, prefilter, prefix, and firstSet scans.
	longNoMatch := strings.Repeat("c", 2<<20)
	for _, tc := range []struct {
		pat, flags string
	}{
		{"z", ""},
		{"zzzz", ""},
		{"agggtaaa|tttaccct", "ig"},
		{"(agggtaaa|tttaccct)", "ig"},
		{"xyz.*w", ""},
		{"[x].*z", ""},
		{"a.*z", "i"},
		{"[ab].*z", ""},
		{"[abde].*z", ""},
		{`>.*\n|\n`, "g"},
	} {
		re := MustCompile(tc.pat, tc.flags)
		re.SetInterrupt(func() bool { return true })
		if ok, err := re.ExecASCIIInto(&m, longNoMatch, 0); ok || err != ErrInterrupted {
			t.Errorf("/%s/%s interrupt on long input: got (%v, %v), want (false, ErrInterrupted)",
				tc.pat, tc.flags, ok, err)
		}
	}

	// Quadratic email check stays linear on ASCII path too.
	in := strings.Repeat("list_12345,", 6000)
	re = MustCompile(`\S+(@|%40)\S+\.\S+`, "")
	re.SetStepLimit(int64(40 * len(in)))
	if ok, err := re.ExecASCIIInto(&m, in, 0); ok || err != nil {
		t.Fatalf("quadratic email check: got (%v, %v), want (false, nil)", ok, err)
	}
}

// TestASCIISecurityStepBudgets verifies that the ASCII fast paths enforce the
// same step-budget security invariants as the UTF-16 engine (backrefs, long
// literal prefix/filter/firstSet scans).
func TestASCIISecurityStepBudgets(t *testing.T) {
	// Long case-sensitive backref chain must trip ErrStepLimit on ASCII.
	pat := `^([a-z]{500})` + strings.Repeat(`\1`, 50)
	re := MustCompile(pat, "")
	re.SetStepLimit(10_000)
	input := strings.Repeat("a", 26000)
	start := time.Now()
	if _, err := re.ExecASCIIErr(input, 0); err != ErrStepLimit {
		t.Fatalf("expected ErrStepLimit on ASCII backref chain, got err=%v in %v", err, time.Since(start))
	}

	// Case-insensitive /iu backref mismatches must also trip ErrStepLimit on ASCII.
	patIU := `^([a-z]{200})` + strings.Repeat(`(?:\1|x)?`, 30)
	reIU := MustCompile(patIU, "iu")
	reIU.SetStepLimit(3_000)
	inputIU := strings.Repeat("a", 200) + strings.Repeat("A", 199) + "b"
	if _, err := reIU.ExecASCIIErr(inputIU, 0); err != ErrStepLimit {
		t.Fatalf("expected ErrStepLimit on ASCII /iu backref mismatches, got err=%v", err)
	}

	// Long literal prefix on hostile repetitive input stays linear and fast.
	rePref := MustCompile(strings.Repeat("a", 50000)+"b", "")
	rePref.SetStepLimit(1_000_000)
	start = time.Now()
	m, err := rePref.ExecASCIIErr(strings.Repeat("a", 200000), 0)
	if m != nil || time.Since(start) > 500*time.Millisecond*raceSlowdown {
		t.Fatalf("ASCII literal prefix scan: m=%v err=%v dur=%v", m, err, time.Since(start))
	}

	// Small stepLimit on long pureLiteral / pureFilter / firstSet scans must trip ErrStepLimit.
	longInput := strings.Repeat("c", 200_000)
	for _, tc := range []struct{ pat, flags string }{
		{"zzzz", ""},
		{"agggtaaa|tttaccct", "ig"},
		{"(agggtaaa|tttaccct)", "ig"},
		{"[abde].*z", ""},
		{`>.*\n|\n`, "g"},
	} {
		re := MustCompile(tc.pat, tc.flags)
		re.SetStepLimit(10_000)
		if _, err := re.ExecASCIIErr(longInput, 0); err != ErrStepLimit {
			t.Errorf("/%s/%s on 200KB ASCII with stepLimit=10000: got err=%v, want ErrStepLimit", tc.pat, tc.flags, err)
		}
	}
}

func TestASCIIZeroAlloc(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("skipping alloc count check under -race")
	}
	input := "prefix >header\n" + strings.Repeat("acgt", 200) + "AGGGtaaa cgggtaaa user@example.com 2026-12-24 B"
	cases := []struct {
		pat, flags string
	}{
		{"B", "g"},
		{"agggtaaa|tttaccct", "ig"},
		{"[cgt]gggtaaa|tttaccc[acg]", "ig"},
		{"(agggtaaa|tttaccct)", "ig"},
		{"user@", ""},
		{`>.*\n|\n`, "g"},
		{`\S+@\S+\.\S+`, ""},
		{`[0-9]{4}-[0-9]{2}-[0-9]{2}`, ""},
	}
	for _, tc := range cases {
		re := MustCompile(tc.pat, tc.flags)
		var m Match
		// Warm up m.Indices and re.spare.
		if ok, err := re.ExecASCIIInto(&m, input, 0); !ok || err != nil {
			t.Fatalf("/%s/%s warmup failed: (%v, %v)", tc.pat, tc.flags, ok, err)
		}
		allocs := testing.AllocsPerRun(50, func() {
			ok, err := re.ExecASCIIInto(&m, input, 0)
			if !ok || err != nil {
				t.Fatalf("/%s/%s failed: (%v, %v)", tc.pat, tc.flags, ok, err)
			}
		})
		if allocs != 0 {
			t.Errorf("/%s/%s ExecASCIIInto allocated %.1f times per run, want 0", tc.pat, tc.flags, allocs)
		}
	}
}

func makeSyntheticDNA(size int) string {
	rng := rand.New(rand.NewSource(7))
	const bases = "acgtacgtacgtacgtacgtacgtacgtacgtacgtacgtacgtacgtBDHKMNRSVWY"
	var sb strings.Builder
	sb.Grow(size)
	sb.WriteString(">ONE Homo sapiens alu\n")
	col := 0
	for sb.Len() < size {
		sb.WriteByte(bases[rng.Intn(len(bases))])
		col++
		if col == 60 {
			sb.WriteByte('\n')
			col = 0
		}
	}
	return sb.String()
}

var benchDNAPats = []string{
	`agggtaaa|tttaccct`,
	`[cgt]gggtaaa|tttaccc[acg]`,
	`a[act]ggtaaa|tttacc[agt]t`,
	`ag[act]gtaaa|tttac[agt]ct`,
	`agg[act]taaa|ttta[agt]cct`,
	`aggg[acg]aaa|ttt[cgt]ccct`,
	`agggt[cgt]aa|tt[acg]accct`,
	`agggta[cgt]a|t[acg]taccct`,
	`agggtaa[cgt]|[acg]ttaccct`,
}

func BenchmarkDNAUTF16(b *testing.B) {
	s := makeSyntheticDNA(100_000)
	u := FromString(s)
	res := make([]*Regexp, len(benchDNAPats))
	for i, p := range benchDNAPats {
		res[i] = MustCompile(p, "ig")
	}
	var m Match
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, re := range res {
			pos := 0
			for {
				ok, err := re.ExecInto(&m, u, pos)
				if err != nil {
					b.Fatal(err)
				}
				if !ok {
					break
				}
				pos = m.Indices[0][1]
				if m.Indices[0][0] == pos {
					pos++
				}
			}
		}
	}
}

func BenchmarkDNAASCII(b *testing.B) {
	s := makeSyntheticDNA(100_000)
	res := make([]*Regexp, len(benchDNAPats))
	for i, p := range benchDNAPats {
		res[i] = MustCompile(p, "ig")
	}
	var m Match
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, re := range res {
			pos := 0
			for {
				ok, err := re.ExecASCIIInto(&m, s, pos)
				if err != nil {
					b.Fatal(err)
				}
				if !ok {
					break
				}
				pos = m.Indices[0][1]
				if m.Indices[0][0] == pos {
					pos++
				}
			}
		}
	}
}

var benchV8Pats = []struct {
	pat, flags string
}{
	{`\S+@\S+\.\S+`, "g"},
	{`https?://[a-z0-9.-]+(?:/[^\s]*)?`, "ig"},
	{`<([a-z][a-z0-9]*)\b[^>]*>`, "ig"},
	{`\b(function|return|const|let|var|class|import|export)\b`, "g"},
	{`[0-9]{4}-[0-9]{2}-[0-9]{2}`, "g"},
	{`\w+`, "g"},
}

func makeSyntheticV8Text() string {
	return strings.Repeat(
		"function parse(url) { const u = 'https://example.com/path/2026-12-24'; return '<div class=\"a\">user@example.com</div>'; }\n",
		200,
	)
}

func BenchmarkV8PatternsUTF16(b *testing.B) {
	s := makeSyntheticV8Text()
	u := FromString(s)
	res := make([]*Regexp, len(benchV8Pats))
	for i, p := range benchV8Pats {
		res[i] = MustCompile(p.pat, p.flags)
	}
	var m Match
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, re := range res {
			pos := 0
			for {
				ok, err := re.ExecInto(&m, u, pos)
				if err != nil {
					b.Fatal(err)
				}
				if !ok {
					break
				}
				pos = m.Indices[0][1]
				if m.Indices[0][0] == pos {
					pos++
				}
			}
		}
	}
}

func BenchmarkV8PatternsASCII(b *testing.B) {
	s := makeSyntheticV8Text()
	res := make([]*Regexp, len(benchV8Pats))
	for i, p := range benchV8Pats {
		res[i] = MustCompile(p.pat, p.flags)
	}
	var m Match
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, re := range res {
			pos := 0
			for {
				ok, err := re.ExecASCIIInto(&m, s, pos)
				if err != nil {
					b.Fatal(err)
				}
				if !ok {
					break
				}
				pos = m.Indices[0][1]
				if m.Indices[0][0] == pos {
					pos++
				}
			}
		}
	}
}
