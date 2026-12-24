package secfetch

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"browser/netload"
)

// Each redirect hop secfetch follows applies the (possibly updated)
// referrer policy to the Referer the previous hop sent: A → B → A under
// the default policy sends the full URL, the origin, then the origin
// again (not the full URL), and a Referrer-Policy on a redirect governs
// the following hops.
func TestReferrerRedirectHops(t *testing.T) {
	var mu sync.Mutex
	var got []string
	rec := func(r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.Path+" "+r.Header.Get("Referer"))
		mu.Unlock()
	}
	var aURL string
	b := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		rec(r)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		http.Redirect(w, r, aURL+"/a2", http.StatusFound)
	})
	a := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		rec(r)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		switch r.URL.Path {
		case "/a1":
			http.Redirect(w, r, strings.Replace(b.URL, "127.0.0.1", "localhost", 1)+"/b1", http.StatusFound)
		case "/p1":
			w.Header().Set("Referrer-Policy", "no-referrer")
			http.Redirect(w, r, "/p2", http.StatusFound)
		default:
			w.Write([]byte("ok"))
		}
	})
	aURL = a.URL
	l := netload.NewLoader()
	ini := mustURL(t, a.URL+"/page?secret=1")
	for _, mode := range []Mode{CORS, NoCORS} {
		got = nil
		r, err := fetch(t, l, Request{URL: mustURL(t, a.URL+"/a1"), Mode: mode, Origin: originOf(t, a.URL), Initiator: ini})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"/a1 " + a.URL + "/page?secret=1", "/b1 " + a.URL + "/", "/a2 " + a.URL + "/"}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("mode %v: %q want %q", mode, got, want)
		}
		if r.Referrer != a.URL+"/" {
			t.Errorf("mode %v: Response.Referrer %q", mode, r.Referrer)
		}
	}
	got = nil
	if _, err := fetch(t, l, Request{URL: mustURL(t, a.URL+"/p1"), Mode: CORS, Origin: originOf(t, a.URL), Initiator: ini,
		ReferrerPolicy: netload.PolicyUnsafeURL}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/p1 " + a.URL + "/page?secret=1", "/p2 "}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("policy hop: %q want %q", got, want)
	}
}
