package engine

import (
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	"browser/gfx"
	"browser/internal/geom"
)

// setDecodeLimits changes the decode admission limits for one test.
func setDecodeLimits(t *testing.T, slots int, bytes int64) {
	t.Helper()
	decodes.mu.Lock()
	oldS, oldB := decodeSlots, decodeBytes
	decodeSlots, decodeBytes = slots, bytes
	decodes.mu.Unlock()
	t.Cleanup(func() {
		decodes.mu.Lock()
		decodeSlots, decodeBytes = oldS, oldB
		decodes.mu.Unlock()
	})
}

// TestDecodeAdmission: process-wide slots and working bytes, the per-page
// share, waiting, stopping a wait.
func TestDecodeAdmission(t *testing.T) {
	setDecodeLimits(t, 4, 100)
	if s, b := decodeStats(); s != 0 || b != 0 {
		t.Skipf("decodes of other tests still running (%d, %d)", s, b)
	}
	var p1, p2 pageMem
	var held []*decodeTicket
	take := func(pm *pageMem, w int64) bool {
		tk, ok := tryAcquireDecode(pm, w)
		if ok {
			held = append(held, tk)
		}
		return ok
	}
	for i := 0; i < 3; i++ {
		if !take(&p1, 10) {
			t.Fatalf("slot %d refused", i)
		}
	}
	if take(&p1, 10) {
		t.Error("one page got every slot")
	}
	if !take(&p2, 10) {
		t.Error("another page got no slot")
	}
	if take(&p2, 10) {
		t.Error("more decodes than slots")
	}
	// a waiting decode starts when a slot is released
	got := make(chan *decodeTicket)
	go func() {
		tk, _ := acquireDecode(&p1, 10, nil)
		got <- tk
	}()
	select {
	case <-got:
		t.Fatal("waiting decode started without a free slot")
	case <-time.After(50 * time.Millisecond):
	}
	held[0].release()
	held[0].release() // idempotent
	var w *decodeTicket
	select {
	case w = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("waiting decode did not start after a release")
	}
	held = append(held[1:], w)
	// a wait ends when stop says so, and holds nothing
	stopAt := time.Now().Add(150 * time.Millisecond)
	if tk, ok := acquireDecode(&p2, 10, func() bool { return time.Now().After(stopAt) }); ok {
		t.Error("stopped wait got a slot")
		tk.release()
	}
	for _, tk := range held {
		tk.release()
	}
	if s, b := decodeStats(); s != 0 || b != 0 || p1.decSlots != 0 || p2.decSlots != 0 {
		t.Fatalf("after releases: %d slots, %d bytes held", s, b)
	}
	// working bytes: half per page, all in the process; a heavy decode
	// is admitted at half
	held = nil
	if !take(&p1, 40) || take(&p1, 20) {
		t.Error("page byte share not enforced")
	}
	if !take(&p2, 40) || take(&p2, 30) {
		t.Error("process bytes not enforced")
	}
	for _, tk := range held {
		tk.release()
	}
	held = nil
	if !take(&p1, 1000) {
		t.Error("a decode heavier than the limit never runs")
	} else if held[0].weight != 50 {
		t.Errorf("heavy decode admitted at %d, want 50", held[0].weight)
	}
	for _, tk := range held {
		tk.release()
	}
}

// brokenPNG is a PNG whose header is fine and whose pixel data is cut.
func brokenPNG(t *testing.T) []byte {
	b := solidPNG(t, budgetImgSide, budgetImgSide, budgetColors[0])
	return b[:len(b)/2]
}

// TestBrokenImageNotRedecodedPerPaint: an image deferred on arrival
// whose data does not decode is decoded once, not again on every paint
// (it used to be retried on the event loop at every paint pass).
func TestBrokenImageNotRedecodedPerPaint(t *testing.T) {
	const size = budgetImgSide * budgetImgSide * 4
	setBudget(t, &pageImageBudget, size+1000) // too small for the arrival decode (2x)
	u := imgServer(t, `<!doctype html><style>body{margin:0}img{display:block}</style><img id=b src="/i/b.png">`,
		map[string][]byte{"/i/b.png": brokenPNG(t)})
	tp := newTestPage(t, false)
	before := rasterDecodes.Load()
	tp.load(u + "/p")
	var e *imgEntry
	tp.do(func(d *Doc) { e = entryOf(d, "b") })
	if e == nil || e.state != imgOK || !e.evicted {
		t.Fatalf("not deferred on arrival: state %v evicted %v", e.state, e.evicted)
	}
	for i := 0; i < 4; i++ {
		tp.pixel(10, 10)
		scrollDoc(tp, float64(i%2))
		tp.idle()
	}
	if n := rasterDecodes.Load() - before; n != 1 {
		t.Errorf("%d decodes over the load and 4 paints, want 1", n)
	}
	tp.do(func(d *Doc) {
		if !e.decodeBroken || e.decoding {
			t.Errorf("entry broken=%v decoding=%v", e.decodeBroken, e.decoding)
		}
		if pg, _, _ := d.ds.p.imageBudgetStats(); pg != 0 {
			t.Errorf("%d image bytes still charged", pg)
		}
	})
}

// TestSlowDecodeOffLoop: a paint-time decode that is not cheap runs on a
// worker goroutine; the image shows once it is done.
func TestSlowDecodeOffLoop(t *testing.T) {
	old := syncDecodeMax.Load()
	syncDecodeMax.Store(0) // every decode counts as slow
	t.Cleanup(func() { syncDecodeMax.Store(old) })
	const size = budgetImgSide * budgetImgSide * 4
	setBudget(t, &pageImageBudget, size+1000)
	c := budgetColors[2]
	u := imgServer(t, `<!doctype html><style>body{margin:0}img{display:block}</style><img id=a src="/i/a.png">`,
		map[string][]byte{"/i/a.png": solidPNG(t, budgetImgSide, budgetImgSide, c)})
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	tp.waitPixel("image decoded after load", 10, 10, rgbaOf(c))
	var e *imgEntry
	tp.do(func(d *Doc) {
		e = entryOf(d, "a")
		e.lastUse = 0
		d.ds.evictImage(e)
	})
	// the paint starts the decode on a worker and shows the placeholder;
	// a later task installs the pixels
	if got := tp.pixel(10, 10); got == rgbaOf(c) {
		t.Errorf("first paint after discarding shows the image: decoded on the event loop")
	}
	tp.waitPixel("decoded image", 10, 10, rgbaOf(c))
	tp.do(func(d *Doc) {
		if e.evicted || e.decoding || e.decodeBroken {
			t.Errorf("entry evicted=%v decoding=%v broken=%v", e.evicted, e.decoding, e.decodeBroken)
		}
	})
}

// TestImgRegistryIndex: the request-key index of the <img> registry
// follows source changes, removals and re-insertions.
func TestImgRegistryIndex(t *testing.T) {
	files := map[string][]byte{}
	var b strings.Builder
	b.WriteString(`<!doctype html><div id=box>`)
	for i := 0; i < 12; i++ {
		p := fmt.Sprintf("/i/%d.png", i%3)
		files[p] = solidPNG(t, 4, 4, budgetColors[i%3])
		fmt.Fprintf(&b, `<img id=i%d src="%s">`, i, p)
	}
	b.WriteString(`</div>`)
	u := imgServer(t, b.String(), files)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	check := func(when string) {
		tp.do(func(d *Doc) {
			ds := d.ds
			n := 0
			for k, set := range ds.imgByKey {
				for el := range set {
					n++
					if ds.imgNodes[el] != k {
						t.Errorf("%s: index has %p under %q, registry says %q", when, el, k, ds.imgNodes[el])
					}
				}
			}
			if n != len(ds.imgNodes) {
				t.Errorf("%s: index holds %d elements, registry %d", when, n, len(ds.imgNodes))
			}
		})
	}
	check("load")
	tp.do(func(d *Doc) {
		doc := d.Document()
		doc.GetElementByID("i0").SetAttribute("src", "/i/2.png")
		doc.GetElementByID("i1").SetAttribute("src", "/i/missing.png")
		box := doc.GetElementByID("box")
		i4 := doc.GetElementByID("i4")
		box.RemoveChild(i4)
		box.RemoveChild(doc.GetElementByID("i5"))
		box.AppendChild(i4)
	})
	tp.idle()
	check("after changes")
}

// TestPaintCacheRefusesWhatCannotFit: a reduction or resampled entry
// that the page budget cannot hold is reported uncacheable before it is
// computed, and entries used in the current paint pass are never evicted
// for another one.
func TestPaintCacheRefusesWhatCannotFit(t *testing.T) {
	red := budgetColors[0]
	u := imgServer(t, `<!doctype html><style>body{margin:0}img{display:block;width:100px;height:100px}</style><img id=a src="/i/a.png">`,
		map[string][]byte{"/i/a.png": solidPNG(t, 800, 800, red)})
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	tp.pixel(10, 10)
	tp.do(func(d *Doc) {
		ds := d.ds
		e := entryOf(d, "a")
		if e == nil || e.rgba == nil || e.evicted {
			t.Fatal("image not decoded")
		}
		ds.noteMipSource(e)
		mc := docMipCache{ds}
		key := func(level int) gfx.MipKey {
			return gfx.MipKey{Src: e.rgba, Pix: &e.rgba.Pix[0], Rect: e.rgba.Rect, Level: level}
		}
		if _, ok := mc.LoadMip(key(1)); !ok {
			t.Fatal("reduction refused with an ample budget")
		}
		pg, _, _ := ds.p.imageBudgetStats()
		old := pageImageBudget.Load()
		pageImageBudget.Store(pg + 1000)
		defer pageImageBudget.Store(old)
		if _, ok := mc.LoadMip(key(1)); ok {
			t.Error("reduction that cannot be stored reported cacheable")
		}
		// entries of this paint pass stay
		pageImageBudget.Store(old)
		ds.p.mem.tick++
		m1 := key(1)
		mc.StoreMip(m1, gfxMip(t, 400, 400))
		if ds.pcache.mips[m1] == nil {
			t.Fatal("first reduction not stored")
		}
		pg, _, _ = ds.p.imageBudgetStats()
		pageImageBudget.Store(pg + 1000)
		m2 := key(2)
		mc.StoreMip(m2, gfxMip(t, 200, 200))
		if ds.pcache.mips[m1] == nil {
			t.Error("an entry of the current paint pass was evicted for another")
		}
		pageImageBudget.Store(old)
	})
}

// gfxMip returns a reduction of w x h pixels (via a direct canvas draw
// into a cache that keeps it).
func gfxMip(t *testing.T, w, h int) *gfx.Mip {
	t.Helper()
	src := image.NewRGBA(image.Rect(0, 0, 4*w, 4*h))
	for i := range src.Pix {
		src.Pix[i] = 255
	}
	kc := &keepMip{}
	c := gfx.NewCanvas(image.NewRGBA(image.Rect(0, 0, 8, 8)))
	c.SetMipCache(kc)
	c.DrawImageFilter(src, geom.RectXYWH(0, 0, float64(4*w), float64(4*h)), geom.RectXYWH(0, 0, float64(w)/2, float64(h)/2), gfx.FilterBilinear)
	if kc.m == nil {
		t.Fatal("canvas offered no reduction")
	}
	return kc.m
}

type keepMip struct{ m *gfx.Mip }

func (k *keepMip) LoadMip(gfx.MipKey) (*gfx.Mip, bool) { return nil, true }
func (k *keepMip) StoreMip(_ gfx.MipKey, m *gfx.Mip)   { k.m = m }

// TestPrepaintImagesYieldToVisible: images in bands prepainted ahead of
// the viewport (a paint region much taller than the viewport) never keep
// a visible image blank: only images near the viewport are pinned and may
// discard others; the rest are decoded only when they fit.
func TestPrepaintImagesYieldToVisible(t *testing.T) {
	const budget = 4*budgetImgSide*budgetImgSide*4 + 1000
	setBudget(t, &pageImageBudget, budget)
	u := budgetPage(t)
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	for _, i := range []int{0, 6, 11, 3, 0} {
		scrollDoc(tp, float64(600*i))
		tp.do(func(d *Doc) {
			ds := d.ds
			// three bands of margin each way, as the compositor prepaints
			for pass := 0; pass < 2; pass++ {
				ds.prepareImages(geom.RectXYWH(0, ds.scrollY-1200, 800, 600+2400))
			}
			e := entryOf(d, fmt.Sprintf("i%d", i))
			if e.evicted {
				t.Errorf("at i%d: the visible image has no pixels", i)
			}
			if pg, _, _ := ds.p.imageBudgetStats(); pg > budget {
				t.Errorf("at i%d: %d image bytes, budget %d", i, pg, budget)
			}
		})
		if got := tp.pixel(200, 200); got != rgbaOf(budgetColors[i]) {
			t.Errorf("at i%d: pixel %v, want %v", i, got, rgbaOf(budgetColors[i]))
		}
	}
}
