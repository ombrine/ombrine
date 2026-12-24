package textgrid

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DumpOptions control Dump.
type DumpOptions struct {
	// NoNumbers leaves out the [n] link markers and the reference list.
	NoNumbers bool
	// NoReferences leaves out the reference list (markers stay).
	NoReferences bool
}

// placedMark records where a link's [n] marker was placed so bordered
// button boxes can be widened to fit the marker cleanly.
type placedMark struct {
	row, col int
	own      int32
}

// Dump returns the grid as plain text (lynx -dump style): the rows with
// runs of blank rows collapsed to one and trailing blanks trimmed, link
// numbers [n] after each link's text, then the numbered link list.
func (g *Grid) Dump(o DumpOptions) string {
	// link marker positions: after the last character of each link
	marks := map[int]map[int]string{} // row -> col -> markers
	var placed []placedMark
	if !o.NoNumbers {
		for i := range g.Elems {
			e := &g.Elems[i]
			if e.Kind != ElemLink || len(e.Rects) == 0 || e.Empty {
				continue // (an empty overlay link: its marker would split the text under it)
			}
			// the link's own last character: a rectangle that reaches
			// into the next line (padding, a tall icon) must not put the
			// marker into another element's text
			lr, lc := -1, -1
			fr, fc := -1, -1 // the last character of any element (fallback)
			own := int32(i + 1)
			for _, r := range e.Rects {
				for row := r.R0; row < r.R1; row++ {
					for c := r.C0; c < r.C1; c++ {
						cell := g.Cells[row*g.Cols+c]
						if cell.R == 0 || cell.R == ' ' {
							continue
						}
						if row > fr || row == fr && c > fc {
							fr, fc = row, c
						}
						if cell.Elem != own && cell.Elem != 0 {
							continue
						}
						if row > lr || row == lr && c > lc {
							lr, lc = row, c
						}
					}
				}
			}
			if lr < 0 {
				// all its text belongs to elements over or inside it (a
				// full-width overlay, a child with a role): the marker
				// still follows its text
				lr, lc = fr, fc
			}
			if lr < 0 {
				continue
			}
			if g.Cells[lr*g.Cols+lc].W == 2 {
				lc++
			}
			// never in the middle of a word: a link that ends inside one
			// (a hidden anchor over "Kijken") is marked after it
			for k := 0; k < 64 && lc+1 < g.Cols; k++ {
				nx := g.Cells[lr*g.Cols+lc+1]
				if nx.Elem != 0 && nx.Elem != own || !wordRune(g.Cells[lr*g.Cols+lc].R) || !wordRune(nx.R) {
					break
				}
				lc++
				if nx.W == 2 {
					lc++
				}
			}
			if marks[lr] == nil {
				marks[lr] = map[int]string{}
			}
			marks[lr][lc] += fmt.Sprintf("[%d]", e.N)
			placed = append(placed, placedMark{row: lr, col: lc, own: own})
		}
		g.fitBorderedButtonMarks(marks, placed)
	}
	var b strings.Builder
	blank := 0
	wrote := false
	for row := 0; row < g.Rows; row++ {
		s := g.rowWithMarks(row, marks[row])
		if s == "" {
			blank++
			continue
		}
		if wrote && blank > 0 {
			b.WriteByte('\n')
		}
		blank = 0
		wrote = true
		b.WriteString(s)
		b.WriteByte('\n')
	}
	if o.NoNumbers || o.NoReferences {
		return b.String()
	}
	var vis, hidden []string
	for i := range g.Elems {
		e := &g.Elems[i]
		if e.Kind != ElemLink {
			continue
		}
		line := fmt.Sprintf("%4d. %s\n", e.N, e.URL)
		if len(e.Rects) == 0 {
			hidden = append(hidden, line)
		} else {
			vis = append(vis, line)
		}
	}
	if len(vis) > 0 {
		b.WriteString("\nReferences\n\n")
		for _, l := range vis {
			b.WriteString(l)
		}
	}
	if len(hidden) > 0 {
		b.WriteString("\nHidden links:\n")
		for _, l := range hidden {
			b.WriteString(l)
		}
	}
	return b.String()
}

const (
	maxButtonBoxRows = 32 // max height of a bordered button box widened for [n]
	maxBoxEdgeScan   = 64 // max vertical border scan in rowWithMarks
	maxBoxNestDepth  = 32 // max nested box stack depth in rowWithMarks
)

// fitBorderedButtonMarks widens the other rows (top/bottom border and
// interior padding rows) of any single-link bordered button whose [n]
// marker would otherwise push its right border past its top and bottom
// corners. Unbordered links and multi-element cards are untouched.
func (g *Grid) fitBorderedButtonMarks(marks map[int]map[int]string, placed []placedMark) {
	type boxKey struct{ c0, rc, r0, r1 int }
	seen := map[boxKey]bool{}
	for _, pm := range placed {
		c0, rc, r0, r1, ok := g.borderedButtonBox(pm.row, pm.col, pm.own)
		if !ok {
			continue
		}
		key := boxKey{c0, rc, r0, r1}
		if seen[key] {
			continue
		}
		seen[key] = true
		mw := utf8.RuneCountInString(marks[pm.row][pm.col])
		blanks := rc - pm.col - 1
		// rowWithMarks absorbs blanks whose following cell is also blank,
		// keeping one space before │ whenever at least one blank existed.
		absorbed := max(0, blanks-1)
		extra := mw - absorbed
		if extra <= 0 {
			continue
		}
		for r := r0; r <= r1; r++ {
			if r == pm.row {
				continue
			}
			fill := ' '
			if l := g.Cells[r*g.Cols+rc].Line; l&LineLeft != 0 {
				fill = BoxRune(LineLeft | LineRight | (l & (LineDouble | LineHeavy)))
			}
			if marks[r] == nil {
				marks[r] = map[int]string{}
			}
			marks[r][rc-1] += strings.Repeat(string(fill), extra)
		}
	}
}

// borderedButtonBox reports the inclusive border coordinates [c0, rc] x
// [r0, r1] of a closed, single-link bordered box enclosing (lr, lc).
// Returns ok=false for unbordered links, table grids, or multi-element
// containers.
func (g *Grid) borderedButtonBox(lr, lc int, own int32) (c0, rc, r0, r1 int, ok bool) {
	rc = lc + 1
	for rc < g.Cols && blankCell(g.Cells[lr*g.Cols+rc]) {
		rc++
	}
	if rc >= g.Cols {
		return 0, 0, 0, 0, false
	}
	edge := g.Cells[lr*g.Cols+rc]
	if edge.R != 0 || edge.Line&(LineUp|LineDown) != (LineUp|LineDown) || edge.Line&LineRight != 0 {
		return 0, 0, 0, 0, false
	}
	// Walk up to top-right corner (┐/╮).
	r0 = lr
	for r0 > 0 && lr-r0 < maxButtonBoxRows && g.Cells[r0*g.Cols+rc].Line&LineUp != 0 {
		r0--
		c := g.Cells[r0*g.Cols+rc]
		if c.R != 0 || c.Line&LineDown == 0 || c.Line&LineRight != 0 {
			return 0, 0, 0, 0, false
		}
	}
	tr := g.Cells[r0*g.Cols+rc]
	if r0 >= lr || tr.R != 0 || tr.Line&(LineLeft|LineDown) != (LineLeft|LineDown) || tr.Line&(LineUp|LineRight) != 0 {
		return 0, 0, 0, 0, false
	}
	// Walk down to bottom-right corner (┘/╯).
	r1 = lr
	for r1+1 < g.Rows && r1-lr < maxButtonBoxRows && g.Cells[r1*g.Cols+rc].Line&LineDown != 0 {
		r1++
		c := g.Cells[r1*g.Cols+rc]
		if c.R != 0 || c.Line&LineUp == 0 || c.Line&LineRight != 0 {
			return 0, 0, 0, 0, false
		}
	}
	br := g.Cells[r1*g.Cols+rc]
	if r1 <= lr || br.R != 0 || br.Line&(LineLeft|LineUp) != (LineLeft|LineUp) || br.Line&(LineDown|LineRight) != 0 {
		return 0, 0, 0, 0, false
	}
	// Walk left along the top border to top-left corner (┌/╭).
	c0 = rc - 1
	for c0 >= 0 {
		c := g.Cells[r0*g.Cols+c0]
		if c.R != 0 || c.Line&LineRight == 0 || c.Line&LineUp != 0 {
			return 0, 0, 0, 0, false
		}
		if c.Line&LineLeft == 0 {
			break
		}
		if c.Line&LineDown != 0 {
			return 0, 0, 0, 0, false // T-junction (table header)
		}
		c0--
	}
	if c0 < 0 || c0 >= lc {
		return 0, 0, 0, 0, false
	}
	tl := g.Cells[r0*g.Cols+c0]
	if tl.Line&LineDown == 0 {
		return 0, 0, 0, 0, false
	}
	// Verify bottom-left corner (└/╰) and left/bottom border continuity.
	bl := g.Cells[r1*g.Cols+c0]
	if bl.R != 0 || bl.Line&(LineRight|LineUp) != (LineRight|LineUp) || bl.Line&(LineDown|LineLeft) != 0 {
		return 0, 0, 0, 0, false
	}
	for r := r0 + 1; r < r1; r++ {
		c := g.Cells[r*g.Cols+c0]
		if c.R != 0 || c.Line&(LineUp|LineDown) != (LineUp|LineDown) || c.Line&LineLeft != 0 {
			return 0, 0, 0, 0, false
		}
	}
	for c := c0 + 1; c < rc; c++ {
		cell := g.Cells[r1*g.Cols+c]
		if cell.R != 0 || cell.Line&(LineLeft|LineRight) != (LineLeft|LineRight) || cell.Line&(LineUp|LineDown) != 0 {
			return 0, 0, 0, 0, false
		}
	}
	// Interior must belong solely to this link (no nested boxes or other
	// elements' text, so multi-element cards stay untouched).
	for r := r0 + 1; r < r1; r++ {
		for c := c0 + 1; c < rc; c++ {
			cell := g.Cells[r*g.Cols+c]
			if cell.Line != 0 {
				return 0, 0, 0, 0, false
			}
			if cell.R != 0 && cell.R != ' ' && cell.Elem != own {
				return 0, 0, 0, 0, false
			}
		}
	}
	return c0, rc, r0, r1, true
}

// verticalBoxEdge classifies vertical border cell (c, row) as the left
// edge (+1, under ┌/╭), right edge (-1, under ┐/╮), or neither (0) of a
// closed bordered box.
func (g *Grid) verticalBoxEdge(c, row int) int {
	r := row
	for r > 0 && row-r < maxBoxEdgeScan && g.Cells[r*g.Cols+c].Line&LineUp != 0 {
		r--
		cell := g.Cells[r*g.Cols+c]
		if cell.R != 0 || cell.Line&LineDown == 0 {
			return 0
		}
	}
	top := g.Cells[r*g.Cols+c]
	if r == row || top.R != 0 || top.Line&LineUp != 0 {
		return 0
	}
	left := top.Line&LineLeft != 0
	right := top.Line&LineRight != 0
	if right && !left {
		return 1
	}
	if left && !right {
		return -1
	}
	return 0
}

// rowWithMarks is RowText with link markers inserted after the given
// columns.
func (g *Grid) rowWithMarks(row int, marks map[int]string) string {
	if len(marks) == 0 {
		return g.RowText(row)
	}
	var b strings.Builder
	debt := 0 // cells the markers pushed the rest of the row to the right
	var saved [maxBoxNestDepth]int
	depth := 0
	for c := 0; c < g.Cols; c++ {
		cell := g.Cells[row*g.Cols+c]
		if cell.R == 0 && cell.Line&(LineUp|LineDown) == (LineUp|LineDown) {
			switch g.verticalBoxEdge(c, row) {
			case 1:
				// Entering a closed box: external debt must not eat blanks
				// inside the box (which would shrink it relative to its
				// top/bottom borders).
				if depth < maxBoxNestDepth {
					saved[depth] = debt
					depth++
					debt = 0
				}
			case -1:
				if depth > 0 {
					depth--
					debt += saved[depth]
				}
			}
		}
		switch {
		case cell.R != 0 || cell.Line != 0:
			b.WriteString(g.Glyph(c, row))
		case c > 0 && g.Cells[row*g.Cols+c-1].W == 2:
		case debt > 0 && !marksAt(marks, c) && c+1 < g.Cols && blankCell(g.Cells[row*g.Cols+c+1]):
			// blank cells after a marker make up for its width, so
			// that columns and box borders further right stay aligned
			// (one blank always stays: words are not glued together)
			debt--
		default:
			b.WriteByte(' ')
		}
		if m, ok := marks[c]; ok {
			b.WriteString(m)
			debt += utf8.RuneCountInString(m)
		}
	}
	return strings.TrimRight(b.String(), " \u00a0") // (a row of no-break spaces is blank)
}

func marksAt(marks map[int]string, c int) bool {
	_, ok := marks[c]
	return ok
}

func blankCell(c Cell) bool { return c.R == 0 && c.Line == 0 }

// wordRune reports a letter or digit (not of a wide script: CJK text has
// no spaces between words, any cell is a word boundary).
func wordRune(r rune) bool {
	return r != 0 && r < 0x1100 && (unicode.IsLetter(r) || unicode.IsDigit(r))
}
