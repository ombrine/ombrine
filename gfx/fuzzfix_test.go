package gfx

import (
	"testing"
)

// Regression (lab fuzz campaign): many long dashed subpaths with tiny
// dashes produced millions of dash pieces (300+ MB) in one stroke. The
// whole path now shares a dash budget.
func TestDashBudgetAcrossSubpaths(t *testing.T) {
	p := &Path{}
	for i := 0; i < 50; i++ {
		y := float64(i)
		p.MoveTo(0, y)
		p.LineTo(1e5, y)
	}
	out := StrokeToPath(p, StrokeStyle{Width: 1, Dash: []float64{0.2, 0.2}}, 0)
	if n := len(out.Points()); n > 4*maxDashPieces*8 {
		t.Fatalf("dashed stroke produced %d points", n)
	}
}
