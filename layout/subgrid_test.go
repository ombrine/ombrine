package layout

import "testing"

// CSS Grid 2 §9 subgrids, through the box tree (layout/grid/subgrid.go).

func TestSubgridColumnsShareParentTracks(t *testing.T) {
	// GitLab's blame view: rows spanning a `250px auto 1fr` grid with
	// grid-template-columns: subgrid share the parent's columns; the auto
	// column is sized by the widest number cell across every subgrid
	p := layoutHTML(t, reset+`<style>
.outer{display:grid;grid-template-columns:250px auto 1fr;width:900px}
.row{grid-column:span 3;display:grid;grid-template-columns:subgrid}
.num{padding:0 8px} .num i{display:block;height:20px}
</style><div class=outer>
<div class=row id=r1><div id=i1 style="height:20px"></div><div class=num id=n1><i style="width:10px"></i></div><div id=c1 style="height:20px"></div></div>
<div class=row id=r2><div id=i2 style="height:20px"></div><div class=num id=n2><i style="width:40px"></i></div><div id=c2 style="height:20px"></div></div>
</div>`, 1000, 600)
	p.expect("r1", 0, 0, 900, 20)
	p.expect("i1", 0, 0, 250, 20)
	p.expect("n1", 250, 0, 56, 20)
	p.expect("c1", 306, 0, 594, 20)
	p.expect("r2", 0, 20, 900, 20)
	p.expect("n2", 250, 20, 56, 20)
	p.expect("c2", 306, 20, 594, 20)
}

func TestSubgridNegativeLines(t *testing.T) {
	// notion.com pricing: in a row subgrid spanning 5 rows, line -1 is the
	// subgrid's last line (its explicit grid is the adopted tracks)
	p := layoutHTML(t, reset+`<style>
#outer{display:grid;grid-template-columns:400px;grid-template-rows:repeat(6,30px);width:400px}
#sub{display:grid;grid-template-rows:subgrid;grid-row:1 / span 5}
#a{grid-row:1}
#b{grid-row:2 / -1;display:grid;grid-template-columns:repeat(2,minmax(0,1fr));grid-template-rows:subgrid;column-gap:20px}
#b > div{grid-row:1 / span 4}
</style><div id=outer><div id=sub><div id=a></div><div id=b><div id=c1></div><div id=c2></div></div></div></div>`, 800, 600)
	p.expect("sub", 0, 0, 400, 150)
	p.expect("a", 0, 0, 400, 30)
	p.expect("b", 0, 30, 400, 120)
	p.expect("c1", 0, 30, 190, 120)
	p.expect("c2", 210, 30, 190, 120)
}

func TestSubgridItemsSizeParentRows(t *testing.T) {
	// a row subgrid's items size the parent's auto rows, with the
	// subgrid's border and padding added at its edges; a smaller row-gap
	// on the subgrid narrows its gutters
	p := layoutHTML(t, reset+`<style>
#g{display:grid;grid-template-columns:100px 100px;grid-template-rows:auto auto;row-gap:10px;width:200px}
#s{grid-column:2;grid-row:1 / 3;display:grid;grid-template-rows:subgrid;padding-top:5px;border-bottom:3px solid;row-gap:4px}
</style><div id=g><div id=x style="height:20px"></div>
<div id=s><div id=s1 style="height:40px"></div><div id=s2 style="height:30px"></div></div></div>`, 800, 600)
	// row 1 = 5 + 40 + (4-10)/2 = 42; row 2 = 30 + 3 - 3 = 30
	p.expect("x", 0, 0, 100, 20)
	p.expect("s", 100, 0, 100, 82)
	p.expect("s1", 100, 5, 100, 40)
	p.expect("s2", 100, 49, 100, 30)
}

func TestSubgridNestedAndLineNames(t *testing.T) {
	// nested subgrids inherit the parent's line names (reversed in an rtl
	// subgrid) and add their own <line-name-list>; a subgrid without an
	// explicit span spans one track (as in Blink) and ignores the names
	// past its last line
	p := layoutHTML(t, reset+`<style>
#g{display:grid;grid-template-columns:[a] 10px [b] 20px [c] 30px [d] 40px [e];width:100px}
.s{display:grid;grid-template-columns:subgrid}
i{display:block;height:10px}
</style><div id=g>
<div class=s style="grid-column:1 / 5"><div class=s style="grid-column:2 / 4"><i id=x style="grid-column:c / d"></i></div></div>
<div class=s style="grid-column:1 / 5;direction:rtl"><i id=y style="grid-column:b"></i></div>
<div class=s style="grid-template-columns:subgrid [p] [q] [r];grid-column-start:2"><i id=z style="grid-column:q / r"></i></div>
</div>`, 800, 600)
	p.expect("x", 30, 0, 30, 10)
	p.expect("y", 0, 10, 10, 10)
	p.expect("z", 10, 20, 20, 10)
}

func TestSubgridDeepNestingBounded(t *testing.T) {
	// a long chain of subgrids lays out without blowing up; levels past
	// the depth bound are ordinary grids
	html := reset + `<style>.s{display:grid;grid-template-columns:subgrid;grid-template-rows:subgrid;grid-column:1/3;grid-row:1/3}</style>
<div style="display:grid;grid-template-columns:50px 50px;grid-template-rows:20px 20px;width:100px">`
	for i := 0; i < 200; i++ {
		html += `<div class=s>`
	}
	html += `<div id=leaf style="grid-column:2;grid-row:2"></div>`
	for i := 0; i < 200; i++ {
		html += `</div>`
	}
	html += `</div>`
	p := layoutHTML(t, html, 800, 600)
	if r := p.box("leaf"); r.W() < 0 || r.H() < 0 {
		t.Errorf("leaf box %v", r)
	}
}

func TestGridLastBaselineOfFlexItem(t *testing.T) {
	// a flex container's last baseline comes from its last item, not its
	// first (WPT css-grid alignment/grid-align-baseline-flex-001)
	p := layoutHTML(t, reset+`<style>
#g{display:grid;grid-auto-flow:column;align-items:last baseline;line-height:0;font-size:20px;width:200px}
.inner{display:flex;border:solid 5px;padding:10px}
span{display:inline-block;width:1em;height:1em}
</style><div id=g><div id=a><span></span></div><div class=inner id=b>
<div style="font-size:10px"><span></span></div><div style="font-size:30px"><span></span></div>
</div></div>`, 800, 600)
	p.expectY("b", 0)
	p.expectY("a", 25)
}
