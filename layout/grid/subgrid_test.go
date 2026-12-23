package grid

import (
	"math"
	"testing"

	"browser/css"
	"browser/layout/fc"
)

// subItem is a fake grid container item that can be a subgrid: its
// Layout runs the grid algorithm on its children with the tracks passed
// through SetSubgrid.
type subItem struct {
	item
	kids []fc.Item
	sg   *fc.Subgrid
	sets int
}

func newSub(decls string, kids ...fc.Item) *subItem {
	return &subItem{item: item{st: style(decls), baseline: math.NaN()}, kids: kids}
}

func (s *subItem) SubgridItems() ([]fc.Item, bool) { return s.kids, true }
func (s *subItem) SetSubgrid(sg *fc.Subgrid)       { s.sg = sg; s.sets++ }

func (s *subItem) ContentWidths(cbW float64) (float64, float64) {
	c := fc.Container{Style: s.st, ContentW: -1, ContentH: -1, MaxH: math.Inf(1)}
	mn, mx := IntrinsicWidths(c, s.kids)
	bp := fc.BorderPadding(s.st, cbW).H()
	return mn + bp, mx + bp
}

func (s *subItem) Layout(w, h, cbW, cbH float64) fc.Result {
	s.layouts++
	s.w = w
	bp := fc.BorderPadding(s.st, cbW)
	c := fc.Container{Style: s.st, ContentW: math.Max(0, w-bp.H()), ContentH: -1, MaxH: math.Inf(1),
		OffsetX: bp.Left, OffsetY: bp.Top, Subgrid: s.sg}
	if h >= 0 {
		c.ContentH = math.Max(0, h-bp.V())
	}
	res := Layout(c, s.kids)
	s.hh = res.ContentH + bp.V()
	if h >= 0 {
		s.hh = h
	}
	return fc.Result{Height: s.hh, Baseline: math.NaN(), LastBaseline: math.NaN()}
}

func TestSubgridColumnContributions(t *testing.T) {
	// two column subgrids share the parent's auto column: it is as wide as
	// the widest item across both, plus the subgrid's padding at its edge
	n1 := newItem("", 10, 10, 20)
	n2 := newItem("", 40, 40, 20)
	r1 := newSub("display:grid;grid-template-columns:subgrid;grid-column:span 2", newItem("", 5, 5, 20), n1)
	r2 := newSub("display:grid;grid-template-columns:subgrid;grid-column:span 2;padding-right:7px", newItem("", 5, 5, 20), n2)
	res := Layout(container("grid-template-columns:100px auto;justify-content:start", 500, -1), []fc.Item{r1, r2})
	if len(res.Columns) != 2 || res.Columns[1] != 47 {
		t.Fatalf("columns %v, want [100 47]", res.Columns)
	}
	if r1.w != 147 || n1.w != 47 || n2.w != 40 {
		t.Errorf("widths: row %g, n1 %g, n2 %g; want 147, 47, 40", r1.w, n1.w, n2.w)
	}
	if r1.sg == nil || r1.sg.Cols == nil || r1.sg.Rows != nil || r1.sg.Depth != 1 {
		t.Errorf("subgrid info %+v", r1.sg)
	}
}

func TestSubgridDepthBounded(t *testing.T) {
	// a deep chain of subgrids lays out in bounded time; levels at the
	// depth bound are not subgrids
	leaf := newItem("grid-column:2;grid-row:2", 0, 0, 5)
	var it fc.Item = leaf
	var subs []*subItem
	for i := 0; i < 3*maxSubgridDepth; i++ {
		s := newSub("display:grid;grid-template-columns:subgrid;grid-template-rows:subgrid;grid-column:1/3;grid-row:1/3", it)
		subs = append(subs, s)
		it = s
	}
	Layout(container("grid-template-columns:50px 50px;grid-template-rows:20px 20px", 100, -1), []fc.Item{it})
	outer := subs[len(subs)-1]
	if outer.sg == nil || outer.sg.Rows == nil {
		t.Fatalf("outer subgrid got no rows")
	}
	for _, s := range subs {
		if s.sg != nil && s.sg.Depth > maxSubgridDepth {
			t.Fatalf("subgrid at depth %d", s.sg.Depth)
		}
	}
}

func TestSubgridGarbage(t *testing.T) {
	// hostile values in a subgrid never panic
	kids := []fc.Item{newItem("grid-column:-100000 / span 100000;margin-left:-1e30px", math.NaN(), math.Inf(1), math.NaN())}
	s := newSub("display:grid;grid-template-columns:subgrid repeat(auto-fill,[a]) [b];grid-template-rows:subgrid;grid-column:span 100000;column-gap:1e30px;padding:1e30px", kids...)
	s.st = s.st.Clone()
	s.st.GridTemplateColumns = css.GridTrackList{Subgrid: true, Entries: []css.GridTrackEntry{{Repeat: css.RepeatCount, Count: 1 << 30, LineNames: [][]string{{"x"}}}}}
	Layout(container("grid-template-columns:repeat(3,1fr)", 300, -1), []fc.Item{s})
	IntrinsicWidths(container("grid-template-columns:repeat(3,auto)", -1, -1), []fc.Item{s})
}

func BenchmarkGridLayout(b *testing.B) {
	its := make([]fc.Item, 300)
	for i := range its {
		its[i] = newItem("", 20, 80, 20)
	}
	c := container("grid-template-columns:repeat(auto-fill,minmax(100px,1fr))", 1000, -1)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Layout(c, its)
	}
}

func BenchmarkSubgridRows(b *testing.B) {
	its := make([]fc.Item, 100)
	for i := range its {
		its[i] = newSub("display:grid;grid-template-columns:subgrid;grid-column:span 3",
			newItem("", 50, 250, 20), newItem("", 10, 40, 20), newItem("", 100, 600, 20))
	}
	c := container("grid-template-columns:250px auto 1fr", 1000, -1)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Layout(c, its)
	}
}
