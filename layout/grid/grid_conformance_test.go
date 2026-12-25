package grid

import (
	"testing"

	"browser/layout/fc"
)

func TestAutoRepeatMinMaxFloor(t *testing.T) {
	// CSS Grid §7.2.3.2: if a definite max is smaller than a definite min
	// in repeat(auto-fill, minmax(min, max)), the max is floored by min.
	c := container("display:grid; grid-template-columns:repeat(auto-fill, minmax(100px, 50px))", 250, -1)
	res := run(c, newItem("", 10, 10, 10))
	if len(res.Columns) != 2 {
		t.Fatalf("got %d columns (%v), want 2 (floored at 100px)", len(res.Columns), res.Columns)
	}
	checkF(t, "col0", res.Columns[0], 100)
	checkF(t, "col1", res.Columns[1], 100)
}

func TestSpanInfiniteGrowthLimitFinalization(t *testing.T) {
	// CSS Grid §11.5.1: distributing extra <= 0 to infinite growth limits
	// still marks them touched so they finalize to their base sizes (and
	// become non-growable for larger spans) rather than staying infinite.
	c := container("display:grid; justify-content:start; grid-template-columns:minmax(100px, auto) minmax(100px, auto) minmax(0px, auto)", 500, -1)
	span2 := newItem("grid-column:1 / 3", 50, 50, 20)
	span3 := newItem("grid-column:1 / 4", 300, 300, 20)
	res := run(c, span2, span3)
	// span2 finalizes cols 0..1 limits to 100 (non-growable for span3), so
	// span3's extra 100px goes entirely to col 2 (which still has infinite limit).
	checkF(t, "col0", res.Columns[0], 100)
	checkF(t, "col1", res.Columns[1], 100)
	checkF(t, "col2", res.Columns[2], 100)
}

func TestSpanLimitedMaxContentMinMaxAutoZero(t *testing.T) {
	// CSS Grid §11.5: under max-content sizing, a spanning item whose spanned
	// tracks all have fixed maxes (0px + 100px = 100px) uses its limited
	// max-content contribution (capped at 100px), so minmax(auto, 0px) does
	// not expand beyond 0px.
	c := container("display:grid; grid-template-columns:minmax(auto, 0px) 100px", 500, -1)
	it := newItem("grid-column:1 / 3", 40, 200, 20)
	mn, mx := IntrinsicWidths(c, []fc.Item{it})
	checkF(t, "min-content", mn, 100)
	checkF(t, "max-content", mx, 100)
}

func TestMaximizeIgnoresMaxAvailWhenIndefinite(t *testing.T) {
	// CSS Grid §11.6: when the container's block size is indefinite
	// (avail < 0), free space in maximize() is infinite regardless of MaxH,
	// so tracks maximize to their growth limits (100px) while the container's
	// used content height is clamped by MaxH (50px).
	c := container("display:grid; grid-template-rows:minmax(20px, 100px)", 200, -1)
	c.MaxH = 50
	res := run(c, newItem("", 10, 10, 20))
	checkF(t, "row0", res.Rows[0], 100)
	checkF(t, "contentH", res.ContentH, 50)
}

func TestFlexRowSecondPassFractionalFr(t *testing.T) {
	// CSS Grid §11.7: with an indefinite container height and flex sum < 1,
	// rows resolve in a second pass against the resolved container height.
	c := container("display:grid; grid-template-rows:0.25fr 0.25fr", 200, -1)
	a := newItem("", 10, 10, 20)
	b := newItem("", 10, 10, 0)
	res := run(c, a, b)
	// Pass 1 (indefinite): flex factor = 20/max(0.25,1) = 20 -> 20px, 5px -> ContentH=25px.
	// Pass 2 (avail=25px, flexSum=0.5<1): track 0 freezes at base 20px;
	// left=5px, hyp=5/max(0.25,1)=5 -> track 1 = 0.25*5 = 1.25px.
	checkF(t, "contentH-unclamped", res.ContentH, 25)
	checkF(t, "row0-unclamped", res.Rows[0], 20)
	checkF(t, "row1-unclamped", res.Rows[1], 1.25)

	c2 := container("display:grid; grid-template-rows:0.25fr 0.25fr", 200, -1)
	c2.MinH = 200
	res2 := run(c2, newItem("", 10, 10, 20), newItem("", 10, 10, 20))
	checkF(t, "contentH-minh", res2.ContentH, 200)
	checkF(t, "row0-minh", res2.Rows[0], 50)
	checkF(t, "row1-minh", res2.Rows[1], 50)
}

func TestAutoMarginOverflowIgnoresAlignment(t *testing.T) {
	// CSS Grid §10.2: auto margins resolve to 0 on overflow and suppress
	// justify-self / align-self alignment.
	c := container("display:grid; grid-template-columns:80px; grid-template-rows:40px", 80, 40)
	it := newItem("width:120px; height:60px; margin-left:auto; justify-self:end; margin-top:auto; align-self:end", 120, 120, 60)
	run(c, it)
	checkBox(t, "overflow-auto-margin", it, 0, 0, 120, 60)
}

func TestDefiniteRowAreaAspectRatioTransfer(t *testing.T) {
	// An item with a preferred aspect-ratio and stretched/percentage height
	// in a definite row transfers that height to resolve its auto column width.
	c := container("display:grid; justify-content:start; grid-template-columns:auto; grid-template-rows:100px", 400, 100)
	it := newItem("aspect-ratio:2/1; align-self:stretch", 10, 10, 10)
	it.ratio = 2
	res := run(c, it)
	checkF(t, "col0", res.Columns[0], 200)
	checkF(t, "itemW", it.w, 200)
}

func TestColumnReResolutionAfterIndefiniteRows(t *testing.T) {
	// CSS Grid §11.1 step 3: after indefinite rows resolve (here to 100px
	// from sibling a), re-resolve columns so sibling b (height:100% with
	// aspect-ratio 1/1) gets 100px width.
	c := container("display:grid; justify-content:start; grid-template-columns:auto auto; grid-template-rows:auto", 400, -1)
	a := newItem("width:50px", 50, 50, 100)
	b := newItem("height:100%; aspect-ratio:1/1", 10, 10, 10)
	b.ratio = 1
	res := run(c, a, b)
	checkF(t, "row0", res.Rows[0], 100)
	checkF(t, "col1", res.Columns[1], 100)
	checkF(t, "b.w", b.w, 100)
}

func TestContainerBaselinesMixedAndMultiRow(t *testing.T) {
	// CSS Grid §10.7: first row item with last-baseline participates in
	// container first baseline; when first row has no baseline, fall back
	// to the next row that has one.
	c1 := container("display:grid; grid-template-columns:50px; grid-template-rows:40px", 50, 40)
	it1 := newItem("align-self:last baseline", 20, 20, 20)
	it1.baseline = 12
	res1 := run(c1, it1)
	// align-self:last baseline places item at y=20 (40-20), baseline at 20+12=32.
	checkF(t, "first-from-last-baseline", res1.Baseline, 32)

	c2 := container("display:grid; grid-template-columns:50px; grid-template-rows:30px 40px", 50, 70)
	empty := newItem("grid-row:1", 20, 20, 20) // baseline = NaN
	withBase := newItem("grid-row:2", 20, 20, 20)
	withBase.baseline = 15
	res2 := run(c2, empty, withBase)
	checkF(t, "fallback-row2", res2.Baseline, 45)
}
