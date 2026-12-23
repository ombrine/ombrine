package css

import "testing"

// Computed serializations that Chromium shortens (testdata/oracle cases
// svg/css-paint-order-and-vector-effect, paint/clip-path-inset-round-hit,
// position/anchor-position-visibility).
func TestComputedShortestSerializations(t *testing.T) {
	cases := []struct{ prop, in, comp string }{
		{"paint-order", "stroke fill", "stroke"},
		{"paint-order", "stroke fill markers", "stroke"},
		{"paint-order", "fill stroke", "normal"},
		{"paint-order", "fill stroke markers", "normal"},
		{"paint-order", "fill", "normal"},
		{"paint-order", "fill markers", "fill markers"},
		{"paint-order", "fill markers stroke", "fill markers"},
		{"paint-order", "stroke markers", "stroke markers"},
		{"paint-order", "markers", "markers"},
		{"paint-order", "markers fill", "markers"},
		{"paint-order", "markers stroke", "markers stroke"},
		{"clip-path", "inset(20px 10px 20px 30px round 30px)", "inset(20px 10px 20px 30px round 30px)"},
		{"clip-path", "inset(10px round 5px 6px / 7px)", "inset(10px round 5px 6px / 7px)"},
		{"clip-path", "inset(10px round 0px)", "inset(10px)"},
		{"clip-path", "inset(10px)", "inset(10px)"},
		{"position-visibility", "anchors-visible", "anchors-visible"},
		{"position-visibility", "anchor-visible no-overflow", "anchors-visible no-overflow"},
	}
	for _, c := range cases {
		e := NewEngine(nil)
		e.SetSheets([]*Stylesheet{ParseStylesheet("div { "+c.prop+": "+c.in+" }", "", OriginAuthor)})
		cs := e.Compute(E("div", ""), nil, nil, PseudoNone)
		if got := cs.GetPropertyValue(c.prop); got != c.comp {
			t.Errorf("%s: %q computed = %q, want %q", c.prop, c.in, got, c.comp)
		}
	}
}
