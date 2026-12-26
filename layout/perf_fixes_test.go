package layout

import (
	"fmt"
	"strings"
	"testing"
)

// TestHitIndexInverseCache verifies that repeated hit tests at the same scroll
// offset reuse per-group spatial inverses rather than calling queryGen /
// worldMatrix / invertFast on every query, and invalidate on SetScroll.
func TestHitIndexInverseCache(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>html,body{margin:0}.t{width:40px;height:20px;margin:2px}</style>`)
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&sb, `<div class=t id=t%d style="transform:translate(%dpx,%dpx) rotate(%ddeg)">x</div>`, i, i%7, i%5, i%15)
	}
	p := layoutHTML(t, sb.String(), 400, 2000)
	tr := p.tr

	// First query builds the index and populates the per-group inverse cache.
	tr.HitTest(10, 10)
	g0 := tr.paintGen
	for i := 0; i < 10; i++ {
		x, y := float64(5+i*3), float64(5+i*25)
		b1, l1, n1 := tr.hitBox(x, y)
		b2, l2, n2 := tr.hitBoxScan(x, y)
		if b1 != b2 || l1 != l2 || n1 != n2 {
			t.Fatalf("query %d (%v,%v): index=(%v,%v,%v) scan=(%v,%v,%v)", i, x, y, b1, l1, n1, b2, l2, n2)
		}
	}
	// Run 10 unclipped queries without calling hitBoxScan (which calls queryGen).
	g1 := tr.paintGen
	for i := 0; i < 10; i++ {
		tr.HitTest(float64(10+i*2), float64(10+i*20))
	}
	if tr.paintGen != g1 {
		t.Errorf("HitTest advanced paintGen from %d to %d (expected cached per-group inverses)", g1, tr.paintGen)
	}
	_ = g0

	// Scroll must invalidate the inverse cache and still agree with hitBoxScan.
	tr.SetScroll(nil, 0, 120)
	for i := 0; i < 10; i++ {
		x, y := float64(10+i*3), float64(10+i*25)
		b1, l1, n1 := tr.hitBox(x, y)
		b2, l2, n2 := tr.hitBoxScan(x, y)
		if b1 != b2 || l1 != l2 || n1 != n2 {
			t.Fatalf("after scroll (%v,%v): index=(%v,%v,%v) scan=(%v,%v,%v)", x, y, b1, l1, n1, b2, l2, n2)
		}
	}
}
