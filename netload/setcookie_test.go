package netload

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Values that net/http's strict parser rejects or rewrites but browsers
// (RFC 6265bis) keep verbatim, as service-public.fr's Orejime consent
// cookie does: `SP_RGPD_OREJIME={"internal-tracker":true,...}`.
func TestParseSetCookieBrowserValues(t *testing.T) {
	for _, tc := range []struct{ line, name, value string }{
		{`k={"a":true,"b":false}`, "k", `{"a":true,"b":false}`},
		{`q="quoted"`, "q", `"quoted"`},
		{`s=a b, c\d`, "s", `a b, c\d`},
		{`  sp  =  v w  ; Path=/`, "sp", "v w"},
		{`nameless`, "", "nameless"},
		{`=v2`, "", "v2"},
		{`e=`, "e", ""},
		{"t=a\tb", "t", "a\tb"},
		{`u=é€`, "u", "é€"},
		{`eq=a=b=c`, "eq", "a=b=c"},
	} {
		c := parseSetCookie(tc.line)
		if c == nil || c.Name != tc.name || c.Value != tc.value {
			t.Errorf("parseSetCookie(%q) = %+v, want %q=%q", tc.line, c, tc.name, tc.value)
		}
	}
	for _, line := range []string{"", "=", " ; Path=/", "a=b\x00c", "a=\nb", "a=b\x7f", "x=" + strings.Repeat("v", DefaultMaxCookieSize)} {
		if c := parseSetCookie(line); c != nil {
			t.Errorf("parseSetCookie(%q) = %+v, want ignored", line, c)
		}
	}
}

func TestParseSetCookieAttributes(t *testing.T) {
	c := parseSetCookie(`a=b; Path=/x; path=nope; DOMAIN=.Example.COM; secure; HTTPONLY; SameSite=strict; Max-Age=60; Expires=Wed, 21 Oct 2099 07:28:00 GMT; Partitioned; Unknown=1`)
	if c == nil {
		t.Fatal("nil")
	}
	if c.Path != "" || c.Domain != "example.com" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode ||
		c.MaxAge != 60 || !c.Expires.Equal(time.Date(2099, 10, 21, 7, 28, 0, 0, time.UTC)) || !c.Partitioned {
		t.Errorf("attributes: %+v", c)
	}
	for _, tc := range []struct {
		av   string
		want int
	}{{"Max-Age=0", -1}, {"Max-Age=-5", -1}, {"Max-Age=+5", 0}, {"Max-Age=5x", 0}, {"Max-Age=", 0},
		{"Max-Age=99999999999999999999999", maxCookieAgeSeconds + 1}} {
		if c := parseSetCookie("a=b; " + tc.av); c == nil || c.MaxAge != tc.want {
			t.Errorf("%s: MaxAge %+v, want %d", tc.av, c, tc.want)
		}
	}
	if c := parseSetCookie("a=b; SameSite=bogus"); c.SameSite != http.SameSiteDefaultMode {
		t.Errorf("SameSite=bogus: %v", c.SameSite)
	}
	if c := parseSetCookie("a=b; Domain="); c.Domain != "" {
		t.Errorf("empty Domain kept: %q", c.Domain)
	}
	if c := parseSetCookie("a=b; Path=" + strings.Repeat("/p", 600)); c.Path != "" {
		t.Error("over-long attribute value not ignored")
	}
}

func TestParseCookieDate(t *testing.T) {
	want := time.Date(2099, 10, 21, 7, 28, 0, 0, time.UTC)
	for _, s := range []string{
		"Wed, 21 Oct 2099 07:28:00 GMT",
		"Wed, 21-Oct-2099 07:28:00 GMT",
		"Wednesday, 21-Oct-99 07:28:00 GMT", // 2-digit 99 -> 1999, checked below
		"21 October 2099 7:28:0",
		"Oct 21 07:28:00 2099",
		"Wed Oct 21 2099 07:28:00 GMT+0200 (CEST)",
	} {
		got, ok := parseCookieDate(s)
		w := want
		if strings.Contains(s, "-99 ") {
			w = time.Date(1999, 10, 21, 7, 28, 0, 0, time.UTC)
		}
		if !ok || !got.Equal(w) {
			t.Errorf("parseCookieDate(%q) = %v, %v", s, got, ok)
		}
	}
	if got, ok := parseCookieDate("Thu, 01 Jan 30 00:00:00 GMT"); !ok || got.Year() != 2030 {
		t.Errorf("year 30: %v %v", got, ok)
	}
	for _, s := range []string{"", "garbage", "Wed, 30 Feb 2099 07:28:00 GMT", "21 Oct 2099", "21 Oct 1500 00:00:00",
		"32 Oct 2099 00:00:00", "21 Oct 2099 24:00:00", strings.Repeat("1 ", 500)} {
		if got, ok := parseCookieDate(s); ok {
			t.Errorf("parseCookieDate(%q) = %v, want failure", s, got)
		}
	}
}

// document.cookie and Set-Cookie both keep JSON/quoted values, and the
// jar's security rules still apply to the new parser.
func TestCookieJSONValueRoundTrip(t *testing.T) {
	j := NewCookieJar()
	u, _ := url.Parse("https://www.service.test/a/b")
	if !j.SetDocumentCookie(u, u, `SP_RGPD_OREJIME={"internal-tracker":true,"eulerian":false}; path=/; max-age=3600`) {
		t.Fatal("JSON document.cookie rejected")
	}
	if !j.SetDocumentCookie(u, u, `q="x"`) {
		t.Fatal("quoted document.cookie rejected")
	}
	if got := j.DocumentCookie(u, u); !strings.Contains(got, `SP_RGPD_OREJIME={"internal-tracker":true,"eulerian":false}`) || !strings.Contains(got, `q="x"`) {
		t.Errorf("document.cookie = %q", got)
	}
	// Prefix, Secure, SameSite and public-suffix rules are unchanged.
	insecure, _ := url.Parse("http://www.service.test/")
	for _, tc := range []struct {
		u    *url.URL
		line string
	}{
		{u, `__Host-a={"x":1}; Secure; Path=/a`},
		{u, `__Secure-b="1"`},
		{insecure, `c="1"; Secure`},
		{u, `d="1"; SameSite=None`},
		{u, `e="1"; Domain=test`},
		{u, `=__Host-f="1"`},
		{u, `__Secure-g`},
		{u, `h="1"; HttpOnly`},
	} {
		if j.SetDocumentCookie(tc.u, tc.u, tc.line) {
			t.Errorf("accepted %q from %s", tc.line, tc.u)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/set" {
			w.Header().Add("Set-Cookie", `json={"a":[1,2],"b":"c d"}; Path=/`)
			w.Header().Add("Set-Cookie", `quoted="v"; Path=/`)
			return
		}
		w.Write([]byte(r.Header.Get("Cookie")))
	}))
	defer srv.Close()
	l := NewLoader()
	get(t, l, srv.URL+"/set")
	resp, _ := get(t, l, srv.URL+"/echo")
	if got := string(resp.Body); !strings.Contains(got, `json={"a":[1,2],"b":"c d"}`) || !strings.Contains(got, `quoted="v"`) {
		t.Errorf("Cookie header = %q", got)
	}
}
