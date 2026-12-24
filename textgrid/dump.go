package textgrid

import (
	"fmt"
	"strings"
	"unicode"
)

// DumpOptions control Dump.
type DumpOptions struct {
	// NoNumbers leaves out the [n] link markers and the reference list.
	NoNumbers bool
	// NoReferences leaves out the reference list (markers stay).
	NoReferences bool
}

// Dump returns the grid as plain text (lynx -dump style): the rows with
// runs of blank rows collapsed to one and trailing blanks trimmed, link
// numbers [n] after each link's text, then the numbered link list.
func (g *Grid) Dump(o DumpOptions) string {
	// link marker positions: after the last character of each link
	marks := map[int]map[int]string{} // row -> col -> markers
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
		}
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

// rowWithMarks is RowText with link markers inserted after the given
// columns.
func (g *Grid) rowWithMarks(row int, marks map[int]string) string {
	if len(marks) == 0 {
		return g.RowText(row)
	}
	var b strings.Builder
	debt := 0 // cells the markers pushed the rest of the row to the right
	for c := 0; c < g.Cols; c++ {
		cell := g.Cells[row*g.Cols+c]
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
			debt += len(m)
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
