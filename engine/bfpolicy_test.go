package engine

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"browser/layout"
)

// TestTrimMemoryFlushesBFCache: when the system is short of memory the
// back/forward cache goes (it was only stripped of its decoded images,
// and kept the documents: the largest thing a tab holds without showing
// it). Going back then loads the page again.
func TestTrimMemoryFlushesBFCache(t *testing.T) {
	s := newBFServer(t, bfPages(""))
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.load(s.URL + "/b")
	if n := bfLen(tp); n != 1 {
		t.Fatalf("entries after leaving /a = %d, want 1", n)
	}
	tp.TrimMemory(false)
	tp.waitFor("the cache to empty", func(d *Doc) bool { return d.BFCacheLen() == 0 })
	if n := bfProcBytes.Load(); n < 0 {
		t.Errorf("cache bytes of the process = %d", n)
	}
	tp.goBackTo("/a")
	if got := s.hit("/a"); got != 2 {
		t.Errorf("/a fetched %d times, want 2 (loaded again)", got)
	}
	if got := notRestored(tp); got != `"cache-limit"` {
		t.Errorf("notRestoredReasons = %s, want cache-limit", got)
	}
	// a page event sequence as for any document that was not restored
	if got := evalJS(tp, `sessionStorage.getItem('log')`); !strings.Contains(got, "hide:true") || !strings.HasSuffix(strings.TrimSpace(strings.Trim(got, `"`)), "show:false") {
		t.Errorf("transitions = %s, want pagehide persisted, then a fresh pageshow", got)
	}
}

// TestMobileBFCacheBounds: phones keep fewer documents and for less time.
func TestMobileBFCacheBounds(t *testing.T) {
	bfSaveState(t) // bfbudget_test.go
	tb, lb, pc, bf, sq := tileBudget, lowBudget, paintCacheMax, bfProcBudget, scratchQuiet
	pi, pr, pf, prf := pageImageBudget.Load(), procImageBudget.Load(), pageFontBudget.Load(), procFontBudget.Load()
	me, mt := bfMaxEntries, bfTimeout
	lpcDoc, lpcProc := layout.PaintCacheBudgets()
	t.Cleanup(func() {
		tileBudget, lowBudget, paintCacheMax, bfProcBudget, scratchQuiet = tb, lb, pc, bf, sq
		pageImageBudget.Store(pi)
		procImageBudget.Store(pr)
		pageFontBudget.Store(pf)
		procFontBudget.Store(prf)
		bfMaxEntries, bfTimeout = me, mt
		layout.SetPaintCacheBudgets(lpcDoc, lpcProc)
	})
	bfMaxEntries, bfTimeout = 6, 10*time.Minute
	scaleBudgets(1) // desktops: unchanged
	if bfMaxEntries != 6 || bfTimeout != 10*time.Minute {
		t.Fatalf("scale 1: %d entries, %v", bfMaxEntries, bfTimeout)
	}
	if !bfPressureLowers || bfProcBudget != bf {
		t.Fatalf("scale 1: budget %d (was %d), halved under pressure %v", bfProcBudget, bf, bfPressureLowers)
	}
	base := bfMobileBase // the rule phones were tuned with, not the desktop budget
	scaleBudgets(1.0 / 6)
	if bfMaxEntries != 3 || bfTimeout != 3*time.Minute {
		t.Errorf("phone: %d entries for %v, want 3 for 3m0s", bfMaxEntries, bfTimeout)
	}
	if want := max(int64(float64(base)*(1.0/6)), min(base, 96<<20)); bfProcBudget != want || bfPressureLowers {
		t.Errorf("phone: budget %d, want %d (a sixth of %d, at least 96 MiB); halved under pressure %v, want false",
			bfProcBudget, want, base, bfPressureLowers)
	}
	bfNotePressure()
	if l := bfLimitsFor(BFCacheAuto, bfProcBudget, bfMaxEntries, bfPressured()); l.bytes != bfProcBudget || l.entries != 3 {
		t.Errorf("phone under memory pressure: limits %+v, want %d bytes and 3 entries", l, bfProcBudget)
	}
	s := newBFServer(t, bfPages(""))
	tp := newWebPage(t)
	for _, p := range []string{"/a", "/b", "/c", "/d", "/a", "/b"} {
		tp.load(s.URL + p)
	}
	if n := bfLen(tp); n != 3 {
		t.Errorf("entries = %d, want 3", n)
	}
}

// TestBFCacheChargeCoversStyleAndLayout: the bytes charged for a cached
// document are near what it really keeps alive. With 400 bytes per node
// for the DOM and nothing for the styles, boxes and display lists made
// for it, a document heavy in markup was charged a fifth of its cost
// and the byte budget kept several times its size.
func TestBFCacheChargeCoversStyleAndLayout(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("heap sizes differ under the race detector")
	}
	old := bfProcBudget
	bfProcBudget = 1 << 40 // (the cache must keep the document whatever it is charged)
	t.Cleanup(func() { bfProcBudget = old })
	var b strings.Builder
	b.WriteString(`<!doctype html><title>cards</title><style>
body { font: 14px/1.4 sans-serif; margin: 0 } .card { border: 1px solid #ccc; margin: 4px; padding: 6px 8px; border-radius: 4px }
.c0 { background: #fee } .c1 { background: #efe; color: #030 } .c2 { background: #eef } .c3 { float: left; width: 45% } .c4 h3 { color: #900 }
.card h3 { margin: 0 0 4px; font-size: 16px } .card p.t { margin: 0; color: #333 } .card a { text-decoration: none; color: #06c }
.card ul { margin: 2px 0; padding-left: 18px; list-style: square } .card li:nth-child(2n) { font-style: italic } .card span { font-weight: bold }
</style>`)
	const cards = 3000
	for i := 0; i < cards; i++ {
		fmt.Fprintf(&b, `<div class="card c%d"><h3>Card number %d</h3><p class="t">Some text about item %d with a <a href="#i%d">link</a> and <span>more words</span> after it.</p><ul><li>first</li><li>second</li><li>third</li></ul></div>`, i%5, i, i, i)
	}
	s := newBFServer(t, map[string]string{"/a": b.String(), "/b": bfPageB})
	tp := newWebPage(t)
	base := liveHeap()
	tp.load(s.URL + "/a")
	tp.load(s.URL + "/b")
	var charged int64
	var w docWatch
	tp.do(func(d *Doc) {
		for _, be := range d.ds.p.bf.entries {
			charged += be.bytes
			w.add(be.ds)
		}
	})
	if w.created.Load() != 1 {
		t.Fatalf("%d cached documents, want 1", w.created.Load())
	}
	with := liveHeap()
	tp.do(func(d *Doc) { d.ds.p.bfFlush("cache-limit") })
	if alive := w.wait(0); alive != 0 {
		t.Fatalf("the evicted document is still alive; %s", w.why())
	}
	without := liveHeap()
	real := int64(with) - int64(without)
	t.Logf("cached document: charged %d KB, keeps %d KB alive (heap %d KB before it, %d KB with it, %d KB after eviction)",
		charged>>10, real>>10, base>>10, with>>10, without>>10)
	if real < 4<<20 {
		t.Fatalf("the cached document keeps only %d KB alive: the test page is too small to measure", real>>10)
	}
	if charged < real/2 || charged > 4*real {
		t.Errorf("charged %d KB for a document that keeps %d KB alive, want between a half and four times that", charged>>10, real>>10)
	}
}
