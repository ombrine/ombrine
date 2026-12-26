package layout

import (
	"testing"

	"browser/html"
	"browser/resource"
	"browser/style"
)

// TestHitTestSkipsPointerEventsNoneOverlay confirms the baseline behavior
// noted in layout/TODO.md (autofill security): Tree.HitTest ignores an opaque
// overlay with pointer-events:none and returns the covered input behind it.
func TestHitTestSkipsPointerEventsNoneOverlay(t *testing.T) {
	src := `<!doctype html><style>body{margin:0}
#field{position:absolute;left:10px;top:10px;width:120px;height:30px}
#cover{position:absolute;left:0;top:0;width:200px;height:80px;background:#fff;pointer-events:none}
</style><input id=field><div id=cover></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 300, H: 200, DPR: 1})
	if tr.err != nil {
		t.Fatal(tr.err)
	}
	hit, _ := tr.HitTest(60, 25)
	if hit != doc.GetElementByID("field") {
		t.Fatalf("HitTest = %v, expected #field (skipped pointer-events:none overlay)", hit)
	}
}

// TestVisualHitTest verifies that VisualHitTest detects visually painted
// overlays regardless of pointer-events, while seeing through transparent,
// opacity:0 and clipped overlays.
func TestVisualHitTest(t *testing.T) {
	t.Run("opaque_pointer_events_none", func(t *testing.T) {
		src := `<!doctype html><style>body{margin:0}
#field{position:absolute;left:10px;top:10px;width:120px;height:30px}
#cover{position:absolute;left:0;top:0;width:200px;height:80px;background:#fff;pointer-events:none}
</style><input id=field><div id=cover></div>`
		doc := html.ParseString(src, html.ParseOptions{})
		tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 300, H: 200, DPR: 1})
		if got, _ := tr.VisualHitTest(60, 25); got != doc.GetElementByID("cover") {
			t.Errorf("VisualHitTest = %v, want #cover", got)
		}
	})

	t.Run("transparent_overlay_ignored", func(t *testing.T) {
		src := `<!doctype html><style>body{margin:0}
#field{position:absolute;left:10px;top:10px;width:120px;height:30px}
#portal{position:fixed;inset:0;pointer-events:none}
</style><input id=field><div id=portal></div>`
		doc := html.ParseString(src, html.ParseOptions{})
		tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 300, H: 200, DPR: 1})
		if got, _ := tr.VisualHitTest(60, 25); got != doc.GetElementByID("field") {
			t.Errorf("VisualHitTest = %v, want #field through transparent portal", got)
		}
	})

	t.Run("opacity_zero_overlay_ignored", func(t *testing.T) {
		src := `<!doctype html><style>body{margin:0}
#field{position:absolute;left:10px;top:10px;width:120px;height:30px}
#ghost{position:absolute;left:0;top:0;width:200px;height:80px;background:#000;opacity:0;pointer-events:none}
</style><input id=field><div id=ghost></div>`
		doc := html.ParseString(src, html.ParseOptions{})
		tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 300, H: 200, DPR: 1})
		if got, _ := tr.VisualHitTest(60, 25); got != doc.GetElementByID("field") {
			t.Errorf("VisualHitTest = %v, want #field through opacity:0 overlay", got)
		}
	})

	t.Run("clipped_overlay_ignored", func(t *testing.T) {
		src := `<!doctype html><style>body{margin:0}
#field{position:absolute;left:10px;top:10px;width:120px;height:30px}
#clip{position:absolute;left:0;top:0;width:20px;height:20px;overflow:hidden;pointer-events:none}
#cover{width:200px;height:80px;background:#f00;pointer-events:none}
</style><input id=field><div id=clip><div id=cover></div></div>`
		doc := html.ParseString(src, html.ParseOptions{})
		tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 300, H: 200, DPR: 1})
		if got, _ := tr.VisualHitTest(60, 25); got != doc.GetElementByID("field") {
			t.Errorf("VisualHitTest outside clip = %v, want #field", got)
		}
		if got, _ := tr.VisualHitTest(15, 15); got != doc.GetElementByID("cover") {
			t.Errorf("VisualHitTest inside clip = %v, want #cover", got)
		}
	})

	t.Run("border_only_overlay", func(t *testing.T) {
		src := `<!doctype html><style>body{margin:0}
#field{position:absolute;left:10px;top:10px;width:120px;height:40px}
#frame{position:absolute;left:10px;top:10px;width:100px;height:20px;border:10px solid #00f;background:transparent;pointer-events:none}
</style><input id=field><div id=frame></div>`
		doc := html.ParseString(src, html.ParseOptions{})
		tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 300, H: 200, DPR: 1})
		if got, _ := tr.VisualHitTest(15, 15); got != doc.GetElementByID("frame") {
			t.Errorf("VisualHitTest on border = %v, want #frame", got)
		}
		if got, _ := tr.VisualHitTest(60, 30); got != doc.GetElementByID("field") {
			t.Errorf("VisualHitTest in transparent center = %v, want #field", got)
		}
	})

	t.Run("text_overlay_pointer_events_none", func(t *testing.T) {
		src := `<!doctype html><style>body{margin:0;font:20px/30px "DejaVu Sans",sans-serif}
#field{position:absolute;left:0;top:0;width:160px;height:30px}
#txt{position:absolute;left:0;top:0;color:#000;pointer-events:none}
</style><input id=field><div id=txt>COVERING</div>`
		doc := html.ParseString(src, html.ParseOptions{})
		tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 300, H: 200, DPR: 1})
		if got, _ := tr.VisualHitTest(20, 15); got != doc.GetElementByID("txt") {
			t.Errorf("VisualHitTest on text overlay = %v, want #txt", got)
		}
	})
}
