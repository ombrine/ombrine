package engine

import (
	"bytes"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

// Reproducer for the TestImageLoadEvents flake ("1x candidate fetched at
// DPR 2") filed in TODO.md ("Race/flake findings (lab)"). When a layout
// runs while the selected srcset candidate is still loading,
// layout.loadImage (layout/replaced.go) gets no image from
// provider.Image and falls back to provider.SVGImage(url), where url is
// layout's own pick: the FIRST srcset candidate (firstSrcset), not the
// engine's DPR selection. provider.SVGImage (images.go) starts a fetch of
// any URL it does not know, so the 1x candidate is requested too. In
// TestImageLoadEvents the 2x image usually arrives before the first
// layout; a slow 2x response makes it deterministic. Run with
// BROWSER_RACE_REPRO=1.
func TestRaceSrcsetWrongCandidateFetched(t *testing.T) {
	if os.Getenv("BROWSER_RACE_REPRO") == "" {
		t.Skip("set BROWSER_RACE_REPRO=1 (lab reproducer)")
	}
	var buf bytes.Buffer
	png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 20, 10)))
	var mu sync.Mutex
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.URL.RequestURI())
		mu.Unlock()
		switch r.URL.Path {
		case "/p":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<img id=ss srcset="/img.png?1x 1x, /img.png?2x 2x">`))
		case "/img.png":
			if r.URL.RawQuery == "2x" {
				time.Sleep(300 * time.Millisecond)
			}
			w.Header().Set("Content-Type", "image/png")
			w.Write(buf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	tp := newTestPage(t, false, func(c *Config) { c.DPR = 2 })
	tp.load(srv.URL + "/p")
	mu.Lock()
	defer mu.Unlock()
	for _, r := range reqs {
		if r == "/img.png?1x" {
			t.Errorf("1x candidate fetched at DPR 2: %v", reqs)
		}
	}
}

// Same path, crossorigin variant: while a <img crossorigin> loads (CORS
// mode, cache key with a CORS prefix), layout's SVGImage fallback asks for
// the plain URL, which misses the cache and starts a second, no-cors
// (credentialed, no Origin) request for the same image.
func TestRaceCrossOriginImageDuplicateNoCORSFetch(t *testing.T) {
	if os.Getenv("BROWSER_RACE_REPRO") == "" {
		t.Skip("set BROWSER_RACE_REPRO=1 (lab reproducer)")
	}
	var buf bytes.Buffer
	png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 20, 10)))
	var mu sync.Mutex
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.URL.RequestURI()+" origin="+r.Header.Get("Origin"))
		mu.Unlock()
		switch r.URL.Path {
		case "/p":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<img id=co crossorigin src="/img.png?co">`))
		case "/img.png":
			time.Sleep(300 * time.Millisecond)
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Write(buf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	tp := newTestPage(t, false)
	tp.load(srv.URL + "/p")
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, r := range reqs {
		if len(r) >= 12 && r[:12] == "/img.png?co " {
			n++
		}
	}
	if n != 1 {
		t.Errorf("crossorigin image requested %d times: %v", n, reqs)
	}
}
