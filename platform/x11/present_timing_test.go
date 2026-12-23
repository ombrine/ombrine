package x11

import (
	"image"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestX11PresentTiming measures full-window Present cost against a real
// server. It only runs when BROWSER_X11_TIMING is set (in addition to
// BROWSER_X11_TEST_DISPLAY), e.g.
//
//	Xvfb :91 -screen 0 2560x1600x24 -nolisten tcp &
//	BROWSER_X11_TIMING=1 BROWSER_X11_TEST_DISPLAY=:91 go test -run PresentTiming -v ./platform/x11/
//
// For each size it reports the median and p90 of: encode (pixel format
// conversion, measured separately), present (the Present call: encode +
// transfer), sync (the round trip after Present, i.e. the server
// finishing the copy) and total (present+sync). BROWSER_X11_TIMING_SIZES
// overrides the sizes ("1280x800,2560x1600"), BROWSER_X11_TIMING_FRAMES
// the frame count.
func TestX11PresentTiming(t *testing.T) {
	if os.Getenv("BROWSER_X11_TIMING") == "" {
		t.Skip("BROWSER_X11_TIMING not set")
	}
	disp := testDisplay(t)
	frames := 60
	if n, err := strconv.Atoi(os.Getenv("BROWSER_X11_TIMING_FRAMES")); err == nil && n > 0 {
		frames = n
	}
	sizes := []image.Point{{1280, 800}, {2560, 1600}}
	if s := os.Getenv("BROWSER_X11_TIMING_SIZES"); s != "" {
		sizes = nil
		for _, f := range strings.Split(s, ",") {
			var w, h int
			if a, b, ok := strings.Cut(f, "x"); ok {
				w, _ = strconv.Atoi(a)
				h, _ = strconv.Atoi(b)
			}
			if w > 0 && h > 0 {
				sizes = append(sizes, image.Pt(w, h))
			}
		}
	}
	for _, sz := range sizes {
		win, err := OpenDisplay(disp, "present timing", sz.X, sz.Y)
		if err != nil {
			t.Fatal(err)
		}
		waitExpose(t, win)
		img := pattern(sz.X, sz.Y)
		var enc, pres, syn, tot []time.Duration
		var buf []byte
		for i := 0; i < frames+5; i++ {
			// Change the content every frame (a scroll by 8 rows).
			copy(img.Pix, img.Pix[8*img.Stride:])
			t0 := time.Now()
			buf = win.pf.encode(buf, img, img.Rect)
			t1 := time.Now()
			if err := win.Present(img, img.Rect); err != nil {
				t.Fatal(err)
			}
			t2 := time.Now()
			if err := win.c.sync(); err != nil {
				t.Fatal(err)
			}
			t3 := time.Now()
			if i >= 5 { // warm-up
				enc = append(enc, t1.Sub(t0))
				pres = append(pres, t2.Sub(t1))
				syn = append(syn, t3.Sub(t2))
				tot = append(tot, t3.Sub(t1))
			}
		}
		t.Logf("%dx%d %s: encode %s  present %s  sync %s  total %s",
			sz.X, sz.Y, win.presentMode(), stats(enc), stats(pres), stats(syn), stats(tot))
		win.Close()
	}
}

func stats(d []time.Duration) string {
	if len(d) == 0 {
		return "-"
	}
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	ms := func(x time.Duration) string { return strconv.FormatFloat(float64(x)/1e6, 'f', 2, 64) }
	return ms(s[len(s)/2]) + "/" + ms(s[len(s)*9/10]) + "ms"
}
