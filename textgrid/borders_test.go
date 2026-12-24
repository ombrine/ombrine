package textgrid

import (
	"testing"
	"time"
)

// drawBox only walks the cells on the grid: a box far off the grid, or
// one billions of rows tall, costs nothing (it used to loop per cell
// and let stroke drop each one).
func TestDrawBoxClipped(t *testing.T) {
	g := &Grid{Cols: 10, Rows: 5, Cells: make([]Cell, 50)}
	on := borderSide{on: true}
	sides := [4]borderSide{on, on, on, on}
	start := time.Now()
	g.drawBox(Rect{C0: -1 << 40, R0: 0, C1: -10, R1: 1 << 40}, sides, [4]bool{})
	g.drawBox(Rect{C0: 2, R0: 1, C1: 5, R1: 1 << 40}, sides, [4]bool{})
	g.drawBox(Rect{C0: -1 << 40, R0: 3, C1: 1 << 40, R1: 5}, sides, [4]bool{})
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("drawBox took %v", d)
	}
	// the on-grid parts are still drawn
	for r := 1; r < 5; r++ {
		if g.Cells[r*10+2].Line == 0 || g.Cells[r*10+4].Line == 0 {
			t.Errorf("row %d: left/right sides of the tall box missing", r)
		}
	}
	if g.Cells[1*10+3].Line == 0 {
		t.Error("top side of the tall box missing")
	}
	for c := 0; c < 10; c++ {
		if g.Cells[3*10+c].Line == 0 || g.Cells[4*10+c].Line == 0 {
			t.Errorf("col %d: the wide box's lines missing", c)
		}
	}
}

// put never leaves half of a wide character behind.
func TestPutClearsWideHalves(t *testing.T) {
	g := &Grid{Cols: 6, Rows: 1, Cells: make([]Cell, 6)}
	r := &renderer{g: g}
	r.put(0, 0, '中', 0)
	r.put(1, 0, 'x', 0) // over its right half
	if g.Cells[0].W == 2 || g.Cells[0].R == '中' {
		t.Errorf("left half kept: %+v", g.Cells[0])
	}
	r.put(2, 0, '中', 0)
	r.put(2, 0, 'y', 0) // over its left half
	if g.Cells[2].R != 'y' || g.Cells[2].W != 1 || g.Cells[3].W != 0 || g.Cells[3].R != 0 {
		t.Errorf("cells %+v %+v", g.Cells[2], g.Cells[3])
	}
}
