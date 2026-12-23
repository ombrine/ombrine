//go:build linux

package pipewire

import (
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// TestLivePortal is the manual end-to-end check of the Wayland path
// (ScreenCast portal dialog + PipeWire). It opens a real portal dialog,
// so it only runs with BROWSER_PORTAL_SCREENCAST=1 in a Wayland session;
// see platform/TODO.md "Capture" for the steps. BROWSER_PORTAL_CURSOR=1
// asks for an embedded cursor.
func TestLivePortal(t *testing.T) {
	if os.Getenv("BROWSER_PORTAL_SCREENCAST") != "1" {
		t.Skip("BROWSER_PORTAL_SCREENCAST=1 not set (opens a portal dialog)")
	}
	p := NewPortalScreenCapturer("")
	if !p.SystemPicker() {
		t.Fatal("SystemPicker false")
	}
	if _, err := p.Open("x", 30, false); !errors.Is(err, ptypes.ErrDeviceNotFound) {
		t.Fatalf("Open with an id: %v", err)
	}
	start := time.Now()
	c, err := p.Open("", 30, os.Getenv("BROWSER_PORTAL_CURSOR") == "1")
	if err != nil {
		t.Fatalf("Open after %v: %v", time.Since(start), err)
	}
	defer c.Close()
	t.Logf("negotiated %v", c.Format())
	frames := make(chan *ptypes.RawFrame, 64)
	c.Start(func(f *ptypes.RawFrame) {
		g := *f
		for i := range g.Planes {
			g.Planes[i] = append([]byte(nil), f.Planes[i]...)
		}
		select {
		case frames <- &g:
		default:
		}
	})
	var first *ptypes.RawFrame
	n := 0
	timeout := time.After(30 * time.Second)
	for n < 30 {
		select {
		case f := <-frames:
			if first == nil {
				first = f
			}
			n++
		case <-c.Done():
			t.Fatalf("capture ended after %d frames: %v", n, c.Err())
		case <-timeout:
			// A still screen may produce few frames: move the mouse.
			t.Fatalf("only %d frames in 30 s", n)
		}
	}
	// BROWSER_PORTAL_HOLD=<seconds> keeps capturing (close the captured
	// window meanwhile: the capture must end with ErrDeviceLost).
	if d, err := time.ParseDuration(os.Getenv("BROWSER_PORTAL_HOLD") + "s"); err == nil && d > 0 {
		hold := time.After(d)
	wait:
		for {
			select {
			case <-frames:
			case <-c.Done():
				t.Logf("capture ended: %v", c.Err())
				if !errors.Is(c.Err(), ptypes.ErrDeviceLost) {
					t.Errorf("ended with %v, want ErrDeviceLost", c.Err())
				}
				break wait
			case <-hold:
				t.Logf("still capturing after %v", d)
				break wait
			}
		}
	}
	out := filepath.Join(t.TempDir(), "portal-frame.png")
	if dir := os.Getenv("BROWSER_PORTAL_PNG_DIR"); dir != "" {
		out = filepath.Join(dir, "portal-frame.png")
	}
	if err := writeFramePNG(out, first); err != nil {
		t.Error(err)
	} else {
		t.Logf("first frame %v written to %s", first.Format, out)
	}
}

// writeFramePNG writes a packed RGB frame as is and a YUV frame as its
// luma plane.
func writeFramePNG(path string, f *ptypes.RawFrame) error {
	w, h := f.Format.Width, f.Format.Height
	var img image.Image
	switch f.Format.Pix {
	case ptypes.PixBGRA, ptypes.PixRGBA:
		m := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			src := f.Planes[0][y*f.Strides[0]:]
			dst := m.Pix[y*m.Stride:]
			for x := 0; x < w; x++ {
				r, g, b := src[4*x], src[4*x+1], src[4*x+2]
				if f.Format.Pix == ptypes.PixBGRA {
					r, b = b, r
				}
				dst[4*x], dst[4*x+1], dst[4*x+2], dst[4*x+3] = r, g, b, 255
			}
		}
		img = m
	default:
		m := image.NewGray(image.Rect(0, 0, w, h))
		step := 1
		if f.Format.Pix == ptypes.PixYUY2 {
			step = 2
		}
		for y := 0; y < h; y++ {
			src := f.Planes[0][y*f.Strides[0]:]
			for x := 0; x < w && x*step < len(src); x++ {
				m.Pix[y*m.Stride+x] = src[x*step]
			}
		}
		img = m
	}
	fh, err := os.Create(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	return png.Encode(fh, img)
}
