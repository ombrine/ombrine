package engine

import (
	"testing"
	"time"
)

// While a CSS transition moves fixed content (an off-canvas menu sliding
// in), the costly viewport layer capture for the compositor happens at
// most every vlAnimGap, not every vlChurnGap (on a slow device each
// frame outlasted that gap and was painted twice); once the transition
// ends, a usable commit comes back.
func TestViewportLayerTransitionNoCapture(t *testing.T) {
	old := vlCaptureCheap
	vlCaptureCheap = -1 // (every capture counts as costly)
	t.Cleanup(func() { vlCaptureCheap = old })
	fl := &frameLog{}
	const closed = "position:fixed;top:0;bottom:0;left:0;width:150px;background:rgb(240,240,240);transition:transform 1s linear;transform:translateX(-100%)"
	tp := newCompPage(t, stripesPage("", `<div id=dr style="`+closed+`"></div>`), fl)
	counts := func() (held, usable, frames int) {
		tp.do(func(d *Doc) {
			cp := &d.ds.p.comp
			cp.mu.Lock()
			held, usable = cp.stats.commits["viewport layer animating"], cp.stats.commits[""]
			cp.mu.Unlock()
			frames = d.ds.p.tiles.stats.frames
		})
		return
	}
	time.Sleep(vlChurnGap + 50*time.Millisecond)
	tp.do(func(d *Doc) {
		d.Document().GetElementByID("dr").SetAttribute("style", closed+";transform:none")
	})
	time.Sleep(150 * time.Millisecond)
	held0, usable0, f0 := counts()
	time.Sleep(2 * vlChurnGap)
	held, usable, f := counts()
	if f-f0 < 3 {
		t.Fatalf("the transition rendered %d frames", f-f0)
	}
	if usable != usable0 || held < held0+3 {
		t.Errorf("during the transition: %d usable commits (want 0), %d held (want 3 or more) in %d frames", usable-usable0, held-held0, f-f0)
	}
	waitCommit(t, tp) // (after the transition ends)
}
