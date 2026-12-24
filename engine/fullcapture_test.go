package engine

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func testSolidPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestFullCaptureLazyImages verifies that a full-page capture loads
// loading="lazy" images within the captured area before painting, while
// leaving display:none and past-cap lazy images deferred.
func TestFullCaptureLazyImages(t *testing.T) {
	green := color.RGBA{0, 200, 0, 255}
	pngBytes := testSolidPNG(t, 100, 100, green)
	var mu sync.Mutex
	reqs := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/far.png", "/hidden.png", "/pastcap.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngBytes)
		default:
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<!doctype html><body style="margin:0;background:white">
<div style="height:4000px"></div>
<img id="far" loading="lazy" src="/far.png" width="100" height="100" style="display:block">
<img id="hidden" loading="lazy" src="/hidden.png" width="100" height="100" style="display:none">
<div style="height:20000px"></div>
<img id="pastcap" loading="lazy" src="/pastcap.png" width="100" height="100" style="display:block">
</body>`)
		}
	}))
	defer srv.Close()

	p := NewPage(Config{Width: 400, Height: 300, DPR: 1, ScriptingEnabled: true})
	defer p.Close()
	p.Navigate(srv.URL + "/")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := p.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}

	mu.Lock()
	farBefore := reqs["/far.png"]
	mu.Unlock()
	if farBefore != 0 {
		t.Fatalf("far lazy image fetched before full capture (%d times)", farBefore)
	}

	img, err := p.Snapshot(true)
	if err != nil {
		t.Fatalf("Snapshot(true): %v", err)
	}
	if got := img.RGBAAt(50, 4050); got != green {
		t.Errorf("far lazy image pixel (50,4050) = %v, want %v", got, green)
	}
	mu.Lock()
	farAfter := reqs["/far.png"]
	hiddenAfter := reqs["/hidden.png"]
	pastAfter := reqs["/pastcap.png"]
	mu.Unlock()
	if farAfter == 0 {
		t.Error("far lazy image was not fetched for full capture")
	}
	if hiddenAfter != 0 {
		t.Errorf("display:none lazy image was fetched %d times", hiddenAfter)
	}
	if pastAfter != 0 {
		t.Errorf("lazy image past 16384px capture cap was fetched %d times", pastAfter)
	}
}

// TestFullCaptureNoScrollbar verifies that full-page capture omits the
// page scrollbar both from layout width and from painting, and restores
// normal scrollbar layout afterwards on pages that use classic scrollbars.
func TestFullCaptureNoScrollbar(t *testing.T) {
	withScrollbarSize(t, 15)
	blue := color.RGBA{0, 128, 255, 255}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><body style="margin:0;background:rgb(255,0,0)">
<div id="box" style="height:1200px;background:rgb(0,128,255)"></div>
</body>`)
	}))
	defer srv.Close()

	p := NewPage(Config{Width: 400, Height: 300, DPR: 1, ScriptingEnabled: true})
	defer p.Close()
	p.Navigate(srv.URL + "/")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := p.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}

	boxW := func() float64 {
		var w float64
		p.Do(ctx, func(d *Doc) {
			tree := d.Layout()
			if tree == nil || d.Document() == nil {
				t.Fatal("missing tree or document")
			}
			r, ok := tree.BorderBox(d.Document().GetElementByID("box"))
			if !ok {
				t.Fatal("missing #box border box")
			}
			w = r.W()
		})
		return w
	}
	if w := boxW(); w != 385 {
		t.Fatalf("initial classic-scrollbar #box width = %v, want 385", w)
	}

	img, err := p.Snapshot(true)
	if err != nil {
		t.Fatalf("Snapshot(true): %v", err)
	}
	if img.Bounds().Dx() != 400 || img.Bounds().Dy() < 1200 {
		t.Fatalf("Snapshot(true) size = %v, want 400x>=1200", img.Bounds())
	}
	// Check right-edge strip (x=392, inside the 15px classic scrollbar zone)
	// in both the top viewport height and further down.
	for _, y := range []int{40, 150, 600, 1000} {
		if got := img.RGBAAt(392, y); got != blue {
			t.Errorf("full capture right edge (392,%d) = %v, want %v", y, got, blue)
		}
	}
	// Normal classic-scrollbar layout is restored after Snapshot(true).
	if w := boxW(); w != 385 {
		t.Errorf("post-capture #box width = %v, want 385", w)
	}

	// Config.NoScrollbars=true (used by headless mode) omits the scrollbar
	// gutter from initial layout and from viewport screenshots as well.
	p2 := NewPage(Config{Width: 400, Height: 300, DPR: 1, ScriptingEnabled: true, NoScrollbars: true})
	defer p2.Close()
	p2.Navigate(srv.URL + "/")
	if err := p2.WaitIdle(ctx); err != nil {
		t.Fatalf("p2 WaitIdle: %v", err)
	}
	var w2 float64
	p2.Do(ctx, func(d *Doc) {
		r, ok := d.Layout().BorderBox(d.Document().GetElementByID("box"))
		if !ok {
			t.Fatal("p2 missing #box")
		}
		w2 = r.W()
	})
	if w2 != 400 {
		t.Errorf("NoScrollbars=true #box width = %v, want 400", w2)
	}
	vpImg, err := p2.Snapshot(false)
	if err != nil {
		t.Fatalf("p2 Snapshot(false): %v", err)
	}
	for _, y := range []int{40, 150, 260} {
		if got := vpImg.RGBAAt(392, y); got != blue {
			t.Errorf("NoScrollbars viewport right edge (392,%d) = %v, want %v", y, got, blue)
		}
	}
}
