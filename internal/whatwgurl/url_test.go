package whatwgurl

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestParserCases checks the parser against cases from the
// web-platform-tests urltestdata corpus and regressions.
func TestParserCases(t *testing.T) {
	cases := []struct{ in, base, want string }{
		{"http://example.com/foo/%2e%2", "", "http://example.com/foo/%2e%2"},
		{"http://example.com/foo/%2e./%2e%2e/.%2e/%2e.bar", "", "http://example.com/%2e.bar"},
		{"http://www.google.com/foo?bar=baz# »", "", "http://www.google.com/foo?bar=baz#%20%C2%BB"},
		{"http://[1:0::]", "", "http://[1::]/"},
		{"http://192.168.0.257", "", "FAIL"},
		{"http://0x100000000/", "", "FAIL"},
		{"http://4294967295/", "", "http://255.255.255.255/"},
		{"http://%30%78%63%30%2e%30%32%35%30.01", "", "http://192.168.0.1/"},
		{"http://%ef%bc%85%ef%bc%94%ef%bc%91.com", "", "FAIL"},
		{"http://ExAmPlE.CoM", "", "http://example.com/"},
		{"http::@c:29", "http://example.org/foo/bar", "http://example.org/foo/:@c:29"},
		{"http://&a:foo(b]c@d:2/", "", "http://&a:foo(b%5Dc@d:2/"},
		{"http://::@c@d:2", "", "http://:%3A%40c@d:2/"},
		{"a:\t foo.com", "http://example.org/foo/bar", "a: foo.com"},
		{"http://f:00000000000000/c", "", "http://f:0/c"},
		{"http://f:00000000000000000000080/c", "", "http://f/c"},
		{"http://f:b/c", "", "FAIL"},
		{"http://f: /c", "", "FAIL"},
		{"http://f:\n/c", "", "http://f/c"},
		{"sc://\x00/", "", "FAIL"},
		{"sc:// /", "", "FAIL"},
		{"sc://%/", "", "sc://%/"},
		{"sc://@/", "", "FAIL"},
		{"https://x/\x00y", "", "https://x/%00y"},
		{"non-special://test:@test/x", "", "non-special://test@test/x"},
		{"http://[::127.0.0.1]", "", "http://[::7f00:1]/"},
		{"http://[0:0:0:0:0:0:13.1.68.3]", "", "http://[::d01:4403]/"},
		{"http://[::1.2.3.]", "", "FAIL"},
		{"http://[::%31]", "", "FAIL"},
		{"http://[1:2:3:4:5:6:7:8:9]", "", "FAIL"},
		{"http://foo.09", "", "FAIL"},
		{"http://foo.0x", "", "FAIL"},
		{"http://1.2.3.4./", "", "http://1.2.3.4/"},
		{"http://0x7f.0.0.0x7f/", "", "http://127.0.0.127/"},
		{"http://GOO\u3000goo.com", "", "FAIL"},
		{"http://ab\u00ADc.com", "", "http://abc.com/"},
		{"http://www.foo\u3002bar.com", "", "http://www.foo.bar.com/"},
		{"\x00\x1b\x04\x12 http://example.com/\x1f \r ", "", "http://example.com/"},
		{"https://faß.ExAmPlE/", "", "https://xn--fa-hia.example/"},
		{"http://user@/www.example.com", "", "FAIL"},
		{"http:@:www.example.com", "", "FAIL"},
		{"http://@www.example.com", "", "http://www.example.com/"},
		{"?x", "sc://ñ", "sc://%C3%B1?x"},
		{"#x", "sc://ñ", "sc://%C3%B1#x"},
		{"#x", "data:,test", "data:,test#x"},
		{"abc", "data:,test", "FAIL"},
		{"test:test", "", "test:test"},
		{"file:///C|/foo", "", "file:///C:/foo"},
		{"/c:/foo/bar", "file:///c:/baz/qux", "file:///c:/foo/bar"},
		{"file:/C|/", "", "file:///C:/"},
		{"..", "file:///C:/", "file:///C:/"},
		{"file://example.net/C:/", "", "file://example.net/C:/"},
		{"\\\\server\\file", "file:///tmp/mock/path", "file://server/file"},
		{"//", "https://www.example.com", "FAIL"},
		{"", "http://example.org/foo/bar", "http://example.org/foo/bar"},
		{"  \t", "http://example.org/foo/bar", "http://example.org/foo/bar"},
		{":foo.com/", "http://example.org/foo/bar", "http://example.org/foo/:foo.com/"},
		{"/:23", "http://example.org/foo/bar", "http://example.org/:23"},
		{"::23", "http://example.org/foo/bar", "http://example.org/foo/::23"},
		{"http://example.com/foo/../../..", "", "http://example.com/"},
		{"http://example.com////../..", "", "http://example.com//"},
		{"http://a/b/c/./../../g", "", "http://a/g"},
		{"web+demo:/.//not-a-host/", "", "web+demo:/.//not-a-host/"},
		{"web+demo:/path/..//not-a-host/", "", "web+demo:/.//not-a-host/"},
		{"blob:https://example.com:443/", "", "blob:https://example.com:443/"},
		{"http://example.com/\uFFFD", "", "http://example.com/%EF%BF%BD"},
		{"http://[::1]:65536", "", "FAIL"},
		{"http://[::1]:65535", "", "http://[::1]:65535/"},
		{"wss://x:443/", "", "wss://x/"},
		{"ws://x:80/", "", "ws://x/"},
		// ASCII domains are only lowercased (no Punycode validation).
		{"http://a.b.c.XN--pokxncvks", "", "http://a.b.c.xn--pokxncvks/"},
		{"http://10.0.0.xn--pokxncvks", "", "http://10.0.0.xn--pokxncvks/"},
		{"file://xn--/p", "", "file://xn--/p"},
		{"https://xn--a.ß/", "", "FAIL"},
		{"http://\x1flookout.net/", "", "FAIL"},
		// Opaque paths: a space before '?' or '#' is encoded.
		{"non-special:opaque  ?hi", "", "non-special:opaque %20?hi"},
		{"non-special:opaque \t\t  \t#hi", "", "non-special:opaque  %20#hi"},
		{"mailto:\U00010300", "", "mailto:%F0%90%8C%80"},
		{"javascript:alert(\" \x01 β \")", "", "javascript:alert(\" %01 %CE%B2 \")"},
		{"file://example:1/", "", "FAIL"},
		{"file://example%/", "", "FAIL"},
		{"C|/foo/bar", "file:///tmp/mock/path", "file:///C:/foo/bar"},
		{"file:/example.com/", "http://example.org/foo/bar", "file:///example.com/"},
		{"https://test:@test", "", "https://test@test/"},
		{"https://:@test", "", "https://test/"},
		{"", "about:blank", "FAIL"},
		{"javascript://:443", "", "FAIL"},
		{"http://%25", "", "FAIL"},
		{"http://hello%00", "", "FAIL"},
		{"http://192.168.0.1 hello", "", "FAIL"},
		{"http://0..0x300/", "", "FAIL"},
		{"http://0..0x300./", "", "FAIL"},
		{"http://256.256.256.256.256", "", "FAIL"},
		{"http://1.2.3.08", "", "FAIL"},
		{"http://1.2.3.09.", "", "FAIL"},
		{"http://foo.1.2.3.4", "", "FAIL"},
		{"http://0xffffffff1", "", "FAIL"},
		{"http://0x.0x.0", "", "http://0.0.0.0/"},
		{"http://example.com/a\\b?c\\d#e\\f", "", "http://example.com/a/b?c\\d#e\\f"},
		{"foo:/a\\b", "", "foo:/a\\b"},
		{"https://example.com/'", "", "https://example.com/'"},
		{"https://example.com/?'", "", "https://example.com/?%27"},
		{"foo://example.com/?'", "", "foo://example.com/?'"},
		{"https://example.com/{}^`|", "", "https://example.com/%7B%7D%5E%60|"},
	}
	for _, c := range cases {
		var base *URL
		if c.base != "" {
			var ok bool
			base, ok = Parse(c.base, nil)
			if !ok {
				t.Errorf("bad base %q", c.base)
				continue
			}
		}
		got := "FAIL"
		if u, ok := Parse(c.in, base); ok {
			got = u.String()
		}
		if got != c.want {
			t.Errorf("Parse(%q, %q) = %q, want %q", c.in, c.base, got, c.want)
		}
	}
}

func TestDecodeUTF8(t *testing.T) {
	for in, want := range map[string]string{
		"\xfe\xff":          "\uFFFD\uFFFD",
		"\xe2\x82":          "\uFFFD",
		"\xe2\x82x":         "\uFFFDx",
		"\xf0\x9f\x98":      "\uFFFD",
		"\xed\xa0\x80":      "\uFFFD\uFFFD\uFFFD",
		"\xc0\xaf":          "\uFFFD\uFFFD",
		"a\xf4\x90\x80\x80": "a\uFFFD\uFFFD\uFFFD\uFFFD",
		"ok€":               "ok€",
	} {
		if got := DecodeUTF8([]byte(in)); got != want {
			t.Errorf("DecodeUTF8(%q) = %q, want %q", in, got, want)
		}
	}
	if got := ParseForm("%FE%FF=1&a+b=%zz"); len(got) != 2 || got[0] != (Pair{"\uFFFD\uFFFD", "1"}) || got[1] != (Pair{"a b", "%zz"}) {
		t.Errorf("ParseForm: %q", got)
	}
}

func TestSettersInPlace(t *testing.T) {
	u, _ := Parse("data:space ?query", nil)
	u.SetSearch("", nil)
	if u.String() != "data:space%20" {
		t.Errorf("search reset: %q", u)
	}
	u, _ = Parse("https://example.com/", nil)
	u.SetHost("xn--")
	if u.String() != "https://xn--/" {
		t.Errorf("host xn--: %q", u)
	}
	u, _ = Parse("http://h:8000/", nil)
	u.SetHost("example.com:65536")
	if u.String() != "http://example.com:8000/" {
		t.Errorf("host with bad port keeps the host: %q", u)
	}
}

// TestLongInputsLinear guards against quadratic building of opaque paths,
// fragments and queries.
func TestLongInputsLinear(t *testing.T) {
	long := strings.Repeat("a", 4<<20)
	for _, in := range []string{"sc:" + long, "http://h/#" + long, "http://h/?" + long, "http://h/" + long} {
		u, ok := Parse(in, nil)
		if !ok || len(u.String()) != len(in) {
			t.Fatalf("%.20q: %v", in, ok)
		}
	}
}

// TestAdversarialInputsLinear: input shapes that revisit parser state
// (userinfo '@' runs, dot segments, brackets, percent runs) must cost time
// and memory linear in the input (review C1: '@' runs were quadratic).
func TestAdversarialInputsLinear(t *testing.T) {
	r := strings.Repeat
	shapes := []func(n int) string{
		func(n int) string { return "http://" + r("@", n) + "a/" },
		func(n int) string { return "http://" + r("a@", n) + "h/" },
		func(n int) string { return "http://" + r(":@", n) + "h/" },
		func(n int) string { return "http://u" + r(":", n) + "@h/" },
		func(n int) string { return "sc://" + r("@", n) + "h/" },
		func(n int) string { return "http://" + r("/", n) + "h/" },
		func(n int) string { return "http://[" + r(":", n) + "]/" },
		func(n int) string { return "http://h:" + r("1", n) + "/" },
		func(n int) string { return "http://" + r("%41", n) + "/" },
		func(n int) string { return "http://" + r("a.", n) + "/" },
		func(n int) string { return "http://" + r("1.", n) + "1/" },
		func(n int) string { return "file:" + r("/", n) },
		func(n int) string { return "file:///" + r("C|/", n) },
		func(n int) string { return "http://h/" + r("../", n) },
		func(n int) string { return "http://h/" + r("%2e%2E/", n) },
		func(n int) string { return "http://h/" + r("./", n) },
		func(n int) string { return "sc:" + r(" ", n) + "#" },
		func(n int) string { return "sc:" + r(" ", n) + "?" },
		func(n int) string { return r("blob:", n) + "http://h/" },
		func(n int) string { return "http://h/?" + r("\u00e9", n) },
		func(n int) string { return "http://" + r("\u00e9", n) + "/" },
		func(n int) string { return "http://xn--" + r("a", n) + "/" },
	}
	cost := func(in string) (uint64, time.Duration) {
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		start := time.Now()
		if u, ok := Parse(in, nil); ok {
			_ = u.String()
			_ = u.Origin()
		}
		d := time.Since(start)
		runtime.ReadMemStats(&m1)
		return m1.TotalAlloc - m0.TotalAlloc, d
	}
	const n = 1 << 16
	for i, shape := range shapes {
		small, big := shape(n), shape(8*n)
		a1, _ := cost(small)
		a8, d8 := cost(big)
		// 8x the input: linear code allocates about 8x, quadratic 64x.
		if a8 > 16*a1+(1<<20) || a8 > uint64(256*len(big)) {
			t.Errorf("shape %d %.20q: alloc %d for len %d, %d for len %d", i, small, a1, len(small), a8, len(big))
		}
		if d8 > 2*time.Second {
			t.Errorf("shape %d %.20q: took %v for len %d", i, small, d8, len(big))
		}
	}
}

func TestNetURLRoundTrip(t *testing.T) {
	for in, want := range map[string]string{
		"a://":                   "a://",
		"git:/.//a?q#r":          "git:/.//a?q#r",
		"non-spec:/..//p":        "non-spec:/.//p",
		"sc://%41/x":             "sc://%41/x",
		"sc://u:p%zz@h/":         "sc://u:p%zz@h/",
		"http://h/a|b%zz?x#y#z":  "http://h/a%7Cb%25zz?x#y%23z",
		"https://xn--fa-hia.de/": "https://xn--fa-hia.de/",
		"mailto:x@y":             "mailto:x@y",
		"file:///C:/x":           "file:///C:/x",
	} {
		u, ok := Parse(in, nil)
		if !ok {
			t.Fatalf("%q", in)
		}
		n := u.NetURL()
		if n.String() != want {
			t.Errorf("NetURL(%q) = %q, want %q", in, n.String(), want)
		}
		if n.Host != u.HostPort() {
			t.Errorf("NetURL(%q).Host = %q, want %q", in, n.Host, u.HostPort())
		}
	}
}

// TestSettersMaxInput: setters ignore inputs over MaxInput and undo
// changes that would make the href longer than MaxInput, so the record
// keeps its invariants and its serialization parses again (review M7).
func TestSettersMaxInput(t *testing.T) {
	big := strings.Repeat("a", MaxInput+1)
	half := strings.Repeat("b", MaxInput/2+16)
	const start = "http://u:p@example.com:81/a/b?q=1#f"
	set := map[string]func(u *URL, v string){
		"protocol": func(u *URL, v string) { u.SetProtocol(v) },
		"username": func(u *URL, v string) { u.SetUsername(v) },
		"password": func(u *URL, v string) { u.SetPassword(v) },
		"host":     func(u *URL, v string) { u.SetHost(v) },
		"hostname": func(u *URL, v string) { u.SetHostname(v) },
		"port":     func(u *URL, v string) { u.SetPort(v) },
		"pathname": func(u *URL, v string) { u.SetPathname(v) },
		"search":   func(u *URL, v string) { u.SetSearch(v, nil) },
		"hash":     func(u *URL, v string) { u.SetHash(v) },
	}
	for name, f := range set {
		u, _ := Parse(start, nil)
		f(u, big)
		if got := u.String(); got != start {
			t.Errorf("%s(>MaxInput): href %.60q", name, got)
		}
		// Two setters that are each under the limit but together over it.
		u, _ = Parse(start, nil)
		u.SetPathname(half)
		f(u, half)
		s := u.String()
		if len(s) > MaxInput {
			t.Errorf("%s: href grew to %d bytes", name, len(s))
		}
		if v, ok := Parse(s, nil); !ok || v.String() != s {
			t.Errorf("%s: href does not parse again", name)
		}
	}
}
