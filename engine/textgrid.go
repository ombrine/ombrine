package engine

import (
	"fmt"
	"math"
	"strings"
	"unicode"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/netload"
)

// Text mode (cmd/browser -text): the page is laid out by the normal
// pipeline with a user style sheet that forces every font to one monospace
// face at 16px with 16px lines, so text runs fall on a grid of
// TextCellWidth x TextCellHeight cells. The characters of each text node
// are then placed, in order, into the cells of its fragments
// (Tree.ClientRects), advancing by the monospace face's glyph advances
// (wide CJK glyphs from fallback fonts take more than one cell). Links are numbered in document order: "[n]"
// follows a link's text (shifting the rest of that row) and the URLs are
// listed after the grid. Images show their alternative text in brackets.

// TextCellHeight is the height of a text-mode cell (CSS px).
const TextCellHeight = 16.0

const textModeCSS = `* { font-family: monospace !important; font-size: 16px !important;
	line-height: 16px !important; letter-spacing: 0 !important; word-spacing: 0 !important;
	text-indent: 0 !important; font-variant: normal !important }`

const (
	textMaxRows  = 20000
	textMaxCols  = 1000
	textMaxCells = 1 << 20 // characters per grid
)

// TextCellWidth returns the advance of the monospace face at 16px (the
// width of a text-mode cell, CSS px).
func TextCellWidth(db *text.FontDB) float64 {
	if db == nil {
		db = sharedFonts()
	}
	f := db.Match([]string{"monospace"}, 400, text.StyleNormal, 100)
	w := text.Measure(f, 16, "0000000000", text.ShapeOptions{}) / 10
	if !(w > 1) || w > 64 {
		return 9.6
	}
	return w
}

// TextGrid is a document rendered as rows of character cells.
type TextGrid struct {
	Rows  []string   // trailing spaces trimmed
	Links []TextLink // numbered links in document order
}

// TextLink is a numbered link of a TextGrid.
type TextLink struct {
	N    int
	URL  string
	Text string
}

// String renders the grid followed by the link list.
func (g *TextGrid) String() string {
	var b strings.Builder
	for _, r := range g.Rows {
		b.WriteString(r)
		b.WriteByte('\n')
	}
	if len(g.Links) > 0 {
		b.WriteString("\nLinks:\n")
		for _, l := range g.Links {
			fmt.Fprintf(&b, "[%d] %s\n", l.N, l.URL)
		}
	}
	return b.String()
}

// TextGrid switches the document to text mode (monospace user sheet) and
// returns it as a character grid as wide as the viewport.
func (d *Doc) TextGrid() *TextGrid {
	ds := d.ds
	if ds == nil || ds.doc == nil || ds.res == nil {
		return &TextGrid{}
	}
	if !ds.textMode {
		ds.textMode = true
		ds.res.Engine.SetUserSheets([]*css.Stylesheet{css.ParseStylesheet(textModeCSS, "", css.OriginUser)})
		ds.res.Invalidate()
		ds.resGen++
		ds.p.dirty = true
	}
	tree := ds.layoutTree()
	g := &TextGrid{}
	if tree == nil {
		return g
	}
	cw, ch := TextCellWidth(ds.p.fonts), TextCellHeight
	cols := int(math.Ceil(ds.viewport().W/cw - 0.01))
	cols = max(1, min(cols, textMaxCols))

	grid := map[int][]rune{}
	linkOf := map[int][]int{} // row -> link number per cell (0 = none)
	maxRow := -1
	cell := func(row, col int) bool {
		if row < 0 || row >= textMaxRows || col < 0 || col >= cols {
			return false
		}
		if grid[row] == nil {
			r := make([]rune, cols)
			for i := range r {
				r[i] = ' '
			}
			grid[row] = r
			linkOf[row] = make([]int, cols)
		}
		maxRow = max(maxRow, row)
		return true
	}
	put := func(row, col int, r rune, link int) {
		if cell(row, col) {
			grid[row][col] = r
			linkOf[row][col] = link
		}
	}
	free := func(row, col, n int) bool {
		for i := 0; i < n; i++ {
			if !cell(row, col+i) || grid[row][col+i] != ' ' {
				return false
			}
		}
		return true
	}

	// links in document order
	type linkInfo struct {
		n        int
		text     []rune
		lastRow  int
		lastCol  int
		anchored bool
	}
	links := map[*dom.Node]*linkInfo{}
	var order []*dom.Node
	linkFor := func(n *dom.Node) *linkInfo {
		for a, depth := n, 0; a != nil && depth < 256; a, depth = a.Parent, depth+1 {
			if a.Type != dom.ElementNode || !(a.IsHTMLElement("a") || a.IsHTMLElement("area")) {
				continue
			}
			if _, ok := a.GetAttribute("href"); !ok {
				return nil
			}
			li := links[a]
			if li == nil {
				li = &linkInfo{n: len(order) + 1, lastRow: -1}
				links[a] = li
				order = append(order, a)
			}
			return li
		}
		return nil
	}

	face := ds.p.fonts.Match([]string{"monospace"}, 400, text.StyleNormal, 100)
	advCache := map[rune]float64{}
	advance := func(r rune) float64 {
		if a, ok := advCache[r]; ok {
			return a
		}
		a := text.Measure(face, 16, string(r), text.ShapeOptions{})
		if !(a >= 0) || a > 8*cw {
			a = cw
		}
		advCache[r] = a
		return a
	}
	chars := 0
	ds.doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode && n.Namespace == dom.NamespaceSVG {
			return false // drawings: no text cells
		}
		if n.Type != dom.TextNode || chars > textMaxCells {
			return true
		}
		rects := tree.ClientRects(n)
		if len(rects) == 0 {
			return true
		}
		seq := renderedText(n, ds.res.Style(n))
		chars += len(seq)
		// characters the layout dropped (collapsible spaces at line
		// starts and ends): seq is wider than the fragments
		sumAdv, sumW := 0.0, 0.0
		for _, r := range seq {
			sumAdv += advance(r)
		}
		for _, r := range rects {
			sumW += r.W()
		}
		excess := int(math.Round((sumAdv - sumW) / cw))
		li := linkFor(n)
		i := 0
		for k, r := range rects {
			// a space dropped at each line break; at the start of the
			// first fragment only when there is more to drop than that
			// (a collapsible space at the start of a line)
			if k > 0 || excess > len(rects)-1 {
				for excess > 0 && i < len(seq) && seq[i] == ' ' {
					i++
					excess--
				}
			}
			row := int(math.Floor((r.Min.Y + r.Max.Y) / 2 / ch))
			acc := 0.0
			for i < len(seq) {
				a := advance(seq[i])
				if a == 0 {
					i++ // combining mark: part of the previous cell
					continue
				}
				if acc+a > r.W()+cw/2 {
					break
				}
				col := int(math.Round((r.Min.X + acc) / cw))
				link := 0
				if li != nil {
					link = li.n
					li.text = append(li.text, seq[i])
					if row > li.lastRow || row == li.lastRow && col > li.lastCol {
						li.lastRow, li.lastCol = row, col
					}
				}
				put(row, col, seq[i], link)
				acc += a
				i++
			}
		}
		return true
	})

	// images: [alt]
	ds.doc.Walk(func(n *dom.Node) bool {
		if n.Type != dom.ElementNode {
			return true
		}
		if n.IsHTMLElement("img") {
			alt, _ := n.GetAttribute("alt")
			alt = strings.TrimSpace(alt)
			if alt == "" {
				return false
			}
			bb, ok := tree.BorderBox(n)
			if !ok || bb.Empty() {
				return false
			}
			label := []rune("[" + alt + "]")
			row := int(math.Floor((bb.Min.Y + math.Min(bb.H(), ch)/2) / ch))
			col := int(math.Round(bb.Min.X / cw))
			if len(label) > cols-col {
				label = label[:max(0, cols-col)]
			}
			if free(row, col, len(label)) {
				link := 0
				if li := linkFor(n); li != nil {
					link = li.n
					li.text = append(li.text, label...)
					if row > li.lastRow || row == li.lastRow && col+len(label)-1 > li.lastCol {
						li.lastRow, li.lastCol = row, col+len(label)-1
					}
				}
				for i, r := range label {
					put(row, col+i, r, link)
				}
			}
			return false
		}
		return true
	})

	// link numbers are inserted after the link's last cell (that row's
	// later cells shift right, eating trailing blanks first)
	ins := map[int]map[int]string{}
	for _, a := range order {
		li := links[a]
		if li.lastRow < 0 {
			continue
		}
		if ins[li.lastRow] == nil {
			ins[li.lastRow] = map[int]string{}
		}
		ins[li.lastRow][li.lastCol] += fmt.Sprintf("[%d]", li.n)
	}
	for row, m := range ins {
		r := grid[row]
		var out []rune
		for c, x := range r {
			out = append(out, x)
			if l, ok := m[c]; ok {
				out = append(out, []rune(l)...)
			}
		}
		for len(out) > cols && out[len(out)-1] == ' ' {
			out = out[:len(out)-1]
		}
		grid[row] = out
	}
	for _, a := range order {
		li := links[a]
		href, _ := a.GetAttribute("href")
		u := strings.TrimSpace(href)
		if base := ds.doc.BaseURL(); base != nil {
			if pu, err := netload.Resolve(base, u); err == nil {
				u = pu.String()
			}
		}
		g.Links = append(g.Links, TextLink{N: li.n, URL: u, Text: strings.TrimSpace(string(li.text))})
	}

	// rows, with runs of blank rows collapsed to one
	blank := 0
	for row := 0; row <= maxRow; row++ {
		s := ""
		if r := grid[row]; r != nil {
			s = strings.TrimRight(string(r), " ")
		}
		if s == "" {
			blank++
			if blank > 1 || len(g.Rows) == 0 {
				continue
			}
		} else {
			blank = 0
		}
		g.Rows = append(g.Rows, s)
	}
	for len(g.Rows) > 0 && g.Rows[len(g.Rows)-1] == "" {
		g.Rows = g.Rows[:len(g.Rows)-1]
	}
	return g
}

// renderedText returns the characters of text node n as rendered with
// style cs: white space collapsed (unless preserved), tabs and newlines
// as spaces, text-transform upper/lowercase applied, unprintable
// characters as U+FFFD.
func renderedText(n *dom.Node, cs *css.ComputedStyle) []rune {
	collapse := true
	if cs != nil {
		switch cs.WhiteSpace() {
		case css.WhiteSpacePre, css.WhiteSpacePreWrap, css.WhiteSpaceBreakSpaces:
			collapse = false
		}
	}
	data := n.Data
	if cs != nil {
		switch cs.TextTransform {
		case css.TextTransformUppercase:
			data = strings.ToUpper(data)
		case css.TextTransformLowercase:
			data = strings.ToLower(data)
		}
	}
	out := make([]rune, 0, len(data))
	space := false
	for _, r := range data {
		if unicode.IsSpace(r) {
			if collapse && space {
				continue
			}
			space = true
			if !collapse && r == '\n' {
				continue // preserved line break: the next fragment starts a line
			}
			out = append(out, ' ')
			continue
		}
		space = false
		if !unicode.IsPrint(r) {
			if unicode.Is(unicode.Mn, r) || r == 0x200d || r == 0xfe0f {
				continue // combining marks and joiners take no cell
			}
			r = 0xfffd
		}
		out = append(out, r)
	}
	return out
}
