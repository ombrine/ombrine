package layout

import (
	"math"
	"testing"

	"browser/css"
)

// CSS2 §10.4: a percentage max-height of an auto-sized image resolves
// against a definite containing block height before the constraint table
// transfers it through the ratio (a media viewer stretched portrait
// images to full width).
func TestReplacedPercentMaxHeightKeepsRatio(t *testing.T) {
	p := layoutHTMLImg(t, `<!doctype html><style>body{margin:0} img{vertical-align:top}
.viewer{display:flex;justify-content:center;align-items:center;width:600px;height:400px}
.viewer img{max-width:100%;max-height:80%;width:auto;height:auto}
.blk{width:700px;height:400px}
</style><div class=viewer><img id=v src=a.png></div>
<div class=blk><img id=p src=a.png style="max-height:80%"></div>
<div class=blk><img id=b src=a.png style="display:block;margin:0 auto;max-height:50%"></div>
<div class=blk><img id=f src=a.png style="float:left;max-height:25%"></div>
<div class=blk style="position:relative"><img id=a src=a.png style="position:absolute;top:0;left:0;max-height:10%"></div>
<div style="width:700px"><img id=i src=a.png style="max-height:80%"></div>`, 600, 800, 800, 600)
	p.expect("v", 180, 40, 240, 320)
	p.expect("p", 0, 400, 240, 320)
	p.expect("b", 275, 800, 150, 200)
	p.expect("f", 0, 1200, 75, 100)
	p.expect("a", 0, 1600, 30, 40)
	// indefinite containing block height: the percentage is ignored
	p.expect("i", 0, 2000, 600, 800)
}

// An aspect-ratio box with auto width and height gets its max-height
// transferred to a max-width (CSS Sizing 4 §5.1).
func TestAspectRatioTransferredMaxHeight(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="width:500px"><div id=g style="display:grid;max-height:200px;aspect-ratio:0.8"></div>
<div id=b style="max-height:100px;aspect-ratio:2"></div>
<div id=f style="float:left;max-height:50px;aspect-ratio:2;min-width:10px"></div></div>`, 800, 600)
	p.expect("g", 0, 0, 160, 200)
	p.expect("b", 0, 200, 200, 100)
}

// A replaced box with a ratio but no natural size (an <svg> with only a
// viewBox) contributes 0 to its container's intrinsic width, unless it
// is a flex item (as in Blink and Gecko): the icon wrapper keeps its
// 24px min-width instead of growing to the 300px default.
func TestRatioOnlyReplacedIntrinsic(t *testing.T) {
	p := layoutHTML(t, reset+`<style>.f{display:flex;width:400px} svg{display:block}</style>
<div class=f><div id=a2 style="min-width:24px;height:24px"><svg id=s2 viewBox="0 0 24 24"></svg></div></div>
<div class=f><div id=a3><svg id=s3 viewBox="0 0 24 12"></svg></div></div>
<div style="display:grid;grid-template-columns:auto 1fr;width:300px"><svg id=s14 viewBox="0 0 24 24"></svg><div>x</div></div>
<div class=f style="height:100px"><svg id=s9 viewBox="0 0 24 24"></svg></div>
<div style="width:200px"><svg id=s8 viewBox="0 0 24 24"></svg></div>`, 800, 600)
	p.expect("s2", 0, 0, 24, 24)
	p.expect("a2", 0, 0, 24, 24)
	p.expect("a3", 0, 24, 0, 0)
	p.expect("s14", 0, 24, 0, 0)
	p.expect("s8", 0, 144, 200, 200)
}

// Background concrete object size (CSS Images 3 default sizing): an SVG
// with only a viewBox (ratio, no natural size) under contain is fitted by
// its ratio, not stretched over the positioning area (Wikipedia's
// citation lock icons were drawn over the link text).
func TestBgImageSizeRatioOnly(t *testing.T) {
	auto := css.Length{Unit: css.UnitAuto}
	px := func(v float64) css.Length { return css.Length{Value: v, Unit: css.UnitPx} }
	for _, c := range []struct {
		sz              css.BgSize
		natW, natH, rat float64
		wantW, wantH    float64
	}{
		{css.BgSize{Kind: css.BgSizeContain}, 0, 0, 595.0 / 945, 20 * 595.0 / 945, 20},
		{css.BgSize{Kind: css.BgSizeCover}, 0, 0, 2, 300, 150},
		{css.BgSize{Kind: css.BgSizeContain}, 0, 0, 0, 300, 20},
		{css.BgSize{W: auto, H: auto}, 0, 0, 0.5, 10, 20},
		{css.BgSize{W: auto, H: auto}, 40, 0, 2, 40, 20},
		{css.BgSize{W: px(30), H: auto}, 0, 0, 3, 30, 10},
		{css.BgSize{W: auto, H: px(10)}, 50, 0, 0, 50, 10},
		{css.BgSize{W: auto, H: auto}, 600, 800, 0, 600, 800},
		{css.BgSize{Kind: css.BgSizeContain}, 600, 800, 0, 15, 20},
	} {
		w, h := bgImageSize(c.sz, 300, 20, c.natW, c.natH, c.rat)
		if math.Abs(w-c.wantW) > 1e-9 || math.Abs(h-c.wantH) > 1e-9 {
			t.Errorf("%+v nat %gx%g ratio %g: %gx%g, want %gx%g", c.sz, c.natW, c.natH, c.rat, w, h, c.wantW, c.wantH)
		}
	}
}

// A height:100% grid item is definite against its area: an image inside
// it with max-height:100% is capped by it, and with justify-items:center
// the item's fit-content width follows that (the google.com doodle);
// anonymous blocks are skipped when inline images resolve percentages
// (CSS 2.1 §10.1).
func TestGridItemPercentMaxHeightImage(t *testing.T) {
	p := layoutHTMLImg(t, `<!doctype html><style>body{margin:0}
.c{display:grid;justify-items:center;align-items:center;grid-template-rows:minmax(0,1fr);height:240px;width:800px}
.item{grid-area:1/1;height:100%;max-height:230px}
img{max-height:100%;max-width:100%;width:auto;vertical-align:bottom}
</style><div class=c><div class=item id=it><img id=i src=a.png style="display:block"></div></div>
<div class=c><div class=item id=it2><div></div><span><img id=j src=a.png></span></div></div>`, 1000, 400, 800, 600)
	p.expect("i", 112.5, 5, 575, 230)
	p.expect("it", 112.5, 5, 575, 230)
	p.expect("j", 112.5, 245, 575, 230)
}

// A ratio-only replaced box with a percentage width contributes the
// default object width (300px, clamped by max-width) to a shrink-to-fit
// container, as in Blink; with an auto width it contributes 0 (a
// viewBox-only logo <svg style="width:100%;max-width:260px"> in a flex
// item header vanished).
func TestRatioOnlyReplacedPercentWidthIntrinsic(t *testing.T) {
	p := layoutHTML(t, reset+`<style>.ib{display:inline-block;vertical-align:top} .fl{display:flex}</style>
<div class=fl><div id=s1 style="padding:16px"><a href="#"><svg id=v1 viewBox="30 17 630 126" style="width:100%;height:auto;max-width:260px"></svg></a></div></div>
<div class=fl><div id=s2><svg id=v2 viewBox="0 0 200 50" style="width:100%"></svg></div></div>
<div><div class=ib id=s3><svg id=v3 viewBox="0 0 200 50" style="display:block;width:50%"></svg></div></div>
<div><div class=ib id=s4><svg id=v4 viewBox="0 0 200 50" style="display:block"></svg></div></div>`, 800, 600)
	p.expect("v1", 16, 16, 260, 52)
	p.expect("s1", 0, 0, 292, 89)
	p.expect("v2", 0, 89, 300, 75)
	p.expect("s3", 0, 169, 300, 37.5)
	p.expect("v3", 0, 169, 150, 37.5)
	p.expect("v4", 0, 206.5, 0, 0)
}
