package style

import (
	"testing"

	"browser/dom"
	"browser/html"
)

func TestFullscreenIncrementalInvalidation(t *testing.T) {
	src := `<!DOCTYPE html><style>
		#box { color: rgb(1,1,1); }
		#box:fullscreen { color: rgb(10,20,30); }
		#box:-webkit-full-screen { padding-left: 7px; }
		#wrap:has(#box:fullscreen) { margin-top: 9px; }
	</style><body><div id=wrap><div id=box></div></div></body>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)

	box := doc.GetElementByID("box")
	u0 := doc.UnrecordedVersion()

	box.SetState(dom.StateFullscreen, true)
	if doc.UnrecordedVersion() != u0 {
		t.Fatal("SetState(StateFullscreen) bumped UnrecordedVersion")
	}
	styleAll(doc, r)
	compareAll(t, "fullscreen on", doc, r)
	if got := r.Style(box).Color; got.R != 10 || got.G != 20 || got.B != 30 {
		t.Fatalf(":fullscreen color = %v, want rgb(10,20,30)", got)
	}

	box.SetState(dom.StateFullscreen, false)
	styleAll(doc, r)
	compareAll(t, "fullscreen off", doc, r)
	if got := r.Style(box).Color; got.R != 1 || got.G != 1 || got.B != 1 {
		t.Fatalf("after fullscreen off color = %v, want rgb(1,1,1)", got)
	}
}
