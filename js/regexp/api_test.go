package regexp

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf16"
)

func TestGroupAPI(t *testing.T) {
	re := MustCompile(`(?<year>\d{4})-(\d{2})-(?<day>\d{2})`, "")
	if re.GroupCount() != 3 {
		t.Errorf("GroupCount = %d", re.GroupCount())
	}
	names := re.GroupNames()
	if len(names) != 4 || names[0] != "" || names[1] != "year" || names[2] != "" || names[3] != "day" {
		t.Errorf("GroupNames = %q", names)
	}
	if ng := re.NamedGroups(); len(ng) != 2 || ng[0] != "year" || ng[1] != "day" {
		t.Errorf("NamedGroups = %q", ng)
	}
	m := re.Exec(FromString("x 2024-05-17"), 0)
	if m == nil {
		t.Fatal("no match")
	}
	if m.Indices[0] != [2]int{2, 12} || m.Indices[1] != [2]int{2, 6} || m.Indices[3] != [2]int{10, 12} {
		t.Errorf("Indices = %v", m.Indices)
	}
	if m.Names["year"] != 1 || m.Names["day"] != 3 || len(m.Names) != 2 {
		t.Errorf("Names = %v", m.Names)
	}

	dup := MustCompile(`(?:(?<a>x)|(?<a>y))(?<b>z)?`, "")
	if dup.GroupCount() != 3 {
		t.Errorf("dup GroupCount = %d", dup.GroupCount())
	}
	if ng := dup.NamedGroups(); len(ng) != 2 {
		t.Errorf("dup NamedGroups = %q", ng)
	}
	m = dup.Exec(FromString("y"), 0)
	if m.Names["a"] != 2 || m.Names["b"] != 3 || m.Indices[3] != [2]int{-1, -1} {
		t.Errorf("dup Names = %v %v", m.Names, m.Indices)
	}
	m = dup.Exec(FromString("x"), 0)
	if m.Names["a"] != 1 {
		t.Errorf("dup Names = %v", m.Names)
	}
	if MustCompile("a", "").Exec(FromString("a"), 0).Names != nil {
		t.Error("Names should be nil without named groups")
	}
	if s := ToString(re.Source()); s != `(?<year>\d{4})-(\d{2})-(?<day>\d{2})` {
		t.Errorf("Source = %q", s)
	}
}

func TestStartPositions(t *testing.T) {
	re := MustCompile("a", "g")
	in := FromString("aXa")
	if m := re.Exec(in, 1); m == nil || m.Indices[0][0] != 2 {
		t.Errorf("Exec from 1: %+v", m)
	}
	if m := re.Exec(in, 3); m != nil {
		t.Error("Exec from len should fail")
	}
	if m := re.Exec(in, 4); m != nil {
		t.Error("Exec beyond len should fail")
	}
	if m := re.Exec(in, -5); m == nil || m.Indices[0][0] != 0 {
		t.Error("negative start should clamp to 0")
	}
	if m := MustCompile("", "").Exec(in, 3); m == nil || m.Indices[0] != [2]int{3, 3} {
		t.Error("empty match at end")
	}
}

// Lone surrogates and positions inside surrogate pairs.
func TestSurrogates(t *testing.T) {
	type sc struct {
		pat, flags string
		in         []uint16
		start      int
		want       [2]int // -1 = no match
	}
	cases := []sc{
		{`\udf06`, "u", js(`\ud834\udf06`), 0, [2]int{-1, -1}},
		{`\udf06`, "", js(`\ud834\udf06`), 0, [2]int{1, 2}},
		{`\ud834`, "u", js(`\ud834\udf06`), 0, [2]int{-1, -1}},
		{`\ud834`, "", js(`\ud834\udf06`), 0, [2]int{0, 1}},
		{`\ud834`, "u", js(`\ud834x`), 0, [2]int{0, 1}},
		{`\udf06`, "u", js(`x\udf06`), 0, [2]int{1, 2}},
		{`.`, "u", js(`\ud834\udf06`), 1, [2]int{0, 2}},
		{`.`, "uy", js(`\ud834\udf06`), 1, [2]int{0, 2}},
		{`.`, "y", js(`\ud834\udf06`), 1, [2]int{1, 2}},
		{`^[\ud834\udf06]$`, "u", js(`\ud834\udf06`), 0, [2]int{0, 2}},
		{`[\ud834\udf06]`, "", js(`\udf06`), 0, [2]int{0, 1}},
		{`\S`, "u", js(`\ud800`), 0, [2]int{0, 1}},
		{`.`, "u", js(`\udc00\ud800`), 0, [2]int{0, 1}},
		{`.$`, "u", js(`\udc00\ud800`), 0, [2]int{1, 2}},
		{`(\ud83d)\1`, "u", js(`\ud83d\ud83d\ude00`), 0, [2]int{-1, -1}},
		{`(\ud83d)\1`, "", js(`\ud83d\ud83d\ude00`), 0, [2]int{0, 2}},
		{`(?<=\ud83d)\ude00`, "u", js(`\ud83d\ude00`), 0, [2]int{-1, -1}},
		{`(?<=\ud83d)\ude00`, "", js(`\ud83d\ude00`), 0, [2]int{1, 2}},
		{`(?<=x)\ud83d`, "u", js(`x\ud83d\ude00`), 0, [2]int{-1, -1}},
		{`\p{Cs}`, "u", js(`a\ud800`), 0, [2]int{1, 2}},
		{`[\ud800-\udfff]`, "u", js(`\ud83d\ude00\udc00`), 0, [2]int{2, 3}},
		{`[^a]`, "u", js(`\ud83d\ude00`), 0, [2]int{0, 2}},
		{`\W`, "u", js(`\ud83d\ude00`), 0, [2]int{0, 2}},
		{`.*`, "u", js(`\ud83d\ude00\ud83d`), 0, [2]int{0, 3}},
		{`a*?$`, "u", js(`\ud83d\ude00`), 0, [2]int{2, 2}},
		{`\ude00`, "u", js(`\ud83d\ude00\ude00`), 0, [2]int{2, 3}},
		{`(?<=.)a`, "u", js(`\ud83d\ude00a`), 0, [2]int{2, 3}},
		{`(?<=^.)a`, "u", js(`\ud83d\ude00a`), 0, [2]int{2, 3}},
		{`(?<=^.)a`, "", js(`\ud83d\ude00a`), 0, [2]int{-1, -1}},
		{`(?<=^.*)a`, "u", js(`\ud83d\ude00a`), 0, [2]int{2, 3}},
		{`(?<=^\S{1})a`, "u", js(`\ud83d\ude00a`), 0, [2]int{2, 3}},
		{`(.)(?<=^\1)`, "u", js(`\ud83d\ude00`), 0, [2]int{0, 2}},
		{`\u{1F600}`, "ui", js(`\ud83d\ude00`), 0, [2]int{0, 2}},
	}
	for _, c := range cases {
		f, _ := ParseFlags(c.flags)
		re, err := Compile(FromString(c.pat), f)
		if err != nil {
			t.Errorf("/%s/%s: %v", c.pat, c.flags, err)
			continue
		}
		m := re.Exec(c.in, c.start)
		got := [2]int{-1, -1}
		if m != nil {
			got = m.Indices[0]
		}
		if got != c.want {
			t.Errorf("/%s/%s on %x @%d = %v, want %v", c.pat, c.flags, c.in, c.start, got, c.want)
		}
	}
}

func TestStepLimit(t *testing.T) {
	re := MustCompile(`(a+)+b`, "")
	re.SetStepLimit(100000)
	in := FromString(strings.Repeat("a", 40) + "c")
	m, err := re.ExecErr(in, 0)
	if m != nil || !errors.Is(err, ErrStepLimit) {
		t.Fatalf("expected ErrStepLimit, got %v %v", m, err)
	}
	if re.Exec(in, 0) != nil {
		t.Error("Exec should return nil on limit")
	}
	// The default limit applies to new regexps and terminates in reasonable
	// time. Running the full default budget costs ~3 s (26 s under -race),
	// so run a 1/20 slice of it and extrapolate: the step loop's cost per
	// step is constant (limits are polled every checkEvery steps).
	re2 := MustCompile(`^(\w+\s?)*$`, "")
	if re2.stepLimit != DefaultStepLimit {
		t.Fatalf("new regexp step limit = %d, want DefaultStepLimit %d", re2.stepLimit, DefaultStepLimit)
	}
	const slice = 20
	re2.SetStepLimit(DefaultStepLimit / slice)
	start := time.Now()
	_, err = re2.ExecErr(FromString(strings.Repeat("word ", 20)+"!"), 0)
	if !errors.Is(err, ErrStepLimit) {
		t.Errorf("expected step limit error, got %v", err)
	}
	if d := time.Since(start) * slice; d > 20*time.Second*raceSlowdown {
		t.Errorf("default limit would take ~%v", d)
	}
	// Unlimited still finds simple matches.
	re3 := MustCompile(`(a+)+b`, "")
	re3.SetStepLimit(0)
	if m := re3.Exec(FromString("aaab"), 0); m == nil {
		t.Error("unlimited match failed")
	}
}

func TestInterrupt(t *testing.T) {
	re := MustCompile(`(x+x+)+y`, "")
	re.SetStepLimit(0)
	calls := 0
	re.SetInterrupt(func() bool { calls++; return calls > 3 })
	_, err := re.ExecErr(FromString(strings.Repeat("x", 60)), 0)
	if !errors.Is(err, ErrInterrupted) {
		t.Errorf("expected ErrInterrupted, got %v", err)
	}
	re.SetInterrupt(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = re.ExecContext(ctx, FromString(strings.Repeat("x", 60)), 0)
	if !errors.Is(err, ErrInterrupted) {
		t.Errorf("expected ErrInterrupted from ctx, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("context cancel too slow")
	}
}

func TestBacktrackStackLimit(t *testing.T) {
	re := MustCompile(`(?:a|b)*c`, "")
	re.SetStackLimit(1000)
	_, err := re.ExecErr(FromString(strings.Repeat("a", 100000)), 0)
	if !errors.Is(err, ErrBacktrackLimit) {
		t.Errorf("expected ErrBacktrackLimit, got %v", err)
	}
}

// Long inputs must not recurse in Go.
func TestLongInputs(t *testing.T) {
	n := 300000
	big := FromString(strings.Repeat("ab", n) + "c")
	for _, p := range []string{`(a|b)*c`, `(?:ab)*c`, `(?:a|b)*?c`, `((a)(b))*c`, `(?:(?:a|b)(?=\w))*c`, `[ab]*c`, `.*c`, `(?:a|b){0,1000000}c`} {
		re := MustCompile(p, "")
		m, err := re.ExecErr(big, 0)
		if err != nil || m == nil || m.Indices[0] != [2]int{0, 2*n + 1} {
			t.Errorf("/%s/ on long input: %v %v", p, m, err)
		}
	}
	// Lookbehind scanning a long way back.
	re := MustCompile(`(?<=^[ab]*)c`, "")
	if m := re.Exec(big, 0); m == nil || m.Indices[0][0] != 2*n {
		t.Errorf("long lookbehind: %v", m)
	}
	// Scanning a long input with no match.
	re = MustCompile(`xyz`, "")
	if re.Exec(big, 0) != nil {
		t.Error("unexpected match")
	}
}

func TestConcurrent(t *testing.T) {
	re := MustCompile(`(\w+)@(\w+)\.com`, "i")
	in := FromString("contact: Foo@Example.com, bar@test.com")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				m := re.Exec(in, 0)
				if m == nil || ToString(in[m.Indices[1][0]:m.Indices[1][1]]) != "Foo" {
					t.Error("bad concurrent match")
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestScfConsistency(t *testing.T) {
	// Every simple-fold orbit must agree on one canonical value, and the
	// canonical value should be the CaseFolding (C+S) target.
	for c := rune(0); c < 0x20000; c++ {
		if unicode.SimpleFold(c) == c {
			continue
		}
		k := scf(c)
		for f := unicode.SimpleFold(c); f != c; f = unicode.SimpleFold(f) {
			if scf(f) != k {
				t.Errorf("orbit of %U: scf(%U)=%U but scf(%U)=%U", c, c, k, f, scf(f))
				break
			}
		}
	}
	known := map[rune]rune{'A': 'a', 0x212A: 'k', 0x17F: 's', 0x3C2: 0x3C3, 0x1E9E: 0xDF, 0x13A0: 0x13A0,
		0xAB70: 0x13A0, 0x1FD3: 0x390, 0xFB05: 0xFB06, 0x345: 0x3B9, 0x1F88: 0x1F80, 0x10400: 0x10428, 0x130: 0x130}
	for c, want := range known {
		if got := scf(c); got != want {
			t.Errorf("scf(%U) = %U, want %U", c, got, want)
		}
	}
}

func TestCanonicalizeLegacy(t *testing.T) {
	cases := map[rune]rune{'a': 'A', 0xE0: 0xC0, 0xFF: 0x178, 0x17F: 0x17F, 0x131: 0x131, 0xDF: 0xDF,
		0x1F80: 0x1F80, 0xB5: 0x39C, 0x3C2: 0x3A3, 0x212A: 0x212A, 0x1C5: 0x1C4, 0xD800: 0xD800, 0xFB00: 0xFB00}
	for c, want := range cases {
		if got := canonicalize(c, false); got != want {
			t.Errorf("canonicalize(%U) = %U, want %U", c, got, want)
		}
	}
}

// TestClassStringBudget: v-mode properties of strings are expanded per
// occurrence; repeating them must fail fast instead of allocating
// gigabytes (URLPattern compiles every component with the v flag).
func TestClassStringBudget(t *testing.T) {
	enc := func(s string) []uint16 { return utf16.Encode([]rune(s)) }
	ok := []string{`^\p{RGI_Emoji}+$`, `[\p{RGI_Emoji}--\q{abc}]`, `[\p{RGI_Emoji}&&\p{Basic_Emoji}]`,
		`(?:\p{RGI_Emoji}|\p{RGI_Emoji_Flag_Sequence})`}
	for _, s := range ok {
		if _, err := Compile(enc(s), Flags{UnicodeSets: true, IgnoreCase: true}); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	r := strings.Repeat
	for _, s := range []string{
		"(" + r(`\p{RGI_Emoji}`, 5000) + ")",
		"[" + r(`\p{RGI_Emoji}`, 5000) + "]",
		"[" + r(`[\p{RGI_Emoji}]`, 5000) + "]",
		`[\p{RGI_Emoji}` + r(`--\p{RGI_Emoji}`, 5000) + "]",
		`[\p{RGI_Emoji}` + r(`&&\p{RGI_Emoji}`, 5000) + "]",
		r(`(?:\p{RGI_Emoji})`, 5000),
	} {
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		start := time.Now()
		_, err := Compile(enc(s), Flags{UnicodeSets: true, IgnoreCase: true})
		d := time.Since(start)
		runtime.ReadMemStats(&m1)
		if err == nil {
			t.Errorf("%.40s...: compiled", s)
		}
		if a := m1.TotalAlloc - m0.TotalAlloc; a > 256<<20 || d > 2*time.Second {
			t.Errorf("%.40s...: %d MiB, %v", s, a>>20, d)
		}
	}
}
