package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"browser/profile"
)

// Global Privacy Control: Prefs.GPC drives both the Sec-GPC request header
// (netload.Loader.GPC, wired by profile.ConfigureLoader) and
// navigator.globalPrivacyControl, and a change applies without a restart.
func TestGlobalPrivacyControlPref(t *testing.T) {
	var mu sync.Mutex
	var hdrs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hdrs = append(hdrs, r.URL.Path+"="+r.Header.Get("Sec-GPC"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<body>gpc</body>`))
	}))
	defer srv.Close()
	prof := profile.OpenInMemory()
	tp := newWebPage(t, withProfile(prof))

	check := func(path, want string) {
		t.Helper()
		mu.Lock()
		hdrs = nil
		mu.Unlock()
		tp.load(srv.URL + path)
		pre := "log gpc" + path + "="
		tp.Eval(`console.log("gpc` + path + `=" + navigator.globalPrivacyControl)`)
		tp.waitFor("gpc log", func(d *Doc) bool { return len(tp.logs.get(pre)) > 0 })
		on := want == "1"
		if got := tp.logs.get(pre)[0]; got != map[bool]string{true: "true", false: "false"}[on] {
			t.Errorf("%s: navigator.globalPrivacyControl = %s, want %v", path, got, on)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(hdrs) == 0 || hdrs[0] != path+"="+want {
			t.Errorf("%s: requests %q, want Sec-GPC %q", path, hdrs, want)
		}
	}
	check("/on0", "1") // on by default (profile/privacy.go)
	prof.Prefs().Update(func(p *profile.Prefs) { p.GPC = false })
	check("/off", "")
	prof.Prefs().Update(func(p *profile.Prefs) { p.GPC = true })
	check("/on", "1")
	prof.Prefs().Update(func(p *profile.Prefs) { p.GPC = false })
	check("/off2", "")
}

// Third-party cookie blocking (Prefs.ThirdPartyCookies = "block"): a
// cross-site frame neither receives its SameSite=None cookie in the frame
// request nor sees it through document.cookie; the first-party page keeps
// it. The setting applies without reconfiguring the loader.
func TestThirdPartyCookiesPref(t *testing.T) {
	var mu sync.Mutex
	frameCookies := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/set":
			w.Write([]byte(`<script>document.cookie = 'tp=1; SameSite=None; Secure; Path=/'; console.log('SET:' + document.cookie)</script>`))
		case "/frame":
			mu.Lock()
			frameCookies = append(frameCookies, r.Header.Get("Cookie"))
			mu.Unlock()
			w.Write([]byte(`<script>console.log('FRAME' + location.search + ':' + document.cookie)</script>`))
		case "/top":
			q := r.URL.Query()
			w.Write([]byte(`<iframe src="http://localhost:` + q.Get("p") + `/frame?` + q.Get("n") + `"></iframe>`))
		}
	}))
	t.Cleanup(srv.Close)
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	prof := profile.OpenInMemory()
	prof.Prefs().Update(func(p *profile.Prefs) { p.ThirdPartyCookies = profile.CookiesAllow })
	tp := newWebPage(t, withProfile(prof))
	tp.load("http://localhost:" + port + "/set")
	if !waitLog(tp, "SET:tp=1") {
		t.Skipf("localhost not usable here: %v", tp.logs.get(""))
	}
	frame := func(n string) (string, string) {
		t.Helper()
		tp.load("http://127.0.0.1:" + port + "/top?p=" + port + "&n=" + n)
		if !waitLog(tp, "FRAME?"+n+":") {
			t.Fatalf("frame %s did not run: %v", n, tp.logs.get(""))
		}
		var js string
		for _, l := range tp.logs.get("log FRAME?" + n + ":") {
			js = l
		}
		mu.Lock()
		defer mu.Unlock()
		return frameCookies[len(frameCookies)-1], js
	}
	if hdr, js := frame("a"); hdr != "tp=1" || js != "tp=1" {
		t.Fatalf("allowed: frame request Cookie %q, document.cookie %q", hdr, js)
	}
	// partitioned (the default): the frame has its own, empty jar under
	// 127.0.0.1
	prof.Prefs().Update(func(p *profile.Prefs) { p.ThirdPartyCookies = profile.CookiesPartition })
	if hdr, js := frame("p"); hdr != "" || js != "" {
		t.Fatalf("partitioned: frame request Cookie %q, document.cookie %q", hdr, js)
	}
	prof.Prefs().Update(func(p *profile.Prefs) { p.ThirdPartyCookies = profile.CookiesBlock })
	if hdr, js := frame("b"); hdr != "" || js != "" {
		t.Fatalf("blocked: frame request Cookie %q, document.cookie %q", hdr, js)
	}
	// first party unaffected
	tp.load("http://localhost:" + port + "/set")
	if !waitLog(tp, "SET:tp=1") {
		t.Fatalf("first-party cookie lost: %v", tp.logs.get(""))
	}
}
