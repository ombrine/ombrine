package engine

import (
	"context"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/netload"
	"browser/platform"
	"browser/profile"
)

// HTTPS-Only mode: an http navigation is upgraded; when the secure
// connection fails the interstitial offers "Continue to HTTP site", which
// works only after the input delay and is remembered for the site.
func TestHTTPSOnlyInterstitial(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		scheme := "plain"
		if r.TLS != nil {
			scheme = "tls"
		}
		w.Write([]byte(`<!doctype html><title>` + scheme + `</title><body>` + scheme + `</body>`))
	})
	plain := httptest.NewServer(h)
	t.Cleanup(plain.Close)
	secure := httptest.NewTLSServer(h) // certificate for example.com
	t.Cleanup(secure.Close)
	pool := x509.NewCertPool()
	pool.AddCert(secure.Certificate())
	prof := profile.OpenInMemory()
	_ = prof.Prefs().Update(func(p *profile.Prefs) { p.HTTPSOnly = true })
	l := prof.NewLoader()
	tr := netload.NewTransport()
	tr.Proxy = nil
	tr.TLSClientConfig.RootCAs = pool
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		if _, port, _ := net.SplitHostPort(addr); port == "443" {
			return d.DialContext(ctx, network, secure.Listener.Addr().String())
		}
		return d.DialContext(ctx, network, plain.Listener.Addr().String())
	}
	t.Cleanup(tr.CloseIdleConnections)
	l.Client = &http.Client{Transport: tr}
	tp := newWebPage(t, withProfile(prof), func(c *Config) { c.Loader = l })
	title := func() string {
		var ti string
		tp.do(func(d *Doc) { ti = d.Document().Title() })
		return ti
	}
	tp.load("http://example.com/a")
	if ti, u := title(), tp.url(); ti != "tls" || !strings.HasPrefix(u, "https://example.com/a") {
		t.Fatalf("upgrade: title %q url %q", ti, u)
	}
	// a site without a valid certificate: the interstitial
	tp.load("http://nohttps.example/b")
	if ti := title(); ti != "Secure site not available" {
		t.Fatalf("no interstitial: %q %q", ti, docText(tp))
	}
	var x, y int
	tp.do(func(d *Doc) {
		d.Document().Root().Walk(func(e *dom.Node) bool {
			if cl, _ := e.GetAttribute("class"); e.Type == dom.ElementNode && cl == "btn" {
				if bb, ok := d.Layout().BorderBox(e); ok {
					x, y = int(bb.Min.X+bb.W()/2), int(bb.Min.Y+bb.H()/2)
				}
			}
			return true
		})
	})
	if x == 0 {
		t.Fatal("no Continue button")
	}
	click := func() {
		tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
		tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
		tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	}
	// a click right away is ignored (clickjacking delay)
	click()
	time.Sleep(100 * time.Millisecond)
	tp.idle()
	if ti := title(); ti != "Secure site not available" {
		t.Fatalf("early click went through: %q", ti)
	}
	waitInputDelay(t, tp)
	click()
	deadline := time.Now().Add(5 * time.Second)
	for title() != "plain" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if ti, u := title(), tp.url(); ti != "plain" || u != "http://nohttps.example/b" {
		t.Fatalf("continue: title %q url %q", ti, u)
	}
	if ss, _ := prof.Prefs().Site("nohttps.example"); ss.InsecureHTTP != profile.ToggleAllow {
		t.Fatalf("choice not remembered: %+v", ss)
	}
	// remembered: the next visit goes straight to http
	tp.load("http://www.nohttps.example/c")
	if ti := title(); ti != "plain" {
		t.Fatalf("remembered site: %q", ti)
	}
	// a forged proceed link from a page does nothing
	tp.load("http://other.example/")
	if ti := title(); ti != "Secure site not available" {
		t.Fatalf("other site: %q", ti)
	}
	tp.load("about:httpsonlyproceed?token=00")
	if ss, _ := prof.Prefs().Site("other.example"); ss.InsecureHTTP != profile.ToggleDefault {
		t.Fatal("typed proceed URL allowed http")
	}
	// local hosts are never upgraded; mode off: nothing is upgraded
	_ = prof.Prefs().Update(func(p *profile.Prefs) { p.HTTPSOnly = false })
	tp.load("http://other.example/")
	if ti := title(); ti != "plain" {
		t.Fatalf("mode off: %q", ti)
	}
}

// The Storage Access API: under partitioned third-party cookies a
// cross-site frame has its own jar; requestStorageAccess() from a click
// asks the user, and an accepted request gives the frame its cookies
// (remembered for the pair of sites). Without a gesture, or after a
// refusal, it is rejected without a prompt.
func TestStorageAccessAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/set":
			w.Write([]byte(`<script>document.cookie = 'sso=1; SameSite=None; Secure; Path=/'; console.log('SET:' + document.cookie)</script>`))
		case "/frame":
			w.Write([]byte(`<!doctype html><body style="margin:0"><button id=b style="width:300px;height:150px;display:block" onclick="ask('click' + location.search)">sign in</button><script>
function ask(why){ document.requestStorageAccess().then(function(){ console.log('SAA-' + why + ':ok:' + document.cookie) }, function(e){ console.log('SAA-' + why + ':' + e.name) }) }
document.hasStorageAccess().then(function(v){ console.log('FRAME' + location.search + ':' + document.cookie + ':' + v); if (location.search == '?auto') ask('auto') })
</script>`))
		case "/top":
			q := r.URL.Query()
			w.Write([]byte(`<!doctype html><body style="margin:0"><iframe style="border:0;width:300px;height:150px;display:block" src="http://localhost:` + q.Get("p") + `/frame?` + q.Get("n") + `"></iframe>`))
		}
	}))
	t.Cleanup(srv.Close)
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	var mu sync.Mutex
	var prompts []PermissionRequest
	answer := PermissionDecision{Allow: true}
	prof := profile.OpenInMemory()
	tp := newWebPage(t, withProfile(prof), func(c *Config) {
		c.OnPermissionRequest = func(r PermissionRequest, decide func(PermissionDecision)) {
			mu.Lock()
			prompts = append(prompts, r)
			d := answer
			mu.Unlock()
			decide(d)
		}
	})
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.load("http://localhost:" + port + "/set")
	if !waitLog(tp, "SET:sso=1") {
		t.Skipf("localhost not usable here: %v", tp.logs.get(""))
	}
	frame := func(n string) string {
		t.Helper()
		tp.load("http://127.0.0.1:" + port + "/top?p=" + port + "&n=" + n)
		if !waitLog(tp, "FRAME?"+n+":") {
			t.Fatalf("frame %s did not run: %v", n, tp.logs.get(""))
		}
		return tp.logs.get("log FRAME?" + n + ":")[0]
	}
	nprompts := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(prompts)
	}
	if got := frame("a"); got != ":false" {
		t.Fatalf("partitioned frame: %q, want no cookie and no access", got)
	}
	// without a gesture: rejected, no prompt
	frame("auto")
	if !waitLog(tp, "SAA-auto:NotAllowedError") || nprompts() != 0 {
		t.Fatalf("request without a gesture: %v (prompts %d)", tp.logs.get("log SAA"), nprompts())
	}
	// a click in the frame: the prompt, then access
	frame("b")
	tp.clickAt(50, 50)
	if !waitLog(tp, "SAA-click?b:ok:sso=1") {
		t.Fatalf("granted request: %v", tp.logs.get(""))
	}
	mu.Lock()
	p0 := prompts[0]
	mu.Unlock()
	if !p0.StorageAccess || p0.Origin != "http://localhost:"+port || !strings.HasPrefix(p0.TopOrigin, "http://127.0.0.1") {
		t.Fatalf("prompt %+v", p0)
	}
	if dec, ok := prof.StorageAccess("http://127.0.0.1", "http://localhost"); !dec || !ok {
		t.Fatal("grant not remembered")
	}
	// remembered: the frame has its cookies at once
	if got := frame("c"); got != "sso=1:true" {
		t.Fatalf("after the grant: %q", got)
	}
	// a remembered refusal: rejected without a prompt
	prof.SetStorageAccess("http://127.0.0.1", "http://localhost", false)
	n := nprompts()
	frame("d")
	tp.clickAt(50, 50)
	if !waitLog(tp, "SAA-click?d:NotAllowedError") || nprompts() != n {
		t.Fatalf("refused pair: %v (prompts %d, was %d)", tp.logs.get("log SAA"), nprompts(), n)
	}
	// the user blocks in the prompt: remembered as a refusal
	prof.RevokeStorageAccess("", "")
	mu.Lock()
	answer = PermissionDecision{}
	mu.Unlock()
	frame("e")
	tp.clickAt(50, 50)
	if !waitLog(tp, "SAA-click?e:NotAllowedError") || nprompts() != n+1 {
		t.Fatalf("blocked in the prompt: %v (prompts %d)", tp.logs.get("log SAA"), nprompts())
	}
	if dec, ok := prof.StorageAccess("http://127.0.0.1", "http://localhost"); !dec || ok {
		t.Fatal("refusal not remembered")
	}
}

// The privacy settings sections: HTTPS-Only switch and its sites,
// third-party cookie exceptions, clear on exit, Storage Access decisions,
// the site data summary and the per-site data list (its sub-page) with
// per-site deletion.
func TestPrivacySettingsSections(t *testing.T) {
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	prof.ConfigureLoader(&netload.Loader{})
	jar := prof.Cookies()
	tr, _ := netload.ParseURL("https://cdn.tracker.example/p")
	top, _ := netload.ParseURL("https://news.example/")
	jar.SetCookiesFromResponse(tr, []*http.Cookie{{Name: "id", Value: "1", Secure: true, SameSite: http.SameSiteNoneMode}},
		netload.CookieContext{SiteForCookies: top, TopLevelSite: top})
	jar.SetCookiesFromResponse(top, []*http.Cookie{{Name: "s", Value: "1"}}, netload.CookieContext{})
	prof.SetStorageAccess("app.example", "idp.example", true)
	_ = ps.AllowInsecureHTTP("legacy.example")
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	txt := docText(tp)
	for _, want := range []string{"Cookies and site data", "HTTPS-Only mode", "See all site data", "2 sites store data, using",
		"idp.example on app.example", "legacy.example", "Keep separate per site"} {
		if !strings.Contains(txt, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}
	if strings.Contains(txt, "1 cookie (1 kept per site)") {
		t.Error("settings page still lists the site data")
	}
	if h := findHref(tp, "about:settings?page=sitedata"); h != "about:settings?page=sitedata" {
		t.Errorf("no link to the site data page: %q", h)
	}
	byID := func(id string) func(*dom.Node) bool {
		return func(n *dom.Node) bool { return n.GetAttr("id") == id }
	}
	ipAct(tp, section("https-only"), map[string]string{"httpsonly": "on"}, "")
	if !ps.Get().HTTPSOnly {
		t.Fatal("HTTPS-Only not switched on")
	}
	ipAct(tp, byID("http-legacy.example"), nil, "op=httpforget")
	if ss, _ := ps.Site("legacy.example"); ss.InsecureHTTP != profile.ToggleDefault {
		t.Fatal("http exception not removed")
	}
	ipAct(tp, section("site-data"), map[string]string{"clearexit": "on"}, "")
	if !ps.Get().ClearOnExit {
		t.Fatal("clear on exit not set")
	}
	ipAct(tp, byID("tpc-add"), map[string]string{"site": "https://www.sso.example/login", "tpc": "allow"}, "")
	if ss, _ := ps.Site("sso.example"); ss.ThirdPartyCookies != profile.ToggleAllow {
		t.Fatalf("exception not added: %+v", ss)
	}
	tp.load("about:settings")
	ipAct(tp, byID("tpc-sso.example"), nil, "op=tpcforget")
	if ss, _ := ps.Site("sso.example"); ss.ThirdPartyCookies != profile.ToggleDefault {
		t.Fatal("exception not removed")
	}
	tp.load("about:settings?page=sitedata")
	if txt := docText(tp); !strings.Contains(txt, "1 cookie (1 kept per site)") || !strings.Contains(txt, "news.example") {
		t.Fatalf("site data page: %q", txt)
	}
	ipAct(tp, byID("data-tracker.example"), nil, "op=dataclear")
	for _, c := range jar.All() {
		if strings.Contains(c.Domain, "tracker") {
			t.Fatal("tracker cookies not deleted")
		}
	}
	if jar.Len() != 1 {
		t.Fatalf("other sites' cookies deleted: %d left", jar.Len())
	}
	tp.load("about:settings")
	ipAct(tp, func(n *dom.Node) bool {
		for _, el := range n.FormElements() {
			if el.GetAttr("name") == "top" && el.GetAttr("value") == "https://app.example" {
				return true
			}
		}
		return false
	}, nil, "op=sarevoke")
	if len(prof.StorageAccessGrants()) != 0 {
		t.Fatal("storage access decision not removed")
	}
}
