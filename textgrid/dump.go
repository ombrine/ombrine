package textgrid

import (
	"fmt"
	"strings"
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
			if e.Kind != ElemLink || len(e.Rects) == 0 {
				continue
			}
			lr, lc := -1, -1
			for _, r := range e.Rects {
				for row := r.R0; row < r.R1; row++ {
					for c := r.C0; c < r.C1; c++ {
						cell := g.Cells[row*g.Cols+c]
						if cell.R == 0 || cell.R == ' ' {
							continue
						}
						if row > lr || row == lr && c > lc {
							lr, lc = row, c
						}
					}
				}
			}
			if lr < 0 {
				continue
			}
			if g.Cells[lr*g.Cols+lc].W == 2 {
				lc++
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
	for c := 0; c < g.Cols; c++ {
		cell := g.Cells[row*g.Cols+c]
		switch {
		case cell.R != 0 || cell.Line != 0:
			b.WriteString(g.Glyph(c, row))
		case c > 0 && g.Cells[row*g.Cols+c-1].W == 2:
		default:
			b.WriteByte(' ')
		}
		if m, ok := marks[c]; ok {
			b.WriteString(m)
		}
	}
	return strings.TrimRight(b.String(), " ")
}
