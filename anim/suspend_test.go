package anim

import (
	"testing"

	"browser/css"
)

// TestSuspendedForPrint: while suspended (print media) a media-dependent
// change starts no transition, running animations keep their values, and
// returning to screen media starts nothing either.
func TestSuspendedForPrint(t *testing.T) {
	f := setup(t, `<style>@keyframes slide { from { margin-top: 0 } to { margin-top: 100px } }
	#a { transition: margin-left 1s linear }
	@media screen { #a { margin-left: 300px } }
	#b { animation: slide 1s linear }</style><div id=a></div><div id=b></div>`)
	f.at(0)
	f.at(250)
	if ml := f.style("a").MarginLeft.Value; ml != 300 {
		t.Fatalf("screen margin-left = %v, want 300", ml)
	}
	if mt := f.style("b").MarginTop.Value; !near(mt, 25) {
		t.Fatalf("animated margin-top = %v, want 25", mt)
	}
	f.tl.SetSuspended(true)
	f.r.SetMedia(css.MediaEnv{Width: 800, Height: 1000, DPR: 1, Print: true})
	f.flush()
	if ml := f.style("a").MarginLeft.Value; ml != 0 {
		t.Errorf("print margin-left = %v, want 0 (no transition from the screen value)", ml)
	}
	if mt := f.style("b").MarginTop.Value; !near(mt, 25) {
		t.Errorf("print margin-top = %v, want the animation's current 25", mt)
	}
	f.tl.SetSuspended(false)
	f.r.SetMedia(css.MediaEnv{Width: 800, Height: 600, DPR: 1})
	f.at(300)
	if ml := f.style("a").MarginLeft.Value; ml != 300 {
		t.Errorf("back on screen margin-left = %v, want 300 (no transition)", ml)
	}
	for _, e := range f.events {
		if e.Type == "transitionrun" || e.Type == "transitionstart" {
			t.Errorf("unexpected %s", e.Type)
		}
	}
	if mt := f.style("b").MarginTop.Value; !near(mt, 30) {
		t.Errorf("margin-top at 300ms = %v, want 30 (the animation went on)", mt)
	}
}
