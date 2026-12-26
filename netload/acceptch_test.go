package netload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Accept-CH on a top-level navigation response makes later requests of
// that origin carry the high-entropy hints; Critical-CH retries the
// navigation once with a critical hint it lacked (Chromium behaviour).
func TestAcceptCHAndCriticalCH(t *testing.T) {
	var mu sync.Mutex
	var log []string // path + " " + full-version-list
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		log = append(log, r.URL.Path+" "+r.Header.Get("Sec-Ch-Ua-Full-Version-List")+" arch="+r.Header.Get("Sec-Ch-Ua-Arch"))
		mu.Unlock()
		if r.URL.Path == "/" {
			w.Header().Set("Accept-CH", "Sec-CH-UA-Arch, Sec-CH-UA-Full-Version-List, UA-Model, Sec-CH-UA-Bitness")
			w.Header().Set("Critical-CH", "Sec-CH-UA-Full-Version-List")
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	if runtime.GOARCH != "amd64" {
		t.Skip("the expected Sec-CH-UA-Arch value is amd64's")
	}
	l := &Loader{UserAgent: ChromeUA("linux") + " " + ProductToken}
	top := mustURL(t, srv.URL+"/")
	resp, err := l.Fetch(context.Background(), Request{URL: top, Dest: DestDocument})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != 200 {
		t.Fatalf("status %d", resp.Status)
	}
	// same-origin subresource of that top-level page
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/api"), Dest: DestEmpty, Initiator: top, TopLevel: top}); err != nil {
		t.Fatal(err)
	}
	// a navigation again: the hints are sent at once, no retry
	if _, err := l.Fetch(context.Background(), Request{URL: top, Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := append([]string(nil), log...)
	mu.Unlock()
	fvl := brandHeader(UAProfileOf(l.UserAgent).FullBrands)
	want := []string{
		"/  arch=",                    // first visit: low-entropy hints only
		"/ " + fvl + ` arch="x86"`,    // Critical-CH retry
		"/api " + fvl + ` arch="x86"`, // same-origin subresource
		"/ " + fvl + ` arch="x86"`,    // later navigation
	}
	if len(got) != len(want) {
		t.Fatalf("requests:\n%s", strings.Join(got, "\n"))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("request %d: %q, want %q", i, got[i], want[i])
		}
	}
}

// Hints are kept per origin and only go to the origin of the top-level
// document; parsing ignores unknown names and parameters.
func TestAcceptCHScope(t *testing.T) {
	var s acceptCHStore
	u := func(v string) *url.URL { p, _ := url.Parse(v); return p }
	h := http.Header{}
	h.Set("Accept-CH", "sec-ch-ua-arch;x=1, DPR, Sec-CH-UA-Model")
	h.Set("Critical-CH", "Sec-CH-UA-Model, Sec-CH-UA-WoW64")
	top := u("https://a.example/")
	if missing := s.noteResponse(&Request{Dest: DestDocument}, top, h, 0); missing != chModel {
		t.Errorf("missing %b, want model", missing)
	}
	if got := s.hintsFor(&Request{Dest: DestDocument}, top); got != chArch|chModel {
		t.Errorf("hints %b", got)
	}
	if got := s.hintsFor(&Request{Dest: DestScript, TopLevel: top}, u("https://a.example/s.js")); got != chArch|chModel {
		t.Errorf("same-origin subresource: %b", got)
	}
	if got := s.hintsFor(&Request{Dest: DestScript, TopLevel: u("https://b.example/")}, u("https://a.example/s.js")); got != 0 {
		t.Errorf("third-party context: %b", got)
	}
	if got := s.hintsFor(&Request{Dest: DestDocument}, u("http://a.example/")); got != 0 {
		t.Errorf("insecure origin: %b", got)
	}
	// subresource responses and insecure origins are not remembered
	if s.noteResponse(&Request{Dest: DestScript}, u("https://c.example/"), h, 0) != 0 || s.get("https://c.example:443") != 0 {
		t.Error("subresource Accept-CH stored")
	}
	s.noteResponse(&Request{Dest: DestDocument}, u("http://d.example/"), h, 0)
	if len(s.m) != 1 {
		t.Errorf("origins %v", s.m)
	}
	// bounded
	for i := 0; i < 3*maxAcceptCHOrigins; i++ {
		s.set("https://h"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+strconv.Itoa(i)+".example:443", chArch)
	}
	if len(s.m) > maxAcceptCHOrigins || len(s.order) > 2*maxAcceptCHOrigins+1 {
		t.Errorf("store grew to %d (%d in order)", len(s.m), len(s.order))
	}
}

// Chrome on Android phones and on iOS reports an empty architecture and
// bitness (Chromium's GetCpuArchitecture/GetCpuBitness); desktop UAs
// report the build's CPU.
func TestUAArchBitness(t *testing.T) {
	cases := []struct{ ua, goarch, arch, bitness string }{
		{AndroidUA(), "amd64", "", ""}, // an x86_64 emulator
		{AndroidUA(), "arm64", "", ""},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/156.0.0.0 Mobile/15E148 Safari/604.1", "arm64", "", ""},
		{BrowserUA("linux"), "amd64", "x86", "64"},
		{BrowserUA("linux"), "arm64", "arm", "64"},
		{BrowserUA("windows"), "386", "x86", "32"},
		{BrowserUA("linux"), "arm", "arm", "32"},
	}
	for _, c := range cases {
		if a, b := UAArchBitness(c.ua, c.goarch); a != c.arch || b != c.bitness {
			t.Errorf("UAArchBitness(%q, %s) = %q, %q; want %q, %q", c.ua, c.goarch, a, b, c.arch, c.bitness)
		}
	}
	h := http.Header{}
	setHighEntropyHints(h, chArch|chBitness|chFormFactors, UAProfileOf(AndroidChromeUA()))
	if h.Get("Sec-CH-UA-Arch") != `""` || h.Get("Sec-CH-UA-Bitness") != `""` || h.Get("Sec-CH-UA-Form-Factors") != `"Mobile"` {
		t.Errorf("Android hints: %v", h)
	}
}
