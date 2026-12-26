package layout

import (
	"testing"

	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// TestForeignObjectClipAndTextQueries verifies OwnClip, ClipChain, CaretRect,
// RangeRects and TextPositionAt for content inside SVG <foreignObject>.
func TestForeignObjectClipAndTextQueries(t *testing.T) {
	withSVGHooks(t)
	// viewBox 0 0 100 100 mapped into 200x200 => scale 2x
	src := `<!doctype html><style>body{margin:0;font:16px/20px "DejaVu Sans",sans-serif}</style>
<svg width="200" height="200" viewBox="0 0 100 100" style="display:block">
  <foreignObject x="10" y="10" width="80" height="80">
    <div id="clip" style="width:60px;height:40px;overflow:hidden;border:2px solid black">
      <div id="inner">hello world</div>
    </div>
  </foreignObject>
</svg>`
	doc := html.ParseString(src, html.ParseOptions{})
	tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 400, H: 400, DPR: 1})
	if tr.err != nil {
		t.Fatal(tr.err)
	}
	clipEl := doc.GetElementByID("clip")
	innerEl := doc.GetElementByID("inner")
	txt := innerEl.FirstChild

	// OwnClip: padding box of #clip is (2, 2, 60, 40) inside foreignObject at (10,10), scaled 2x => (24, 24, 120, 80)
	oc, ok := tr.OwnClip(clipEl)
	wantClip := geom.RectXYWH(24, 24, 120, 80)
	if !ok || oc.Node != clipEl || !rectNear(oc.Rect, wantClip) {
		t.Errorf("OwnClip(#clip) = %+v %v, want node=#clip rect=%v", oc, ok, wantClip)
	}

	// ClipChain for #inner must include #clip
	chain, ok := tr.ClipChain(innerEl, nil)
	if !ok || len(chain) == 0 || chain[0].Node != clipEl || !rectNear(chain[0].Rect, wantClip) {
		t.Errorf("ClipChain(#inner) = %+v %v, want first=#clip rect=%v", chain, ok, wantClip)
	}

	// CaretRect inside foreignObject text node
	cr := tr.CaretRect(txt, 2)
	if cr.Empty() || cr.Min.X < 24 || cr.Min.Y < 24 || cr.Max.X > 144 || cr.Max.Y > 104 {
		t.Errorf("CaretRect(txt, 2) = %v, want non-empty rect inside %v", cr, wantClip)
	}

	// RangeRects inside foreignObject text node
	rr := tr.RangeRects(txt, 0, txt, 5)
	if len(rr) == 0 || rr[0].Empty() || rr[0].Min.X < 24 || rr[0].Min.Y < 24 || rr[0].W() < 10 {
		t.Errorf("RangeRects(txt, 0..5) = %v, want non-empty scaled rect inside %v", rr, wantClip)
	}

	// TextPositionAt inside foreignObject
	cx, cy := 40.0, 40.0
	if len(rr) > 0 && !rr[0].Empty() {
		cx = (rr[0].Min.X + rr[0].Max.X) / 2
		cy = (rr[0].Min.Y + rr[0].Max.Y) / 2
	}
	gotNode, gotOff, ok := tr.TextPositionAt(cx, cy)
	if !ok || gotNode != txt || gotOff < 0 || gotOff > 5 {
		t.Errorf("TextPositionAt(%.1f, %.1f) = (%v, %d, %v), want (txt, 0..5, true)", cx, cy, gotNode, gotOff, ok)
	}
}
