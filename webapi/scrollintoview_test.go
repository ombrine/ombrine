package webapi

import "testing"

func TestScrollAlignDelta(t *testing.T) {
	// scrollport 100..200
	tests := []struct {
		a          ScrollAlign
		tMin, tMax float64
		startMin   bool
		want       float64
	}{
		{ScrollAlignStart, 300, 320, true, 200},
		{ScrollAlignEnd, 300, 320, true, 120},
		{ScrollAlignCenter, 300, 320, true, 160},
		{ScrollAlignNearest, 120, 140, true, 0},   // visible
		{ScrollAlignNearest, 300, 320, true, 120}, // below: align end
		{ScrollAlignNearest, 50, 70, true, -50},   // above: align start
		{ScrollAlignNearest, 50, 250, true, 0},    // covers the scrollport
		{ScrollAlignNearest, 150, 400, true, 50},  // taller, below: align start
		{ScrollAlignCenterIfNeeded, 120, 140, true, 0},
		{ScrollAlignCenterIfNeeded, 190, 210, true, 10}, // partly visible: nearest
		{ScrollAlignCenterIfNeeded, 300, 320, true, 160},
		{ScrollAlignStart, 300, 320, false, 120}, // rtl/vertical-rl: start is the max edge
		{ScrollAlignEnd, 300, 320, false, 200},
	}
	for _, tc := range tests {
		if got := ScrollAlignDelta(tc.a, tc.tMin, tc.tMax, 100, 200, tc.startMin); got != tc.want {
			t.Errorf("align %d [%v,%v] startMin=%v: %v, want %v", tc.a, tc.tMin, tc.tMax, tc.startMin, got, tc.want)
		}
	}
}
