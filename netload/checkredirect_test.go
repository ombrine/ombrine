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

// CredentialsSameOrigin stays uncredentialed after a cross-origin redirect
// even if a later hop redirects back to the initiator's origin (A -> B -> A).
func TestCredentialsSameOriginRedirectTainted(t *testing.T) {
	var aURL, bURL string
	var hop1Cookie, hop2Cookie, hop3Cookie string
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/set":
			http.SetCookie(w, &http.Cookie{Name: "s", Value: "1", Path: "/"})
			w.Write([]byte("set"))
		case "/start":
			hop1Cookie = r.Header.Get("Cookie")
			http.Redirect(w, r, bURL+"/mid", http.StatusFound)
		case "/end":
			hop3Cookie = r.Header.Get("Cookie")
			w.Write([]byte("end"))
		}
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hop2Cookie = r.Header.Get("Cookie")
		http.Redirect(w, r, aURL+"/end", http.StatusFound)
	}))
	defer b.Close()
	aURL, bURL = a.URL, b.URL

	l := NewLoader()
	l.AllowPrivateNetwork = true
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, aURL+"/set"), Dest: DestDocument, Cache: CacheNoStore}); err != nil {
		t.Fatal(err)
	}
	ini := mustURL(t, aURL+"/page")
	resp, err := l.Fetch(context.Background(), Request{
		URL:         mustURL(t, aURL+"/start"),
		Dest:        DestImage,
		Initiator:   ini,
		TopLevel:    ini,
		Credentials: CredentialsSameOrigin,
		Cache:       CacheNoStore,
	})
	if err != nil || string(resp.Body) != "end" {
		t.Fatalf("fetch: resp=%v err=%v", resp, err)
	}
	if hop1Cookie == "" {
		t.Error("first same-origin hop missing cookie")
	}
	if hop2Cookie != "" {
		t.Errorf("cross-origin hop got cookie %q", hop2Cookie)
	}
	if hop3Cookie != "" {
		t.Errorf("return hop back to initiator origin got cookie %q after cross-origin redirect", hop3Cookie)
	}
}
