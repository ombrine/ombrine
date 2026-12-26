package layout

import (
	"testing"

	"browser/css"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// TestRestylePaintKeepsLayerSplit verifies that a paint-only RestylePaint
// patch changing no split-affecting properties keeps t.split valid without
// re-running computeSplit, while split-affecting changes still invalidate it.
func TestRestylePaintKeepsLayerSplit(t *testing.T) {
	doc := html.ParseString(skeletonPage(), html.ParseOptions{})
	r := style.NewResolver(doc)
	vp := Viewport{W: 400, H: 300, DPR: 1}
	r.SetMedia(css.MediaEnv{Width: vp.W, Height: vp.H, DPR: 1})
	doc.AddObserver(r.NoteMutation)
	tr := Layout(doc, r, resource.Null{}, vp)
	if tr.err != nil {
		t.Fatal(tr.err)
	}
	view := geom.RectXYWH(0, 0, 400, 300)
	if _, ok := tr.PaintLayers(view, 0, 300); !ok {
		t.Fatalf("initial PaintLayers failed: %s", tr.SplitFailure())
	}
	planBefore := tr.split.plan
	if planBefore == nil {
		t.Fatal("expected memoized layer plan")
	}

	// Safe paint-only change on a scrolling skeleton item: background-position
	ske := doc.GetElementByID("c0").FirstChild
	ske.SetAttribute("style", "background-position:120px 0")
	r.Settle()
	if !tr.RestylePaint(r.PaintChanges()) {
		t.Fatal("expected RestylePaint to succeed")
	}
	if tr.split.gen != tr.dl.gen {
		t.Errorf("layerSplit was invalidated on background-position patch: split.gen=%d dl.gen=%d", tr.split.gen, tr.dl.gen)
	}
	if tr.split.plan != planBefore {
		t.Errorf("layer plan was dropped on safe paint-only patch")
	}

	// Split-affecting change: adding box-shadow changes inkMargin
	ske.SetAttribute("style", "background-position:120px 0;box-shadow:0 0 20px #000")
	r.Settle()
	if !tr.RestylePaint(r.PaintChanges()) {
		t.Fatal("expected RestylePaint to succeed")
	}
	if tr.split.gen == tr.dl.gen {
		t.Errorf("layerSplit should be invalidated when box-shadow changes")
	}
	// Re-computing split and layers still works
	if _, ok := tr.PaintLayers(view, 0, 300); !ok {
		t.Errorf("PaintLayers after box-shadow failed: %s", tr.SplitFailure())
	}
}
