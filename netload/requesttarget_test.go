package netload

import (
	"bufio"
	"bytes"
	"context"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"browser/internal/whatwgurl"
)

// wireTarget returns the request-target net/http writes for an HTTP/1.1
// request to u (also what HTTP/2 sends as :path: RequestURI).
func wireTarget(t *testing.T, ref string) (target, href, pathSearch string) {
	t.Helper()
	rec, err := ResolveRecord(nil, ref, "")
	if err != nil {
		t.Fatalf("%q: %v", ref, err)
	}
	u := rec.NetURL()
	req, err := httpRequest(context.Background(), "GET", u)
	if err != nil {
		t.Fatalf("%q: %v", ref, err)
	}
	var buf bytes.Buffer
	if err := req.Write(&buf); err != nil {
		t.Fatalf("%q: write: %v", ref, err)
	}
	line, err := bufio.NewReader(&buf).ReadString('\n')
	if err != nil {
		t.Fatalf("%q: %v", ref, err)
	}
	f := strings.Fields(line)
	if len(f) != 3 || f[0] != "GET" || f[2] != "HTTP/1.1" {
		t.Fatalf("%q: request line %q", ref, line)
	}
	if ru := req.URL.RequestURI(); ru != f[1] {
		t.Fatalf("%q: RequestURI %q, wire %q", ref, ru, f[1])
	}
	return f[1], u.String(), rec.PathString() + querySuffix(rec)
}

func querySuffix(rec *whatwgurl.URL) string {
	if !rec.HasQuery {
		return ""
	}
	return "?" + rec.Query
}

// chromiumPath applies the escapes Chromium adds to a serialized special
// URL path on the wire beyond the URL Standard's path set ('|' and '^';
// checked against Chromium 156 with a raw-path server), plus the one
// documented difference: a '%' that starts no escape is sent as "%25"
// (Chromium sends it as is; net/url cannot express it without Opaque).
func chromiumPath(p string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case c == '|':
			b.WriteString("%7C")
		case c == '^':
			b.WriteString("%5E")
		case c == '%' && !(i+2 < len(p) && isHex(p[i+1]) && isHex(p[i+2])):
			b.WriteString("%25")
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func expectTarget(path, search string) string {
	return chromiumPath(path) + search
}

// TestRequestTargetMatchesURLSerialization is a differential test: the
// request-target written on the wire is the URL's serialized path and
// query, byte for byte (modulo chromiumPath), for every printable ASCII
// byte, escapes and non-ASCII text in paths and queries, and random
// mixes of them. Signed image CDNs (thumbor, imgix) compare raw paths:
// "filters:format(png)" sent as "format%28png%29" is a 404.
func TestRequestTargetMatchesURLSerialization(t *testing.T) {
	var refs []string
	for c := 0x20; c < 0x7f; c++ {
		s := string(rune(c))
		refs = append(refs, "http://h.test/a"+s+"b", "http://h.test/p?a"+s+"b", "https://h.test/"+s+s)
	}
	refs = append(refs,
		"https://www.francetvinfo.fr/image/thumb/filters:format(png)/echo",
		"https://i.test/pictures/x/1200x675/filters:format(avif):quality(50)/a.jpg",
		"http://h.test/a!b*c'd(e)f[g]h;i=j,k+l$m&n@o:p~q",
		"http://h.test/%28%29%7c%7C%2F%2f%25",
		"http://h.test/a%zz%4%",
		"http://h.test/é/日本?é=日本",
		"http://h.test/a b?c d",
		"http://h.test/./a/../b/%2e%2E/c",
		"http://h.test/a?b?c/d#e(f)",
		"http://h.test/?",
		"http://h.test",
		"http://user:pw@h.test:8080/(x)?(y)",
		"http://[::1]:81/a(b)",
		"http://h.test/*",
	)
	rng := rand.New(rand.NewSource(1))
	const alpha = "abc/()!*'[]|^%25%2F%7c;=:@$&+,~-._{}` \"<>éß?#\\"
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		b.WriteString("http://h.test/")
		for n := rng.Intn(24); n > 0; n-- {
			r := []rune(alpha)
			b.WriteRune(r[rng.Intn(len(r))])
		}
		refs = append(refs, b.String())
	}
	for _, ref := range refs {
		target, href, pathQuery := wireTarget(t, ref)
		rec, _ := ResolveRecord(nil, ref, "")
		want := expectTarget(rec.PathString(), querySuffix(rec))
		if target != want {
			t.Errorf("%q: wire target %q, want %q (href %q)", ref, target, want, rec.String())
		}
		// String() is the serialization too, except fragments
		// (net/url escapes '#' and friends there) and the path bytes
		// chromiumPath handles.
		wantHref := rec.Serialize(true)
		wantHref = wantHref[:len(wantHref)-len(pathQuery)] + want
		if !rec.HasFragment && href != wantHref {
			t.Errorf("%q: NetURL().String() %q, want %q", ref, href, wantHref)
		}
	}
}

// TestRequestTargetSubDelims: the francetvinfo case end to end through
// Resolve against a base and a real server, which sees the raw path.
func TestRequestTargetSubDelims(t *testing.T) {
	var mu sync.Mutex
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = r.RequestURI
		mu.Unlock()
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	base, err := ParseURL(srv.URL + "/page/")
	if err != nil {
		t.Fatal(err)
	}
	const ref = "/thumb/filters:format(png):quality(50)/it's!*[x].jpg?w=(1)"
	u, err := Resolve(base, ref)
	if err != nil {
		t.Fatal(err)
	}
	l := &Loader{}
	resp, err := l.Fetch(context.Background(), Request{URL: u, Dest: DestImage})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("status %d", resp.Status)
	}
	mu.Lock()
	defer mu.Unlock()
	if seen != ref {
		t.Errorf("server saw %q, want %q", seen, ref)
	}
}
