package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/profile"
)

// A site whose JavaScript the user blocked cannot run script by sending
// the tab to another spelling of its own host: a trailing dot (by 302 or
// meta refresh), an IPv4-mapped IPv6 literal, the other scheme
// (fable-sec2 IP-2).
func TestSiteSettingsRespelledHostStaysBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/p":
			fmt.Fprint(w, `<title>static</title><body>page<script>document.title="JS-RAN"</script>`)
		case "/hop-refresh":
			fmt.Fprintf(w, `<title>hop</title><meta http-equiv=refresh content="0;url=%s/p">`, r.URL.Query().Get("to"))
		case "/hop-302":
			w.Header().Set("Location", r.URL.Query().Get("to")+"/p")
			w.WriteHeader(302)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	port := srv.URL[strings.LastIndexByte(srv.URL, ':'):]
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	for _, s := range []string{"https://127.0.0.1", "localhost"} { // https key: covers http too
		if err := ps.SetSite(s, profile.SiteSettings{JavaScript: profile.ToggleBlock}); err != nil {
			t.Fatal(err)
		}
	}
	tp := newWebPage(t, withProfile(prof))
	title := func() string {
		var s string
		tp.do(func(d *Doc) { s = d.Document().Title() })
		return s
	}
	q := func(to string) string { return "?to=" + url.QueryEscape(to) }
	for _, c := range []struct{ what, u string }{
		{"direct", "http://127.0.0.1" + port + "/p"},
		{"trailing dot typed", "http://localhost." + port + "/p"},
		{"trailing dot via 302", "http://localhost" + port + "/hop-302" + q("http://localhost."+port)},
		{"trailing dot via meta refresh", "http://localhost" + port + "/hop-refresh" + q("http://localhost."+port)},
		{"ipv4-mapped ipv6", "http://[::ffff:127.0.0.1]" + port + "/p"},
	} {
		tp.load("about:blank")
		tp.load(c.u)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			tp.idle()
			if ti := title(); ti == "JS-RAN" || ti == "static" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		tp.idle()
		var key string
		tp.do(func(d *Doc) { key = ps.For(d.ds.url).Site })
		switch title() {
		case "static":
		case "JS-RAN":
			t.Errorf("%s (%s): script ran under key %q", c.what, c.u, key)
		default:
			t.Errorf("%s (%s): page did not load: %q", c.what, c.u, title())
		}
	}
}
