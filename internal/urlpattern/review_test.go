package urlpattern

import (
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/internal/whatwgurl"
)

// Regression tests for the URL security review (H1, H2, M3, M4, L1).

// TestReviewGenerateOutputCap (H1): generate() output is bounded in total,
// not only per group.
func TestReviewGenerateOutputCap(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 2000; i++ {
		b.WriteString("/:g" + strconv.Itoa(i))
	}
	p, err := NewFromInit(Init{"pathname": b.String()}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	val := strings.Repeat("\u00e9", 30000) // 60 KB, 180 KB encoded
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	out, err := p.Generate(Pathname, func(string) (string, bool) { return val, true })
	runtime.ReadMemStats(&m1)
	if err == nil {
		t.Fatalf("generated %d bytes", len(out))
	}
	if a := m1.TotalAlloc - m0.TotalAlloc; a > 512<<20 {
		t.Errorf("allocated %d MiB", a>>20)
	}
	// small results still work
	if s, err := p.Generate(Pathname, func(n string) (string, bool) { return "x", true }); err != nil || len(s) != 4000 {
		t.Errorf("small generate: %d bytes, %v", len(s), err)
	}
}

// TestReviewEmojiRegexpBudget (H2): repeated properties of strings in a
// component regexp fail fast.
func TestReviewEmojiRegexpBudget(t *testing.T) {
	for _, in := range []Init{
		{"pathname": "/(" + strings.Repeat(`\p{RGI_Emoji}`, 5000) + ")"},
		{"pathname": "{/(" + strings.Repeat(`\p{RGI_Emoji}`, 2000) + ")}*"},
	} {
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		start := time.Now()
		_, err := NewFromInit(in, Options{IgnoreCase: true})
		d := time.Since(start)
		runtime.ReadMemStats(&m1)
		if err == nil {
			t.Error("compiled")
		}
		if a := m1.TotalAlloc - m0.TotalAlloc; a > 256<<20 || d > 2*time.Second {
			t.Errorf("%d MiB, %v", a>>20, d)
		}
	}
	if _, err := NewFromInit(Init{"pathname": `/(\p{RGI_Emoji}+)`}, Options{}); err != nil {
		t.Errorf("single property of strings: %v", err)
	}
}

// TestReviewNamedGroupsInRegexp (M3): named groups inside a regexp group
// do not shift the groups of later parts.
func TestReviewNamedGroupsInRegexp(t *testing.T) {
	p, err := NewFromInit(Init{"pathname": "/((?<injected>admin))/:user/(a(?<y>b)(?<z>c))/:last"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := p.Match(Input{Str: "https://example.com/admin/alice/abc/end"}, "", false)
	if err != nil || r == nil {
		t.Fatalf("no match: %v", err)
	}
	got := map[string]string{}
	for _, g := range r.Components[Pathname].Groups {
		got[g.Name] = g.Value
	}
	want := map[string]string{"0": "admin", "user": "alice", "1": "abc", "last": "end"}
	if len(got) != len(want) {
		t.Fatalf("groups %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("group %q = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
}

// TestReviewMatchInitOverLimit (M4): init members longer than a URL can
// be never match (they used to canonicalize to "" and match "").
func TestReviewMatchInitOverLimit(t *testing.T) {
	big := strings.Repeat("a", whatwgurl.MaxInput+10)
	for _, k := range []string{"pathname", "search", "hash", "username", "password"} {
		p, err := NewFromInit(Init{k: ""}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		r, err := p.Match(Input{IsInit: true, Init: Init{k: big}}, "", false)
		if r != nil {
			t.Errorf("%s: %d-byte value matched the empty pattern (%v)", k, len(big), err)
		}
	}
	for _, f := range []func(string) (string, error){canonPathname, canonSearch, canonHash, canonUsername, canonPassword} {
		if s, err := f(big); err == nil {
			t.Errorf("canonicalized an over-long value to %q", s)
		}
	}
}

// TestReviewInterrupt (L1): Options.Interrupt stops regexp execution, at
// construction and when matching.
func TestReviewInterrupt(t *testing.T) {
	var stop atomic.Bool
	var polls atomic.Int64
	intr := func() bool { polls.Add(1); return stop.Load() }
	alts := strings.Repeat("[a-z]|", 30) + "[a-z]"
	p, err := NewFromInit(Init{"pathname": "/((?:" + alts + ")+z)"}, Options{Interrupt: intr})
	if err != nil {
		t.Fatal(err)
	}
	stop.Store(true)
	start := time.Now()
	r, _ := p.Match(Input{IsInit: true, Init: Init{"pathname": "/" + strings.Repeat("a", 40)}}, "", false)
	if r != nil || polls.Load() == 0 {
		t.Errorf("match %v, interrupt polled %d times", r, polls.Load())
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("interrupted match took %v", d)
	}
}
