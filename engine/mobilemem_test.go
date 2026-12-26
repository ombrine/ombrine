package engine

import (
	"testing"

	"browser/layout"
)

func TestScaleBudgets(t *testing.T) {
	bfSaveState(t) // bfbudget_test.go
	tb, lb, pc, bf := tileBudget, lowBudget, paintCacheMax, bfProcBudget
	pi, pr, pf, prf := pageImageBudget.Load(), procImageBudget.Load(), pageFontBudget.Load(), procFontBudget.Load()
	lpcDoc, lpcProc := layout.PaintCacheBudgets()
	t.Cleanup(func() {
		tileBudget, lowBudget, paintCacheMax, bfProcBudget = tb, lb, pc, bf
		pageImageBudget.Store(pi)
		procImageBudget.Store(pr)
		pageFontBudget.Store(pf)
		procFontBudget.Store(prf)
		layout.SetPaintCacheBudgets(lpcDoc, lpcProc)
	})
	scaleBudgets(1) // desktops: unchanged
	if tileBudget != tb || pageImageBudget.Load() != pi {
		t.Fatal("scale 1 changed the budgets")
	}
	tileBudget, lowBudget = 128<<20, 16<<20
	pageImageBudget.Store(512 << 20)
	scaleBudgets(0.25)
	if tileBudget != 32<<20 || lowBudget != 4<<20 || pageImageBudget.Load() != 128<<20 {
		t.Errorf("1/4: tiles %d MB, low %d MB, images %d MB", tileBudget>>20, lowBudget>>20, pageImageBudget.Load()>>20)
	}
	scaleBudgets(0.01) // floors
	if tileBudget != 16<<20 || lowBudget != 4<<20 || pageImageBudget.Load() != 64<<20 {
		t.Errorf("floors: tiles %d MB, low %d MB, images %d MB", tileBudget>>20, lowBudget>>20, pageImageBudget.Load()>>20)
	}
}

func TestApplyMobileBudgetsIdempotent(t *testing.T) {
	bfSaveState(t)
	tb, lb, pc, bf := tileBudget, lowBudget, paintCacheMax, bfProcBudget
	ht := hiddenTrimAfter
	pi, pr, pf, prf := pageImageBudget.Load(), procImageBudget.Load(), pageFontBudget.Load(), procFontBudget.Load()
	lpcDoc, lpcProc := layout.PaintCacheBudgets()
	t.Cleanup(func() {
		tileBudget, lowBudget, paintCacheMax, bfProcBudget = tb, lb, pc, bf
		hiddenTrimAfter = ht
		pageImageBudget.Store(pi)
		procImageBudget.Store(pr)
		pageFontBudget.Store(pf)
		procFontBudget.Store(prf)
		layout.SetPaintCacheBudgets(lpcDoc, lpcProc)
	})
	ApplyMobileBudgets(0.25)
	firstTile, firstImg := tileBudget, pageImageBudget.Load()
	firstLPCDoc, firstLPCProc := layout.PaintCacheBudgets()
	ApplyMobileBudgets(0.25) // calling twice must NOT double-shrink
	gotLPCDoc, gotLPCProc := layout.PaintCacheBudgets()
	if tileBudget != firstTile || pageImageBudget.Load() != firstImg || gotLPCDoc != firstLPCDoc || gotLPCProc != firstLPCProc {
		t.Errorf("double-shrunk: tiles %d->%d, img %d->%d, lpc %d/%d->%d/%d", firstTile, tileBudget, firstImg, pageImageBudget.Load(), firstLPCDoc, firstLPCProc, gotLPCDoc, gotLPCProc)
	}
	ApplyMobileBudgets(1.0) // restoring desktop scale restores baseline
	gotLPCDoc, gotLPCProc = layout.PaintCacheBudgets()
	if tileBudget != budgetBase.tileBudget || pageImageBudget.Load() != budgetBase.pageImageBudget || gotLPCDoc != budgetBase.layoutPaintDoc || gotLPCProc != budgetBase.layoutPaintProc {
		t.Errorf("restore baseline failed: tiles %d vs %d, lpc %d/%d vs %d/%d", tileBudget, budgetBase.tileBudget, gotLPCDoc, gotLPCProc, budgetBase.layoutPaintDoc, budgetBase.layoutPaintProc)
	}
}

// TrimMemory on a hidden page frees its bitmaps (painted again when
// shown) and its frame buffers.
func TestTrimMemoryHidden(t *testing.T) {
	c := budgetColors[1]
	u := imgServer(t, `<!doctype html><style>body{margin:0}img{display:block}</style><img id=a src="/i/a.png">`,
		map[string][]byte{"/i/a.png": solidPNG(t, budgetImgSide, budgetImgSide, c)})
	tp := newTestPage(t, false)
	tp.load(u + "/p")
	tp.waitPixel("image", 10, 10, rgbaOf(c))
	tp.TrimMemory(true) // visible: bands away from the viewport only
	tp.do(func(d *Doc) {
		if e := entryOf(d, "a"); e.evicted {
			t.Error("visible page lost its decoded image")
		}
	})
	tp.SetVisible(false)
	tp.TrimMemory(true)
	tp.do(func(d *Doc) {
		if e := entryOf(d, "a"); !e.evicted {
			t.Error("hidden page kept its decoded image")
		}
		if tp.frame != nil || tp.vpc.frame != nil || len(tp.tiles.bands) != 0 {
			t.Error("hidden page kept frame buffers or bands")
		}
	})
	tp.SetVisible(true)
	tp.waitPixel("image shown again", 10, 10, rgbaOf(c))
}
