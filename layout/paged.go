package layout

// Paged media (printing): block fragmentation of a laid-out tree into
// pages (CSS Fragmentation 3, CSS Paged Media 3).
//
// The document is laid out once, as a single column of the page area's
// width (print media, viewport = the first page's area). Paginate then
// walks the box tree in layout order and inserts vertical struts so that
// no unbreakable piece (a line box, a monolithic box, a box with
// break-inside: avoid that fits on a page) straddles a page boundary, forced breaks
// (break-before/after: page, left, right) start a new page, and orphans
// and widows are honored. A strut moves the piece and everything after it
// in its flow down to the next page; the boxes containing it grow by the
// strut, so their backgrounds and borders continue to the end of the page
// (box-decoration-break: slice). Parallel flows (table cells of a row,
// flex and grid items side by side, floats beside lines) are fragmented
// independently; the content after them starts below the tallest.
//
// The paginated tree is one tall column in which page i occupies
// [Pages[i].Top, Pages[i].Top+Pages[i].H). PaintPage paints one page:
// the column clipped to that range, position: fixed boxes once per page
// (relative to the page area), and the repeated table headers and footers
// of tables that continue across the page boundary.
//
// The tree must be a fresh layout used for printing only: pagination
// moves its boxes in place.

import (
	"container/heap"
	"fmt"
	"math"
	"runtime/debug"

	"browser/css"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout/table"
)

type tableSeg = table.BorderSegment

const (
	// maxPages bounds the pages of a document (hostile heights).
	maxPages = 5000
	// pageEps absorbs rounding in boundary tests.
	pageEps = 0.01
)

// PageOptions configures Paginate.
type PageOptions struct {
	// PageHeight returns the height of the page area of page i (CSS px,
	// in the tree's units). nil or values < 1 use the viewport height.
	PageHeight func(i int) float64
	// Backgrounds paints background colors and images (print
	// "background graphics"); without it only boxes with
	// print-color-adjust: exact keep theirs, and text too light to read
	// on white paper is darkened, as in Chromium.
	Backgrounds bool
}

// Page is one page of a Pagination.
type Page struct {
	Top, H float64 // the page's range in the paginated tree
	Blank  bool    // left empty by a left/right forced break
}

// Pagination is the result of Paginate.
type Pagination struct {
	Pages         []Page
	repeats       []pageRepeat
	repeatsByPage map[int][]pageRepeat
	repeatSel     map[*Box][]bool
	opts          PageOptions
}

// pageRepeat is a table header or footer group painted again on a page
// (a table that continues across the page boundary).
type pageRepeat struct {
	box  *Box
	page int
	y    float64 // top of the copy in the paginated tree
}

// Paginate fragments t into pages. It moves boxes: t must be a tree laid
// out for printing that nothing else uses.
func (t *Tree) Paginate(o PageOptions) (pg *Pagination) {
	pg = &Pagination{opts: o}
	if t == nil || t.Root == nil {
		pg.Pages = []Page{{Top: 0, H: t.pageH(o, 0)}}
		return pg
	}
	defer func() {
		if e := recover(); e != nil {
			// never let a pagination bug take down the browser: print
			// what we have (the tree may be partially moved)
			t.err = fmt.Errorf("paginate panic: %v\n%s", e, debug.Stack())
			if len(pg.Pages) == 0 {
				pg.Pages = []Page{{Top: 0, H: t.pageH(o, 0)}}
			}
		}
	}()
	p := &paginator{t: t, opts: o, budget: 2000000, consumed: map[*Box]bool{}, trailing: map[*Box]css.BreakValue{}}
	p.tops = []float64{0}
	// position: fixed boxes stay where they are relative to the page
	// area: remember their positions before boxes move
	fixed := map[*Box]float64{}
	walkBoxes(t.Root, func(b *Box) bool {
		if b.fixed && b.abspos && absCB(b) == nil {
			fixed[b] = b.ay
		}
		return true
	})
	root := t.Root
	g := p.flow(root, root.Y, 0)
	root.H += g
	// the trailing margins of the last blocks are truncated at the end of
	// the content (no page for a paragraph's margin-bottom alone), as in
	// Chromium
	p.note(contentEnd(root, root.Y, 0))
	// fixed boxes: back to their place relative to the (moved) parent
	for b, ay := range fixed {
		py := 0.0
		for q := b.Parent; q != nil; q = q.Parent {
			py += q.Y
		}
		b.Y = ay - py
	}
	// pages up to the end of the content
	last := p.pageAt(math.Max(0, p.bottom-pageEps))
	if p.lastForced > last {
		last = p.lastForced
	}
	for i := 0; i <= last && i < maxPages; i++ {
		pg.Pages = append(pg.Pages, Page{Top: p.top(i), H: p.top(i+1) - p.top(i), Blank: p.blank[i]})
	}
	pg.repeats = p.repeats
	// geometry changed: overflow, positions and the display list
	walkBoxes(root, func(b *Box) bool { b.amade = 0; return true })
	t.computeOverflow()
	t.dl, t.dlLazy = nil, false
	t.buildDisplayList()
	t.print = &printState{backgrounds: o.Backgrounds}
	return pg
}

// contentEnd returns the bottom of b (its border box at top) without the
// trailing margins of its last in-flow blocks held inside it: its
// border-box bottom when it has a bottom border or padding, a specified
// height or min-height, line boxes, no in-flow kids, or is not a plain
// block.
func contentEnd(b *Box, top float64, depth int) float64 {
	full := top + b.H
	cs := b.Style
	if depth > 64 || cs == nil || b.kind != kindBlock || len(b.lines) > 0 || b.border.Bottom > 0 || b.padding.Bottom > 0 ||
		!cs.Height.IsAuto() || !(cs.MinHeight.IsAuto() || cs.MinHeight.IsZero()) {
		return full
	}
	end, found := top, false
	for i, c := range b.Kids {
		if i > 4096 {
			return full
		}
		if c.abspos || c.kind == kindMarker {
			continue
		}
		found = true
		end = math.Max(end, contentEnd(c, top+c.Y, depth+1))
	}
	if !found {
		return full
	}
	return math.Min(end, full)
}

// printState is set on trees painted for print.
type printState struct {
	backgrounds bool
}

// skipBackground reports whether painting for print omits the background
// of style cs.
func (t *Tree) skipBackground(cs *css.ComputedStyle) bool {
	return t.print != nil && !t.print.backgrounds && cs.PrintColorAdjust != css.PrintColorAdjustExact
}

// printTextColor darkens text colors too light for white paper when
// backgrounds are not printed (Blink's TextColorForWhiteBackground).
func (t *Tree) printTextColor(col css.Color, cs *css.ComputedStyle) css.Color {
	if !t.skipBackground(cs) {
		return col
	}
	dr, dg, db := 255-int(col.R), 255-int(col.G), 255-int(col.B)
	if dr*dr+dg*dg+db*db > 65025 {
		return col
	}
	// Color::Dark(): a darker color of the same hue
	r, g, b := float64(col.R)/255, float64(col.G)/255, float64(col.B)/255
	v := math.Max(r, math.Max(g, b))
	mul := 0.0
	if v > 0 {
		mul = math.Max(0, (v-0.33)/v)
	}
	return css.Color{R: uint8(r*mul*255 + 0.5), G: uint8(g*mul*255 + 0.5), B: uint8(b*mul*255 + 0.5), A: col.A}
}

func (t *Tree) pageH(o PageOptions, i int) float64 {
	h := 0.0
	if o.PageHeight != nil {
		h = o.PageHeight(i)
	}
	if !(h >= 1) || math.IsInf(h, 0) {
		if t != nil {
			h = t.vp.H
		}
		if !(h >= 1) {
			h = 1000
		}
	}
	return math.Min(h, 1e6)
}

// PaintPage paints page i of pg with the page area's top-left at the
// user-space origin, clipped to the page area of width w.
func (t *Tree) PaintPage(c *gfx.Canvas, pg *Pagination, i int, w float64) {
	if t == nil || c == nil || pg == nil || i < 0 || i >= len(pg.Pages) || t.displayList() == nil {
		return
	}
	pp := pg.Pages[i]
	if pp.Blank {
		return
	}
	area := geom.RectXYWH(0, 0, w, pp.H)
	c.Save()
	defer c.Restore()
	c.ClipRect(area)
	// position: fixed boxes are painted relative to the page area: the
	// viewport "scrolled" to the page
	sx, sy := t.scrollX, t.scrollY
	t.scrollX, t.scrollY = 0, pp.Top
	defer func() { t.scrollX, t.scrollY = sx, sy }()
	c.Save()
	c.Translate(0, -pp.Top)
	dirty := geom.RectXYWH(-1e6, pp.Top, 2e6+w, pp.H)
	t.Paint(c, dirty)
	c.Restore()
	// repeated table headers and footers
	if len(pg.repeats) > 0 && pg.repeatsByPage == nil {
		pg.repeatsByPage = make(map[int][]pageRepeat, len(pg.Pages))
		for _, r := range pg.repeats {
			pg.repeatsByPage[r.page] = append(pg.repeatsByPage[r.page], r)
		}
	}
	for _, r := range pg.repeatsByPage[i] {
		if pg.repeatSel == nil {
			pg.repeatSel = map[*Box][]bool{}
		}
		sel, ok := pg.repeatSel[r.box]
		if !ok {
			sel = make([]bool, len(t.dl.items))
			anyItem := false
			for k := range t.dl.items {
				if b := t.dl.items[k].box; b != nil && (b == r.box || isDescendant(b, r.box)) {
					sel[k] = true
					anyItem = true
				}
			}
			if !anyItem {
				sel = nil
			}
			pg.repeatSel[r.box] = sel
		}
		if sel == nil {
			continue
		}
		c.Save()
		dy := r.y - r.box.ay
		c.Translate(0, -pp.Top+dy)
		t.paintLayer(c, geom.RectXYWH(-1e6, r.box.ay, 2e6+w, r.box.H), 0, len(t.dl.items), sel, true)
		if tbl := r.box.Parent; tbl != nil && tbl.kind == kindTable {
			t.paintTableBordersIn(c, tbl, r.box.Y, r.box.Y+r.box.H, 0)
		}
		c.Restore()
	}
}

// ---------------------------------------------------------------------------
// The paginator

type paginator struct {
	t        *Tree
	opts     PageOptions
	tops     []float64 // tops[i]: top of page i (len: pages known + 1)
	blank    map[int]bool
	repeats  []pageRepeat
	tables   []*pgTable
	consumed map[*Box]bool           // forced breaks already applied by an ancestor
	trailing map[*Box]css.BreakValue // forced break-after values that reached the end of a box
	budget   int
	bottom   float64 // lowest content edge seen (paginated coordinates)
	// lastForced is the page a trailing forced break moved to (a break
	// at the very end makes no page: Chromium drops it)
	lastForced int
}

// pgTable is a table being fragmented: its repeated header and footer.
type pgTable struct {
	head, foot   *Box
	headH, footH float64
	inBody       bool
	headPages    map[int]bool
	footPages    map[int]bool
}

func (p *paginator) top(i int) float64 {
	if i < 0 {
		return 0
	}
	for len(p.tops) <= i+1 && len(p.tops) <= maxPages+1 {
		k := len(p.tops) - 1
		p.tops = append(p.tops, p.tops[k]+p.t.pageH(p.opts, k))
	}
	if i >= len(p.tops) {
		return p.tops[len(p.tops)-1] + float64(i-len(p.tops)+1)*p.t.pageH(p.opts, maxPages)
	}
	return p.tops[i]
}

// pageAt returns the page containing y.
func (p *paginator) pageAt(y float64) int {
	if !(y > 0) {
		return 0
	}
	// extend as needed (bounded), then binary search
	for p.top(len(p.tops)-1) <= y && len(p.tops) <= maxPages+1 {
		p.top(len(p.tops))
	}
	lo, hi := 0, len(p.tops)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if p.tops[mid] <= y {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo > maxPages {
		lo = maxPages
	}
	return lo
}

func (p *paginator) pageHeight(i int) float64 { return p.top(i+1) - p.top(i) }

func (p *paginator) note(y float64) {
	if y > p.bottom && !math.IsInf(y, 0) {
		p.bottom = y
	}
}

// table returns the innermost table whose body is being fragmented.
func (p *paginator) table() *pgTable {
	if n := len(p.tables); n > 0 && p.tables[n-1].inBody {
		return p.tables[n-1]
	}
	return nil
}

// limit is the lowest y content may reach on page k (the repeated footer
// of a table being fragmented takes the bottom).
func (p *paginator) limit(k int) float64 {
	l := p.top(k + 1)
	if tb := p.table(); tb != nil {
		l -= tb.footH
	}
	return l
}

// start is where content resumes on page k after a break (below the
// repeated header of a table being fragmented).
func (p *paginator) start(k int) float64 {
	s := p.top(k)
	if tb := p.table(); tb != nil {
		s += tb.headH
	}
	return s
}

// room is the height available for content on a fresh page k.
func (p *paginator) room(k int) float64 { return p.limit(k) - p.start(k) }

// zone returns how far y lies inside the zone of a repeated table
// header at the top of its page (0 outside).
func (p *paginator) zone(y float64) float64 {
	k := p.pageAt(y)
	if k == 0 || p.table() == nil {
		return 0
	}
	if st := p.start(k); y < st-pageEps && y >= p.top(k)-pageEps {
		return st - y
	}
	return 0
}

// needsBreak reports whether a piece of height h at y (outside header
// zones) crosses the end of its page and moving it to the next page
// helps: it fits there and is not already first on its page.
func (p *paginator) needsBreak(y, h float64) bool {
	k := p.pageAt(y)
	if k+1 >= maxPages {
		return false
	}
	return !(y+h <= p.limit(k)+pageEps || y <= p.start(k)+pageEps || h > p.room(k+1)+pageEps)
}

// startPush reports whether box c (kid of parent) at ct, about to be
// fragmented, moves to the next page as a whole because the content at
// its start does not fit on this page (a break between a box's top and
// its first content is only taken when nothing better exists: CSS
// Fragmentation 3 §4.4, Chromium breaks before the box).
func (p *paginator) startPush(c, parent *Box, ct float64) bool {
	k := p.pageAt(ct)
	if k+1 >= maxPages || ct <= p.start(k)+pageEps {
		return false
	}
	fc := p.firstChunk(c, parent, 0)
	return ct+fc > p.limit(k)+pageEps && fc <= p.room(k+1)+pageEps
}

// firstChunk is the height from the top of b that cannot be separated
// from it: up to the end of its first piece (its orphans lines, its
// first monolithic kid, the first pieces of the cells of a row or of the
// items of a first flex or grid line).
func (p *paginator) firstChunk(b, parent *Box, depth int) float64 {
	if depth > 64 || hardMonolithic(b) || p.unbreakable(b, parent) {
		return b.H
	}
	if n := len(b.lines); n > 0 {
		ln := b.lines[min(n, max(1, b.Style.Orphans))-1]
		return ln.y + ln.h
	}
	inline := b.kind == kindRow || b.kind == kindGrid ||
		b.kind == kindFlex && b.Style.FlexDirection != css.FlexDirectionColumn && b.Style.FlexDirection != css.FlexDirectionColumnReverse
	top := math.Inf(1)
	for _, c := range b.Kids {
		if !c.abspos && c.kind != kindMarker && c.kind != kindColGroup && c.kind != kindCol {
			top = math.Min(top, c.Y)
		}
	}
	if math.IsInf(top, 1) {
		return 0 // no in-flow content: breakable anywhere
	}
	fc := 0.0
	for i, c := range b.Kids {
		if i > 4096 {
			break
		}
		if c.abspos || c.kind == kindMarker || c.kind == kindColGroup || c.kind == kindCol || c.Y > top+pageEps {
			continue
		}
		fc = math.Max(fc, c.Y+p.firstChunk(c, b, depth+1))
		if !inline {
			break
		}
	}
	return fc
}

// tooTall reports whether a box of height h at y (not first on its page)
// is taller than a fresh page and crosses the end of its page.
func (p *paginator) tooTall(y, h float64) bool {
	k := p.pageAt(y)
	return k+1 < maxPages && y > p.start(k)+pageEps && y+h > p.limit(k)+pageEps && h > p.room(k+1)+pageEps
}

// strut returns how far a piece of height h at y must move: below the
// repeated header when it starts inside one, and to the start of the
// next page when needsBreak.
func (p *paginator) strut(y, h float64) float64 {
	d := p.zone(y)
	if d > 0 {
		p.repeat(p.table(), p.pageAt(y)-1)
	}
	if p.needsBreak(y+d, h) {
		d += p.pushTo(y + d)
	}
	return d
}

// pushTo returns the strut that moves content at y to the start of the
// next page, recording the repeated table parts.
func (p *paginator) pushTo(y float64) float64 {
	k := p.pageAt(y)
	if k+1 >= maxPages {
		return 0
	}
	if tb := p.table(); tb != nil {
		p.repeat(tb, k)
	}
	return p.start(k+1) - y
}

func (p *paginator) repeat(tb *pgTable, k int) {
	if tb.foot != nil && !tb.footPages[k] {
		tb.footPages[k] = true
		p.repeats = append(p.repeats, pageRepeat{box: tb.foot, page: k, y: p.top(k+1) - tb.footH})
	}
	if tb.head != nil && !tb.headPages[k+1] {
		tb.headPages[k+1] = true
		p.repeats = append(p.repeats, pageRepeat{box: tb.head, page: k + 1, y: p.top(k + 1)})
	}
}

// isForced reports break values that force a page break.
func isForced(v css.BreakValue) bool {
	switch v {
	case css.BreakValuePage, css.BreakValueAlways, css.BreakValueAll, css.BreakValueLeft, css.BreakValueRight,
		css.BreakValueRecto, css.BreakValueVerso:
		return true
	}
	return false
}

func isAvoid(v css.BreakValue) bool {
	return v == css.BreakValueAvoid || v == css.BreakValueAvoidPage
}

// blankPages: left/right breaks insert a blank page to reach the wanted
// side, as css-break-3 says. Off: Chromium (156) prints no blank pages
// for them (they act as page breaks).
const blankPages = false

// forcedBreak returns the strut a forced break of value v before content
// at y needs (0 at the very start of the document or of a page).
func (p *paginator) forcedBreak(y float64, v css.BreakValue) float64 {
	k := p.pageAt(y)
	if k >= maxPages {
		return 0
	}
	target := k + 1
	if y <= p.top(k)+pageEps {
		if k == 0 && y <= pageEps {
			// before any content: a left/right break may still need a
			// blank first page
			target = 0
		} else {
			target = k
		}
	}
	// left/right: page i is a right (recto) page when i is even (LTR,
	// the first page is a right page)
	want := -1
	switch v {
	case css.BreakValueRight, css.BreakValueRecto:
		want = 0
	case css.BreakValueLeft, css.BreakValueVerso:
		want = 1
	}
	if blankPages && want >= 0 && target%2 != want {
		if p.blank == nil {
			p.blank = map[int]bool{}
		}
		p.blank[target] = true
		target++
	}
	if target >= maxPages {
		return 0
	}
	if target > p.lastForced {
		p.lastForced = target
	}
	return math.Max(0, p.top(target)-y)
}

// unbreakable reports whether kid b of parent avoids breaks inside it
// (it then moves as a whole when it fits on a page: piece).
func (p *paginator) unbreakable(b *Box, parent *Box) bool {
	if b.kind == kindText || b.kind == kindInline {
		return true
	}
	if b.vert != vertNone || b.mc() != nil || b.repl != nil || b.kind == kindReplaced {
		return true
	}
	if hasTransform(b.Style) {
		return true
	}
	// (scroll containers fragment when printing, as in Chromium)
	if isAvoid(b.Style.BreakInside) {
		return true
	}
	// table rows, flex and grid items fragment (each cell or item on
	// its own, the row growing to the tallest), as Chromium's; repeated
	// header and footer groups do not
	switch b.kind {
	case kindColGroup, kindCol:
		return true
	case kindRowGroup:
		d := b.Style.Display.Inner
		if d == css.DisplayTableHeaderGroup || d == css.DisplayTableFooterGroup {
			return true
		}
	}
	return false
}

// hardMonolithic reports boxes that are never fragmented, even when
// taller than a page (they are sliced): replaced elements, transformed
// boxes, vertical writing-mode roots, multicol containers (their content
// was moved into columns). An empty block is not: its height is
// fragmented where the page ends, as in Chromium (a 250px ad slot near
// the end of a page does not leave the rest of the page blank).
func hardMonolithic(b *Box) bool {
	return b.vert != vertNone || b.mc() != nil || b.repl != nil || b.kind == kindReplaced || hasTransform(b.Style)
}

// piece reports whether kid c of parent, at ct, moves as a whole: it is
// unbreakable and fits on a page (an unbreakable box taller than a page
// is fragmented after all, unless hard monolithic: Chromium likewise
// breaks inside rows, items and break-inside: avoid boxes that cannot
// fit).
func (p *paginator) piece(c, parent *Box, ct float64) bool {
	if hardMonolithic(c) {
		return true
	}
	if !p.unbreakable(c, parent) {
		return false
	}
	k := p.pageAt(ct)
	return c.H <= p.room(k+1)+pageEps
}

// flowItem is a kid (box or line) of a container being fragmented.
type flowItem struct {
	top, bot float64 // relative to the container, before moving
	box      *Box
	line     *lineBox
	idx      int // original order
}

// endHeap orders processed items by their bottom.
type endHeap []endEntry

type endEntry struct {
	bot, shift float64
	// solo: an in-flow block alone in its band (nothing beside it); its
	// end shift is the one of the content after it, even when lower
	// (margin truncation moved it up)
	solo bool
}

func (h endHeap) Len() int           { return len(h) }
func (h endHeap) Less(i, j int) bool { return h[i].bot < h[j].bot }
func (h endHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *endHeap) Push(x any)        { *h = append(*h, x.(endEntry)) }
func (h *endHeap) Pop() any {
	old := *h
	e := old[len(old)-1]
	*h = old[:len(old)-1]
	return e
}

// flow fragments b's content, b's border box being at y (paginated
// coordinates). It moves b's kids and lines and returns how much b
// grows.
func (p *paginator) flow(b *Box, y float64, depth int) float64 {
	p.budget--
	if depth > maxBoxDepth || p.budget < 0 {
		p.note(y + b.H)
		return 0
	}
	var tb *pgTable
	if b.kind == kindTable {
		tb = p.tableCtx(b)
		p.tables = append(p.tables, tb)
		defer func() { p.tables = p.tables[:len(p.tables)-1] }()
		if tr := b.tableRes(); tr != nil && len(tr.res.Borders) > 0 {
			// collapsed borders are segments in the table's coordinates:
			// they follow the rows once these have moved
			rows := tableRows(b)
			defer func() { remapTableBorders(b, rows) }()
		}
	}
	if len(b.lines) > 0 {
		return p.flowLines(b, y, depth)
	}
	items := make([]flowItem, 0, len(b.Kids))
	for i, c := range b.Kids {
		if c.kind == kindColGroup || c.kind == kindCol {
			continue
		}
		items = append(items, flowItem{top: c.Y, bot: c.Y + c.H, box: c, idx: i})
	}
	sortItems(items)
	// block flow: forced breaks and break avoidance between siblings
	blockFlow := b.kind == kindBlock || b.kind == kindCell || b.kind == kindTableWrapper ||
		b.kind == kindFlex && (b.Style.FlexDirection == css.FlexDirectionColumn || b.Style.FlexDirection == css.FlexDirectionColumnReverse)
	h := &endHeap{}
	running := 0.0 // max end shift of the items wholly above
	grow := 0.0
	var forceAfter css.BreakValue
	var prev *Box      // previous in-flow block sibling
	prevWhole := false // it lies on one page, unbroken
	firstShift, haveFirst := 0.0, false
	for _, it := range items {
		c := it.box
		for h.Len() > 0 && (*h)[0].bot <= it.top+pageEps {
			e := heap.Pop(h).(endEntry)
			if e.solo {
				running = e.shift
			} else {
				running = math.Max(running, e.shift)
			}
		}
		s := running
		solo := h.Len() == 0
		if c.abspos {
			if !(c.fixed && absCB(c) == nil) {
				c.Y += s
			}
			continue
		}
		if c.kind == kindMarker {
			c.Y += s
			continue
		}
		ct := y + c.Y + s
		inFlow := blockFlow && c.float == css.FloatNone
		solo = solo && inFlow
		if tb != nil && c.kind == kindRowGroup {
			tb.inBody = c != tb.head && c != tb.foot
		}
		// forced breaks (break-after of the previous sibling, our own
		// break-before, and the first child's propagated to us)
		if inFlow {
			v := css.BreakValueAuto
			if isForced(forceAfter) {
				v = forceAfter
			}
			if bb := p.breakBefore(c); isForced(bb) {
				v = bb
			}
			if isForced(v) {
				// the margin after a forced break is kept (unless it
				// collapsed through the parent)
				mt := math.Min(math.Max(c.margin.Top, 0), math.Max(0, it.top))
				d := p.forcedBreak(ct-mt, v)
				s += d
				ct += d
			} else if solo && prev != nil && b.kind != kindFlex {
				ct, s = p.truncateMargin(prev, y, ct, s)
			}
			forceAfter = css.BreakValueAuto
		}
		if p.piece(c, b, ct) {
			if z := p.zone(ct); z > 0 {
				d := p.strut(ct, 0)
				s += d
				ct += d
			}
			if p.tooTall(ct, c.H) {
				// a monolithic box taller than a page starts on a new
				// page (then is sliced), as in Chromium
				d := p.pushTo(ct)
				s += d
				ct += d
			} else if p.needsBreak(ct, c.H) {
				pulled := false
				// break avoidance: keep the previous sibling with us when
				// it asks for it and it moves as a whole
				if inFlow && prev != nil && prevWhole && (isAvoid(prev.Style.BreakAfter) || isAvoid(c.Style.BreakBefore)) {
					if d, ok := p.pullPrev(prev, y, ct, c.H); ok {
						prev.Y += d
						s += d
						ct += d
						pulled = !p.needsBreak(ct, c.H)
					}
				}
				if !pulled {
					d := p.pushTo(ct)
					s += d
					ct += d
				}
			}
			c.Y += s
			p.note(ct + c.H)
			grow = growBy(grow, s, solo)
			heap.Push(h, endEntry{bot: it.bot, shift: s, solo: solo})
			if inFlow {
				prevWhole = p.pageAt(ct) == p.pageAt(ct+c.H-pageEps)
			}
		} else {
			// orphans: a paragraph whose first lines do not fit moves to
			// the next page as a whole
			if z := p.zone(ct); z > 0 {
				d := p.strut(ct, 0)
				s += d
				ct += d
			}
			if len(c.lines) > 0 && p.orphansPush(c, ct) || p.unbreakable(c, b) && p.tooTall(ct, c.H) || p.startPush(c, b, ct) {
				// (a box that avoids breaks inside but is taller than
				// a page starts on a new page before it breaks; so does
				// a box whose first piece does not fit: no break between
				// its top and its first content)
				d := p.pushTo(ct)
				s += d
				ct += d
			}
			c.Y += s
			g := p.flow(c, ct, depth+1)
			c.H += g
			p.note(ct + c.H)
			grow = growBy(grow, s+g, solo)
			heap.Push(h, endEntry{bot: it.bot, shift: s + g, solo: solo})
			if inFlow {
				prevWhole = g == 0 && p.pageAt(ct) == p.pageAt(ct+c.H-pageEps)
			}
		}
		if !haveFirst && c.float == css.FloatNone {
			// the outside list marker follows the first line, which is
			// in the first in-flow kid
			firstShift, haveFirst = c.Y-it.top, true
		}
		if inFlow {
			if isForced(c.Style.BreakAfter) {
				forceAfter = c.Style.BreakAfter
			} else if v, ok := p.trailing[c]; ok {
				forceAfter = v
			}
			prev = c
		}
	}
	if b.marker() != nil && haveFirst {
		b.marker().Y += firstShift
	}
	if isForced(forceAfter) {
		// a trailing break-after propagates to the parent's next sibling
		p.propagated(b, forceAfter)
	}
	// table rows: cells stretch to the grown row
	if b.kind == kindRow && grow > 0 {
		for _, c := range b.Kids {
			if c.kind == kindCell && c.rowSpan <= 1 {
				c.H = math.Max(c.H, b.H+grow-c.Y)
			}
		}
	}
	return grow
}

// truncateMargin moves c, at ct with shift s, up to the start of its page
// when the unforced break before it falls in the margins between it and
// its previous sibling prev (on an earlier page): margins adjoining an
// unforced break are truncated (CSS Fragmentation 3 §5.2), as Chromium
// does.
func (p *paginator) truncateMargin(prev *Box, y, ct, s float64) (float64, float64) {
	k := p.pageAt(ct)
	if k == 0 || ct <= p.start(k)+pageEps || p.zone(ct) > 0 {
		return ct, s
	}
	pe := y + prev.Y + prev.H // prev already moved by its shift
	if p.pageAt(pe-pageEps) >= k {
		return ct, s
	}
	d := p.start(k) - ct
	return ct + d, s + d
}

// growBy updates a container's growth with an item's end shift: the
// item alone in its band sets it (it may be lower after a margin
// truncation), others can only raise it.
func growBy(grow, shift float64, solo bool) float64 {
	if solo {
		return shift
	}
	return math.Max(grow, shift)
}

// pullPrev returns the strut that moves the previous sibling (placed
// whole on the page of ct) to the next page, so that it stays with the
// next piece of height h.
func (p *paginator) pullPrev(prev *Box, y, ct, h float64) (float64, bool) {
	pt := y + prev.Y // prev already moved by its shift
	k := p.pageAt(pt)
	if p.pageAt(ct) != k || pt <= p.start(k)+pageEps {
		return 0, false
	}
	if ct+h-pt > p.room(k+1) {
		return 0, false
	}
	return p.start(k+1) - pt, true
}

// breakBefore returns the forced break before c, including those of its
// first in-flow descendants (they propagate up to c: CSS Fragmentation 3
// §3.1), marking them applied.
func (p *paginator) breakBefore(c *Box) css.BreakValue {
	if p.consumed[c] {
		return css.BreakValueAuto
	}
	v := c.Style.BreakBefore
	q := c
	for n := 0; n < 64; n++ {
		var first *Box
		for _, k := range q.Kids {
			if k.abspos || k.float != css.FloatNone || k.kind == kindMarker || k.kind == kindText || k.kind == kindInline || k.inline {
				continue
			}
			first = k
			break
		}
		if first == nil || len(q.lines) > 0 || (q.kind != kindBlock && q.kind != kindTableWrapper) {
			break
		}
		if isForced(first.Style.BreakBefore) && !isForced(v) {
			v = first.Style.BreakBefore
		}
		p.consumed[first] = true
		q = first
	}
	return v
}

// propagated records a break-after that reached the end of b: b's next
// sibling starts after a forced break.
func (p *paginator) propagated(b *Box, v css.BreakValue) {
	if b.Parent == nil {
		return
	}
	// b's own break-after is checked by its parent's loop: emulate it by
	// treating the trailing break as b's (only when b has none)
	if !isForced(b.Style.BreakAfter) {
		p.trailing[b] = v
	}
}

// orphansPush reports whether the IFC root c at ct must move to the next
// page because fewer than orphans lines would stay on this one.
func (p *paginator) orphansPush(c *Box, ct float64) bool {
	n := len(c.lines)
	orph := max(1, c.Style.Orphans)
	k := p.pageAt(ct)
	if ct <= p.start(k)+pageEps {
		return false
	}
	lim := p.limit(k)
	for i, ln := range c.lines {
		if ct+ln.y+ln.h > lim+pageEps {
			if i >= orph || i >= n {
				return false
			}
			// the block from its top to the end of its first lines must
			// fit on the next page for the move to help
			last := c.lines[min(n, orph)-1]
			return last.y+last.h <= p.room(k+1)+pageEps
		}
	}
	return false
}

// flowLines fragments the lines of IFC root b (at y), honoring orphans and
// widows, and the floats and positioned boxes it contains.
func (p *paginator) flowLines(b *Box, y float64, depth int) float64 {
	lines := b.lines
	n := len(lines)
	orph := max(1, b.Style.Orphans)
	wid := max(1, b.Style.Widows)
	shift := make([]float64, n)
	s := 0.0
	seg := 0 // first line of the current fragment
	for i := 0; i < n; i++ {
		ln := lines[i]
		lt := y + ln.y + s
		if z := p.zone(lt); z > 0 {
			s += p.strut(lt, 0)
			lt = y + ln.y + s
		}
		if p.needsBreak(lt, ln.h) {
			bi := i
			if n-bi < wid {
				bi = n - wid
			}
			if bi-seg < orph || bi <= seg {
				bi = i // cannot honor widows: break here
			}
			if bi < i && shift[bi] == s {
				// move lines bi..i-1 along
				bt := y + lines[bi].y + s
				if p.pageAt(bt) == p.pageAt(lt) {
					d := p.pushTo(bt)
					for k := bi; k < i; k++ {
						shift[k] += d
					}
					s += d
					seg = bi
					shift[i] = s
					continue
				}
			}
			d := p.pushTo(lt)
			s += d
			seg = i
		}
		shift[i] = s
	}
	for i, ln := range lines {
		if shift[i] != 0 {
			shiftLine(ln, 0, shift[i])
		}
		p.note(y + ln.y + ln.h)
	}
	// the shift at a position of b (for floats, positioned boxes, the
	// list marker)
	at := func(yy float64) float64 {
		v := 0.0
		for i, ln := range lines {
			if ln.y > yy+pageEps {
				break
			}
			v = shift[i]
		}
		return v
	}
	grow := s
	var kids []*Box
	var gather func(q *Box, d int)
	gather = func(q *Box, d int) {
		for _, c := range q.Kids {
			if c.kind == kindInline && d < 64 {
				gather(c, d+1)
				continue
			}
			kids = append(kids, c)
		}
	}
	gather(b, 0)
	if b.marker() != nil && n > 0 {
		b.marker().Y += shift[0]
	}
	for _, c := range kids {
		switch {
		case c.abspos:
			if !(c.fixed && absCB(c) == nil) {
				c.Y += at(c.Y)
			}
		case c.float != css.FloatNone:
			fs := at(c.Y)
			ct := y + c.Y + fs
			if p.piece(c, b, ct) {
				fs += p.strut(ct, c.H)
				c.Y += fs
				p.note(y + c.Y + c.H)
				grow = math.Max(grow, fs)
			} else {
				c.Y += fs
				g := p.flow(c, ct, depth+1)
				c.H += g
				p.note(y + c.Y + c.H)
				grow = math.Max(grow, fs+g)
			}
		}
	}
	return grow
}

// tableCtx sets up the repeated header and footer of table grid box b.
func (p *paginator) tableCtx(b *Box) *pgTable {
	tb := &pgTable{headPages: map[int]bool{}, footPages: map[int]bool{}}
	for _, c := range b.Kids {
		if c.kind != kindRowGroup {
			continue
		}
		switch c.Style.Display.Inner {
		case css.DisplayTableHeaderGroup:
			if tb.head == nil {
				tb.head = c
			}
		case css.DisplayTableFooterGroup:
			if tb.foot == nil {
				tb.foot = c
			}
		}
	}
	ph := p.t.pageH(p.opts, 0)
	// as in Chromium, a header or footer group taller than a quarter of
	// the page is not repeated
	if tb.head != nil && tb.head.H <= ph/4 {
		tb.headH = tb.head.H
	} else {
		tb.head = nil
	}
	if tb.foot != nil && tb.foot.H <= ph/4 {
		tb.footH = tb.foot.H
	} else {
		tb.foot = nil
	}
	return tb
}

// sortItems orders items by top (stable: layout order breaks ties).
func sortItems(items []flowItem) {
	// insertion sort: kids are nearly always in order already
	for i := 1; i < len(items); i++ {
		x := items[i]
		j := i - 1
		for j >= 0 && (items[j].top > x.top+pageEps) {
			items[j+1] = items[j]
			j--
			if i-j > 64 {
				// badly out of order: fall back to a full sort
				sortItemsSlow(items)
				return
			}
		}
		items[j+1] = x
	}
}

func sortItemsSlow(items []flowItem) {
	// heap sort on (top, idx): O(n log n), no allocation
	less := func(a, b flowItem) bool {
		if a.top != b.top {
			return a.top < b.top
		}
		return a.idx < b.idx
	}
	n := len(items)
	sift := func(i, n int) {
		for {
			l := 2*i + 1
			if l >= n {
				return
			}
			m := l
			if r := l + 1; r < n && less(items[l], items[r]) {
				m = r
			}
			if !less(items[i], items[m]) {
				return
			}
			items[i], items[m] = items[m], items[i]
			i = m
		}
	}
	for i := n/2 - 1; i >= 0; i-- {
		sift(i, n)
	}
	for e := n - 1; e > 0; e-- {
		items[0], items[e] = items[e], items[0]
		sift(0, e)
	}
}

// tableRow is a row of a table grid box and its position (table
// coordinates) before pagination.
type tableRow struct {
	rg, row  *Box
	top, bot float64
}

func tableRows(t *Box) []tableRow {
	var out []tableRow
	for _, rg := range t.Kids {
		if rg.kind != kindRowGroup {
			continue
		}
		for _, r := range rg.Kids {
			if r.kind == kindRow {
				top := rg.Y + r.Y
				out = append(out, tableRow{rg: rg, row: r, top: top, bot: top + r.H})
			}
		}
	}
	sortRows(out)
	return out
}

func sortRows(rs []tableRow) {
	items := make([]flowItem, len(rs))
	for i, r := range rs {
		items[i] = flowItem{top: r.top, idx: i}
	}
	sortItemsSlow(items)
	out := make([]tableRow, len(rs))
	for i, it := range items {
		out[i] = rs[it.idx]
	}
	copy(rs, out)
}

// remapTableBorders moves the collapsed border segments of table t with
// its rows: horizontal borders at a page break are drawn on both sides of
// the break, vertical ones are cut at breaks.
func remapTableBorders(t *Box, rows []tableRow) {
	tr := t.tableRes()
	if tr == nil || len(rows) == 0 {
		return
	}
	shift := make([]float64, len(rows))
	moved := false
	for i, r := range rows {
		shift[i] = r.rg.Y + r.row.Y - r.top
		if shift[i] != 0 {
			moved = true
		}
	}
	if !moved {
		return
	}
	// rowAt returns the index of the last row whose top is <= y
	rowAt := func(y float64) int {
		lo, hi := 0, len(rows)-1
		if y < rows[0].top {
			return -1
		}
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if rows[mid].top <= y+pageEps {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		return lo
	}
	segs := tr.res.Borders
	out := make([]tableSeg, 0, len(segs)+len(segs)/4)
	for _, sg := range segs {
		if len(out) > 4*len(segs)+1000 {
			break
		}
		if sg.Y0 == sg.Y1 {
			y := sg.Y0
			k := rowAt(y + 1.5)
			var after, before float64
			hasAfter, hasBefore := false, false
			if k >= 0 && math.Abs(rows[k].top-y) <= 1.5 {
				after, hasAfter = shift[k], true
				if k > 0 {
					before, hasBefore = shift[k-1], true
				}
			} else if k >= 0 {
				before, hasBefore = shift[k], true
			}
			switch {
			case hasAfter && hasBefore && after != before:
				a, b := sg, sg
				a.Y0, a.Y1 = y+before, y+before
				b.Y0, b.Y1 = y+after, y+after
				out = append(out, a, b)
			case hasAfter:
				sg.Y0, sg.Y1 = y+after, y+after
				out = append(out, sg)
			case hasBefore:
				sg.Y0, sg.Y1 = y+before, y+before
				out = append(out, sg)
			default:
				out = append(out, sg)
			}
			continue
		}
		y0, y1 := math.Min(sg.Y0, sg.Y1), math.Max(sg.Y0, sg.Y1)
		k := max(0, rowAt(y0))
		start := y0
		cur := shift[k]
		for ; k < len(rows) && rows[k].top < y1; k++ {
			if shift[k] != cur {
				// cut at the row boundary
				piece := sg
				piece.Y0, piece.Y1 = start+cur, rows[k].top+cur
				out = append(out, piece)
				start, cur = rows[k].top, shift[k]
			}
		}
		piece := sg
		piece.Y0, piece.Y1 = start+cur, y1+cur
		out = append(out, piece)
	}
	tr.res.Borders = out
}

// paintTableBordersIn paints the collapsed borders of table t that lie in
// [y0, y1] (table coordinates) shifted by dy (repeated header/footer).
func (t *Tree) paintTableBordersIn(c *gfx.Canvas, table *Box, y0, y1, dy float64) {
	tr := table.tableRes()
	if tr == nil || len(tr.res.Borders) == 0 {
		return
	}
	var sel []tableSeg
	for _, sg := range tr.res.Borders {
		a, b := math.Min(sg.Y0, sg.Y1), math.Max(sg.Y0, sg.Y1)
		if a == b {
			if a < y0-0.5 || a > y1+0.5 {
				continue
			}
		} else {
			// vertical segments may run on into the body: keep the part
			// beside the repeated rows
			if b <= y0 || a >= y1 {
				continue
			}
			a, b = math.Max(a, y0), math.Min(b, y1)
			sg.Y0, sg.Y1 = a, b
		}
		sg.Y0 += dy
		sg.Y1 += dy
		sel = append(sel, sg)
	}
	if len(sel) == 0 {
		return
	}
	saved := tr.res.Borders
	tr.res.Borders = sel
	defer func() { tr.res.Borders = saved }()
	p := &painter{t: t, c: c}
	p.paintTableBorders(table)
}
