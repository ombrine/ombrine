package layout

import (
	"math"
	"strings"
	"testing"
)

func TestStaticPosGridAbsposAlignment(t *testing.T) {
	// A static-positioned grid container is not the abspos containing block,
	// but its content box is the static-position rectangle for its abspos
	// children, aligned by justify-self / align-self (including RTL safe
	// clamping and vertical writing-mode physical axes).
	p := layoutHTML(t, reset+`
<div style="position:relative; width:300px; height:200px; overflow:hidden">
  <div style="display:grid; width:100px; height:80px; margin:10px 0 0 20px">
    <div id=a style="position:absolute; width:20px; height:10px; justify-self:end; align-self:center"></div>
  </div>
  <div style="display:grid; position:relative; direction:rtl; width:40px; height:40px">
    <div id=rtl style="position:absolute; width:60px; height:10px; justify-self:safe end"></div>
  </div>
  <div style="display:grid; writing-mode:vertical-rl; width:100px; height:60px">
    <div id=v style="position:absolute; width:20px; height:10px; align-self:end; justify-self:end"></div>
  </div>
</div>`, 800, 600)
	// a: static rect is (20,10,100,80); justify-self:end -> x=20+80=100; align-self:center -> y=10+35=45
	if x, y, _, _ := p.offset("a"); x != 100 || y != 45 {
		t.Errorf("#a at (%g,%g), want (100,45)", x, y)
	}
	// rtl: safe end overflows -> clamps to start edge (right edge of 40px CB -> x=40-60=-20)
	if x, _, _, _ := p.offset("rtl"); x != -20 {
		t.Errorf("#rtl x=%g, want -20 (RTL safe start edge)", x)
	}
	// v: vertical-rl grid at y=130 (10+80+40), size 100x60; align-self:end (block-end = left) -> x=0; justify-self:end -> y=130+50=180
	if x, y, _, _ := p.offset("v"); x != 0 || y != 180 {
		t.Errorf("#v at (%g,%g), want (0,180)", x, y)
	}
}

func TestVerticalGridDefiniteWidthAndScrollbar(t *testing.T) {
	// Vertical grid with definite physical width resolves percentage row
	// sizes against it; vertical-rl/lr scroll containers subtract the
	// scrollbar gutter consistently for both grid and block containers.
	p := layoutHTML(t, reset+`
<div id=g style="writing-mode:vertical-rl; display:grid; width:200px; height:100px; grid-template-rows:50%">
  <div id=gi style="height:20px"></div>
</div>
<div id=fc style="writing-mode:vertical-rl; display:grid; width:fit-content; height:50px; grid-template-rows:30px 40px">
  <div></div><div></div>
</div>
<div style="writing-mode:vertical-lr; display:grid; width:200px; height:100px; overflow-y:scroll">
  <div id=gs style="width:100%; height:100%"></div>
</div>
<div style="writing-mode:vertical-lr; width:200px; height:100px; overflow-y:scroll">
  <div id=bs style="width:100%; height:100%"></div>
</div>`, 800, 600)
	if _, _, w, _ := p.offset("gi"); w != 100 {
		t.Errorf("#gi width=%g, want 100 (50%% of 200px vertical grid)", w)
	}
	if _, _, w, _ := p.offset("fc"); w != 70 {
		t.Errorf("#fc width=%g, want 70 (fit-content of 30+40 rows)", w)
	}
	_, _, gw, _ := p.offset("gs")
	_, _, bw, _ := p.offset("bs")
	if math.Abs(gw-bw) > 0.5 || gw >= 200 {
		t.Errorf("vertical-lr scroll grid item w=%g vs block child w=%g (want equal and < 200)", gw, bw)
	}
}

func TestVerticalLRGridAbsposMirrored(t *testing.T) {
	// Abspos child of a positioned vertical-lr grid is laid out in logical
	// space and mirrored into vertical-lr block-axis order.
	p := layoutHTML(t, reset+`
<div style="writing-mode:vertical-lr; display:grid; position:relative; width:100px; height:80px; grid-template-rows:30px 70px; grid-template-columns:80px">
  <div id=a style="position:absolute; grid-row:1; left:0; top:0; width:10px; height:10px"></div>
  <div id=b style="position:absolute; grid-row:2; left:0; top:0; width:10px; height:10px"></div>
</div>`, 800, 600)
	if x, y, _, _ := p.offset("a"); x != 0 || y != 0 {
		t.Errorf("#a at (%g,%g), want (0,0)", x, y)
	}
	if x, y, _, _ := p.offset("b"); x != 30 || y != 0 {
		t.Errorf("#b at (%g,%g), want (30,0)", x, y)
	}
}

func TestGridItemRelativePercentOffset(t *testing.T) {
	// CSS Grid §9 / CSS Positioned Layout: relative percentage offsets of a
	// grid item resolve against its grid area, not the grid container.
	p := layoutHTML(t, reset+`
<div style="display:grid; width:400px; height:200px; grid-template-columns:100px 300px; grid-template-rows:60px 140px">
  <div id=a style="position:relative; left:50%; top:50%; width:20px; height:10px"></div>
</div>`, 800, 600)
	if x, y, _, _ := p.offset("a"); x != 50 || y != 30 {
		t.Errorf("#a at (%g,%g), want (50,30)", x, y)
	}
}

func TestEmptyGridOverflowTracksScrollable(t *testing.T) {
	// An empty scroll-container grid whose explicit tracks overflow its
	// padding box still reports scrollable overflow for those tracks
	// (including in vertical-lr where rows run along physical X).
	p := layoutHTML(t, reset+`
<div id=g style="display:grid; overflow:scroll; width:100px; height:100px; grid-template-columns:300px; grid-template-rows:250px"></div>
<div id=vg style="writing-mode:vertical-lr; display:grid; overflow:scroll; width:100px; height:100px; grid-template-columns:300px; grid-template-rows:250px"></div>`, 800, 600)
	n := p.doc.GetElementByID("g")
	sw, sh, _, _ := p.tr.ScrollInfo(n)
	if sw < 299 || sh < 249 {
		t.Errorf("ScrollInfo(#g) = %gx%g, want >= 300x250", sw, sh)
	}
	vn := p.doc.GetElementByID("vg")
	vsw, vsh, _, _ := p.tr.ScrollInfo(vn)
	if vsw < 249 || vsh < 299 {
		t.Errorf("ScrollInfo(#vg) = %gx%g, want >= 250x300", vsw, vsh)
	}
}

func TestGridAspectRatioVisibleOverflowFloor(t *testing.T) {
	// CSS Sizing 4 §5.1: with height:auto, min-height:auto, overflow:visible,
	// aspect-ratio acts as an automatic minimum floor, not a cap.
	p := layoutHTML(t, reset+`
<div id=g style="display:grid; width:100px; aspect-ratio:2/1">
  <div style="height:120px"></div>
</div>`, 800, 600)
	if _, _, _, h := p.offset("g"); h != 120 {
		t.Errorf("#g height=%g, want 120", h)
	}
}

func TestGridFirstLineLineHeight(t *testing.T) {
	// ::first-line line-height must affect line box height inside a grid item.
	p := layoutHTML(t, reset+`
<style>#i::first-line { line-height: 40px; }</style>
<div style="display:grid; width:200px">
  <div id=i style="font-size:10px; line-height:10px">hello</div>
</div>`, 800, 600)
	if _, _, _, h := p.offset("i"); h < 39.5 {
		t.Errorf("#i height=%g, want >= 40 from ::first-line line-height", h)
	}
}

func TestScrollContainerBaselineClamped(t *testing.T) {
	// CSS Align §9.1: a scroll container's baseline is clamped to its border
	// box [0, H] when participating in grid baseline alignment.
	p := layoutHTML(t, reset+`
<div style="display:grid; grid-template-columns:50px 50px; align-items:baseline; font-size:10px; line-height:20px">
  <div id=sc style="overflow:hidden; height:10px"><div style="margin-top:40px">text</div></div>
  <div id=sib style="height:20px">text</div>
</div>`, 800, 600)
	// Without clamping, #sc's text baseline (~53px) pushes #sib down to y~40;
	// clamped to #sc.H=10, #sib stays at y=0.
	if _, y, _, _ := p.offset("sib"); y > 15 {
		t.Errorf("#sib y=%g, want <= 15 (scroll container baseline clamped to 10px)", y)
	}
}

func TestVerticalGridCentralSynthesizedBaseline(t *testing.T) {
	// In vertical-lr (central baseline), an empty baseline-aligned grid item
	// synthesizes its baseline at its center (w/2 = 20px), not its under edge (40px).
	p := layoutHTML(t, reset+`
<div style="writing-mode:vertical-lr; display:grid; grid-template-columns:50px 50px; align-items:baseline">
  <div id=e style="width:40px; height:20px"></div>
  <div id=s style="width:20px; height:20px"></div>
</div>`, 800, 600)
	// Both are empty: e centers at 20, s centers at 10 -> s shifts by +10 (not +20).
	if x, _, _, _ := p.offset("s"); math.Abs(x-10) > 0.5 {
		t.Errorf("#s x=%g, want 10 (central synthesized baseline h/2)", x)
	}
}

func TestSidewaysRLAlphabeticBaseline(t *testing.T) {
	// CSS Writing Modes §4.2: sideways-rl uses an alphabetic baseline (under
	// edge, physical left), not a central baseline.
	p := layoutHTML(t, reset+`
<div style="writing-mode:sideways-rl; display:grid; grid-template-columns:50px 50px; align-items:baseline">
  <div id=e style="width:40px; height:20px"></div>
  <div id=s style="width:20px; height:20px"></div>
</div>`, 800, 600)
	// Alphabetic synthesized baseline puts both items flush at physical x=0
	// (central baseline would center #s at x=10).
	if x, _, _, _ := p.offset("s"); math.Abs(x) > 0.5 {
		t.Errorf("#s x=%g, want 0 (sideways-rl uses alphabetic baseline)", x)
	}
}

func TestRTLGridAreaSafeClamping(t *testing.T) {
	// Safe alignment in an RTL grid clamps to the container's padding-box
	// right edge (prx + pcbW), not prx + areaW.
	p := layoutHTML(t, reset+`
<div style="display:grid; position:relative; direction:rtl; width:200px; height:40px; grid-template-columns:50px 150px">
  <div id=a style="position:absolute; grid-column:2 / 3; width:60px; height:10px; justify-self:safe end"></div>
  <div id=b style="position:absolute; grid-column:1 / 2; width:80px; height:10px; justify-self:safe end"></div>
</div>`, 800, 600)
	// col 1 (RTL right side) is [150, 200]; #b (width 80) with safe end aligns
	// to start/right edge of col 1 -> x=150, right=230 > padding right 200 ->
	// clamps right edge to 200 (x=120), NOT to prx+areaW=50 (x=-30).
	if x, _, _, _ := p.offset("b"); x != 120 {
		t.Errorf("#b x=%g, want 120 (clamped to RTL padding-box right edge 200)", x)
	}
	// col 2 (RTL left side) is [0, 150]; #a (width 60) with safe end aligns
	// to end/left edge of col 2 -> x=0 (fits inside [0, 200]).
	if x, _, _, _ := p.offset("a"); x != 0 {
		t.Errorf("#a x=%g, want 0", x)
	}
}

func TestHostileNestedGridAndOppositeVertical(t *testing.T) {
	// Hostile input: 24 nested grids with height:100% + aspect-ratio (triggers
	// column re-resolution guard) and 1,000 opposite-block-flow vertical
	// children must terminate cleanly without panic or blowup.
	var sb strings.Builder
	sb.WriteString(reset)
	for i := 0; i < 24; i++ {
		sb.WriteString(`<div style="display:grid; grid-template-columns:auto; grid-template-rows:auto; height:100%; aspect-ratio:1/1">`)
	}
	sb.WriteString(`<div style="width:10px; height:10px"></div>`)
	for i := 0; i < 24; i++ {
		sb.WriteString(`</div>`)
	}
	sb.WriteString(`<div style="display:grid; grid-template-columns:auto; grid-template-rows:100px">`)
	for i := 0; i < 24; i++ {
		sb.WriteString(`<div style="display:grid; grid-template-columns:auto; grid-template-rows:100%; height:100%">`)
	}
	sb.WriteString(`<div style="width:10px; height:10px"></div>`)
	for i := 0; i < 24; i++ {
		sb.WriteString(`</div>`)
	}
	sb.WriteString(`</div>`)
	sb.WriteString(`<div style="writing-mode:vertical-rl; display:grid">`)
	for i := 0; i < 1000; i++ {
		sb.WriteString(`<div style="writing-mode:vertical-lr; width:4px; height:4px"></div>`)
	}
	sb.WriteString(`</div>`)
	p := layoutHTML(t, sb.String(), 800, 600)
	if p.tr == nil {
		t.Fatal("expected non-nil layout tree")
	}
}
