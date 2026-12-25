package layout

import (
	"strconv"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/style"
)

// maxBoxDepth caps the nesting depth of the box tree. Elements nested more
// deeply are flattened: their text content is attached to the deepest box.
const maxBoxDepth = 600

// maxBoxes bounds the total number of boxes created for one document.
const maxBoxes = 2_000_000

type builder struct {
	t        *Tree
	r        *style.Resolver
	counters counterState
	quotes   int
	nboxes   int
	domDepth int
	genBytes int
	// body and bodyStyle: the body element whose overflow was propagated
	// to the viewport, and its style with overflow: visible (buildTree)
	body      *dom.Node
	bodyStyle *css.ComputedStyle
	snaps     incrSnaps // incremental.go
}

func (bd *builder) newBox(n *dom.Node, cs *css.ComputedStyle, kind boxKind) *Box {
	bd.nboxes++
	b := &Box{Node: n, Style: cs, kind: kind}
	if n != nil && n.Type == dom.ElementNode {
		bd.incrSigs(b, n) // incremental.go
	}
	return b
}

func anonStyle(parent *css.ComputedStyle, d css.Display) *css.ComputedStyle {
	s := css.InitialStyle()
	if parent != nil {
		*s.InheritedStyle = *parent.InheritedStyle // s owns its group (InitialStyle clones)
		s.Custom = parent.Custom
	}
	s.Display = d
	return s
}

func (b *Box) add(c *Box) {
	c.Parent = b
	c.depth = b.depth + 1
	b.Kids = append(b.Kids, c)
}

// buildTree constructs the box tree for doc. It returns nil when there is
// no document element or it is display: none.
func (bd *builder) buildTree(doc *dom.Document) *Box {
	root := doc.DocumentElement()
	if root == nil {
		return nil
	}
	cs := bd.r.Style(root)
	if cs == nil || cs.Display.IsNone() {
		return nil
	}
	// presentational hints are applied by the css cascade (style.Hints)
	cs = bd.propagateOverflow(root, cs)
	b := bd.elementBox(root, cs, nil)
	if b == nil {
		return nil
	}
	b.inline = false
	return b
}

// propagateOverflow implements CSS Overflow 3 §3.3: the root's overflow
// applies to the viewport (the root box's style carries it), except that
// when the root is an HTML html element with overflow: visible in both
// axes, the overflow of its first body child (not display: none) applies
// to the viewport instead, and that body then uses overflow: visible.
// Paint or layout containment on either element prevents it. It returns
// the style to use for the root box.
func (bd *builder) propagateOverflow(root *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
	bd.body, bd.bodyStyle = nil, nil
	if !root.IsHTMLElement("html") || cs.OverflowX != css.OverflowVisible || cs.OverflowY != css.OverflowVisible ||
		cs.Contain&(css.ContainPaint|css.ContainLayout) != 0 {
		return cs
	}
	var body *dom.Node
	var bs *css.ComputedStyle
	for c := root.FirstChild; c != nil; c = c.NextSibling {
		if c.IsHTMLElement("body") {
			if s := bd.r.Style(c); s != nil && !s.Display.IsNone() {
				body, bs = c, s
				break
			}
		}
	}
	if body == nil || bs.Contain&(css.ContainPaint|css.ContainLayout) != 0 ||
		(bs.OverflowX == css.OverflowVisible && bs.OverflowY == css.OverflowVisible) {
		return cs
	}
	rs, nb := bd.propagated(cs, bs) // incremental.go
	bd.body, bd.bodyStyle = body, nb
	return rs
}

// elementBox creates the box(es) for element n with style cs and builds its
// subtree. parent is the box it will be attached to (used for depth only).
func (bd *builder) elementBox(n *dom.Node, cs *css.ComputedStyle, parent *Box) *Box {
	depth := int16(0)
	if parent != nil {
		depth = parent.depth + 1
	}
	d := cs.Display
	var b *Box
	if rk, ok := bd.replacedKind(n, cs); ok {
		b = bd.newBox(n, cs, kindReplaced)
		b.inline = d.Outer == css.DisplayOuterInline
		b.depth = depth
		bd.setupOutOfFlow(b)
		bd.counters.enter(n, cs, bd)
		bd.initReplaced(b, rk)
		bd.counters.leave(n)
		return b
	}
	switch {
	case n.IsHTMLElement("br"):
		b = bd.newBox(n, cs, kindBR)
		b.inline = true
		b.depth = depth
		return b
	case n.IsHTMLElement("wbr"):
		b = bd.newBox(n, cs, kindWBR)
		b.inline = true
		b.depth = depth
		return b
	}
	kind := kindBlock
	inline := d.Outer == css.DisplayOuterInline
	switch d.Outer {
	case css.DisplayOuterInternal:
		inline = false
		switch d.Inner {
		case css.DisplayTableRowGroup, css.DisplayTableHeaderGroup, css.DisplayTableFooterGroup:
			kind = kindRowGroup
		case css.DisplayTableRow:
			kind = kindRow
		case css.DisplayTableCell:
			kind = kindCell
		case css.DisplayTableColumnGroup:
			kind = kindColGroup
		case css.DisplayTableColumn:
			kind = kindCol
		case css.DisplayTableCaption:
			kind = kindBlock
		default: // ruby internals
			kind = kindInline
			inline = true
		}
	default:
		switch d.Inner {
		case css.DisplayInnerFlow, css.DisplayInnerRuby, css.DisplayInnerMath:
			if inline && !d.ListItem {
				kind = kindInline
			}
		case css.DisplayInnerFlex:
			kind = kindFlex
		case css.DisplayInnerWebkitBox:
			kind = kindFlex
			if lineClampBox(cs) {
				kind = kindBlock // -webkit-line-clamp: a clamped block container
			}
		case css.DisplayInnerGrid:
			kind = kindGrid
		case css.DisplayInnerTable:
			kind = kindTableWrapper
		}
	}
	if n.IsHTMLElement("button") && kind == kindInline {
		kind = kindBlock // buttons are always inline-block-like
	}
	if kind == kindFlex && d.Inner == css.DisplayInnerWebkitBox {
		cs = webkitBoxStyle(cs)
	}
	b = bd.newBox(n, cs, kind)
	b.inline = inline
	b.depth = depth
	bd.setupOutOfFlow(b)
	if kind == kindCell {
		cspan, rspan := cellSpans(n)
		b.colSpan, b.rowSpan = uint16(cspan), uint16(rspan)
	}
	if kind == kindCol || kind == kindColGroup {
		b.colSpan = uint16(attrInt(n, "span", 1, 1, 1000))
	}

	bd.counters.enter(n, cs, bd)
	if kind == kindTableWrapper {
		bd.buildTable(b, n, cs)
	} else {
		// content-visibility: hidden skips the element's contents (and
		// ::before/::after/::marker); the empty box is what size
		// containment gives. It has no effect on non-atomic inlines and
		// internal table boxes other than cells.
		if cs.ContentVisibility == css.ContentVisibilityHidden && kind != kindInline &&
			kind != kindRow && kind != kindRowGroup && kind != kindCol && kind != kindColGroup {
			bd.counters.leave(n)
			bd.fixup(b)
			return b
		}
		// list marker
		if d.ListItem && kind == kindBlock {
			bd.makeMarker(b, n, cs)
		}
		bd.addPseudo(b, n, css.PseudoBefore)
		if depth >= maxBoxDepth {
			bd.flattenChildren(b, n)
		} else {
			bd.addChildren(b, n)
		}
		bd.addPseudo(b, n, css.PseudoAfter)
		if kind == kindBlock || kind == kindCell {
			bd.firstLetter(b, n)
		}
	}
	bd.counters.leave(n)
	bd.fixup(b)
	return b
}

func (bd *builder) setupOutOfFlow(b *Box) {
	cs := b.Style
	if b.Parent == nil && b.depth == 0 {
		return
	}
	switch cs.Position {
	case css.PositionAbsolute:
		b.abspos = true
	case css.PositionFixed:
		b.abspos = true
		b.fixed = true
	}
	if !b.abspos {
		switch cs.Float {
		case css.FloatLeft:
			b.float = css.FloatLeft
		case css.FloatRight:
			b.float = css.FloatRight
		case css.FloatInlineStart:
			b.float = css.FloatLeft
			if cs.Direction == css.DirectionRtl {
				b.float = css.FloatRight
			}
		case css.FloatInlineEnd:
			b.float = css.FloatRight
			if cs.Direction == css.DirectionRtl {
				b.float = css.FloatLeft
			}
		}
	}
	if b.abspos || b.float != css.FloatNone {
		b.inline = false
		if b.kind == kindInline {
			b.kind = kindBlock
		}
	}
}

// addChildren builds boxes for the DOM children of n and appends them to b.
func (bd *builder) addChildren(b *Box, n *dom.Node) {
	if n.IsHTMLElement("template") {
		return
	}
	details := n.IsHTMLElement("details")
	open := details && n.HasAttribute("open")
	var firstSummary *dom.Node
	if details {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.IsHTMLElement("summary") {
				firstSummary = c
				break
			}
		}
	}
	// Boxes follow the flat tree: a shadow host's shadow tree replaces its
	// children, and a slot shows its assigned nodes (or its fallback).
	for c := range dom.FlatTreeChildren(n) {
		if bd.nboxes > maxBoxes {
			return
		}
		if details && !open && c != firstSummary {
			continue
		}
		bd.addNode(b, c)
	}
}

// addNode adds the box(es) for DOM node c to b.
func (bd *builder) addNode(b *Box, c *dom.Node) {
	bd.t.tick()
	switch c.Type {
	case dom.TextNode, dom.CDATASectionNode:
		if c.Data == "" {
			return
		}
		cs := b.Style
		if s := bd.r.Style(c); s != nil { // flat-tree parent's style (a slot for slotted text)
			cs = s
		}
		tb := bd.newBox(c, cs, kindText)
		tb.inline = true
		tb.text = transformText(c.Data, cs.TextTransform)
		b.add(tb)
	case dom.ElementNode:
		if c.Namespace == dom.NamespaceSVG && !c.Is(dom.NamespaceSVG, "svg") {
			return // SVG content outside an <svg> root is not rendered
		}
		cs := bd.r.Style(c)
		if cs == nil || cs.Display.IsNone() {
			return
		}
		if c == bd.body && bd.bodyStyle != nil {
			cs = bd.bodyStyle // overflow propagated to the viewport
		}
		// presentational hints are applied by the css cascade (style.Hints)
		if cs.Display.IsContents() {
			if _, repl := bd.replacedKind(c, cs); repl {
				return // display: contents on replaced elements behaves as none
			}
			bd.nboxes++
			bd.domDepth++
			defer func() { bd.domDepth-- }()
			bd.counters.enter(c, cs, bd)
			bd.addPseudo(b, c, css.PseudoBefore)
			if b.depth >= maxBoxDepth || bd.domDepth >= maxBoxDepth {
				bd.flattenChildren(b, c)
			} else {
				bd.addChildren(b, c)
			}
			bd.addPseudo(b, c, css.PseudoAfter)
			bd.counters.leave(c)
			return
		}
		cb := bd.prebuilt(c, cs, b) // prebuild.go: an unchanged subtree of the previous tree
		if cb == nil {
			cb = bd.elementBox(c, cs, b)
		}
		if cb != nil {
			b.add(cb)
			fixDepth(cb)
		}
	}
}

// fixDepth makes depth consistent after attaching (boxes are created with
// the depth of their future parent + 1 already; this is a cheap check).
func fixDepth(b *Box) {
	if b.Parent != nil {
		b.depth = b.Parent.depth + 1
	}
}

// flattenChildren appends the text of n's descendants to b without
// creating element boxes (used beyond maxBoxDepth). Iterative.
func (bd *builder) flattenChildren(b *Box, n *dom.Node) {
	cs := b.Style
	for c := n.FirstChild; c != nil; {
		if bd.nboxes > maxBoxes {
			return
		}
		if c.Type == dom.TextNode && c.Data != "" {
			tb := bd.newBox(c, cs, kindText)
			tb.inline = true
			tb.text = c.Data
			b.add(tb)
		}
		// iterative pre-order walk within n
		if c.FirstChild != nil && c.Type == dom.ElementNode && !c.IsHTMLElement("script") && !c.IsHTMLElement("style") && !c.IsHTMLElement("template") {
			c = c.FirstChild
			continue
		}
		for c != nil && c.NextSibling == nil {
			c = c.Parent
			if c == n {
				c = nil
			}
		}
		if c != nil {
			c = c.NextSibling
		}
	}
}

// addPseudo generates a ::before or ::after box for element n.
func (bd *builder) addPseudo(b *Box, n *dom.Node, p css.PseudoElement) {
	ps := bd.r.PseudoBox(n, p)
	if ps == nil || ps.Content.Kind != css.ContentList || ps.Display.IsNone() {
		return
	}
	d := ps.Display
	kind := kindInline
	inline := true
	if d.Outer != css.DisplayOuterInline || d.Inner != css.DisplayInnerFlow {
		inline = d.Outer == css.DisplayOuterInline
		kind = kindBlock
		switch d.Inner {
		case css.DisplayInnerFlex:
			kind = kindFlex
		case css.DisplayInnerGrid:
			kind = kindGrid
		}
	}
	pb := bd.newBox(n, ps, kind)
	pb.pseudo = p
	pb.inline = inline
	pb.depth = b.depth + 1
	bd.setupOutOfFlow(pb)
	bd.counters.enterPseudo(ps)
	bd.genContent(pb, n, ps, ps.Content.Items)
	bd.counters.leavePseudo()
	if len(pb.Kids) == 0 && pb.kind == kindInline && !hasInlineEdges(ps) {
		// still keep: an empty inline pseudo may carry background; but
		// with no edges and no content it is invisible.
	}
	bd.fixup(pb)
	b.add(pb)
}

func hasInlineEdges(cs *css.ComputedStyle) bool {
	return cs.BorderLeftWidth > 0 || cs.BorderRightWidth > 0 || !cs.PaddingLeft.IsZero() || !cs.PaddingRight.IsZero() ||
		!cs.MarginLeft.IsZero() || !cs.MarginRight.IsZero()
}

const (
	// maxGenContentBytes bounds text generated for a single pseudo-element
	// (counters(), quotes, attr(), var() content).
	maxGenContentBytes = 64 << 10
	// maxDocGenContentBytes bounds total generated content text across a
	// layout pass.
	maxDocGenContentBytes = 4 << 20
)

// genContent appends boxes for content items to pb.
func (bd *builder) genContent(pb *Box, n *dom.Node, cs *css.ComputedStyle, items []css.ContentItem) {
	var sb strings.Builder
	written := 0
	write := func(s string) bool {
		if s == "" {
			return true
		}
		rem := maxGenContentBytes - written
		if docRem := maxDocGenContentBytes - bd.genBytes; docRem < rem {
			rem = docRem
		}
		if rem <= 0 {
			return false
		}
		truncated := false
		if len(s) > rem {
			truncated = true
			// Cut on a UTF-8 rune boundary.
			cut := rem
			for cut > 0 && s[cut]&0xc0 == 0x80 {
				cut--
			}
			s = s[:cut]
		}
		sb.WriteString(s)
		written += len(s)
		bd.genBytes += len(s)
		return !truncated && written < maxGenContentBytes && bd.genBytes < maxDocGenContentBytes
	}
	flush := func() {
		if sb.Len() == 0 {
			return
		}
		tb := bd.newBox(n, cs, kindText)
		tb.inline = true
		tb.pseudo = pb.pseudo
		tb.text = transformText(sb.String(), cs.TextTransform)
		pb.add(tb)
		sb.Reset()
	}
	for _, it := range items {
		switch it.Kind {
		case css.ContentString:
			write(it.Text)
		case css.ContentAttr:
			if v, ok := n.GetAttribute(it.Text); ok {
				write(v)
			}
		case css.ContentCounter:
			write(formatCounter(bd.counters.value(it.Name), it.Style))
		case css.ContentCounters:
			vals := bd.counters.values(it.Name)
			for i, v := range vals {
				if i > 0 && !write(it.Text) {
					break
				}
				if !write(formatCounter(v, it.Style)) {
					break
				}
			}
		case css.ContentOpenQuote:
			write(bd.quote(cs, true))
		case css.ContentCloseQuote:
			write(bd.quote(cs, false))
		case css.ContentNoOpenQuote:
			bd.quotes++
		case css.ContentNoCloseQuote:
			if bd.quotes > 0 {
				bd.quotes--
			}
		case css.ContentImage:
			flush()
			if u, ok := it.Image.(*css.URLImage); ok && u.URL != "" {
				ib := bd.newBox(n, bd.anonStyle(cs, css.DisplayInline), kindReplaced)
				ib.inline = true
				ib.pseudo = pb.pseudo
				ib.repl = &replaced{kind: replImage, url: u.URL}
				bd.loadImage(ib, n, u.URL)
				pb.add(ib)
			}
		}
	}
	flush()
}

var defaultQuotes = [][2]string{{"\u201c", "\u201d"}, {"\u2018", "\u2019"}}

func (bd *builder) quote(cs *css.ComputedStyle, open bool) string {
	pairs := cs.Quotes.Pairs
	if cs.Quotes.Auto {
		pairs = defaultQuotes
	}
	if open {
		d := bd.quotes
		bd.quotes++
		if len(pairs) == 0 {
			return ""
		}
		if d >= len(pairs) {
			d = len(pairs) - 1
		}
		return pairs[d][0]
	}
	if bd.quotes == 0 {
		return ""
	}
	bd.quotes--
	d := bd.quotes
	if len(pairs) == 0 {
		return ""
	}
	if d >= len(pairs) {
		d = len(pairs) - 1
	}
	return pairs[d][1]
}

// makeMarker creates the ::marker box of list item b.
func (bd *builder) makeMarker(b *Box, n *dom.Node, cs *css.ComputedStyle) {
	ms := bd.r.PseudoStyle(n, css.PseudoMarker)
	if ms == nil {
		ms = bd.anonStyle(cs, css.DisplayInline)
	}
	if ms.Content.Kind == css.ContentNone {
		return
	}
	mb := bd.newBox(n, ms, kindInline)
	mb.pseudo = css.PseudoMarker
	mb.inline = true
	mb.depth = b.depth + 1
	if ms.Content.Kind == css.ContentList {
		bd.genContent(mb, n, ms, ms.Content.Items)
	} else {
		img := false
		if u, ok := cs.ListStyleImage.(*css.URLImage); ok && u.URL != "" {
			if im, ok := bd.t.res.Image(n, u.URL); ok && im != nil {
				ib := bd.newBox(n, bd.anonStyle(ms, css.DisplayInline), kindReplaced)
				ib.inline = true
				ib.pseudo = css.PseudoMarker
				ib.repl = &replaced{kind: replImage, url: u.URL}
				bd.loadImage(ib, n, u.URL)
				mb.add(ib)
				tb := bd.newBox(n, ms, kindText)
				tb.inline = true
				tb.pseudo = css.PseudoMarker
				tb.text = " "
				mb.add(tb)
				img = true
			}
		}
		if !img {
			lt := cs.ListStyleType
			if lt.None {
				return
			}
			s := markerText(lt, bd.counters.value("list-item"))
			if s == "" {
				return
			}
			tb := bd.newBox(n, ms, kindText)
			tb.inline = true
			tb.pseudo = css.PseudoMarker
			tb.text = s
			if !lt.IsString {
				tb.symbol = symbolOf(lt.Name)
			}
			mb.add(tb)
		}
	}
	if len(mb.Kids) == 0 {
		return
	}
	if cs.ListStylePosition == css.ListStylePositionInside {
		b.add(mb)
		return
	}
	mb.kind = kindMarker
	mb.Parent = b
	b.setMarker(mb)
}

// ---------------------------------------------------------------------------
// fixups (anonymous boxes)

func isCollapsibleWS(b *Box) bool {
	if b.kind != kindText {
		return false
	}
	if b.Style.WhiteSpaceCollapse != css.WhiteSpaceCollapseCollapse {
		return false
	}
	for i := 0; i < len(b.text); i++ {
		switch b.text[i] {
		case ' ', '\t', '\n', '\r', '\f':
		default:
			return false
		}
	}
	return true
}

// isWSOnlyText reports a text box holding only document white space,
// whatever its white-space value.
func isWSOnlyText(b *Box) bool {
	if b.kind != kindText {
		return false
	}
	for i := 0; i < len(b.text); i++ {
		switch b.text[i] {
		case ' ', '\t', '\n', '\r', '\f':
		default:
			return false
		}
	}
	return true
}

func isInlineLevel(b *Box) bool {
	switch b.kind {
	case kindText, kindBR, kindWBR, kindInline:
		return true
	}
	return b.inline && b.inFlow()
}

func isTablePart(k boxKind) bool {
	switch k {
	case kindRowGroup, kindRow, kindCell, kindColGroup, kindCol:
		return true
	}
	return false
}

// fixup normalizes b's children: anonymous block boxes in block containers
// with mixed content, anonymous flex/grid items, and anonymous table boxes
// around misparented table parts.
func (bd *builder) fixup(b *Box) {
	switch b.kind {
	case kindTable, kindRowGroup, kindRow:
		bd.fixupTablePart(b)
		return
	case kindTableWrapper, kindReplaced, kindText:
		return
	case kindColGroup, kindCol:
		// columns are not containers: their <col> children are kept as
		// they are (other content is never rendered)
		return
	}
	// misparented table parts → anonymous tables
	hasTablePart := false
	for _, c := range b.Kids {
		if isTablePart(c.kind) || (c.kind == kindBlock && c.Style.Display.Outer == css.DisplayOuterInternal && c.Style.Display.Inner == css.DisplayTableCaption) {
			hasTablePart = true
			break
		}
	}
	if hasTablePart {
		bd.wrapTableParts(b)
	}
	switch b.kind {
	case kindFlex, kindGrid:
		bd.wrapItems(b)
	case kindBlock, kindCell:
		bd.wrapInlineRuns(b)
	}
}

// wrapInlineRuns wraps runs of inline-level children in anonymous blocks
// when b also has block-level in-flow children.
func (bd *builder) wrapInlineRuns(b *Box) {
	hasBlock := false
	for _, c := range b.Kids {
		if c.inFlow() && !isInlineLevel(c) {
			hasBlock = true
			break
		}
	}
	if !hasBlock {
		return
	}
	out := make([]*Box, 0, len(b.Kids))
	var run []*Box
	flush := func() {
		if len(run) == 0 {
			return
		}
		real := false
		for _, c := range run {
			if isInlineLevel(c) && !isCollapsibleWS(c) {
				real = true
				break
			}
		}
		if !real {
			for _, c := range run {
				if !isInlineLevel(c) {
					out = append(out, c)
				}
			}
			run = run[:0]
			return
		}
		ab := bd.newBox(nil, bd.anonStyle(b.Style, css.DisplayBlock), kindBlock)
		ab.anon = true
		ab.Parent = b
		ab.depth = b.depth + 1
		for _, c := range run {
			ab.add(c)
		}
		out = append(out, ab)
		run = run[:0]
	}
	for _, c := range b.Kids {
		if c.inFlow() && !isInlineLevel(c) {
			flush()
			out = append(out, c)
			continue
		}
		run = append(run, c)
	}
	flush()
	b.Kids = out
	for _, c := range b.Kids {
		c.Parent = b
	}
}

// wrapItems wraps text runs of a flex/grid container in anonymous blocks
// (for -webkit-box, runs of any inline-level children).
func (bd *builder) wrapItems(b *Box) {
	legacy := b.Style.Display.Inner == css.DisplayInnerWebkitBox
	out := make([]*Box, 0, len(b.Kids))
	var run []*Box
	flush := func() {
		if len(run) == 0 {
			return
		}
		real := false
		for _, c := range run {
			// a run of text that is only white space is not rendered,
			// whatever its white-space value (CSS Flexbox §4, Grid §6)
			if legacy && !isCollapsibleWS(c) || !legacy && !isWSOnlyText(c) {
				real = true
			}
		}
		if real {
			ab := bd.newBox(nil, bd.anonStyle(b.Style, css.DisplayBlock), kindBlock)
			ab.anon = true
			ab.depth = b.depth + 1
			for _, c := range run {
				ab.add(c)
			}
			ab.Parent = b
			out = append(out, ab)
		}
		run = run[:0]
	}
	for _, c := range b.Kids {
		if c.kind == kindText || c.kind == kindBR || c.kind == kindWBR || (c.kind == kindInline || legacy && c.inline) && c.inFlow() {
			run = append(run, c)
			continue
		}
		flush()
		if c.inline && c.inFlow() {
			c.inline = false // flex/grid items are blockified
		}
		out = append(out, c)
	}
	flush()
	b.Kids = out
	for _, c := range b.Kids {
		c.Parent = b
	}
}

// ---------------------------------------------------------------------------
// tables

func (bd *builder) buildTable(w *Box, n *dom.Node, cs *css.ComputedStyle) {
	// wrapper keeps margins/position/float/effects; the grid box keeps
	// border/padding/background/sizing.
	ws := cs.Clone()
	ws.BorderTopWidth, ws.BorderRightWidth, ws.BorderBottomWidth, ws.BorderLeftWidth = 0, 0, 0, 0
	ws.BorderTopStyle, ws.BorderRightStyle, ws.BorderBottomStyle, ws.BorderLeftStyle = 0, 0, 0, 0
	ws.PaddingTop, ws.PaddingRight, ws.PaddingBottom, ws.PaddingLeft = css.LengthZero, css.LengthZero, css.LengthZero, css.LengthZero
	ws.BackgroundColor = css.Transparent
	ws.BackgroundImage = nil
	ws.BoxShadow = nil
	ws.Width, ws.Height = css.LengthAuto, css.LengthAuto
	ws.MinWidth, ws.MinHeight = css.LengthAuto, css.LengthAuto
	ws.MaxWidth, ws.MaxHeight = css.LengthNone, css.LengthNone
	ws.BoxSizing = css.BoxSizingContentBox
	ws.OverflowX, ws.OverflowY = css.OverflowVisible, css.OverflowVisible
	ws.BorderTopLeftRadius, ws.BorderTopRightRadius, ws.BorderBottomLeftRadius, ws.BorderBottomRightRadius = css.Radius{}, css.Radius{}, css.Radius{}, css.Radius{}
	w.Style = ws

	gs := cs.Clone()
	gs.MarginTop, gs.MarginRight, gs.MarginBottom, gs.MarginLeft = css.LengthZero, css.LengthZero, css.LengthZero, css.LengthZero
	gs.Position = css.PositionStatic
	gs.Float = css.FloatNone
	gs.Top, gs.Right, gs.Bottom, gs.Left = css.LengthAuto, css.LengthAuto, css.LengthAuto, css.LengthAuto
	gs.Opacity = 1
	gs.Transform = nil
	gs.Translate, gs.Rotate, gs.Scale = css.Translate{None: true}, css.Rotate{None: true}, css.Scale{None: true}
	gs.Filter = nil
	gs.ZIndex = css.ZIndex{Auto: true}
	gs.Isolation = css.IsolationAuto
	gs.MixBlendMode = css.BlendModeNormal
	gs.OutlineWidth, gs.OutlineStyle = 0, css.BorderStyleNone
	gs.Display = css.DisplayTable
	g := bd.newBox(n, gs, kindTable)
	g.depth = w.depth + 1

	tmp := bd.newBox(n, gs, kindBlock) // collect children
	tmp.depth = w.depth
	bd.addPseudo(tmp, n, css.PseudoBefore)
	if w.depth >= maxBoxDepth {
		bd.flattenChildren(tmp, n)
	} else {
		bd.addChildren(tmp, n)
	}
	bd.addPseudo(tmp, n, css.PseudoAfter)
	var top, bottom []*Box
	for _, c := range tmp.Kids {
		if c.kind == kindBlock && c.Style.Display.Outer == css.DisplayOuterInternal && c.Style.Display.Inner == css.DisplayTableCaption {
			if c.Style.CaptionSide == css.CaptionSideBottom {
				bottom = append(bottom, c)
			} else {
				top = append(top, c)
			}
			continue
		}
		g.add(c)
	}
	bd.fixupTablePart(g)
	for _, c := range top {
		w.add(c)
	}
	w.add(g)
	for _, c := range bottom {
		w.add(c)
	}
}

// fixupTablePart wraps misparented children of table / row group / row
// boxes in anonymous rows and cells, and drops whitespace.
func (bd *builder) fixupTablePart(b *Box) {
	var want func(c *Box) bool
	var wrapKind boxKind
	switch b.kind {
	case kindTable:
		want = func(c *Box) bool {
			return c.kind == kindRowGroup || c.kind == kindColGroup || c.kind == kindCol || (c.kind == kindRow)
		}
		wrapKind = kindRow
	case kindRowGroup:
		want = func(c *Box) bool { return c.kind == kindRow }
		wrapKind = kindRow
	case kindRow:
		want = func(c *Box) bool { return c.kind == kindCell }
		wrapKind = kindCell
	default:
		return
	}
	out := make([]*Box, 0, len(b.Kids))
	var run []*Box
	flush := func() {
		if len(run) == 0 {
			return
		}
		real := false
		for _, c := range run {
			if !isCollapsibleWS(c) {
				real = true
			}
		}
		if !real {
			run = run[:0]
			return
		}
		var d css.Display
		if wrapKind == kindRow {
			d = css.Display{Outer: css.DisplayOuterInternal, Inner: css.DisplayTableRow}
		} else {
			d = css.Display{Outer: css.DisplayOuterInternal, Inner: css.DisplayTableCell}
		}
		ab := bd.newBox(nil, bd.anonStyle(b.Style, d), wrapKind)
		ab.anon = true
		ab.depth = b.depth + 1
		ab.colSpan, ab.rowSpan = 1, 1
		for _, c := range run {
			ab.add(c)
		}
		if wrapKind == kindRow {
			bd.fixupTablePart(ab)
		} else {
			bd.fixup(ab)
		}
		ab.Parent = b
		out = append(out, ab)
		run = run[:0]
	}
	for _, c := range b.Kids {
		if want(c) {
			flush()
			out = append(out, c)
			continue
		}
		if b.kind == kindTable && c.kind == kindCell {
			run = append(run, c)
			continue
		}
		run = append(run, c)
	}
	flush()
	b.Kids = out
	for _, c := range b.Kids {
		c.Parent = b
	}
	// rows directly in a table → anonymous row groups
	if b.kind == kindTable {
		out = out[:0:0]
		var rows []*Box
		flushRows := func() {
			if len(rows) == 0 {
				return
			}
			rg := bd.newBox(nil, bd.anonStyle(b.Style, css.Display{Outer: css.DisplayOuterInternal, Inner: css.DisplayTableRowGroup}), kindRowGroup)
			rg.anon = true
			rg.depth = b.depth + 1
			for _, r := range rows {
				rg.add(r)
			}
			rg.Parent = b
			out = append(out, rg)
			rows = nil
		}
		for _, c := range b.Kids {
			if c.kind == kindRow {
				rows = append(rows, c)
				continue
			}
			flushRows()
			out = append(out, c)
		}
		flushRows()
		b.Kids = out
		for _, c := range b.Kids {
			c.Parent = b
		}
	}
}

// wrapTableParts wraps consecutive misparented table parts of b in an
// anonymous table.
func (bd *builder) wrapTableParts(b *Box) {
	out := make([]*Box, 0, len(b.Kids))
	var run []*Box
	flush := func() {
		if len(run) == 0 {
			return
		}
		inline := isInlineLevel(b) || b.kind == kindInline
		wd := css.DisplayTable
		if inline {
			wd = css.Display{Outer: css.DisplayOuterInline, Inner: css.DisplayInnerTable}
		}
		ws := bd.anonStyle(b.Style, wd)
		w := bd.newBox(nil, ws, kindTableWrapper)
		w.anon = true
		w.inline = inline
		w.depth = b.depth + 1
		g := bd.newBox(nil, bd.anonStyle(b.Style, css.DisplayTable), kindTable)
		g.anon = true
		g.depth = w.depth + 1
		for _, c := range run {
			if c.kind == kindBlock { // caption
				w.add(c)
				continue
			}
			g.add(c)
		}
		bd.fixupTablePart(g)
		w.add(g)
		w.Parent = b
		out = append(out, w)
		run = run[:0]
	}
	for _, c := range b.Kids {
		if isTablePart(c.kind) || (c.kind == kindBlock && c.Style.Display.Outer == css.DisplayOuterInternal && c.Style.Display.Inner == css.DisplayTableCaption) {
			run = append(run, c)
			continue
		}
		if len(run) > 0 && isCollapsibleWS(c) {
			continue
		}
		flush()
		out = append(out, c)
	}
	flush()
	b.Kids = out
	for _, c := range b.Kids {
		c.Parent = b
	}
}

func cellSpans(n *dom.Node) (int, int) {
	return attrInt(n, "colspan", 1, 1, 1000), attrInt(n, "rowspan", 1, 0, 65534)
}

func attrInt(n *dom.Node, name string, def, lo, hi int) int {
	if n == nil {
		return def
	}
	v, ok := n.GetAttribute(name)
	if !ok {
		return def
	}
	v = strings.TrimSpace(v)
	end := 0
	for end < len(v) && (v[end] >= '0' && v[end] <= '9' || (end == 0 && (v[end] == '-' || v[end] == '+'))) {
		end++
	}
	i, err := strconv.Atoi(v[:end])
	if err != nil {
		return def
	}
	if i < lo {
		if name == "colspan" || name == "span" {
			return def
		}
		i = lo
	}
	if i > hi {
		i = hi
	}
	return i
}

// ---------------------------------------------------------------------------
// text-transform

func transformText(s string, tt css.TextTransform) string {
	switch tt {
	case css.TextTransformUppercase:
		return strings.ToUpper(s)
	case css.TextTransformLowercase:
		return strings.ToLower(s)
	case css.TextTransformCapitalize:
		var sb strings.Builder
		sb.Grow(len(s))
		start := true
		for _, r := range s {
			if isWordChar(r) {
				if start {
					sb.WriteString(strings.ToTitle(string(r)))
				} else {
					sb.WriteRune(r)
				}
				start = false
			} else {
				sb.WriteRune(r)
				if r != '\'' && r != '\u2019' {
					start = true
				}
			}
		}
		return sb.String()
	case css.TextTransformFullWidth:
		var sb strings.Builder
		for _, r := range s {
			if r == ' ' {
				sb.WriteRune(0x3000)
			} else if r > 0x20 && r < 0x7F {
				sb.WriteRune(r - 0x21 + 0xFF01)
			} else {
				sb.WriteRune(r)
			}
		}
		return sb.String()
	}
	return s
}

func isWordChar(r rune) bool {
	return r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r > 0x7F && !isSpaceRune(r)
}

func isSpaceRune(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\f', 0xA0, 0x3000:
		return true
	}
	return false
}
