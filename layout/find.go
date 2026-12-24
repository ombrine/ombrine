package layout

import (
	"math"
	"sort"
	"time"
	"unicode"
	"unicode/utf8"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"

	"golang.org/x/text/unicode/norm"
)

// Find in page: searching the rendered text of a tree.
//
// The searchable text is the collapsed paragraph text of every inline
// formatting context (ifcData.para), visited in document (flat tree)
// order: an IFC's items are scanned in order and the boxes of its atomic
// inlines, floats, abspos and block-in-inline items are searched where
// they occur, as separate paragraphs (Chromium's FindBuffer stops at
// block boundaries and inline-blocks too). Matches therefore cross
// inline element boundaries ("foo<b>bar</b>") but never block
// boundaries. Only text of DOM text nodes is searched: display:none
// content has no boxes, visibility:hidden text is skipped (the text
// around it joins), generated content (::before, list markers) is not
// searchable, a <br> is a space.
//
// Content the layout skipped but find in page reveals is searched too, as
// Chromium does: the subtree of a hidden=until-found element (its
// content-visibility: hidden box has no children) and the children of a
// closed <details> other than its summary. That text comes from the DOM
// (computed display decides the paragraph breaks: anything but inline
// flow and display: contents is a break; display: none and
// visibility: hidden text is skipped), at most maxFindHiddenNodes nodes
// per search; the matches are ordinary TextMatches (Hidden tells them
// apart: they have no rectangles until revealed).
//
// Matching folds both sides the same way: white space runs (including
// no-break spaces) become one space, soft hyphens and zero-width spaces
// are dropped, text is NFD-decomposed; unless CaseSensitive, combining
// marks are dropped (accent-insensitive, as Chrome) and letters are case
// folded (simple folding: the smallest rune of the unicode.SimpleFold
// orbit). A match must start and end on source character boundaries.
// Matches do not overlap (the search restarts after a match, as Chrome).
//
// The search is incremental (TextFinder.Step with a deadline) and bounded:
// MaxFindQuery runes of query, at most MaxMatches matches (Capped).

// MaxFindQuery bounds the query length in runes (longer queries are
// truncated).
const MaxFindQuery = 1000

// DefaultMaxMatches is the match cap of a search when
// FindTextOptions.MaxMatches is 0.
const DefaultMaxMatches = 1000

// maxFindStack bounds the walk's frame stack (box nesting is bounded by
// maxBoxDepth already; this guards against cycles in a corrupt tree).
const maxFindStack = 4 * maxBoxDepth

// maxFindHiddenNodes bounds the DOM nodes visited in revealable hidden
// content per search; maxFindHiddenDepth bounds the nesting walked.
const (
	maxFindHiddenNodes = 1 << 17
	maxFindHiddenDepth = 256
)

// TextMatch is a match found by FindText: a DOM range whose boundary
// points are in text nodes (offsets in UTF-16 code units).
type TextMatch struct {
	StartNode   *dom.Node
	StartOffset int
	EndNode     *dom.Node
	EndOffset   int
	Hidden      bool // in revealable hidden content (hidden=until-found, closed <details>)
}

// FindTextOptions configures a search.
type FindTextOptions struct {
	CaseSensitive bool // also accent-sensitive
	MaxMatches    int  // match cap (0: DefaultMaxMatches)
}

// TextFinder is an incremental search of a tree's rendered text. It must
// be used on the goroutine that owns the tree, and only while the tree is
// current (a newer layout may reuse its boxes: start a new search then).
type TextFinder struct {
	t       *Tree
	q       []rune // folded query
	fail    []int  // KMP failure function of q
	cs      bool
	max     int
	matches []TextMatch
	capped  bool
	done    bool

	stack []findFrame
	// revealable hidden content searched (DOM walks)
	hiddenSeen  map[*dom.Node]bool
	hiddenNodes int
	// the paragraph segment being collected (one IFC part between
	// separators)
	segChars []segChar
	folded   []rune
	src      []int32 // folded rune -> index into segChars
	dbuf     [utf8.UTFMax]byte
}

type findFrame struct {
	b   *Box
	ifc bool // iterating b.ifc items (else b.Kids)
	i   int
	// revealable content to search from the DOM when the frame ends
	// (hidden=until-found element, closed <details> minus skip)
	hidden, skip *dom.Node
}

// segChar is one source character of a segment: its text box and byte
// range in the IFC paragraph, or (revealable hidden content) its text
// node and UTF-16 range; neither for a <br>.
type segChar struct {
	box  *Box
	node *dom.Node
	off  int32
	n    int32
}

func (c *segChar) isBR() bool { return c.box == nil && c.node == nil }

// NewTextFinder prepares a search of query in t. An empty query (after
// folding) finds nothing.
func (t *Tree) NewTextFinder(query string, opts FindTextOptions) *TextFinder {
	f := &TextFinder{t: t, cs: opts.CaseSensitive, max: opts.MaxMatches}
	if f.max <= 0 {
		f.max = DefaultMaxMatches
	}
	if n := 0; len(query) > MaxFindQuery {
		for i := range query {
			if n == MaxFindQuery {
				query = query[:i]
				break
			}
			n++
		}
	}
	space := false
	for _, r := range query {
		f.q = f.foldAppend(f.q, r, &space)
	}
	if len(f.q) == 0 || t == nil || t.Root == nil {
		f.done = true
		return f
	}
	f.fail = kmpTable(f.q)
	f.stack = append(f.stack, findFrame{b: t.Root})
	return f
}

// FindText runs a whole search (tests, small documents).
func (t *Tree) FindText(query string, opts FindTextOptions) (matches []TextMatch, capped bool) {
	f := t.NewTextFinder(query, opts)
	for !f.Step(time.Time{}) {
	}
	return f.Matches(), f.Capped()
}

// Matches returns the matches found so far, in document order. The slice
// is only appended to by later steps.
func (f *TextFinder) Matches() []TextMatch { return f.matches }

// Capped reports whether the search stopped at the match cap.
func (f *TextFinder) Capped() bool { return f.capped }

// Done reports whether the search is complete.
func (f *TextFinder) Done() bool { return f.done }

// Step continues the search until it completes (true) or deadline passes
// (false; a zero deadline means no limit). It never panics: an internal
// error ends the search with the matches found so far.
func (f *TextFinder) Step(deadline time.Time) (done bool) {
	if f.done {
		return true
	}
	defer func() {
		if r := recover(); r != nil {
			f.done = true
			f.stack = nil
		}
	}()
	ops := 0
	for len(f.stack) > 0 && !f.done {
		ops++
		if ops&63 == 0 && !deadline.IsZero() && time.Now().After(deadline) {
			return false
		}
		top := &f.stack[len(f.stack)-1]
		b := top.b
		if top.ifc {
			d := b.ifc
			var items []inlineItem
			if d != nil {
				items = d.base
				if items == nil {
					items = d.items
				}
			}
			if d == nil || top.i >= len(items) {
				f.flush()
				f.pop()
				continue
			}
			it := &items[top.i]
			top.i++
			switch it.kind {
			case itText:
				f.addText(b, d, it)
			case itBR:
				f.segChars = append(f.segChars, segChar{})
				space := len(f.folded) > 0 && f.folded[len(f.folded)-1] == ' '
				if !space {
					f.folded = append(f.folded, ' ')
					f.src = append(f.src, int32(len(f.segChars)-1))
				}
			case itAtomic, itBlock, itFloat, itAbs:
				f.flush()
				f.push(it.box)
			}
			continue
		}
		if top.i >= len(b.Kids) {
			f.pop()
			continue
		}
		k := b.Kids[top.i]
		top.i++
		f.push(k)
	}
	f.flush()
	f.done = true
	f.stack = nil
	return true
}

// push starts walking box b.
func (f *TextFinder) push(b *Box) {
	if b == nil || len(f.stack) >= maxFindStack {
		return
	}
	fr := findFrame{b: b, ifc: b.ifc != nil && len(b.lines) > 0}
	if n := b.Node; n != nil && n.Type == dom.ElementNode && b.Style != nil && f.t.r != nil {
		switch {
		case b.Style.ContentVisibility == css.ContentVisibilityHidden && len(b.Kids) == 0 && b.ifc == nil && IsUntilFound(n):
			fr.hidden = n
		case n.IsHTMLElement("details") && !n.HasAttribute("open"):
			fr.hidden = n
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.IsHTMLElement("summary") {
					fr.skip = c
					break
				}
			}
		}
	}
	f.stack = append(f.stack, fr)
}

// pop ends the top frame, searching its revealable hidden content.
func (f *TextFinder) pop() {
	fr := f.stack[len(f.stack)-1]
	f.stack = f.stack[:len(f.stack)-1]
	if fr.hidden == nil || f.hiddenSeen[fr.hidden] {
		return
	}
	if f.hiddenSeen == nil {
		f.hiddenSeen = map[*dom.Node]bool{}
	}
	f.hiddenSeen[fr.hidden] = true
	f.flush()
	f.walkHidden(fr.hidden, fr.skip, 0)
	f.flush()
}

// IsUntilFound reports whether n is an element with hidden=until-found.
func IsUntilFound(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode {
		return false
	}
	v, ok := n.GetAttribute("hidden")
	return ok && len(v) == len("until-found") && asciiEqualFold(v, "until-found")
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// walkHidden searches the DOM text of n's flat tree children (but skip),
// content the layout skipped (see the overview).
func (f *TextFinder) walkHidden(n, skip *dom.Node, depth int) {
	if depth > maxFindHiddenDepth || n.IsHTMLElement("template") {
		return
	}
	for c := range dom.FlatTreeChildren(n) {
		if f.capped || f.hiddenNodes >= maxFindHiddenNodes {
			return
		}
		f.hiddenNodes++
		if c == skip {
			continue
		}
		switch c.Type {
		case dom.TextNode:
			if cs := f.t.r.Style(c); cs == nil || cs.Visibility == css.VisibilityVisible {
				f.addDOMText(c)
			}
		case dom.ElementNode:
			cs := f.t.r.Style(c)
			if cs == nil || cs.Display.IsNone() {
				continue
			}
			if c.IsHTMLElement("br") {
				f.segChars = append(f.segChars, segChar{})
				if len(f.folded) == 0 || f.folded[len(f.folded)-1] != ' ' {
					f.folded = append(f.folded, ' ')
					f.src = append(f.src, int32(len(f.segChars)-1))
				}
				continue
			}
			if c.Namespace == dom.NamespaceHTML {
				switch c.Data {
				case "select", "textarea", "input", "button", "img", "iframe", "object", "embed", "video", "audio", "canvas", "meter", "progress":
					f.flush()
					continue // replaced elements and form controls: no searchable DOM text
				}
			}
			brk := !cs.Display.IsContents() && !cs.Display.IsInlineFlow()
			if brk {
				f.flush()
			}
			f.walkHidden(c, nil, depth+1) // (nested closed <details>: all of it, summary first in DOM order)
			if brk {
				f.flush()
			}
		}
	}
}

// addDOMText appends the text of text node n (revealable hidden content)
// to the segment.
func (f *TextFinder) addDOMText(n *dom.Node) {
	s := n.Data
	space := len(f.folded) > 0 && f.folded[len(f.folded)-1] == ' '
	u := int32(0)
	for i := 0; i < len(s); {
		r, sz := utf8.DecodeRuneInString(s[i:])
		w := int32(1)
		if r >= 0x10000 {
			w = 2
		}
		f.segChars = append(f.segChars, segChar{node: n, off: u, n: w})
		k := int32(len(f.segChars) - 1)
		m := len(f.folded)
		f.folded = f.foldAppend(f.folded, r, &space)
		for ; m < len(f.folded); m++ {
			f.src = append(f.src, k)
		}
		i += sz
		u += w
	}
}

// addText appends the visible DOM text of item it (IFC root root) to the
// segment.
func (f *TextFinder) addText(root *Box, d *ifcData, it *inlineItem) {
	b := it.box
	if b == nil || b.kind != kindText || b.Node == nil || b.Node.Type != dom.TextNode || b.ifcRoot != root {
		return // generated content, <wbr>
	}
	if b.Style != nil && b.Style.Visibility != css.VisibilityVisible {
		return
	}
	if f.t.doc.MayHaveInert() && b.Node.Inert() {
		return // inert (behind a modal dialog, inert attribute): not searched
	}
	if it.start < 0 || it.end > len(d.para) || it.start >= it.end {
		return
	}
	s := d.para[it.start:it.end]
	space := len(f.folded) > 0 && f.folded[len(f.folded)-1] == ' '
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		f.segChars = append(f.segChars, segChar{box: b, off: int32(it.start + i), n: int32(n)})
		k := int32(len(f.segChars) - 1)
		m := len(f.folded)
		f.folded = f.foldAppend(f.folded, r, &space)
		for ; m < len(f.folded); m++ {
			f.src = append(f.src, k)
		}
		i += n
	}
}

// foldAppend appends the folded form of r to out. space tracks whether
// out ends with a (collapsed) space.
func (f *TextFinder) foldAppend(out []rune, r rune, space *bool) []rune {
	switch {
	case r == 0xad || r == 0x200b || r == 0x200c || r == 0x200d || r == 0xfeff || r == 0x2060:
		return out // soft hyphen, zero-width characters
	case r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f' || r == 0xa0 || r < 0x80 && r < ' ' ||
		r >= 0x80 && unicode.Is(unicode.Zs, r) || r == 0x2028 || r == 0x2029:
		if !*space {
			out = append(out, ' ')
			*space = true
		}
		return out
	}
	*space = false
	if r < 0x80 {
		if !f.cs && r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		return append(out, r)
	}
	n := utf8.EncodeRune(f.dbuf[:], r)
	if dec := norm.NFD.Properties(f.dbuf[:n]).Decomposition(); len(dec) > 0 {
		for len(dec) > 0 {
			c, sz := utf8.DecodeRune(dec)
			dec = dec[sz:]
			out = f.foldOne(out, c)
		}
		return out
	}
	return f.foldOne(out, r)
}

func (f *TextFinder) foldOne(out []rune, r rune) []rune {
	if f.cs {
		return append(out, r)
	}
	if unicode.Is(unicode.Mn, r) {
		return out // accent-insensitive
	}
	return append(out, foldCase(r))
}

// foldCase returns the smallest rune of r's simple case folding orbit.
func foldCase(r rune) rune {
	if r < 0x80 {
		if r >= 'a' && r <= 'z' {
			return r - ('a' - 'A')
		}
		return r
	}
	m := r
	for c, n := unicode.SimpleFold(r), 0; c != r && n < 8; c, n = unicode.SimpleFold(c), n+1 {
		if c < m {
			m = c
		}
	}
	return m
}

// kmpTable returns the KMP failure function of q.
func kmpTable(q []rune) []int {
	fail := make([]int, len(q))
	k := 0
	for i := 1; i < len(q); i++ {
		for k > 0 && q[i] != q[k] {
			k = fail[k-1]
		}
		if q[i] == q[k] {
			k++
		}
		fail[i] = k
	}
	return fail
}

// flush searches the collected segment and starts a new one.
func (f *TextFinder) flush() {
	defer func() {
		f.segChars, f.folded, f.src = f.segChars[:0], f.folded[:0], f.src[:0]
	}()
	if len(f.folded) < len(f.q) || f.capped {
		return
	}
	q, fail, txt := f.q, f.fail, f.folded
	k := 0
	for i := 0; i < len(txt); i++ {
		for k > 0 && txt[i] != q[k] {
			k = fail[k-1]
		}
		if txt[i] == q[k] {
			k++
		}
		if k < len(q) {
			continue
		}
		s, e := i+1-len(q), i+1
		if m, ok := f.match(s, e); ok {
			f.matches = append(f.matches, m)
			if len(f.matches) >= f.max {
				f.capped = true
				f.done = true
				f.stack = nil
				return
			}
			k = 0 // no overlapping matches
			continue
		}
		k = fail[k-1]
	}
}

// match converts folded range [s, e) of the segment into a DOM range. A
// match must cover whole source characters; <br> characters at its ends
// are left out.
func (f *TextFinder) match(s, e int) (TextMatch, bool) {
	src := f.src
	if s > 0 && src[s-1] == src[s] || e < len(src) && src[e] == src[e-1] {
		return TextMatch{}, false
	}
	// the match ends before the next folded character's source: trailing
	// characters that fold to nothing (combining marks when accents are
	// ignored, collapsed white space) belong to it
	cs, ce := int(src[s]), len(f.segChars)-1
	if e < len(src) {
		ce = int(src[e]) - 1
	}
	for cs <= ce && f.segChars[cs].isBR() {
		cs++
	}
	for ce >= cs && f.segChars[ce].isBR() {
		ce--
	}
	if cs > ce {
		return TextMatch{}, false
	}
	a, z := f.segChars[cs], f.segChars[ce]
	var m TextMatch
	if a.node != nil {
		m.StartNode, m.StartOffset, m.Hidden = a.node, int(a.off), true
	} else if tm := f.t.textMapOf(a.box); tm != nil {
		m.StartNode, m.StartOffset = a.box.Node, tm.domOf(int(a.off))
	} else {
		return TextMatch{}, false
	}
	if z.node != nil {
		m.EndNode, m.EndOffset, m.Hidden = z.node, int(z.off+z.n), true
	} else if tm := f.t.textMapOf(z.box); tm != nil {
		m.EndNode, m.EndOffset = z.box.Node, tm.domOf(int(z.off+z.n))
	} else {
		return TextMatch{}, false
	}
	if m.StartNode == m.EndNode && m.EndOffset <= m.StartOffset {
		return TextMatch{}, false
	}
	return m, true
}

// ---------------------------------------------------------------------------
// highlights (painted by paintText, rectangles for damage tracking)

// Highlight is a DOM range painted with a find-in-page highlight
// (Tree.Highlights). Boundary points are in text nodes (UTF-16 offsets);
// Active ones use the active match color.
type Highlight struct {
	StartNode   *dom.Node
	StartOffset int
	EndNode     *dom.Node
	EndOffset   int
	Active      bool
}

// Find-in-page highlight colors (Chrome's text match markers).
var (
	HighlightColor       = css.Color{R: 255, G: 255, B: 0, A: 255}
	ActiveHighlightColor = css.Color{R: 255, G: 150, B: 50, A: 255}
)

// HighlightRect is a document rectangle painted by highlight Index of
// Tree.Highlights (one per highlighted part of a text fragment).
type HighlightRect struct {
	Rect  geom.Rect
	Index int
}

// hlSpan is the part [a, b) (UTF-16) of a text node covered by highlight
// idx.
type hlSpan struct {
	a, b int
	idx  int32
}

// hlIndex is Tree.Highlights resolved per text node (built once per
// HighlightGen), with the highlight rectangles cache.
type hlIndex struct {
	gen    uint64
	n      int // len(Highlights) when built
	byNode map[*dom.Node][]hlSpan
	active map[int32]bool
	ranges []Highlight // the highlights it was built from (Active false)

	local    []hlLocal // rectangles in IFC root space (nil: not computed)
	localOK  bool
	docRects []HighlightRect
	docKey   [3]uint64 // HighlightGen, DisplayGen, scrollGen of docRects
	docOK    bool

	dmg     []geom.Rect // HighlightDamage cache
	dmgGrow float64
	dmgKey  [3]uint64
	dmgOK   bool

	ticks   []ScrollTick // ViewportTicks cache
	ticksAt [3]uint64
	ticksOK bool
}

type hlLocal struct {
	root *Box
	r    geom.Rect
	idx  int
}

// Walk bounds when splitting highlights that span several text nodes.
const (
	maxHLWalk      = 4096    // nodes per highlight
	maxHLWalkTotal = 1 << 20 // nodes per index
)

// highlights returns the resolved Tree.Highlights (nil when there are
// none: painting then costs one nil check per text fragment).
func (t *Tree) highlights() *hlIndex {
	if t == nil || len(t.Highlights) == 0 {
		return nil
	}
	old := t.hl
	if old != nil && old.gen == t.HighlightGen && old.n == len(t.Highlights) {
		return old
	}
	if old != nil && sameRanges(old.ranges, t.Highlights) {
		// only the active highlight changed (find next): keep the
		// resolved spans and rectangles
		x := *old
		x.gen, x.active, x.dmg, x.dmgOK, x.ticks, x.ticksOK = t.HighlightGen, nil, nil, false, nil, false
		x.docKey[0] = t.HighlightGen
		for i, h := range t.Highlights {
			if h.Active {
				if x.active == nil {
					x.active = map[int32]bool{}
				}
				x.active[int32(i)] = true
			}
		}
		t.hl = &x
		return &x
	}
	x := &hlIndex{gen: t.HighlightGen, n: len(t.Highlights), byNode: map[*dom.Node][]hlSpan{}}
	x.ranges = make([]Highlight, len(t.Highlights))
	for i, h := range t.Highlights {
		h.Active = false
		x.ranges[i] = h
	}
	add := func(n *dom.Node, a, b int, i int) {
		if b > a {
			x.byNode[n] = append(x.byNode[n], hlSpan{a: a, b: b, idx: int32(i)})
		}
	}
	total := 0
	for i, h := range t.Highlights {
		sn, en := h.StartNode, h.EndNode
		if sn == nil || en == nil || sn.Type != dom.TextNode || en.Type != dom.TextNode || h.StartOffset < 0 || h.EndOffset < 0 {
			continue
		}
		if h.Active {
			if x.active == nil {
				x.active = map[int32]bool{}
			}
			x.active[int32(i)] = true
		}
		if sn == en {
			add(sn, h.StartOffset, h.EndOffset, i)
			continue
		}
		const all = 1 << 30
		add(sn, h.StartOffset, all, i)
		var mid []*dom.Node
		reached := false
		root := sn.Root()
		for n, k := nextInTree(sn, root), 0; n != nil && k < maxHLWalk && total < maxHLWalkTotal; n, k = nextInTree(n, root), k+1 {
			total++
			if n == en {
				reached = true
				break
			}
			if n.Type == dom.TextNode {
				mid = append(mid, n)
			}
		}
		if reached {
			for _, n := range mid {
				add(n, 0, all, i)
			}
		}
		add(en, 0, h.EndOffset, i)
	}
	for _, sp := range x.byNode {
		if !sort.SliceIsSorted(sp, func(i, j int) bool { return sp[i].a < sp[j].a }) {
			sort.SliceStable(sp, func(i, j int) bool { return sp[i].a < sp[j].a })
		}
	}
	t.hl = x
	return x
}

// sameRanges reports whether hs has the ranges of rs (Active aside).
func sameRanges(rs, hs []Highlight) bool {
	if len(rs) != len(hs) {
		return false
	}
	for i := range rs {
		a, b := rs[i], hs[i]
		if a.StartNode != b.StartNode || a.StartOffset != b.StartOffset || a.EndNode != b.EndNode || a.EndOffset != b.EndOffset {
			return false
		}
	}
	return true
}

// fragHighlights calls fn for every highlighted part [pa, pb) (paragraph
// offsets) of text frag fr.
func (t *Tree) fragHighlights(x *hlIndex, fr *frag, fn func(pa, pb int, idx int32)) {
	if fr.kind != fragText || fr.box == nil || fr.gen != "" || fr.box.Node == nil {
		return
	}
	spans := x.byNode[fr.box.Node]
	if len(spans) == 0 {
		return
	}
	_, da, db, tm := t.fragDOMRange(fr)
	if tm == nil {
		return
	}
	// first span ending after da (spans are sorted and do not overlap)
	lo, hi := 0, len(spans)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if spans[m].b <= da {
			lo = m + 1
		} else {
			hi = m
		}
	}
	for k := lo; k < len(spans) && spans[k].a < db; k++ {
		a, b := max(spans[k].a, da), min(spans[k].b, db)
		if b <= a {
			continue
		}
		pa, pb := max(tm.paraOf(a), fr.start), min(tm.paraOf(b), fr.end)
		if pb > pa {
			fn(pa, pb, spans[k].idx)
		}
	}
}

// paintHighlights paints the find-in-page highlights of text frag fr
// (below the text, before the selection).
func (p *painter) paintHighlights(fr *frag, ox, oy float64) {
	x := p.hl
	p.t.fragHighlights(x, fr, func(pa, pb int, idx int32) {
		x0, x1 := fragXAt(fr, pa), fragXAt(fr, pb)
		if x1 < x0 {
			x0, x1 = x1, x0
		}
		col := HighlightColor
		if x.active[idx] {
			col = ActiveHighlightColor
		}
		p.c.FillRect(geom.Rect{Min: geom.Pt(ox+x0, oy+fr.y), Max: geom.Pt(ox+x1, oy+fr.y+fr.h)}, solid(col))
	})
}

// HighlightRects returns the document rectangles painted by
// Tree.Highlights, ordered by highlight index. They are computed once per
// HighlightGen (scanning only the lines of the inline formatting contexts
// that contain highlighted text) and mapped to document coordinates again
// only when the display list or a scroll offset changed.
func (t *Tree) HighlightRects() []HighlightRect {
	x := t.highlights()
	if x == nil {
		return nil
	}
	if !x.localOK {
		x.local = t.highlightLocal(x)
		x.localOK = true
	}
	key := [3]uint64{t.HighlightGen, uint64(t.DisplayGen()), t.scrollGen}
	if x.docOK && x.docKey == key && key[1] != 0 {
		return x.docRects
	}
	gen := t.queryGen()
	out := make([]HighlightRect, 0, len(x.local))
	for _, l := range x.local {
		out = append(out, HighlightRect{Rect: fragDocRect(l.root, l.r, gen), Index: l.idx})
	}
	x.docRects, x.docKey, x.docOK = out, key, true
	return out
}

// HighlightDamage returns HighlightRects grown by grow CSS px, for damage
// tracking (cached with them: the same slice while nothing changed; do
// not modify it). The rectangles of active highlights are grown by a
// further 1/1024 px, so that a change of the active highlight alone
// changes the list.
func (t *Tree) HighlightDamage(grow float64) []geom.Rect {
	rs := t.HighlightRects()
	x := t.hl
	if x == nil || len(rs) == 0 {
		return nil
	}
	if x.dmgOK && x.dmgGrow == grow && x.dmgKey == x.docKey {
		return x.dmg
	}
	out := make([]geom.Rect, len(rs), len(rs)+1)
	for i, hr := range rs {
		g := grow
		if x.active[int32(hr.Index)] {
			g += 1.0 / 1024
		}
		out[i] = hr.Rect.Inset(-g, -g, -g, -g)
	}
	if r, ok := t.tickDamage(); ok {
		out = append(out, r)
	}
	x.dmg, x.dmgGrow, x.dmgKey, x.dmgOK = out, grow, x.docKey, true
	return out
}

// highlightLocal computes the highlight rectangles in the line space of
// their IFC roots.
func (t *Tree) highlightLocal(x *hlIndex) []hlLocal {
	seen := map[*Box]bool{}
	var roots []*Box
	for n := range x.byNode {
		b := t.boxOf[n]
		if b == nil || b.ifcRoot == nil || seen[b.ifcRoot] {
			continue
		}
		seen[b.ifcRoot] = true
		roots = append(roots, b.ifcRoot)
	}
	var out []hlLocal
	for _, root := range roots {
		for _, ln := range root.lines {
			for _, fr := range ln.frags {
				t.fragHighlights(x, fr, func(pa, pb int, idx int32) {
					x0, x1 := fragXAt(fr, pa), fragXAt(fr, pb)
					if x1 < x0 {
						x0, x1 = x1, x0
					}
					ox, oy := fragOrigin(fr, root)
					r := geom.Rect{Min: geom.Pt(ox+fr.x+x0, oy+fr.y), Max: geom.Pt(ox+fr.x+x1, oy+fr.y+fr.h)}
					out = append(out, hlLocal{root: root, r: r, idx: int(idx)})
				})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].idx != out[j].idx {
			return out[i].idx < out[j].idx
		}
		return out[i].r.Min.Y < out[j].r.Min.Y || out[i].r.Min.Y == out[j].r.Min.Y && out[i].r.Min.X < out[j].r.Min.X
	})
	return out
}

// ---------------------------------------------------------------------------
// scrollbar tick marks

// ScrollTick is a find-in-page match mark on the viewport's vertical
// scrollbar: Y is the document y of the top of the match's first
// rectangle; Active marks the active match.
type ScrollTick struct {
	Y      float64
	Active bool
}

// Tick mark colors (Chromium paints yellow marks across the track; the
// active match's mark uses the active highlight color).
var (
	tickColor       = css.Color{R: 238, G: 190, B: 0, A: 255}
	activeTickColor = css.Color{R: 255, G: 128, B: 0, A: 255}
)

// ViewportTicks returns the scrollbar tick marks of Tree.Highlights, one
// per highlight that has rectangles (matches in hidden content have
// none), in highlight order. Cached with the highlight rectangles; nil
// without highlights.
func (t *Tree) ViewportTicks() []ScrollTick {
	if t == nil || len(t.Highlights) == 0 {
		return nil
	}
	rs := t.HighlightRects()
	x := t.hl
	if x == nil || len(rs) == 0 {
		return nil
	}
	if x.ticksOK && x.ticksAt == x.docKey {
		return x.ticks
	}
	out := make([]ScrollTick, 0, len(rs))
	last := -1
	for _, hr := range rs {
		if hr.Index == last {
			continue // the first rectangle of each highlight (sorted by index, then y)
		}
		last = hr.Index
		y := hr.Rect.Min.Y
		if y != y || y < 0 {
			y = 0
		}
		out = append(out, ScrollTick{Y: y, Active: x.active[int32(hr.Index)]})
	}
	x.ticks, x.ticksAt, x.ticksOK = out, x.docKey, true
	return out
}

// tickDamage returns the document rectangle of the viewport's vertical
// scrollbar when it shows tick marks (HighlightDamage), its left edge
// moved by a fraction of a pixel that depends on the marks, so that a
// change of the marks alone changes the damage list.
func (t *Tree) tickDamage() (geom.Rect, bool) {
	ticks := t.ViewportTicks()
	if len(ticks) == 0 {
		return geom.Rect{}, false
	}
	var h uint64 = 14695981039346656037
	for _, tk := range ticks {
		h = (h ^ math.Float64bits(tk.Y)) * 1099511628211
		if tk.Active {
			h = (h ^ 1) * 1099511628211
		}
	}
	w := math.Max(t.vsb, scrollbarW) + 2
	eps := float64(h%1021+1) / (1 << 20)
	return geom.Rect{Min: geom.Pt(t.scrollX+t.vp.W-w-eps, t.scrollY), Max: geom.Pt(t.scrollX+t.vp.W, t.scrollY+t.vp.H)}, true
}

// paintTicks paints tick marks on the vertical scrollbar track tr of a
// scroller whose content is total px tall: a 2 px mark across the track
// at the proportional position of each tick (Chromium's
// ScrollbarTheme::PaintTickmarks), the active one last (on top).
func paintTicks(c *gfx.Canvas, tr geom.Rect, ticks []ScrollTick, total float64) {
	if total <= 0 || tr.H() < 4 || tr.W() < 2 {
		return
	}
	const h = 2.0
	mark := func(tk ScrollTick, col css.Color) {
		y := tr.Min.Y + math.Floor(tr.H()*tk.Y/total)
		y = math.Max(tr.Min.Y, math.Min(y, tr.Max.Y-h))
		c.FillRect(geom.Rect{Min: geom.Pt(tr.Min.X+1, y), Max: geom.Pt(tr.Max.X-1, y+h)}, solid(col))
	}
	active := -1
	prev := math.Inf(-1)
	for i, tk := range ticks {
		if tk.Active {
			active = i
			continue
		}
		if y := math.Floor(tr.H() * tk.Y / total); y == prev {
			continue // same pixel row as the previous mark
		} else {
			prev = y
		}
		mark(tk, tickColor)
	}
	if active >= 0 {
		mark(ticks[active], activeTickColor)
	}
}
