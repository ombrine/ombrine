package tui

import (
	"strings"
	"unicode"

	"browser/internal/i18n"
	"browser/textgrid"
)

// search is find-in-page over the grid's rows (case-insensitive;
// matches do not span rows).
type search struct {
	query   string
	dir     int
	active  bool
	matches []match
	idx     int // current match (-1: none)
}

type match struct{ row, c0, c1 int }

const maxMatches = 10000

// find recomputes the matches of the query in g.
func (s *search) find(g *textgrid.Grid) {
	s.matches = s.matches[:0]
	q := []rune(strings.ToLower(s.query))
	if len(q) == 0 || g == nil {
		return
	}
	for row := 0; row < g.Rows && len(s.matches) < maxMatches; row++ {
		// the row's characters with their columns
		var rs []rune
		var cols []int
		for c := 0; c < g.Cols; c++ {
			cell := g.Cells[row*g.Cols+c]
			switch {
			case cell.R != 0:
				rs = append(rs, unicode.ToLower(cell.R))
				cols = append(cols, c)
			case cell.W == 0 && c > 0 && g.Cells[row*g.Cols+c-1].W == 2:
			default:
				rs = append(rs, ' ')
				cols = append(cols, c)
			}
		}
		for i := 0; i+len(q) <= len(rs); i++ {
			ok := true
			for k, r := range q {
				if rs[i+k] != r {
					ok = false
					break
				}
			}
			if ok {
				last := cols[i+len(q)-1]
				end := last + 1
				if g.Cells[row*g.Cols+last].W == 2 {
					end++
				}
				s.matches = append(s.matches, match{row, cols[i], end})
				i += len(q) - 1
				if len(s.matches) >= maxMatches {
					break
				}
			}
		}
	}
}

func (a *app) startSearch(q string, dir int) {
	if q == "" {
		return
	}
	a.search.query, a.search.dir, a.search.active = q, dir, true
	a.search.find(a.grid)
	a.search.idx = -1
	a.nextMatch(dir)
}

// nextMatch goes to the next match after (dir 1) or before the top of
// the screen / the current match.
func (a *app) nextMatch(dir int) {
	s := &a.search
	if s.query == "" {
		a.setStatus(i18n.T("tui.search.none", "no search (/ to search)"), true)
		return
	}
	if !s.active {
		s.active = true
		s.find(a.grid)
	}
	if dir == 0 {
		dir = 1
	}
	if len(s.matches) == 0 {
		a.setStatus(i18n.T("tui.search.not_found", "not found: {query}", "query", s.query), true)
		return
	}
	n := len(s.matches)
	i := -1
	if s.idx >= 0 && s.idx < n {
		i = (s.idx + dir + n) % n
	} else if dir > 0 {
		for k, m := range s.matches {
			if m.row >= a.top {
				i = k
				break
			}
		}
		if i < 0 {
			i = 0
		}
	} else {
		for k := n - 1; k >= 0; k-- {
			if s.matches[k].row < a.top+a.pageRows() {
				i = k
				break
			}
		}
		if i < 0 {
			i = n - 1
		}
	}
	s.idx = i
	m := s.matches[i]
	if m.row < a.top || m.row >= a.top+a.pageRows() {
		a.scrollTo(m.row - a.pageRows()/3)
	}
	if m.c0 < a.left || m.c1 > a.left+a.cols {
		a.left = max(0, m.c0-a.cols/4)
		a.clampScroll()
	}
	// the element under the match becomes current
	if a.grid != nil {
		if e := int(a.grid.At(m.c0, m.row).Elem) - 1; e >= 0 {
			a.setCur(e)
		} else if a.cur >= 0 && !a.visible(a.cur) {
			a.firstVisible(1)
		}
	}
	a.status = ""
}

// matchAt reports whether grid cell (c, row) is in a match (current
// reports the current match).
func (s *search) matchAt(c, row int) (in, current bool) {
	if len(s.matches) == 0 {
		return false, false
	}
	// binary search on row
	lo, hi := 0, len(s.matches)
	for lo < hi {
		m := (lo + hi) / 2
		if s.matches[m].row < row {
			lo = m + 1
		} else {
			hi = m
		}
	}
	for k := lo; k < len(s.matches) && s.matches[k].row == row; k++ {
		if m := s.matches[k]; c >= m.c0 && c < m.c1 {
			return true, k == s.idx
		}
	}
	return false, false
}
