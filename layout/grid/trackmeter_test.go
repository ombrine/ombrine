package grid

import (
	"testing"

	"browser/layout/fc"
)

// A grid whose tracks do not fit in its track meter is laid out with a
// smaller line clamp, and releases what it reserved.
func TestTrackMeterClamp(t *testing.T) {
	m := &fc.TrackMeter{Max: 100}
	c := container("grid-template-columns: repeat(10000, 1px)", 20000, -1)
	c.Tracks = m
	a := newItem("grid-column: 9000", 0, 0, 10)
	b := newItem("", 0, 0, 10)
	r := run(c, a, b)
	if n := len(r.Columns); n == 0 || n > m.Max {
		t.Fatalf("columns = %d, want 1..%d", n, m.Max)
	}
	if m.Live != 0 {
		t.Fatalf("meter not released: live = %d", m.Live)
	}
	// the resolver of abspos areas works with the clamped grid
	if r.AbsArea == nil {
		t.Fatal("no AbsArea")
	}
	_ = r.AbsArea(style("grid-column: 2 / 4"))

	// without a meter the template clamp applies
	c.Tracks = nil
	r = run(c, newItem("", 0, 0, 10))
	if len(r.Columns) != maxExplicit {
		t.Fatalf("columns = %d, want %d", len(r.Columns), maxExplicit)
	}

	// a meter with room changes nothing
	m = &fc.TrackMeter{Max: 1 << 20}
	c.Tracks = m
	r = run(c, newItem("", 0, 0, 10))
	if len(r.Columns) != maxExplicit || m.Live != 0 {
		t.Fatalf("columns = %d live = %d, want %d and 0", len(r.Columns), m.Live, maxExplicit)
	}
}

// The area resolver keeps the track edges, not the tracks: same answers.
func TestAbsAreaEdges(t *testing.T) {
	c := container("grid-template-columns: [a] 10px [b] 20px [c] 30px [d]; grid-template-rows: 5px 6px; column-gap: 2px", 200, -1)
	r := run(c, newItem("", 0, 0, 1))
	a := r.AbsArea(style("grid-column: b / d; grid-row: 2 / 3"))
	checkF(t, "X0", a.X0, 12)
	checkF(t, "X1", a.X1, 64)
	checkF(t, "Y0", a.Y0, 5)
	checkF(t, "Y1", a.Y1, 11)
	if !a.HasX0 || !a.HasX1 || !a.HasY0 || !a.HasY1 {
		t.Fatalf("edges missing: %+v", a)
	}
	a = r.AbsArea(style("grid-column: auto / 2"))
	if a.HasX0 || !a.HasX1 {
		t.Fatalf("auto start: %+v", a)
	}
	checkF(t, "X1 (line 2)", a.X1, 10)
}
