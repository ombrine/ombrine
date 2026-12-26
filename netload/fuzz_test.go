package netload

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"browser/internal/fuzzcheck"
)

// fuzzNow is the fixed clock of the stateful fuzz targets.
var fuzzNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// parseFuzzHeader parses lenient "Name: value" lines (\n separated) into a
// header, keeping arbitrary bytes in names and values.
func parseFuzzHeader(s string) http.Header {
	h := http.Header{}
	for _, ln := range strings.Split(s, "\n") {
		ln = strings.TrimSuffix(ln, "\r")
		k, v, ok := strings.Cut(ln, ":")
		if !ok || k == "" {
			continue
		}
		k = http.CanonicalHeaderKey(strings.TrimSpace(k))
		h[k] = append(h[k], strings.TrimLeft(v, " \t"))
	}
	return h
}

// fuzzURL parses s as an http(s) URL, falling back to def.
func fuzzURL(s, def string) *url.URL {
	if u, err := ParseURL(s); err == nil && u != nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return u
	}
	u, _ := url.Parse(def)
	return u
}

func FuzzDataURL(f *testing.F) {
	for _, s := range []string{"data:,X", "data:text/html;base64,PHA+", "data:;charset=\"x\",%FF", "data:x/x;base64;charset=x;base64,WA", "data:#", "data:%"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		fuzzcheck.Run(t, func() {
			d, err := ParseDataURL(s, 1<<20)
			if err == nil {
				if len(d.Data) > 1<<20 {
					t.Fatal("cap exceeded")
				}
				_ = d.MIMEType.String()
			}
			if d, err := ParseDataURL(s, 3); err == nil && len(d.Data) > 3 {
				t.Fatalf("cap 3 exceeded: %d", len(d.Data))
			}
			if u, err := Resolve(nil, s); err == nil && u.Scheme == "data" {
				decodeDataURL(u, 1<<20)
			}
			ForgivingBase64Decode([]byte(s))
		}, s)
	})
}

func FuzzDecodeHTML(f *testing.F) {
	f.Add([]byte("<meta charset=koi8-r>\xf0"), "text/html")
	f.Add([]byte("\xff\xfe<\x00"), "")
	f.Add([]byte("<!--<meta http-equiv=content-type content='charset=\"big5'>"), "text/html; charset=\"")
	f.Add([]byte("<meta content=\"charset=x-user-defined\" http-equiv=content-type>"), "")
	f.Add([]byte("@charset \"windows-1251\";\xe0"), "text/css")
	f.Fuzz(func(t *testing.T, body []byte, ct string) {
		fuzzcheck.Run(t, func() {
			s, err := DecodeHTML(body, ct)
			if err == nil && !utf8.ValidString(s) {
				t.Fatalf("invalid UTF-8 output for %q", body)
			}
			if s, err := DecodeCSS(body, ct, ct); err == nil && !utf8.ValidString(s) {
				t.Fatalf("invalid UTF-8 CSS output for %q", body)
			}
			if s, err := DecodeText(body, ct); err == nil && !utf8.ValidString(s) {
				t.Fatalf("invalid UTF-8 text output for %q", body)
			}
			if s := DecodeUTF8(body); !utf8.ValidString(s) {
				t.Fatalf("DecodeUTF8: invalid output for %q", body)
			}
			SniffMIME(ct, len(body)%2 == 0, body)
			PrescanMeta(body)
			SniffHTMLEncoding(body, ct)
			CSSEncoding(body, ct, ct)
			LookupEncoding(ct)
		}, body, ct)
	})
}

func FuzzResolve(f *testing.F) {
	for _, s := range []string{"../a?b#c", "http://bücher.de:80/x", "\\\\h\\p", "http:foo", "//[::1]:1/", "file:///C:/x", "%zz"} {
		f.Add(s)
	}
	base, _ := url.Parse("https://example.com/a/b?c#d")
	f.Fuzz(func(t *testing.T, s string) {
		fuzzcheck.Run(t, func() {
			u, err := Resolve(base, s)
			if err == nil {
				_ = u.String()
				Origin(u)
				StripFragment(u)
				IsPotentiallyTrustworthy(u)
			}
			ParseURL(s)
		}, s)
	})
}

func FuzzMIME(f *testing.F) {
	f.Add(`text/html;charset="a\"b";x=y`)
	f.Fuzz(func(t *testing.T, s string) {
		fuzzcheck.Run(t, func() {
			if m, ok := ParseMIMEType(s); ok && len(m.String()) <= maxMIMELen {
				// Serialization must round-trip (unless escaping pushed it
				// past the parser's length cap).
				m2, ok2 := ParseMIMEType(m.String())
				if !ok2 || m2.String() != m.String() {
					t.Fatalf("round trip %q -> %q -> %q", s, m.String(), m2.String())
				}
			}
			ExtractMIMEType([]string{s, s})
			CharsetFromContentType(s)
		}, s)
	})
}

// FuzzSniff checks the MIME sniffing algorithm and the response type
// computation.
func FuzzSniff(f *testing.F) {
	f.Add("", false, []byte("<!DOCTYPE html><p>"))
	f.Add("text/plain", false, []byte("\x00\x01binary"))
	f.Add("image/png", false, []byte("GIF89a...."))
	f.Add("video/mp4", false, []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"))
	f.Add("unknown/unknown", true, []byte("\xef\xbb\xbf<?xml"))
	f.Add("text/html; charset=\"utf-8\"", true, []byte("%PDF-"))
	f.Add("application/octet-stream", false, []byte("\x1aE\xdf\xa3\x93B\x82\x88matroska"))
	f.Add("font/woff2", false, []byte("wOF2\x00\x01\x00\x00"))
	f.Fuzz(func(t *testing.T, ct string, noSniff bool, data []byte) {
		fuzzcheck.Run(t, func() {
			a := SniffMIME(ct, noSniff, data)
			if b := SniffMIME(ct, noSniff, data); a != b {
				t.Fatalf("non-deterministic: %q vs %q", a, b)
			}
			if a == "" {
				t.Fatalf("empty sniff result for %q", ct)
			}
			if m := SniffImage(data); m != "" && !strings.HasPrefix(m, "image/") {
				t.Fatalf("SniffImage returned %q", m)
			}
			SniffFont(data)
			r := &Response{Header: http.Header{"Content-Type": {ct, ct}, "X-Content-Type-Options": {map[bool]string{true: "nosniff", false: ""}[noSniff]}}, Body: data}
			r.finishType()
			if r.ContentType == "" {
				t.Fatal("empty ContentType")
			}
			if s, err := r.Text(); err == nil && !utf8.ValidString(s) {
				t.Fatal("Text: invalid UTF-8")
			}
		}, ct, noSniff, data)
	})
}

// FuzzSetCookie feeds Set-Cookie header lines and document.cookie writes
// into a jar and checks the storage invariants and the request-side
// filtering (Secure, HttpOnly, SameSite).
func FuzzSetCookie(f *testing.F) {
	f.Add("a=b; Path=/; Max-Age=100\n__Host-x=1; Secure; Path=/\nc=d; Domain=example.com; SameSite=None; Secure", "https://www.example.com/p/q", byte(0))
	f.Add("sid=1; HttpOnly; SameSite=Strict\nlax=2; SameSite=Lax; Expires=Wed, 21 Oct 2099 07:28:00 GMT\n=nameless", "http://example.co.uk/", byte(3))
	f.Add("x=y; Domain=co.uk\nx=z; Domain=.EXAMPLE.co.uk.; Path=/a\nx=; Max-Age=0", "https://a.example.co.uk/a/b", byte(7))
	f.Add("__Secure-a=1\n__secure-b=2; Secure\nv=\"quoted\"; Path=relative", "https://127.0.0.1:8080/x", byte(12))
	f.Add(strings.Repeat("k=v; Path=/\nk2=v; Path=/a\n", 4), "https://localhost/a/b/c", byte(255))
	f.Fuzz(func(t *testing.T, lines, rawURL string, flags byte) {
		fuzzcheck.Run(t, func() {
			u := fuzzURL(rawURL, "https://www.example.com/a/b")
			j := NewCookieJar()
			j.now = func() time.Time { return fuzzNow }
			j.MaxPerDomain, j.MaxTotal = 6, 10
			changes := 0
			j.OnChange = func() { changes++ }
			var site *url.URL
			switch flags & 3 {
			case 1:
				site = u
			case 2:
				site, _ = url.Parse("https://other.test/")
			case 3:
				site, _ = url.Parse("http://" + u.Host + "/")
			}
			ctx := CookieContext{SiteForCookies: site, TopLevelNav: flags&4 != 0, Method: []string{"", "POST", "HEAD", "put"}[flags>>3&3], FromScript: flags&32 != 0}
			var resp http.Response
			resp.Header = http.Header{}
			ls := strings.Split(lines, "\n")
			if len(ls) > 64 {
				ls = ls[:64]
			}
			for _, ln := range ls {
				resp.Header.Add("Set-Cookie", ln)
			}
			j.SetCookiesFromResponse(u, responseCookies(resp.Header), ctx)
			for _, ln := range ls {
				j.SetDocumentCookie(u, site, ln)
			}
			// Storage invariants.
			all := j.All()
			if j.Len() != len(all) {
				t.Fatalf("Len %d != %d stored cookies", j.Len(), len(all))
			}
			if len(all) > j.MaxTotal {
				t.Fatalf("%d cookies > MaxTotal", len(all))
			}
			per := map[string]int{}
			for _, c := range all {
				per[registrableDomain(c.Domain)]++
				if c.Path == "" || c.Path[0] != '/' || len(c.Path) > maxCookiePathLen {
					t.Fatalf("bad path %q", c.Path)
				}
				if len(c.Name)+len(c.Value) > DefaultMaxCookieSize {
					t.Fatalf("oversized cookie %d", len(c.Name)+len(c.Value))
				}
				if c.Domain == "" || c.Domain != strings.ToLower(c.Domain) {
					t.Fatalf("bad domain %q", c.Domain)
				}
				if c.Persistent && (!c.Expires.After(fuzzNow) || c.Expires.After(fuzzNow.Add(maxCookieAge))) {
					t.Fatalf("bad expiry %v", c.Expires)
				}
				ln := strings.ToLower(c.Name)
				if strings.HasPrefix(ln, "__secure-") && !c.Secure {
					t.Fatalf("__Secure- cookie without Secure: %+v", c)
				}
				if strings.HasPrefix(ln, "__host-") && (!c.Secure || !c.HostOnly || c.Path != "/") {
					t.Fatalf("bad __Host- cookie: %+v", c)
				}
				if c.SameSite == http.SameSiteNoneMode && !c.Secure {
					t.Fatalf("SameSite=None without Secure: %+v", c)
				}
				if c.Secure && !cookieURLSecure(u) {
					t.Fatalf("Secure cookie set from insecure URL %s", u)
				}
			}
			for d, n := range per {
				if n > j.MaxPerDomain {
					t.Fatalf("%d cookies for %q > MaxPerDomain", n, d)
				}
			}
			// Request side.
			for _, target := range []*url.URL{u, fuzzURL("http://"+u.Host+"/", "http://example.com/"), fuzzURL("https://sub."+u.Hostname()+"/a/b", "https://example.com/")} {
				for _, rc := range []CookieContext{ctx, {SiteForCookies: site, FromScript: true}, {}} {
					for _, c := range j.matching(target, rc) {
						if c.Secure && !cookieURLSecure(target) {
							t.Fatalf("Secure cookie %q sent to %s", c.Name, target)
						}
						if c.HttpOnly && rc.FromScript {
							t.Fatalf("HttpOnly cookie %q visible to script", c.Name)
						}
						if !SameSite(target, rc.SiteForCookies) && c.SameSite != http.SameSiteNoneMode {
							if c.SameSite == http.SameSiteStrictMode || !rc.TopLevelNav || (!safeMethod(rc.Method) && !c.laxAllowUnsafe(rc, fuzzNow)) {
								t.Fatalf("SameSite=%v cookie %q sent cross-site", c.SameSite, c.Name)
							}
						}
					}
					hdr := j.CookieHeader(target, rc)
					if strings.ContainsAny(hdr, "\r\n\x00") {
						t.Fatalf("control characters in Cookie header %q", hdr)
					}
				}
			}
			// Persistence round trip: importing the snapshot never adds
			// cookies.
			j2 := NewCookieJar()
			j2.now = j.now
			j2.Import(all)
			if j2.Len() > len(all) {
				t.Fatalf("import grew the jar: %d > %d", j2.Len(), len(all))
			}
			j.Clear()
			if j.Len() != 0 {
				t.Fatal("Clear left cookies")
			}
		}, lines, rawURL, flags)
	})
}

// FuzzHSTS checks the Strict-Transport-Security parser and the HSTS
// store.
func FuzzHSTS(f *testing.F) {
	f.Add("max-age=31536000; includeSubDomains", "example.com", "a.b")
	f.Add("max-age=\"100\"; preload", "Example.ORG.", "x")
	f.Add("includesubdomains; max-age=0", "example.com", "")
	f.Add("max-age=99999999999999999999999", "xn--bcher-kva.de", "www")
	f.Add("max-age=1;max-age=2", "127.0.0.1", "")
	f.Add("max-age=10; foo=\"a;b\\\"c\"", "[::1]", "")
	f.Fuzz(func(t *testing.T, header, host, sub string) {
		fuzzcheck.Run(t, func() {
			if maxAge, _, ok := parseSTS(header); ok && (maxAge < 0 || maxAge > MaxHSTSAge) {
				t.Fatalf("max-age %v out of range", maxAge)
			}
			h := NewHSTS()
			h.DisablePreload = true
			h.MaxEntries = 4
			h.now = func() time.Time { return fuzzNow }
			u := &url.URL{Scheme: "https", Host: host, Path: "/"}
			changed := h.ProcessHeader(u, []string{header, "max-age=5"})
			maxAge, incSub, ok := parseSTS(header)
			hn := u.Hostname()
			if changed && ok && maxAge > 0 {
				if !h.ShouldUpgrade(hn) {
					t.Fatalf("learned host %q not upgraded", hn)
				}
				if sh := sub + "." + hn; incSub && sub != "" && !strings.Contains(sub, "[") &&
					!isIPHost(normalizeHSTSHost(sh)) && !h.ShouldUpgrade(sh) {
					t.Fatalf("subdomain %q of includeSubDomains host not upgraded", sh)
				}
				if up, did := h.Upgrade(&url.URL{Scheme: "http", Host: host, Path: "/x"}); !did || up.Scheme != "https" {
					t.Fatalf("Upgrade failed: %v %v", up, did)
				}
			}
			h.ShouldUpgrade(sub)
			h.ProcessHeader(&url.URL{Scheme: "https", Host: sub + "." + host}, []string{header})
			h.ProcessHeader(&url.URL{Scheme: "http", Host: sub}, []string{header})
			es := h.Entries()
			if len(es) > h.MaxEntries {
				t.Fatalf("%d entries > MaxEntries", len(es))
			}
			for _, e := range es {
				if e.Host == "" || isIPHost(e.Host) || !e.Expires.After(fuzzNow) || e.Expires.After(fuzzNow.Add(MaxHSTSAge)) {
					t.Fatalf("bad entry %+v", e)
				}
			}
			h2 := NewHSTS()
			h2.now = h.now
			h2.Import(es)
			if n := len(h2.Entries()); n > len(es) {
				t.Fatalf("import grew the store: %d > %d", n, len(es))
			}
			h.Delete(host)
			h.Clear()
			if len(h.Entries()) != 0 {
				t.Fatal("Clear left entries")
			}
			IsHSTSPreloaded(host)
		}, header, host, sub)
	})
}

// memStore is an in-memory CacheStore.
type memStore struct{ m map[string]*CachedResponse }

func (s *memStore) Load(key string) (*CachedResponse, bool) { r, ok := s.m[key]; return r, ok }
func (s *memStore) Save(r *CachedResponse)                  { s.m[r.Key] = r }
func (s *memStore) Delete(key string)                       { delete(s.m, key) }
func (s *memStore) DeleteURL(u string) {
	for k, r := range s.m {
		if r.URL == u {
			delete(s.m, k)
		}
	}
}
func (s *memStore) Clear() { s.m = map[string]*CachedResponse{} }

// FuzzCache drives the HTTP cache with arbitrary response, request and
// 304 headers (Cache-Control, Expires, Date, Age, Vary, validators).
func FuzzCache(f *testing.F) {
	f.Add("Cache-Control: max-age=60, public\nETag: \"x\"\nVary: Accept-Language", "Accept-Language: en", uint16(200), []byte("body"), "Cache-Control: max-age=120\nSet-Cookie: a=b", uint32(30))
	f.Add("Expires: Thu, 01 Jan 2099 00:00:00 GMT\nDate: Mon, 01 Jun 2026 12:00:00 GMT\nAge: 99999999999999999999", "", uint16(404), []byte(""), "", uint32(1<<20))
	f.Add("Last-Modified: Mon, 01 Jan 2024 00:00:00 GMT\nDate: Mon, 01 Jun 2026 12:00:00 GMT\nVary: *", "Cache-Control: no-store", uint16(301), []byte("x"), "ETag: y", uint32(0))
	f.Add("Cache-Control: no-cache, max-age=\"5\", max-age=7\nVary: Cookie, , Authorization\nSet-Cookie: s=1", "Cookie: a=1\nCookie: b=2", uint16(203), bytes.Repeat([]byte("z"), 2000), "Content-Length: 1", uint32(5))
	f.Fuzz(func(t *testing.T, respH, reqH string, status uint16, body []byte, h304 string, advance uint32) {
		fuzzcheck.Run(t, func() {
			rh, qh, nh := parseFuzzHeader(respH), parseFuzzHeader(reqH), parseFuzzHeader(h304)
			for _, h := range []http.Header{rh, qh} {
				cc := cacheControl(h)
				if v, ok := cc["max-age"]; ok {
					if d, ok := parseDelta(v); ok && d < 0 {
						t.Fatalf("negative delta %v for %q", d, v)
					}
				}
			}
			st := int(status%900) + 100
			store := &memStore{m: map[string]*CachedResponse{}}
			c := NewCache(4096)
			c.MaxEntryBytes = 2048
			c.now = func() time.Time { return fuzzNow }
			c.Store = store
			u, _ := url.Parse("https://example.com/r?q#frag")
			const part = "https://example.com https://example.com"
			c.storeIn(part, u, qh, st, rh, body, fuzzNow.Add(-time.Second), fuzzNow)
			if c.Size() > c.MaxBytes || c.Size() < 0 {
				t.Fatalf("cache size %d out of [0, %d]", c.Size(), c.MaxBytes)
			}
			for _, r := range store.m {
				if r.Header.Get("Set-Cookie") != "" {
					t.Fatal("Set-Cookie persisted to the store")
				}
				if _, ok := r.Vary["Cookie"]; ok {
					t.Fatal("response varying on Cookie persisted")
				}
			}
			e := c.lookupIn(part, u, qh)
			if c.Len() == 1 && e == nil {
				t.Fatal("stored entry not found with the same request headers")
			}
			now := fuzzNow.Add(time.Duration(advance) * time.Second)
			if e != nil {
				e.fresh(now)
				e.hasValidators()
				e.currentAge(now)
				e.toHop()
			}
			// Second-level lookup through the store.
			c2 := NewCache(4096)
			c2.now = c.now
			c2.Store = store
			if e2 := c2.lookupIn(part, u, qh); e2 != nil {
				e2.fresh(now)
			}
			c.lookupIn(part, u, nh)
			if e := c.freshen(part, u, nh, now, now); e != nil {
				e.fresh(now.Add(time.Hour))
				if c.Size() < 0 {
					t.Fatalf("negative size %d after freshen", c.Size())
				}
			}
			c.Invalidate(u)
			if c.Len() != 0 || c.Size() != 0 {
				t.Fatalf("Invalidate left %d entries (%d bytes)", c.Len(), c.Size())
			}
			if len(store.m) != 0 {
				t.Fatalf("Invalidate left %d store entries", len(store.m))
			}
			storable("GET", st, qh, rh, int64(len(body)), 1<<20)
			freshnessLifetime(st, rh, cacheControl(rh))
		}, respH, reqH, status, body, h304, advance)
	})
}

// FuzzReferrerPolicy checks Referrer-Policy parsing, the Referer value
// computation and the Mixed Content decision.
func FuzzReferrerPolicy(f *testing.F) {
	f.Add("no-referrer, unsafe-url", "https://user:pw@a.example/p?q#f", "https://a.example/x", byte(0))
	f.Add("strict-origin-when-cross-origin", "https://a.example/p", "http://b.example/", byte(4))
	f.Add(" ORIGIN ,bogus", "http://a.example:8080/very/long", "http://a.example:8081/", byte(5))
	f.Add("same-origin", "file:///etc/passwd", "https://a.example/", byte(1))
	f.Add("unsafe-url", "http://[::1]/x", "ws://localhost/", byte(7))
	f.Fuzz(func(t *testing.T, policy, ref, target string, dest byte) {
		fuzzcheck.Run(t, func() {
			switch p := ParseReferrerPolicy(policy); p {
			case "", PolicyNoReferrer, PolicyNoReferrerWhenDowngrade, PolicySameOrigin, PolicyOrigin,
				PolicyStrictOrigin, PolicyOriginWhenCrossOrigin, PolicyStrictOriginWhenCrossOrigin, PolicyUnsafeURL:
			default:
				t.Fatalf("unknown policy %q", p)
			}
			ru, err1 := Resolve(nil, ref)
			tu, err2 := Resolve(nil, target)
			if err1 != nil || err2 != nil {
				return
			}
			out := ReferrerFor(policy, ru, tu)
			if out != "" {
				pu, err := url.Parse(out)
				if err != nil {
					t.Fatalf("unparsable referrer %q: %v", out, err)
				}
				if pu.User != nil || strings.Contains(out, "#") {
					t.Fatalf("referrer %q leaks credentials or fragment", out)
				}
				if strings.EqualFold(ru.Scheme, "https") && !strings.EqualFold(tu.Scheme, "https") {
					t.Fatalf("referrer %q sent on downgrade", out)
				}
				if s := strings.ToLower(ru.Scheme); s != "http" && s != "https" {
					t.Fatalf("referrer %q from %s document", out, s)
				}
			}
			req := &Request{URL: tu, Dest: Destination(dest % 9), Initiator: ru}
			if dest&0x80 != 0 {
				req.TopLevel = tu
			}
			a := MixedContentPolicy(req, tu)
			_ = a.String()
			if req.Dest == DestDocument && a != MixedContentAllow {
				t.Fatalf("top-level navigation got %v", a)
			}
			SameSite(ru, tu)
			SameOrigin(ru, tu)
			Origin(ru)
		}, policy, ref, target, dest)
	})
}

// fuzzTransport serves canned responses: each is "STATUS\nheaders\n\nbody",
// separated by fuzzRespSep. https responses carry a (fake) verified chain
// so Strict-Transport-Security is honoured.
type fuzzTransport struct {
	resps [][]byte
	n     int
}

var fuzzRespSep = []byte("\x00--\x00")

func (ft *fuzzTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if ft.n >= len(ft.resps) || ft.n >= 16 {
		return nil, errors.New("fuzz: no more responses")
	}
	raw := ft.resps[ft.n]
	ft.n++
	head, body, _ := bytes.Cut(raw, []byte("\n\n"))
	first, hdr, _ := strings.Cut(string(head), "\n")
	st, err := strconv.Atoi(strings.TrimSpace(first))
	if err != nil || st < 100 || st > 999 {
		st = 200
	}
	h := parseFuzzHeader(hdr)
	resp := &http.Response{StatusCode: st, Status: strconv.Itoa(st), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: h, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: -1, Request: req}
	if cl, err := strconv.ParseInt(h.Get("Content-Length"), 10, 64); err == nil {
		resp.ContentLength = cl
	}
	if req.URL.Scheme == "https" {
		resp.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{}}}}
	}
	return resp, nil
}

// FuzzFetch runs the HTTP loader (redirects, cookies, HSTS, cache and
// revalidation, content decoding, sniffing) against canned responses.
func FuzzFetch(f *testing.F) {
	join := func(rs ...string) []byte { return []byte(strings.Join(rs, string(fuzzRespSep))) }
	f.Add(join("301\nLocation: /next#frag\nSet-Cookie: a=b; Path=/; Max-Age=60\nReferrer-Policy: origin\n\n",
		"200\nContent-Type: text/html; charset=koi8-r\nCache-Control: max-age=60\nETag: \"x\"\nStrict-Transport-Security: max-age=100; includeSubDomains\n\n<p>\xf0",
		"304\nCache-Control: max-age=1\n\n"), "https://www.example.com/start", byte(1), byte(0))
	f.Add(append(join("200\nContent-Encoding: gzip\nContent-Type: text/plain\nLast-Modified: Mon, 01 Jan 2024 00:00:00 GMT\nDate: Mon, 01 Jun 2026 12:00:00 GMT\n\n"), gz([]byte("hello hello hello"))...), "http://example.com/", byte(4), byte(3))
	f.Add(join("302\nLocation: file:///etc/passwd\n\n"), "http://a.test/", byte(0), byte(2))
	f.Add(join("307\nLocation: http://b.test/\n\n", "303\nLocation: //c.test/x\n\n", "200\nVary: Cookie\nCache-Control: max-age=9\n\nok"), "https://a.test/", byte(9), byte(5))
	f.Add(join("200\nContent-Length: 99999999999\n\nx"), "https://a.test/img", byte(5), byte(1))
	f.Add(join("206\nContent-Type: image/png\n\n\x89PNG\r\n\x1a\n", "200\nX-Content-Type-Options: nosniff\nContent-Type: application/json\n\n{}"), "https://a.test/", byte(13), byte(4))
	f.Fuzz(func(t *testing.T, data []byte, rawURL string, dest, mode byte) {
		fuzzcheck.Run(t, func() {
			ft := &fuzzTransport{resps: bytes.Split(data, fuzzRespSep)}
			jar := NewCookieJar()
			jar.now = func() time.Time { return fuzzNow }
			cache := NewCache(1 << 20)
			cache.now = jar.now
			hsts := NewHSTS()
			hsts.now = jar.now
			l := &Loader{Client: &http.Client{Transport: ft}, Jar: jar, Cache: cache, HSTS: hsts,
				MaxBodySize: 64 << 10, MaxRedirects: 4, Timeout: 10 * time.Second}
			u := fuzzURL(rawURL, "https://www.example.com/start")
			req := Request{URL: u, Dest: Destination(dest % 9), Redirect: RedirectMode(dest >> 4 % 3),
				Credentials: CredentialsMode(dest >> 6 % 3)}
			if mode&0x80 != 0 {
				req.Initiator, _ = url.Parse("https://www.example.com/page")
				req.ReferrerPolicy = "unsafe-url"
			}
			if mode&0x40 != 0 {
				req.Method = "POST"
				req.Body = []byte("x=1")
			}
			for i := 0; i < 2; i++ {
				resp, err := l.Fetch(context.Background(), req)
				if err == nil {
					if resp == nil {
						t.Fatal("nil response without error")
					}
					if int64(len(resp.Body)) > l.bodyLimit(&req) {
						t.Fatalf("body %d exceeds limit", len(resp.Body))
					}
					if resp.ContentType == "" || resp.URL == nil || len(resp.URLList) == 0 {
						t.Fatalf("incomplete response %+v", resp)
					}
					if len(resp.URLList) > l.MaxRedirects+1 {
						t.Fatalf("%d hops > MaxRedirects", len(resp.URLList))
					}
					for _, hu := range resp.URLList {
						if hu.Scheme != "http" && hu.Scheme != "https" {
							t.Fatalf("followed redirect to %s", hu)
						}
					}
					resp.Text()
				}
				req.Cache = CacheMode(mode % 6)
				req.Method = ""
				req.Body = nil
			}
			if cache.Size() > cache.MaxBytes || cache.Size() < 0 {
				t.Fatalf("cache size %d", cache.Size())
			}
		}, data, rawURL, dest, mode)
	})
}
