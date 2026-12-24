package text

import (
	"math"
	"sync/atomic"
	"testing"
	"time"
)

// TestWebFacePreload: a face given its data before its first use (the URL
// was already fetched for another face) is loaded synchronously by that
// use: no invisible fallback, the need callback still runs once.
func TestWebFacePreload(t *testing.T) {
	db := testRoot().NewDocumentDB()
	var needs atomic.Int32
	wf, err := db.AddPendingWebFont("WF Box", WebFontDescriptor{Block: true}, func() { needs.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	if err := wf.Preload([]byte("not a font")); err == nil {
		t.Error("bad preload data accepted")
	}
	if err := wf.Preload(webTestFont(t, "wfbox.ttf")); err != nil {
		t.Fatal(err)
	}
	if wf.Status() != WebFaceUnloaded || needs.Load() != 0 {
		t.Fatalf("preload alone changed the state: %v, %d needs", wf.Status(), needs.Load())
	}
	face := db.Match([]string{"WF Box", "Go"}, 400, StyleNormal, 100)
	gs := Shape(face, 20, "B", ShapeOptions{})
	if len(gs) != 1 || IsInvisible(gs[0].Face) || baseFace(gs[0].Face).Family() != "WF Box" || math.Abs(gs[0].Advance-12) > 0.01 {
		t.Fatalf("first use of a preloaded face: %+v", gs)
	}
	if wf.Status() != WebFaceLoaded || wf.Hidden() || needs.Load() != 1 {
		t.Fatalf("after first use: %v hidden=%v needs=%d", wf.Status(), wf.Hidden(), needs.Load())
	}
	// the owner's own load then finds it loaded
	if err := wf.SetData(webTestFont(t, "wfbox.ttf")); err != nil || wf.Status() != WebFaceLoaded {
		t.Fatalf("SetData after preload: %v %v", err, wf.Status())
	}
	// a removed face drops its preloaded data
	wf2, _ := db.AddPendingWebFont("WF Two", WebFontDescriptor{Block: true}, func() {})
	wf2.Preload(webTestFont(t, "wfbox.ttf"))
	wf2.Remove()
	if wf2.e.web.pre != nil || wf2.e.web.preData != nil {
		t.Error("removed face keeps its preloaded data")
	}
}

// TestSegmentedSwapPeriodUsesOlderFace: while the most recently defined
// face of a family loads in its swap period, an older loaded face of the
// same family renders the text (not the next family); in its block
// period the text is invisible.
func TestSegmentedSwapPeriodUsesOlderFace(t *testing.T) {
	for _, block := range []bool{false, true} {
		db := testRoot().NewDocumentDB()
		if _, err := db.AddWebFont("Seg", webTestFont(t, "wfwide.ttf"), WebFontDescriptor{}); err != nil {
			t.Fatal(err)
		}
		newer, _ := db.AddPendingWebFont("Seg", WebFontDescriptor{Block: block}, func() {})
		gs := Shape(db.Match([]string{"Seg", "Go"}, 400, StyleNormal, 100), 10, "AA", ShapeOptions{})
		if newer.Status() != WebFaceLoading {
			t.Fatalf("block=%v: newer face not requested: %v", block, newer.Status())
		}
		if block {
			if len(gs) != 2 || !IsInvisible(gs[0].Face) {
				t.Errorf("block period: text should be invisible: %+v", gs)
			}
			continue
		}
		if w := gs.Width(); math.Abs(w-18) > 0.01 || IsInvisible(gs[0].Face) {
			t.Errorf("swap period: width %v (invisible %v), want the older face's 18", w, IsInvisible(gs[0].Face))
		}
	}
}

// TestWebFontBlockUntil: a face whose load starts after BlockUntil has no
// block period (font-display: auto past Chromium's LCP-aligned limit);
// before it, it blocks like any face with a block period.
func TestWebFontBlockUntil(t *testing.T) {
	for _, past := range []bool{false, true} {
		db := testRoot().NewDocumentDB()
		until := time.Now().Add(time.Hour)
		if past {
			until = time.Now().Add(-time.Millisecond)
		}
		wf, _ := db.AddPendingWebFont("WF Box", WebFontDescriptor{Block: true, BlockUntil: until}, func() {})
		gs := Shape(db.Match([]string{"WF Box", "Go"}, 400, StyleNormal, 100), 20, "x", ShapeOptions{})
		if wf.Status() != WebFaceLoading || IsInvisible(gs[0].Face) != !past || wf.Hidden() != !past {
			t.Errorf("BlockUntil passed=%v: status %v, invisible %v, hidden %v", past, wf.Status(), IsInvisible(gs[0].Face), wf.Hidden())
		}
	}
}
