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

func TestAutofillIncrementalInvalidation(t *testing.T) {
	src := `<!DOCTYPE html><style>
		#inp { color: rgb(2,2,2); }
		#inp:autofill { color: rgb(40,50,60); }
		#inp:-webkit-autofill { padding-right: 11px; }
		#wrap:has(#inp:autofill) { margin-bottom: 13px; }
	</style><body><div id=wrap><input id=inp value="a"></div></body>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := newFullyTracked(doc)
	styleAll(doc, r)

	inp := doc.GetElementByID("inp")
	u0 := doc.UnrecordedVersion()

	inp.SetState(dom.StateAutofill, true)
	if doc.UnrecordedVersion() != u0 {
		t.Fatal("SetState(StateAutofill) bumped UnrecordedVersion")
	}
	styleAll(doc, r)
	compareAll(t, "autofill on", doc, r)
	if got := r.Style(inp).Color; got.R != 40 || got.G != 50 || got.B != 60 {
		t.Fatalf(":autofill color = %v, want rgb(40,50,60)", got)
	}

	// Clearing via SetValue clears :autofill and incrementally restyles.
	_ = inp.SetValue("user-edit")
	styleAll(doc, r)
	compareAll(t, "autofill cleared by SetValue", doc, r)
	if got := r.Style(inp).Color; got.R != 2 || got.G != 2 || got.B != 2 {
		t.Fatalf("after SetValue color = %v, want rgb(2,2,2)", got)
	}
}
