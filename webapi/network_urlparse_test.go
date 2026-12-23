package webapi

import "testing"

// The parser itself is tested in internal/whatwgurl; these cases cover
// the webapi adapters.

func TestURLAdapters(t *testing.T) {
	b, ok := parseURLWithBase("x?a=1", "http://h/d/", true)
	if !ok || b.String() != "http://h/d/x?a=1" {
		t.Fatalf("parseURLWithBase: %v %v", b, ok)
	}
	if _, ok := parseURLWithBase("x", "nope", true); ok {
		t.Fatal("relative input against an invalid base parsed")
	}
	l := parseURLEncoded("a=1&%FE%FF=2")
	if len(l) != 2 || l[1].name != "\uFFFD\uFFFD" || serializeURLEncoded(l) != "a=1&%EF%BF%BD%EF%BF%BD=2" {
		t.Fatalf("urlencoded: %q", l)
	}
}

func FuzzNetURLParse(f *testing.F) {
	f.Add("http://a/b?c#d", "http://x/")
	f.Add("file:///C:/x", "")
	f.Add("http://[::1.2.3.4]:80/", "")
	f.Fuzz(func(t *testing.T, in, base string) {
		var b *urlRec
		if base != "" {
			if bb, ok := parseURL(base, nil); ok {
				b = bb
			}
		}
		u, ok := parseURL(in, b)
		if !ok {
			return
		}
		s := u.String()
		u2, ok := parseURL(s, nil)
		if !ok || u2.String() != s {
			t.Fatalf("reparse of %q (from %q): %v %v", s, in, u2, ok)
		}
		_ = u.Origin()
	})
}
