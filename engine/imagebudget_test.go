package engine

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// setBudget lowers an image/font budget for one test.
func setBudget(t *testing.T, v *atomic.Int64, n int64) {
	t.Helper()
	old := v.Load()
	v.Store(n)
	t.Cleanup(func() { v.Store(old) })
}

func solidPNG(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func animatedGIF(t *testing.T, w, h, frames int) []byte {
	t.Helper()
	a := &gif.GIF{}
	for i := 0; i < frames; i++ {
		f := image.NewPaletted(image.Rect(0, 0, w, h), palette.Plan9)
		for j := range f.Pix {
			f.Pix[j] = uint8(i*7 + 1)
		}
		a.Image = append(a.Image, f)
		a.Delay = append(a.Delay, 10)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, a); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// imgServer serves /p (html) and binary images under /i/.
func imgServer(t *testing.T, html string, files map[string][]byte) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/p" {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(html))
			return
		}
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".gif") {
			w.Header().Set("Content-Type", "image/gif")
		} else {
			w.Header().Set("Content-Type", "image/png")
		}
		w.Write(b)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

var budgetColors = []color.NRGBA{
	{255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}, {255, 255, 0, 255},
	{0, 255, 255, 255}, {255, 0, 255, 255}, {128, 0, 0, 255}, {0, 128, 0, 255},
	{0, 0, 128, 255}, {128, 128, 0, 255}, {0, 128, 128, 255}, {128, 0, 128, 255},
}

const budgetImgSide = 400 // 640000 decoded bytes

// budgetPage serves len(budgetColors) solid 400x400 images, one per
// 600px block (one per viewport).
func budgetPage(t *testing.T) string {
	files := map[string][]byte{}
	var b strings.Builder
	b.WriteString(`<!doctype html><style>body{margin:0}div{height:600px}img{display:block}</style>`)
	for i, c := range budgetColors {
		p := fmt.Sprintf("/i/%d.png", i)
		files[p] = solidPNG(t, budgetImgSide, budgetImgSide, c)
		fmt.Fprintf(&b, `<div><img id=i%d src="%s"></div>`, i, p)
	}
	return imgServer(t, b.String(), files)
}

func rgbaOf(c color.NRGBA) color.RGBA { return color.RGBA{c.R, c.G, c.B, c.A} }

// entryOf returns the image entry of <img id=id>.
func entryOf(d *Doc, id string) *imgEntry {
	n := d.Document().GetElementByID(id)
	if n == nil {
		return nil
	}
	return d.ds.images[d.ds.imgNodes[n]]
}

func scrollDoc(tp *testPage, y float64) {
	tp.do(func(d *Doc) { d.ds.scrollTo(0, y) })
}

// TestImageBudgetEvictsAndRedecodes: 12 images of 640 kB with a 2.6 MB
// page budget. Accounted bytes never exceed the budget, bitmaps of
// off-screen images are discarded, scrolling back decodes them again with
// the right pixels (direct and tiled paint), and canvas drawImage of a
// discarded image works.
func TestImageBudgetEvictsAndRedecodes(t *testing.T) {
	const budget = 4*budgetImgSide*budgetImgSide*4 + 1000
	setBudget(t, &pageImageBudget, budget)
	u := budgetPage(t)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	check := func(when string) {
		t.Helper()
		tp.do(func(d *Doc) {
			pg, _, _ := d.ds.p.imageBudgetStats()
			if pg > budget || pg < 0 {
				t.Errorf("%s: page image bytes %d, budget %d", when, pg, budget)
			}
		})
	}
	check("after load")
	tp.do(func(d *Doc) {
		ok, evicted := 0, 0
		for i := range budgetColors {
			e := entryOf(d, fmt.Sprintf("i%d", i))
			if e == nil || e.state != imgOK || e.rgba == nil {
				t.Fatalf("i%d: not loaded (%+v)", i, e)
			}
			if e.rgba.Rect.Dx() != budgetImgSide || e.rgba.Rect.Dy() != budgetImgSide {
				t.Errorf("i%d: size %v (placeholder must keep the size)", i, e.rgba.Rect)
			}
			if e.evicted {
				evicted++
			} else {
				ok++
			}
		}
		if ok > 4 || evicted == 0 {
			t.Errorf("after load: %d decoded, %d without pixels; want at most 4 decoded", ok, evicted)
		}
		// layout keeps the natural size of images without pixels
		if bb, ok := d.Layout().BorderBox(d.Document().GetElementByID("i11")); !ok || bb.W() != budgetImgSide {
			t.Errorf("i11 box %v", bb)
		}
	})
	// walk down the page: every image is painted with its own color
	for i, c := range budgetColors {
		scrollDoc(tp, float64(600*i))
		if got := tp.pixel(200, 200); got != rgbaOf(c) {
			t.Errorf("scrolled to i%d: pixel %v, want %v", i, got, rgbaOf(c))
		}
		check(fmt.Sprintf("at i%d", i))
	}
	var e0 *imgEntry
	tp.do(func(d *Doc) { e0 = entryOf(d, "i0") })
	tp.do(func(d *Doc) {
		if !e0.evicted {
			t.Errorf("i0 still decoded after walking the page")
		}
	})
	scrollDoc(tp, 0)
	if got := tp.pixel(200, 200); got != rgbaOf(budgetColors[0]) {
		t.Errorf("back at the top: pixel %v, want %v", got, rgbaOf(budgetColors[0]))
	}
	tp.do(func(d *Doc) {
		if e0.evicted {
			t.Errorf("i0 not decoded again")
		}
	})
	check("back at top")

	// tiled paint (OnFrame path): the frame shows the image after scrolling
	scrollDoc(tp, 600*8)
	tp.do(func(d *Doc) { d.ds.p.dirty = true })
	tp.idle()
	tp.do(func(d *Doc) {
		f := d.ds.p.frame
		if f == nil {
			t.Fatal("no frame")
		}
		if got := f.RGBAAt(200, 200); got != rgbaOf(budgetColors[8]) {
			t.Errorf("tiled frame at i8: pixel %v, want %v", got, rgbaOf(budgetColors[8]))
		}
	})
	check("tiled")

	// canvas drawImage of a discarded image decodes it on demand (two
	// paint passes at the same place: only the images around i8 are
	// pinned, which leaves room in the budget)
	tp.pixel(0, 0)
	tp.pixel(0, 0)
	tp.do(func(d *Doc) {
		var id string
		for i := range budgetColors {
			if e := entryOf(d, fmt.Sprintf("i%d", i)); e.evicted {
				id = fmt.Sprintf("i%d", i)
				break
			}
		}
		if id == "" {
			t.Fatal("no discarded image")
		}
		n := d.Document().GetElementByID(id)
		img := d.ds.imageFor(n)
		if img == nil {
			t.Fatalf("imageFor(%s) = nil", id)
		}
		var k int
		fmt.Sscanf(id[1:], "%d", &k)
		want := rgbaOf(budgetColors[k])
		r := img.(*image.RGBA)
		if got := r.RGBAAt(10, 10); got != want {
			t.Errorf("imageFor(%s) pixel %v, want %v", id, got, want)
		}
		pg, _, _ := d.ds.p.imageBudgetStats()
		if pg > budget {
			t.Errorf("after imageFor: %d bytes, budget %d", pg, budget)
		}
		// the caller's pixels survive a later discard
		e := entryOf(d, id)
		e.lastUse = 0
		d.ds.evictImage(e)
		if got := r.RGBAAt(10, 10); got != want {
			t.Errorf("canvas copy changed by discard: %v", got)
		}
	})
}

// TestImageBudgetWorkingSetTooLarge: when the images on screen alone
// exceed the budget, the excess stays undecoded (transparent) instead of
// evicting visible images over and over.
func TestImageBudgetWorkingSetTooLarge(t *testing.T) {
	const budget = 2*budgetImgSide*budgetImgSide*4 + 1000
	setBudget(t, &pageImageBudget, budget)
	files := map[string][]byte{}
	var b strings.Builder
	b.WriteString(`<!doctype html><style>body{margin:0}img{width:40px;height:40px}</style>`)
	for i := 0; i < 6; i++ {
		p := fmt.Sprintf("/i/%d.png", i)
		files[p] = solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[i])
		fmt.Fprintf(&b, `<img id=i%d src="%s">`, i, p)
	}
	u := imgServer(t, b.String(), files)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	decodes := func() (n int) {
		tp.do(func(d *Doc) {
			for i := 0; i < 6; i++ {
				if e := entryOf(d, fmt.Sprintf("i%d", i)); !e.evicted {
					n++
				}
			}
		})
		return
	}
	for i := 0; i < 3; i++ {
		tp.pixel(0, 0)
	}
	var before []bool
	tp.do(func(d *Doc) {
		for i := 0; i < 6; i++ {
			before = append(before, entryOf(d, fmt.Sprintf("i%d", i)).evicted)
		}
	})
	for i := 0; i < 3; i++ {
		tp.pixel(0, 0)
	}
	if n := decodes(); n != 2 {
		t.Errorf("%d images decoded, want 2 (budget)", n)
	}
	tp.do(func(d *Doc) {
		for i := 0; i < 6; i++ {
			if entryOf(d, fmt.Sprintf("i%d", i)).evicted != before[i] {
				t.Errorf("i%d changed state between paints (thrash)", i)
			}
		}
	})
}

// TestImageBudgetPerImageCap: an animation over the per-image cap shows
// its first frame only; a still image over the cap does not load.
func TestImageBudgetPerImageCap(t *testing.T) {
	setBudget(t, &maxImageDecodedBytes, 1<<20)
	files := map[string][]byte{
		"/i/anim.gif":  animatedGIF(t, 200, 200, 10), // 160 kB/frame, 1.76 MB in all
		"/i/small.gif": animatedGIF(t, 50, 50, 3),
		"/i/big.png":   solidPNG(t, 600, 600, budgetColors[0]), // 1.44 MB
	}
	u := imgServer(t, `<!doctype html><img id=a src="/i/anim.gif"><img id=s src="/i/small.gif"><img id=b src="/i/big.png">`, files)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	tp.do(func(d *Doc) {
		a, s, b := entryOf(d, "a"), entryOf(d, "s"), entryOf(d, "b")
		if a.state != imgOK || a.anim != nil || a.rgba == nil {
			t.Errorf("animation over the cap: state %v anim %v (want first frame only)", a.state, a.anim != nil)
		}
		if s.state != imgOK || s.anim == nil {
			t.Errorf("small animation: state %v anim %v", s.state, s.anim != nil)
		}
		if b.state != imgBroken {
			t.Errorf("still image over the cap: state %v, want broken", b.state)
		}
	})
}

// TestImageBudgetProcessWide: the process-wide cap holds across pages and
// is returned when a page closes.
func TestImageBudgetProcessWide(t *testing.T) {
	const one = budgetImgSide * budgetImgSide * 4
	base := procImageBytes.Load()
	setBudget(t, &procImageBudget, base+3*one+1000)
	u := budgetPage(t)
	tp1 := newTestPage(t, false)
	tp1.load(u + "/p")
	tp2 := newTestPage(t, false)
	tp2.load(u + "/p")
	tp1.pixel(0, 0)
	tp2.pixel(0, 0)
	if got := procImageBytes.Load() - base; got > 3*one+1000 {
		t.Errorf("process image bytes +%d, cap +%d", got, 3*one+1000)
	}
	var p1 int64
	tp1.do(func(d *Doc) { p1, _, _ = d.ds.p.imageBudgetStats() })
	tp1.Close()
	deadline := time.Now().Add(testTimeout)
	for procImageBytes.Load()-base > 3*one+1000-p1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if p1 > 0 && procImageBytes.Load()-base > 3*one+1000-p1 {
		t.Errorf("closing a page did not return its %d bytes", p1)
	}
}

// TestFontBudgetPage: decoded web font data is charged to the page budget;
// a font that does not fit fails to load.
func TestFontBudgetPage(t *testing.T) {
	box := fontFile(t, "wfbox.ttf")
	setBudget(t, &pageFontBudget, int64(len(box))+100)
	s := newFontServer(t)
	s.font("/a.ttf", box)
	s.font("/b.ttf", box)
	s.page("/p", wfHead+`@font-face{font-family:A;src:url(/a.ttf)}@font-face{font-family:B;src:url(/b.ttf)}
</style><span id=a style="font-family:A">AAAA</span><span id=b style="font-family:B">AAAA</span>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	wa, wb := tp.width("a"), tp.width("b")
	if near(wa, 24) == near(wb, 24) {
		t.Errorf("widths %v %v: want exactly one web font within the budget", wa, wb)
	}
	tp.do(func(d *Doc) {
		if n := d.ds.p.mem.fontBytes.Load(); n > int64(len(box))+100 {
			t.Errorf("page font bytes %d over budget", n)
		}
	})
}
