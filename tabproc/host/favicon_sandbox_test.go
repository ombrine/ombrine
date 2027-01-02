//go:build linux || (windows && !nogpu) || (darwin && !ios && !nogpu)

package host

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"browser/netload"
	"browser/tabproc/proto"
)

// TestTabFavicon: a real tab process's favicons reach the browser through
// the whole pipeline - engine pick, broker fetch, decode, the KFavicon
// message, the broker-record gate - each under its own document's URL, and
// one document's icon never lands for another.
func TestTabFavicon(t *testing.T) {
	skipUnavailable(t)
	encode := func(c color.RGBA) []byte {
		img := image.NewRGBA(image.Rect(0, 0, 16, 16))
		for i := 0; i < len(img.Pix); i += 4 {
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
		}
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	red, blue := color.RGBA{0xff, 0, 0, 0xff}, color.RGBA{0, 0, 0xff, 0xff}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/p1":
			w.Write([]byte(`<title>One</title><link rel="icon" href="/icon1">`))
		case "/icon1":
			w.Write(encode(red))
		case "/p2":
			w.Write([]byte(`<title>Two</title><link rel="icon" href="/icon2">`))
		case "/icon2":
			w.Write(encode(blue))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	type gotIcon struct {
		url string
		img image.Image
	}
	var mu sync.Mutex
	var icons []gotIcon
	got := func() []gotIcon {
		mu.Lock()
		defer mu.Unlock()
		return append([]gotIcon(nil), icons...)
	}
	w := newWatcher()
	tab, err := Start(Options{W: 320, H: 200, Loader: netload.NewLoader(), OnFrame: w.onFrame, OnState: w.onState,
		OnFavicon: func(u string, img image.Image) {
			if img == nil {
				return // the clear a new document sends first
			}
			mu.Lock()
			icons = append(icons, gotIcon{u, img})
			mu.Unlock()
		},
		Stderr: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	waitIcon := func(t *testing.T, which string, after int) gotIcon {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			if all := got(); len(all) > after {
				return all[len(all)-1]
			}
			if time.Now().After(deadline) {
				w.mu.Lock()
				st := w.state
				w.mu.Unlock()
				t.Fatalf("no icon arrived for %s (icons %+v, state %+v)", which, got(), st)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	if err := tab.Navigate(srv.URL + "/p1"); err != nil {
		t.Fatal(err)
	}
	w.until(t, "page one", func(s proto.State, _ *image.RGBA) bool { return s.Title == "One" })
	icon := waitIcon(t, "page one", 0)
	if icon.url != srv.URL+"/p1" {
		t.Fatalf("page one's icon recorded for %q", icon.url)
	}
	if img, ok := icon.img.(*image.RGBA); !ok || img.RGBAAt(8, 8) != red {
		t.Fatalf("page one's icon is %+v, want the red one", icon.img)
	}
	if err := tab.Navigate(srv.URL + "/p2"); err != nil {
		t.Fatal(err)
	}
	w.until(t, "page two", func(s proto.State, _ *image.RGBA) bool { return s.Title == "Two" })
	icon = waitIcon(t, "page two", 1)
	if icon.url != srv.URL+"/p2" {
		t.Fatalf("page two's icon recorded for %q", icon.url)
	}
	if img, ok := icon.img.(*image.RGBA); !ok || img.RGBAAt(8, 8) != blue {
		t.Fatalf("page two's icon is %+v, want the blue one", icon.img)
	}
	// Let anything late land, then require that each document's icon was
	// recorded only under its own URL.
	time.Sleep(300 * time.Millisecond)
	all := got()
	if len(all) != 2 {
		t.Fatalf("icons: %+v, want exactly one per document", all)
	}
	if all[0].url != srv.URL+"/p1" || all[1].url != srv.URL+"/p2" {
		t.Fatalf("icons: %+v, want each under its own document's URL", all)
	}
}
