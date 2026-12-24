package webapi_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/netload"
	"browser/webapi/webapitest"
)

// A same-site frame under a cross-site frame (A>B>A) sends no
// SameSite=Strict cookie with fetch and XHR, even when the embedder
// does not implement CrossSiteAncestorHost (the window walk).
func TestNestedFetchSameSiteWindowWalk(t *testing.T) {
	seen := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.URL.Path + ":" + r.Header.Get("Cookie")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	jar := netload.NewCookieJar()
	ld.Jar = jar
	u, _ := url.Parse(srv.URL)
	jar.SetCookiesFromResponse(u, []*http.Cookie{{Name: "strict", Value: "S", Path: "/", SameSite: http.SameSiteStrictMode}},
		netload.CookieContext{SiteForCookies: u, TopLevelNav: true})
	top := webapitest.New(t, "<body>", webapitest.Options{URL: srv.URL + "/top", Loader: ld})
	defer top.W.Close()
	mid := webapitest.New(t, "<body>", webapitest.Options{URL: "http://cross-site.example/frame", Loader: ld})
	defer mid.W.Close()
	mid.W.SetFrameParent(top.W, nil)
	inner := webapitest.New(t, "<body>", webapitest.Options{URL: srv.URL + "/inner", Loader: ld})
	defer inner.W.Close()
	inner.W.SetFrameParent(mid.W, nil)
	inner.Expect(`document.cookie`, "")
	inner.Run(`fetch('/fetch', {credentials:'include'}).catch(function(){}); var x=new XMLHttpRequest(); x.open('GET','/xhr'); x.send();`)
	for i := 0; i < 2; i++ {
		select {
		case got := <-seen:
			if strings.Contains(got, "strict=S") {
				t.Errorf("cross-site ancestor request sent a SameSite=Strict cookie: %s", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("request missing")
		}
	}
}
