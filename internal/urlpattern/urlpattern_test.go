package urlpattern

import (
	"strings"
	"testing"
	"time"
)

func mustString(t *testing.T, s, base string) *Pattern {
	t.Helper()
	p, err := NewFromString(s, base, base != "", Options{})
	if err != nil {
		t.Fatalf("NewFromString(%q, %q): %v", s, base, err)
	}
	return p
}

func TestComponents(t *testing.T) {
	cases := []struct {
		in, base string
		want     [8]string
	}{
		{"https://example.com/:category/*", "", [8]string{"https", "*", "*", "example.com", "", "/:category/*", "*", "*"}},
		{"http{s}?://{:subdomain.}?shop.example/products/:id([0-9]+)#reviews", "",
			[8]string{"http{s}?", "*", "*", "{:subdomain.}?shop.example", "", "/products/:id([0-9]+)", "", "reviews"}},
		{"../admin/*", "https://discussion.example/forum/?page=2", [8]string{"https", "*", "*", "discussion.example", "", "/admin/*", "*", "*"}},
		{"https://example.com:443/", "", [8]string{"https", "*", "*", "example.com", "", "/", "*", "*"}},
		{"data\\:foobar", "", [8]string{"data", "*", "*", "", "", "foobar", "*", "*"}},
		{"https://[\\:\\:AB]:8080/", "", [8]string{"https", "*", "*", "[\\:\\:ab]", "8080", "/", "*", "*"}},
	}
	for _, c := range cases {
		p := mustString(t, c.in, c.base)
		for i := range c.want {
			if got := p.PatternString(i); got != c.want[i] {
				t.Errorf("%q: %s = %q, want %q", c.in, componentNames[i], got, c.want[i])
			}
		}
	}
}

func TestMatchGroups(t *testing.T) {
	p := mustString(t, "https://example.com/books/:id(\\d+)/:rest*", "")
	r, err := p.Match(Input{Str: "https://example.com/books/123/a/b"}, "", false)
	if err != nil || r == nil {
		t.Fatalf("no match: %v", err)
	}
	g := r.Components[Pathname].Groups
	if len(g) != 2 || g[0].Value != "123" || g[1].Value != "a/b" || !g[1].Matched {
		t.Fatalf("groups = %+v", g)
	}
	r, _ = p.Match(Input{Str: "https://example.com/books/123"}, "", false)
	if r == nil {
		t.Fatal("optional rest: no match")
	}
	if g := r.Components[Pathname].Groups; g[1].Matched {
		t.Fatalf("unmatched group reported as matched: %+v", g)
	}
	if ok, _ := p.Test(Input{Str: "https://example.com/books/abc"}, "", false); ok {
		t.Fatal("matched non-digits")
	}
	if !p.HasRegExpGroups() {
		t.Fatal("HasRegExpGroups = false")
	}
}

func TestIgnoreCase(t *testing.T) {
	p, err := NewFromInit(Init{"pathname": "/FOO/:x"}, Options{IgnoreCase: true})
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := p.Test(Input{IsInit: true, Init: Init{"pathname": "/foo/bar"}}, "", false); !ok {
		t.Fatal("ignoreCase did not match")
	}
}

func TestErrors(t *testing.T) {
	bad := []Init{
		{"pathname": "()"},
		{"pathname": "(\\"},
		{"pathname": "/:a/:a"},
		{"pathname": "{"},
		{"pathname": "([a)"},
		{"protocol": "ht tp"},
		{"port": "100000"},
		{"hostname": "[::1"},
	}
	for _, in := range bad {
		if _, err := NewFromInit(in, Options{}); err == nil {
			t.Errorf("%v: no error", in)
		}
	}
	if _, err := NewFromString("/relative", "", false, Options{}); err == nil {
		t.Error("relative string without base: no error")
	}
	p, _ := NewFromInit(Init{}, Options{})
	if _, err := p.Match(Input{IsInit: true, Init: Init{}}, "https://x/", true); err == nil {
		t.Error("init input with baseURL: no error")
	}
}

func TestGenerate(t *testing.T) {
	p, err := NewFromInit(Init{"pathname": "/:a/x/:b"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	g := map[string]string{"a": "1 2", "b": "z"}
	s, err := p.Generate(Pathname, func(n string) (string, bool) { v, ok := g[n]; return v, ok })
	if err != nil || s != "/1%202/x/z" {
		t.Fatalf("Generate = %q, %v", s, err)
	}
}

// TestHostileBounded checks that pathological patterns and inputs finish
// quickly.
func TestHostileBounded(t *testing.T) {
	start := time.Now()
	p, err := NewFromInit(Init{"pathname": "/((?:a|a)*)b"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	in := "/" + strings.Repeat("a", 5000)
	if ok, _ := p.Test(Input{IsInit: true, Init: Init{"pathname": in}}, "", false); ok {
		t.Fatal("unexpected match")
	}
	long := strings.Repeat(":a", MaxPatternLength)
	if _, err := NewFromInit(Init{"pathname": long}, Options{}); err == nil {
		t.Fatal("over-long pattern accepted")
	}
	many := strings.Repeat("{:x}", 2000)
	if _, err := NewFromInit(Init{"pathname": many}, Options{}); err == nil {
		t.Fatal("duplicate names accepted")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
}

func FuzzURLPattern(f *testing.F) {
	f.Add("https://example.com/:id(\\d+)/*?q#h", "https://example.com/12/x?q#h")
	f.Add("http{s}?://{:sub.}?a.example/:p*", "http://b.a.example/1/2")
	f.Add("../(a|b)+/:x?", "https://h/a/b")
	f.Add("data\\:foo{bar}?", "data:foobar")
	f.Add("https://[::1]:*/{a:b}+", "https://[::1]:8/ab")
	f.Fuzz(func(t *testing.T, pattern, input string) {
		if len(pattern) > 4096 || len(input) > 4096 {
			return
		}
		p, err := NewFromString(pattern, "https://base.example/dir/", true, Options{IgnoreCase: len(input)%2 == 0})
		if err != nil {
			return
		}
		for i := range componentNames {
			_ = p.PatternString(i)
			_ = CompareComponent(i, p, p)
			_, _ = p.Generate(i, func(string) (string, bool) { return input, true })
		}
		_, _ = p.Match(Input{Str: input}, "", false)
		_, _ = p.Match(Input{Str: input}, "https://base.example/", true)
		_, _ = p.Match(Input{IsInit: true, Init: Init{"pathname": input, "hostname": input, "port": input}}, "", false)
		// The normalized pattern strings are patterns again, but not
		// always valid ones: canonicalization can empty a fixed-text part
		// ("*\r*" gives "**") or produce a hostname the hostname
		// canonicalizer rejects ("[", "0.0.0.00.0.0.0"); the spec (and
		// liburlpattern) behave the same. Re-parsing must still be safe.
		in := Init{}
		for i, k := range componentNames {
			in[k] = p.PatternString(i)
		}
		if q, err := NewFromInit(in, Options{}); err == nil {
			_, _ = q.Match(Input{Str: input}, "", false)
		}
	})
}
