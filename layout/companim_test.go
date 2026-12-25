package layout

import (
	"fmt"
	"image"
	"math"
	"strings"
	"testing"

	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
)

func TestTransformLayerInfoAndRoundedClip(t *testing.T) {
	// Box inside an overflow:hidden rounded container, strictly inside the
	// rounded corners -> accepted, with RoundedInner populated.
	p := layoutHTML(t, `<style>
body { margin: 0; }
.wrap { width: 120px; height: 80px; border-radius: 2px; overflow: hidden; padding: 16px; box-sizing: border-box; }
#spin { width: 30px; height: 30px; background: #228b49; transform: rotate(45deg); }
</style><div class=wrap><div id=spin></div></div>`, 200, 120)

	n := p.doc.GetElementByID("spin")
	layer, ok := p.tr.TransformLayerInfo(n)
	if !ok {
		t.Fatal("TransformLayerInfo rejected box safely inside 2px rounded clip")
	}
	if layer.BoxW != 30 || layer.BoxH != 30 {
		t.Fatalf("box size = %vx%v, want 30x30", layer.BoxW, layer.BoxH)
	}
	if !layer.HasClip || !layer.HasRoundedClip {
		t.Errorf("expected HasClip=true and HasRoundedClip=true for rounded overflow:hidden ancestor")
	}
	if layer.RoundedInner.Min.X != 2 || layer.RoundedInner.Min.Y != 2 ||
		layer.RoundedInner.Max.X != 118 || layer.RoundedInner.Max.Y != 78 {
		t.Errorf("RoundedInner = %+v, want (2,2)-(118,78)", layer.RoundedInner)
	}
	if p.tr.HasPaintedItemsAfter(map[*dom.Node]bool{n: true}, geom.RectXYWH(10, 10, 50, 50)) {
		t.Errorf("unexpected painted item after #spin (viewport dScrollbars with no scroll should not count)")
	}
}

func TestTransformLayerInfoDeclinesOverlapAndEffects(t *testing.T) {
	p := layoutHTML(t, `<style>
body { margin: 0; }
#spin { position: relative; width: 30px; height: 30px; background: #228b49; }
#over { position: absolute; left: 10px; top: 10px; width: 20px; height: 20px; background: red; }
#filt { width: 30px; height: 30px; background: blue; filter: blur(2px); }
.semi { opacity: 0.5; }
#undersemi { width: 30px; height: 30px; background: purple; }
</style><div id=spin></div><div id=over></div><div id=filt></div><div class=semi><div id=undersemi></div></div>`, 200, 160)

	spin := p.doc.GetElementByID("spin")
	if !p.tr.HasPaintedItemsAfter(map[*dom.Node]bool{spin: true}, geom.RectXYWH(0, 0, 40, 40)) {
		t.Errorf("expected HasPaintedItemsAfter=true when #over paints over #spin")
	}
	filt := p.doc.GetElementByID("filt")
	if _, ok := p.tr.TransformLayerInfo(filt); ok {
		t.Errorf("expected TransformLayerInfo to reject filtered element")
	}
	underSemi := p.doc.GetElementByID("undersemi")
	if _, ok := p.tr.TransformLayerInfo(underSemi); ok {
		t.Errorf("expected TransformLayerInfo to reject element inside opacity<1 ancestor")
	}
}

func TestPaintSubtreeSpriteAndExcluding(t *testing.T) {
	p := layoutHTML(t, `<style>
body { margin: 0; background: #ffffff; }
#bg { width: 80px; height: 80px; background: #eeeeee; padding: 20px; box-sizing: border-box; }
#spin { width: 20px; height: 20px; background: #00aa00; transform: rotate(45deg); }
</style><div id=bg><div id=spin></div></div>`, 100, 100)

	spin := p.doc.GetElementByID("spin")
	layer, ok := p.tr.TransformLayerInfo(spin)
	if !ok {
		t.Fatal("TransformLayerInfo returned !ok")
	}

	// Backdrop painted with #spin excluded must contain no green pixels.
	under := image.NewRGBA(image.Rect(0, 0, 80, 80))
	c := gfx.NewCanvas(under)
	p.tr.PaintExcluding(c, geom.RectXYWH(0, 0, 80, 80), map[*dom.Node]bool{spin: true})
	for y := 20; y < 40; y++ {
		for x := 20; x < 40; x++ {
			px := under.RGBAAt(x, y)
			if int(px.G) > int(px.R)+20 {
				t.Fatalf("excluded #spin leaked green pixel %v at (%d,%d)", px, x, y)
			}
		}
	}

	// Untransformed sprite must paint #spin solidly inside its border box
	// (neutralizing its 45deg CSS transform).
	w, h := int(layer.InkRect.W()), int(layer.InkRect.H())
	sp := image.NewRGBA(image.Rect(0, 0, w, h))
	sc := gfx.NewCanvas(sp)
	sc.SetTransform(geom.Translate(-layer.InkRect.Min.X, -layer.InkRect.Min.Y))
	if !p.tr.PaintSubtreeSprite(sc, spin, layer.InkRect) {
		t.Fatal("PaintSubtreeSprite returned false")
	}
	// Corner (21,21) of the 20x20 box at (20,20)-(40,40) is green when
	// untransformed, but would be transparent if rotated by 45deg.
	cx, cy := int(21-layer.InkRect.Min.X), int(21-layer.InkRect.Min.Y)
	corner := sp.RGBAAt(cx, cy)
	if corner.G < 150 || corner.R > 20 || corner.A < 250 {
		t.Fatalf("sprite corner (%d,%d) = %v, want opaque green (untransformed)", cx, cy, corner)
	}
}

func TestPaintSubtreeSpriteBalancesChildOpacityPop(t *testing.T) {
	// First child has opacity: 0.2 (emits dPush/dPop); second child is opaque.
	// If PaintSubtreeSprite dropped dPop (whose it.box is nil), the second
	// child would wrongly inherit opacity 0.2.
	p := layoutHTML(t, `<style>
body { margin: 0; }
#spin { width: 40px; height: 20px; display: flex; transform: rotate(30deg); }
#a { width: 20px; height: 20px; background: #ff0000; opacity: 0.2; }
#b { width: 20px; height: 20px; background: #00aa00; }
</style><div id=spin><div id=a></div><div id=b></div></div>`, 100, 100)

	spin := p.doc.GetElementByID("spin")
	layer, ok := p.tr.TransformLayerInfo(spin)
	if !ok {
		t.Fatal("TransformLayerInfo returned !ok")
	}
	w, h := int(layer.InkRect.W()), int(layer.InkRect.H())
	sp := image.NewRGBA(image.Rect(0, 0, w, h))
	sc := gfx.NewCanvas(sp)
	sc.SetTransform(geom.Translate(-layer.InkRect.Min.X, -layer.InkRect.Min.Y))
	if !p.tr.PaintSubtreeSprite(sc, spin, layer.InkRect) {
		t.Fatal("PaintSubtreeSprite returned false")
	}
	// #a at (10,10) should be translucent (~51 alpha); #b at (30,10) must be opaque (255 alpha).
	pxA := sp.RGBAAt(int(10-layer.InkRect.Min.X), int(10-layer.InkRect.Min.Y))
	pxB := sp.RGBAAt(int(30-layer.InkRect.Min.X), int(10-layer.InkRect.Min.Y))
	if pxA.A > 100 {
		t.Fatalf("#a alpha = %d, want translucent (~51)", pxA.A)
	}
	if pxB.A < 240 || pxB.G < 150 {
		t.Fatalf("#b pixel = %v, want opaque green (dPop leaked opacity group)", pxB)
	}
}

func TestHasPaintedItemsAfterBackdropFilterAndFilterHalo(t *testing.T) {
	t.Run("backdrop-filter", func(t *testing.T) {
		p := layoutHTML(t, `<style>
body { margin: 0; position: relative; }
#spin { position: absolute; left: 20px; top: 20px; width: 30px; height: 30px; background: #228b49; }
#glass { position: absolute; left: 10px; top: 10px; width: 50px; height: 50px; background: transparent; backdrop-filter: blur(8px); }
</style><div id=spin></div><div id=glass></div>`, 120, 120)
		spin := p.doc.GetElementByID("spin")
		if !p.tr.HasPaintedItemsAfter(map[*dom.Node]bool{spin: true}, geom.RectXYWH(20, 20, 30, 30)) {
			t.Fatal("HasPaintedItemsAfter missed transparent foreground backdrop-filter overlay")
		}
	})

	t.Run("filter-blur-halo", func(t *testing.T) {
		p := layoutHTML(t, `<style>
body { margin: 0; position: relative; }
#spin { position: absolute; left: 20px; top: 20px; width: 30px; height: 30px; background: #228b49; }
#sib { position: absolute; left: 56px; top: 20px; width: 20px; height: 30px; background: #ff0000; filter: blur(10px); }
</style><div id=spin></div><div id=sib></div>`, 120, 120)
		spin := p.doc.GetElementByID("spin")
		if !p.tr.HasPaintedItemsAfter(map[*dom.Node]bool{spin: true}, geom.RectXYWH(20, 20, 30, 30)) {
			t.Fatal("HasPaintedItemsAfter missed adjacent foreground filter:blur halo")
		}
	})

	t.Run("filter-drop-shadow-halo", func(t *testing.T) {
		p := layoutHTML(t, `<style>
body { margin: 0; position: relative; }
#spin { position: absolute; left: 20px; top: 20px; width: 30px; height: 30px; background: #228b49; }
#sib { position: absolute; left: 60px; top: 20px; width: 20px; height: 30px; background: #0000ff; filter: drop-shadow(-25px 0 0 #000000); }
</style><div id=spin></div><div id=sib></div>`, 120, 120)
		spin := p.doc.GetElementByID("spin")
		if !p.tr.HasPaintedItemsAfter(map[*dom.Node]bool{spin: true}, geom.RectXYWH(20, 20, 30, 30)) {
			t.Fatal("HasPaintedItemsAfter missed adjacent foreground filter:drop-shadow halo")
		}
	})
}

func TestTransformLayerInfoRejectsClipPropAndCanvasBody(t *testing.T) {
	t.Run("legacy-clip-rect", func(t *testing.T) {
		p := layoutHTML(t, `<style>
body { margin: 0; position: relative; }
#spin { position: absolute; left: 10px; top: 10px; width: 30px; height: 30px; background: #00aa00; clip: rect(0px, 15px, 15px, 0px); }
</style><div id=spin></div>`, 100, 100)
		spin := p.doc.GetElementByID("spin")
		if _, ok := p.tr.TransformLayerInfo(spin); ok {
			t.Fatal("TransformLayerInfo accepted abspos element with legacy clip:rect()")
		}
	})

	t.Run("body-canvas-bg", func(t *testing.T) {
		p := layoutHTML(t, `<style>
body { margin: 0; width: 60px; height: 60px; background: #00aa00; }
</style><body></body>`, 100, 100)
		body := p.doc.Body()
		if _, ok := p.tr.TransformLayerInfo(body); ok {
			t.Fatal("TransformLayerInfo accepted <body> whose background propagated to dCanvas")
		}
	})
}

func TestRoundedInnerRectRotatedAncestorClip(t *testing.T) {
	// Under a 90deg rotation (m.A=0, m.B=1, m.C=-1, m.D=0), local X radius (30)
	// maps to world Y, and local Y radius (5) maps to world X.
	rot90 := geom.Matrix{A: 0, B: 1, C: -1, D: 0}
	cr := geom.RectXYWH(0, 0, 80, 120) // rotated 120x80 box -> 80x120 in world
	radii := gfx.CornerRadii{{X: 30, Y: 5}, {X: 30, Y: 5}, {X: 30, Y: 5}, {X: 30, Y: 5}}
	inner := roundedInnerRect(cr, radii, rot90)
	if math.Abs(inner.W()-70) > 1e-4 || math.Abs(inner.H()-60) > 1e-4 {
		t.Fatalf("roundedInnerRect under 90deg rotation = %+v (w=%v h=%v), want w=70 h=60",
			inner, inner.W(), inner.H())
	}
}

func TestListItemMarkerAndLargeGroupExclusion(t *testing.T) {
	t.Run("list-marker", func(t *testing.T) {
		p := layoutHTML(t, `<style>
body { margin: 0; background: #ffffff; }
ul { margin: 0; padding-left: 30px; }
#item { width: 40px; height: 20px; list-style-type: disc; color: #00aa00; }
</style><ul><li id=item></li></ul>`, 120, 60)
		item := p.doc.GetElementByID("item")
		layer, ok := p.tr.TransformLayerInfo(item)
		if !ok {
			t.Fatal("TransformLayerInfo rejected list-item")
		}
		// Backdrop painted with #item excluded must not contain the green ::marker.
		under := image.NewRGBA(image.Rect(0, 0, 100, 50))
		c := gfx.NewCanvas(under)
		p.tr.PaintExcluding(c, geom.RectXYWH(0, 0, 100, 50), map[*dom.Node]bool{item: true})
		for y := 0; y < 40; y++ {
			for x := 0; x < 35; x++ {
				px := under.RGBAAt(x, y)
				if int(px.G) > int(px.R)+30 {
					t.Fatalf("excluded list-item ::marker leaked green pixel %v at (%d,%d)", px, x, y)
				}
			}
		}
		// Untransformed sprite must include the green ::marker.
		w := int(math.Ceil(layer.InkRect.W()))
		h := int(math.Ceil(layer.InkRect.H()))
		if w <= 0 || h <= 0 {
			t.Fatalf("invalid ink rect %+v", layer.InkRect)
		}
		sp := image.NewRGBA(image.Rect(0, 0, w, h))
		sc := gfx.NewCanvas(sp)
		sc.SetTransform(geom.Translate(-layer.InkRect.Min.X, -layer.InkRect.Min.Y))
		if !p.tr.PaintSubtreeSprite(sc, item, layer.InkRect) {
			t.Fatal("PaintSubtreeSprite returned false")
		}
		greenPx := 0
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				px := sp.RGBAAt(x, y)
				if px.A > 100 && int(px.G) > int(px.R)+30 {
					greenPx++
				}
			}
		}
		if greenPx == 0 {
			t.Fatalf("sprite for list-item did not paint its ::marker (ink=%+v)", layer.InkRect)
		}
	})

	t.Run("large-group-over-4096-boxes", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString(`<style>body{margin:0}.g{position:absolute;left:0;top:0;width:20px;height:20px}.c{width:1px;height:1px;display:inline-block}</style>`)
		for g := 0; g < 5; g++ {
			fmt.Fprintf(&sb, `<div id="g%d" class="g">`, g)
			for i := 0; i < 900; i++ {
				sb.WriteString(`<span class="c"></span>`)
			}
			sb.WriteString(`</div>`)
		}
		p := layoutHTML(t, sb.String(), 100, 100)
		nodes := map[*dom.Node]bool{}
		for g := 0; g < 5; g++ {
			nodes[p.doc.GetElementByID(fmt.Sprintf("g%d", g))] = true
		}
		excl := p.tr.excludedBoxes(nodes)
		if len(excl) < 4500 {
			t.Fatalf("excludedBoxes truncated merged group at %d boxes, want >= 4500", len(excl))
		}
	})
}
