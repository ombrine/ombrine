package webapi

import "testing"

// TestNetURLParserCases checks the WHATWG parser against cases from the
// web-platform-tests urltestdata corpus.
func TestNetURLParserCases(t *testing.T) {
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
		{"http://a.b.c.xn--pokxncvks", "", "FAIL"},
		{"http://10.0.0.xn--pokxncvks", "", "FAIL"},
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
		var base *urlRec
		if c.base != "" {
			var ok bool
			base, ok = parseURL(c.base, nil)
			if !ok {
				t.Errorf("bad base %q", c.base)
				continue
			}
		}
		got := "FAIL"
		if u, ok := parseURL(c.in, base); ok {
			got = u.String()
		}
		if got != c.want {
			t.Errorf("parse(%q, %q) = %q, want %q", c.in, c.base, got, c.want)
		}
	}
}

func FuzzNetURLParse(f *testing.F) {
	f.Add("http://a/b?c#d", "http://x/")
	f.Add("file:///C:/x", "")
	f.Add("http://[::1.2.3.4]:80/", "")
	f.Fuzz(func(t *testing.T, in, base string) {
		var b *urlRec
		if base != "" {
			// a base that fails to parse is never used (parseURL returns a
			// partial record on failure)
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
		if !ok {
			t.Fatalf("reparse of %q failed (from %q)", s, in)
		}
		_ = u2.String()
		_ = u.origin()
	})
}
