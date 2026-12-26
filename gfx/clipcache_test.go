package gfx

import (
	"image"
	"image/color"
	"sync"
	"testing"

	"browser/internal/geom"
)

func TestSharedClipCache(t *testing.T) {
	cc := NewClipCache()

	p := &Path{}
	p.RoundRect(10, 10, 180, 180, UniformRadii(24))

	img1 := image.NewRGBA(image.Rect(0, 0, 200, 200))
	c1 := NewCanvas(img1)
	c1.SetClipCache(cc)
	if c1.ClipCache() != cc {
		t.Fatal("ClipCache() did not return installed cache")
	}
	c1.ClipPath(p, NonZero)
	clip1 := c1.st.clip
	if clip1 == nil || clip1.lazy == nil {
		t.Fatalf("expected lazy clip region, got %+v", clip1)
	}
	c1.FillRect(geom.RectXYWH(0, 0, 200, 200), color.NRGBA{200, 50, 50, 255})

	// Second canvas (simulating a new tile-band repaint) shares the same ClipCache
	// and must hit the cached clipRegion and its already-rasterized lazyMask.
	img2 := image.NewRGBA(image.Rect(0, 0, 200, 200))
	c2 := NewCanvas(img2)
	c2.SetClipCache(cc)
	c2.ClipPath(p, NonZero)
	if c2.st.clip != clip1 {
		t.Errorf("second canvas did not hit shared ClipCache (got %p, want %p)", c2.st.clip, clip1)
	}
	c2.FillRect(geom.RectXYWH(0, 0, 200, 200), color.NRGBA{200, 50, 50, 255})
	for i := range img1.Pix {
		if img1.Pix[i] != img2.Pix[i] {
			t.Fatalf("pixel mismatch at byte %d: %d vs %d", i, img1.Pix[i], img2.Pix[i])
		}
	}

	// Concurrent canvases sharing ClipCache must be race-free and produce identical pixels.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			im := image.NewRGBA(image.Rect(0, 0, 200, 200))
			cv := NewCanvas(im)
			cv.SetClipCache(cc)
			cv.ClipPath(p, NonZero)
			cv.FillRect(geom.RectXYWH(0, 0, 200, 200), color.NRGBA{200, 50, 50, 255})
			for i := range img1.Pix {
				if im.Pix[i] != img1.Pix[i] {
					t.Errorf("concurrent mismatch at byte %d", i)
					return
				}
			}
		}()
	}
	wg.Wait()

	// Reset clears cached entries.
	cc.Reset()
	c3 := NewCanvas(image.NewRGBA(image.Rect(0, 0, 200, 200)))
	c3.SetClipCache(cc)
	c3.ClipPath(p, NonZero)
	if c3.st.clip == clip1 {
		t.Error("Reset did not clear shared ClipCache")
	}
}
