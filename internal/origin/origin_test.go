package origin

import (
	"net/url"
	"testing"
)

func mustParse(t *testing.T, s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestTupleOrigins(t *testing.T) {
	a := FromURL(mustParse(t, "https://Example.com:443/a?b"))
	b := FromURL(mustParse(t, "https://example.com/c"))
	if !a.SameOrigin(b) || a.Serialize() != "https://example.com" || a.Key() != b.Key() {
		t.Errorf("default port / case: %q %q", a.Serialize(), b.Serialize())
	}
	for _, other := range []string{"http://example.com/", "https://example.com:8443/", "https://sub.example.com/"} {
		if a.SameOrigin(FromURL(mustParse(t, other))) {
			t.Errorf("%s same-origin with https://example.com", other)
		}
	}
	if s := FromURL(mustParse(t, "http://[::1]:8080/")).Serialize(); s != "http://[::1]:8080" {
		t.Errorf("IPv6 serialization %q", s)
	}
	blob := FromURL(mustParse(t, "blob:https://example.com/uuid"))
	if !blob.SameOrigin(a) {
		t.Errorf("blob: URL does not have its creator's origin")
	}
}

func TestOpaqueOrigins(t *testing.T) {
	d := mustParse(t, "data:text/html,x")
	o1, o2 := FromURL(d), FromURL(d)
	if !o1.IsOpaque() || o1.SameOrigin(o2) || o1.Key() == o2.Key() {
		t.Errorf("two data: documents share an origin")
	}
	if !o1.SameOrigin(o1) || o1.Serialize() != "null" || o2.Serialize() != "null" {
		t.Errorf("opaque origin identity/serialization")
	}
	inherited := o1 // about:blank inheriting o1
	if !inherited.SameOriginDomain(o1) {
		t.Errorf("inherited opaque origin differs")
	}
	var zero Origin
	if zero.SameOrigin(zero) || !zero.IsOpaque() || zero.SameOrigin(o1) {
		t.Errorf("zero origin must match nothing")
	}
	if SameOriginURL(o1, d) {
		t.Errorf("opaque origin same-origin with a data: URL")
	}
	for _, s := range []string{"about:blank", "javascript:1", "blob:null/uuid", "foo:bar"} {
		if !FromURL(mustParse(t, s)).IsOpaque() {
			t.Errorf("%s has a tuple origin", s)
		}
	}
	// file: documents get a fresh opaque origin each (as in Chrome): two
	// file: URLs, even the same file, are never same-origin.
	f1, f2 := FromURL(mustParse(t, "file:///a.html")), FromURL(mustParse(t, "file:///b/c.html"))
	f3 := FromURL(mustParse(t, "file:///a.html"))
	if f1.SameOrigin(f2) || f1.SameOrigin(f3) || !f1.IsOpaque() || !f1.IsFile() || f1.Serialize() != "null" ||
		f1.SameOrigin(o1) || !f1.SameOrigin(f1) || f1.Key() == f3.Key() {
		t.Errorf("file: origin")
	}
	if SameOriginURL(f1, mustParse(t, "file:///a.html")) || HasTupleOrigin("file") || o1.IsFile() {
		t.Errorf("file: URL same-origin with a file: document")
	}
	if b := FromURL(mustParse(t, "blob:file:///uuid")); !b.IsOpaque() {
		t.Errorf("blob:file: has a tuple origin")
	}
}

// Tuple("file", ...) was a non-opaque origin (Key "file://", same-origin
// with itself) unlike FromURL's per-document opaque file: origins
// (independent review Neon LOW-2).
func TestTupleFileIsOpaque(t *testing.T) {
	a, b := Tuple("file", "", ""), Tuple("FILE", "", "")
	if !a.IsOpaque() || !a.IsFile() || a.Serialize() != "null" || a.Key() == "file://" {
		t.Errorf("Tuple(file) = %+v (key %q)", a, a.Key())
	}
	if a.SameOrigin(b) || a.Key() == b.Key() {
		t.Error("two file: tuple origins are same-origin")
	}
	if !a.SameOrigin(a) {
		t.Error("opaque origin not same-origin with itself")
	}
}

// TestBlobInnerURLParser: the inner URL of a blob: URL is read by the
// browser's URL parser (net/url disagrees on hosts and slashes), once,
// and only http(s) inner URLs give a tuple origin.
func TestBlobInnerURLParser(t *testing.T) {
	for in, want := range map[string]string{
		"blob:http://0x7f000001/uuid":        "http://127.0.0.1",
		"blob:http://example.com:080/uuid":   "http://example.com",
		"blob:http://[0:0:0:0:0:0:0:1]/uuid": "http://[::1]",
		"blob:http://[::ffff:127.0.0.1]/u":   "http://[::ffff:7f00:1]",
		"blob:http:/victim.com/uuid":         "http://victim.com",
		"blob:https://fa\u00df.de/uuid":      "https://xn--fa-hia.de",
		"blob:ftp://example.com/uuid":        "null",
		"blob:blob:https://example.com/u":    "null",
		"blob:file:///etc/passwd":            "null",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if got := FromURL(u).Serialize(); got != want {
			t.Errorf("FromURL(%q) = %q, want %q", in, got, want)
		}
	}
}
