package netload

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// CheckRedirect is called before each redirect is followed; an error
// stops the fetch before the target is contacted.
func TestCheckRedirect(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.Write([]byte("ok"))
	}))
	defer target.Close()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			w.Header().Set("Referrer-Policy", "no-referrer")
			http.Redirect(w, r, "/b", http.StatusMovedPermanently)
		case "/b":
			http.Redirect(w, r, target.URL+"/t#frag", http.StatusSeeOther)
		}
	}))
	defer src.Close()
	l := NewLoader()
	l.AllowPrivateNetwork = true
	var hops []RedirectHop
	errStop := errors.New("stop")
	req := Request{URL: mustURL(t, src.URL+"/a"), Method: "POST", Body: []byte("x"), Dest: DestEmpty, Cache: CacheNoStore,
		CheckRedirect: func(h *RedirectHop) error {
			hops = append(hops, *h)
			if h.URL.Host != h.From.Host {
				return errStop
			}
			return nil
		}}
	if _, err := l.Fetch(context.Background(), req); !errors.Is(err, errStop) {
		t.Fatalf("err = %v, want the hook's error", err)
	}
	if targetHits.Load() != 0 {
		t.Errorf("the refused redirect target was contacted")
	}
	if len(hops) != 2 {
		t.Fatalf("hops %+v", hops)
	}
	h0, h1 := hops[0], hops[1]
	if h0.Index != 1 || h0.Status != 301 || h0.Method != "GET" || h0.ReferrerPolicy != "no-referrer" || h0.URL.Path != "/b" || h0.From.Path != "/a" {
		t.Errorf("first hop %+v", h0)
	}
	if h1.Index != 2 || h1.Status != 303 || h1.URL.Fragment != "" || h1.URL.String() != target.URL+"/t" {
		t.Errorf("second hop %+v", h1)
	}
	req.CheckRedirect = func(*RedirectHop) error { return nil }
	resp, err := l.Fetch(context.Background(), req)
	if err != nil || string(resp.Body) != "ok" || targetHits.Load() != 1 {
		t.Errorf("allowed: %v %v", resp, err)
	}
}
