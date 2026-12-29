package layout

import (
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/layout/fc"
)

type itemKind uint8

const (
	itText itemKind = iota
	itOpen
	itClose
	itAtomic
	itBR
	itFloat
	itAbs
	itBlock // block-level box inside an inline (block-in-inline)
)

// inlineItem is one piece of an inline formatting context's content.
// (The small fields are grouped to pack the struct: an inline formatting
// context keeps its items, TestInlineSizes.)
type inlineItem struct {
	kind       itemKind
	level      uint8
	ws         css.WhiteSpaceCollapse
	nowrap     bool
	shaped     bool
	vertical   bool
	symbol     markerSym
	box        *Box
	style      *css.ComputedStyle
	start, end int // byte range in ifcData.para
	font       *fontInfo
	glyphs     text.PackedGlyphs
	gfonts     *text.GlyphFonts
	cum        []float64 // cum[i] = advance of para[start:start+i]
	decos      []decoration
	edge       float64   // open: start edge (margin+border+padding); close: end edge
	w          float64   // atomic: margin-box width
	ascent     float64   // atomic: distance from margin-box top to baseline
	lang       string    // content language (inherited lang attribute)
	slice      sliceHint // sliceGlyphs scan position (inline_line.go)
}

type ifcData struct {
	items   []inlineItem
	base    []inlineItem // items without ::first-line styling (nil until first layout)
	para    string
	breaks  []text.Break
	allowed []bool // per break: soft wrap allowed
	hasBidi bool
	// aliased: fragments share the glyphs of items (sliceGlyphs)
	aliased bool
	// bidi controls for unicode-bidi on inline boxes, inserted before
	// paragraph offset pos when resolving embedding levels
	bidiCtl []bidiCtl
	// firstDerive maps styles to their ::first-line derived styles while
	// the first line is laid out with them (nil otherwise)
	firstDerive func(*css.ComputedStyle) *css.ComputedStyle
	rtl         bool
}

// ---------------------------------------------------------------------------
// collection

func (l *lctx) collectInline(root *Box) *ifcData {
	d := &ifcData{rtl: root.Style.UsedDirection() == css.DirectionRtl}
	// The items are collected in a buffer of the layout pass and kept
	// in an array of their exact number (keepItems): grown by append,
	// a third of the items' arrays was spare capacity.
	buf := l.itemBuf
	l.itemBuf = nil
	d.items = buf[:0]
	var sb strings.Builder
	prevSpace := true
	base := l.inheritedDecos(root)
	vr := verticalFlowRoot(root)
	vertical := vr != nil && (vr.rare == nil || !vr.rare.sideways)
	rootLang := ""
	if n := nodeOf(root); n != nil {
		rootLang = n.Lang()
	}
	var walk func(p *Box, decos []decoration, lang string, depth int)
	walk = func(p *Box, decos []decoration, lang string, depth int) {
		for _, c := range p.Kids {
			l.t.tick()
			c.ifcRoot = root
			switch {
			case c.kind == kindText:
				s := lineSeparatorsToZWSP(processWS(c.text, c.Style, &prevSpace))
				if s == "" {
					continue
				}
				start := sb.Len()
				sb.WriteString(s)
				d.items = append(d.items, inlineItem{kind: itText, box: c, style: c.Style, start: start, end: sb.Len(),
					ws: c.Style.WhiteSpaceCollapse, nowrap: c.Style.TextWrapMode == css.TextWrapModeNowrap, decos: decos, lang: lang,
					vertical: vertical, symbol: c.symbol})
			case c.kind == kindBR:
				start := sb.Len()
				sb.WriteByte('\n')
				d.items = append(d.items, inlineItem{kind: itBR, box: c, style: c.Style, start: start, end: start + 1})
				prevSpace = true
			case c.kind == kindWBR:
				start := sb.Len()
				sb.WriteString("\u200b")
				d.items = append(d.items, inlineItem{kind: itText, box: c, style: p.Style, start: start, end: sb.Len(), ws: css.WhiteSpaceCollapsePreserve, lang: lang})
			case c.abspos:
				d.items = append(d.items, inlineItem{kind: itAbs, box: c, style: c.Style, start: sb.Len(), end: sb.Len()})
			case c.float != css.FloatNone:
				d.items = append(d.items, inlineItem{kind: itFloat, box: c, style: c.Style, start: sb.Len(), end: sb.Len()})
			case c.kind == kindInline:
				open, closing := bidiControls(c.Style)
				if open != "" {
					d.bidiCtl = append(d.bidiCtl, bidiCtl{sb.Len(), open})
				}
				dd := decos
				if c.Style.TextDecorationLine != 0 {
					dd = append(decos[:len(decos):len(decos)], l.decoFor(c.Style))
				}
				d.items = append(d.items, inlineItem{kind: itOpen, box: c, style: c.Style, start: sb.Len(), end: sb.Len()})
				cl := lang
				if hasLangAttr(c.Node) {
					cl = c.Node.Lang()
				}
				if depth < maxBoxDepth {
					walk(c, dd, cl, depth+1)
				}
				d.items = append(d.items, inlineItem{kind: itClose, box: c, style: c.Style, start: sb.Len(), end: sb.Len()})
				if closing != "" {
					d.bidiCtl = append(d.bidiCtl, bidiCtl{sb.Len(), closing})
				}
			case c.inline:
				start := sb.Len()
				sb.WriteString("\uFFFC")
				d.items = append(d.items, inlineItem{kind: itAtomic, box: c, style: c.Style, start: start, end: sb.Len(),
					nowrap: p.Style.TextWrapMode == css.TextWrapModeNowrap})
				prevSpace = false
			default:
				start := sb.Len()
				sb.WriteString("\uFFFC")
				d.items = append(d.items, inlineItem{kind: itBlock, box: c, style: c.Style, start: start, end: sb.Len()})
				prevSpace = true
			}
		}
	}
	walk(root, base, rootLang, 0)
	collected := d.items
	d.para = sb.String()
	d.breaks = l.lineBreaks(d, root.Style, rootLang)
	d.breaks = d.breakSpaces(d.breaks)
	d.computeAllowed()
	d.hasBidi = d.rtl || len(d.bidiCtl) > 0 || needsBidi(d.para)
	if d.hasBidi {
		l.splitBidi(d, vertical)
	}
	l.keepItems(d, buf, collected)
	return d
}

// maxItemBuf bounds the item buffer a layout pass keeps for
// collectInline (items; the items of larger inline formatting contexts
// are collected in an array of their own).
const maxItemBuf = 256

// keepItems gives d's items an array of their exact number when they
// are in the collection buffer or their array has much spare capacity,
// and hands the buffer back to the layout pass: collected (the array
// collectInline appended to) or, when that grew past maxItemBuf, buf
// (the buffer it started with). No items: nil, which marks an inline
// formatting context to collect (layoutInlineContent).
func (l *lctx) keepItems(d *ifcData, buf, collected []inlineItem) {
	keep := cap(collected) <= maxItemBuf
	items := d.items
	switch n := len(items); {
	case n == 0:
		d.items = nil
	case keep && len(collected) > 0 && &items[0] == &collected[0], cap(items)-n > n/8:
		d.items = make([]inlineItem, n)
		copy(d.items, items)
	}
	if !keep {
		// (append left the first items in buf when it moved to a
		// larger array)
		collected = buf[:cap(buf)]
	}
	if cap(collected) > 0 {
		clear(collected) // the items hold boxes and styles
		l.itemBuf = collected[:0]
	}
}

// lineBreakOptions returns the soft wrap rules of word-break and line-break.
func lineBreakOptions(cs *css.ComputedStyle, lang string) text.LineBreakOptions {
	opts := text.LineBreakOptions{Lang: lang}
	switch cs.WordBreak {
	case css.WordBreakBreakAll:
		opts.WordBreak = text.WordBreakBreakAll
	case css.WordBreakKeepAll:
		opts.WordBreak = text.WordBreakKeepAll
	}
	switch cs.LineBreak {
	case css.LineBreakAnywhere:
		opts.Anywhere = true
	case css.LineBreakStrict:
		opts.Strict = true
	case css.LineBreakNormal:
		opts.Normal = true
	case css.LineBreakLoose:
		opts.Loose = true
	}
	return opts
}

// lineSpan is the part of the paragraph one content item takes, with the
// indexes of the rules for the soft wrap opportunities inside it and at
// its start.
type lineSpan struct {
	start, end int
	in, before int
}

// lineBreaks returns the soft wrap opportunities of d's paragraph.
// word-break and line-break of a text's own element apply inside it; at
// the boundary of two elements those of their nearest common ancestor do,
// and after a space those of the element holding the space (CSS Text 3
// §5.1).
func (l *lctx) lineBreaks(d *ifcData, root *css.ComputedStyle, lang string) []text.Break {
	// the distinct rules in use, the block's first: at most one per pair
	// of word-break and line-break values
	rules := []text.LineBreakOptions{lineBreakOptions(root, lang)}
	ruleOf := func(cs *css.ComputedStyle) int {
		o := lineBreakOptions(cs, lang)
		for i := range rules {
			if rules[i] == o {
				return i
			}
		}
		rules = append(rules, o)
		return len(rules) - 1
	}
	find := func(o text.LineBreakOptions) []text.Break {
		br := l.t.lineBreaksLong(d.para, o)
		if !o.Anywhere && o.WordBreak != text.WordBreakBreakAll {
			br = tailorBreaks(d.para, br)
		}
		return br
	}
	differs := false
	for i := range d.items {
		it := &d.items[i]
		if (it.kind == itText || it.kind == itOpen) && (it.style.WordBreak != root.WordBreak || it.style.LineBreak != root.LineBreak) {
			differs = true
			break
		}
	}
	if !differs {
		return find(rules[0])
	}
	var spans []lineSpan
	open := []int{0} // the rules of the root and the open inline boxes
	common := 0      // the fewest of them open since the last content
	for i := range d.items {
		it := &d.items[i]
		switch {
		case it.kind == itOpen:
			open = append(open, ruleOf(it.style))
		case it.kind == itClose:
			if len(open) > 1 {
				open = open[:len(open)-1]
				common = min(common, len(open)-1)
			}
		case it.end > it.start:
			sp := lineSpan{start: it.start, end: it.end, before: open[common]}
			if it.kind == itText {
				sp.in = ruleOf(it.style)
			}
			spans = append(spans, sp)
			common = len(open) - 1
		}
	}
	used := make([]bool, len(rules))
	used[0] = true
	for i := range spans {
		used[spans[i].in], used[spans[i].before] = true, true
	}
	// Every position belongs to one rule. One rule at a time, so that a long
	// paragraph never holds the unfiltered lists of all of them.
	var out []text.Break
	for r := range rules {
		if !used[r] {
			continue
		}
		j := 0
		for _, br := range find(rules[r]) {
			l.t.tick()
			for j < len(spans) && spans[j].end <= br.Pos {
				j++
			}
			rule := 0
			switch {
			case j == len(spans):
			case br.Pos > spans[j].start:
				rule = spans[j].in
			case j > 0 && d.para[br.Pos-1] == ' ':
				rule = spans[j-1].in
			default:
				rule = spans[j].before
			}
			if rule == r {
				out = append(out, br)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pos < out[j].Pos })
	return out
}

// tailorBreaks applies Blink's (and WebKit's) ASCII line break table
// where it differs from UAX #14: no break after a solidus before an
// ASCII letter or digit (URLs and paths stay unbroken), and a break
// between a hyphen-minus and an ASCII digit when the hyphen follows an
// ASCII letter or digit ("ABCD-1234", "2024-12-01"; UAX #14 LB25 keeps
// HY × NU, which Blink applies only where the hyphen may be a minus sign).
func tailorBreaks(para string, br []text.Break) []text.Break {
	var out []text.Break
	changed := false
	q := 0 // scan position for hyphens
	nextHyphen := func() int {
		for q < len(para) {
			i := strings.IndexByte(para[q:], '-')
			if i < 0 {
				q = len(para)
				return -1
			}
			p := q + i
			q = p + 1
			if p > 0 && p+1 < len(para) && isASCIIAlnum(para[p-1]) && para[p+1] >= '0' && para[p+1] <= '9' {
				return p + 1
			}
		}
		return -1
	}
	add := nextHyphen()
	for i, b := range br {
		for add >= 0 && add <= b.Pos {
			if add < b.Pos {
				if !changed {
					out, changed = append(make([]text.Break, 0, len(br)+4), br[:i]...), true
				}
				out = append(out, text.Break{Pos: add})
			}
			add = nextHyphen()
		}
		if !b.Mandatory && b.Pos > 0 && b.Pos < len(para) && para[b.Pos-1] == '/' && isASCIIAlnum(para[b.Pos]) {
			if !changed {
				out, changed = append(make([]text.Break, 0, len(br)), br[:i]...), true
			}
			continue
		}
		if changed {
			out = append(out, b)
		}
	}
	if !changed {
		return br
	}
	return out
}

// breakSpaces adds a soft wrap opportunity after every preserved space
// of white-space: break-spaces text.
func (d *ifcData) breakSpaces(br []text.Break) []text.Break {
	var add []int
	for _, it := range d.items {
		if it.kind != itText || it.ws != css.WhiteSpaceCollapseBreakSpaces {
			continue
		}
		for q := it.start; q < it.end && len(add) < 1_000_000; q++ {
			if c := d.para[q]; (c == ' ' || c == '\t') && q+1 < len(d.para) {
				add = append(add, q+1)
			}
		}
	}
	if len(add) == 0 {
		return br
	}
	out := make([]text.Break, 0, len(br)+len(add))
	i, j := 0, 0
	for i < len(br) || j < len(add) {
		switch {
		case j >= len(add) || i < len(br) && br[i].Pos < add[j]:
			out = append(out, br[i])
			i++
		case i < len(br) && br[i].Pos == add[j]:
			out = append(out, br[i])
			i++
			j++
		default:
			out = append(out, text.Break{Pos: add[j]})
			j++
		}
	}
	return out
}

func isASCIIAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// lineSeparatorsToZWSP renders U+2028 LINE SEPARATOR and U+2029
// PARAGRAPH SEPARATOR as U+200B (same UTF-8 length, so offsets are kept):
// UAX #14 makes them mandatory breaks (BK), but CSS Text only forces breaks
// at segment breaks (LF), and Chromium and Firefox render them as an
// invisible soft wrap opportunity that nowrap suppresses.
func lineSeparatorsToZWSP(s string) string {
	if !strings.Contains(s, "\u2028") && !strings.Contains(s, "\u2029") {
		return s
	}
	return lineSepReplacer.Replace(s)
}

var lineSepReplacer = strings.NewReplacer("\u2028", "\u200b", "\u2029", "\u200b")

// processWS applies white-space processing to s.
func processWS(s string, cs *css.ComputedStyle, prevSpace *bool) string {
	switch cs.WhiteSpaceCollapse {
	case css.WhiteSpaceCollapseCollapse:
		var b []byte
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' {
				if *prevSpace {
					continue
				}
				b = append(b, ' ')
				*prevSpace = true
				continue
			}
			b = append(b, c)
			*prevSpace = false
		}
		return string(b)
	case css.WhiteSpaceCollapsePreserveBreaks:
		var b []byte
		for i := 0; i < len(s); i++ {
			c := s[i]
			switch c {
			case '\n':
				for len(b) > 0 && b[len(b)-1] == ' ' {
					b = b[:len(b)-1]
				}
				b = append(b, '\n')
				*prevSpace = true
			case ' ', '\t', '\r', '\f':
				if *prevSpace {
					continue
				}
				b = append(b, ' ')
				*prevSpace = true
			default:
				b = append(b, c)
				*prevSpace = false
			}
		}
		return string(b)
	case css.WhiteSpaceCollapseDiscard:
		var b []byte
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' {
				continue
			}
			b = append(b, c)
		}
		*prevSpace = false
		return string(b)
	}
	// preserve / preserve-spaces / break-spaces
	if strings.IndexByte(s, '\r') >= 0 {
		s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	}
	if cs.WhiteSpaceCollapse == css.WhiteSpaceCollapsePreserveSpaces {
		s = strings.ReplaceAll(s, "\n", " ")
	}
	*prevSpace = strings.HasSuffix(s, "\n")
	return s
}

func (d *ifcData) itemAt(pos int) *inlineItem {
	// last item with start <= pos < end (content items only)
	i := sort.Search(len(d.items), func(i int) bool { return d.items[i].start > pos }) - 1
	for ; i >= 0; i-- {
		it := &d.items[i]
		if it.end > it.start && pos >= it.start && pos < it.end {
			return it
		}
		if it.end > it.start && it.end <= pos {
			return nil
		}
	}
	return nil
}

// computeAllowed suppresses soft wrap opportunities inside nowrap text.
func (d *ifcData) computeAllowed() {
	d.allowed = make([]bool, len(d.breaks))
	for k, br := range d.breaks {
		if br.Mandatory {
			d.allowed[k] = true
			continue
		}
		ok := true
		if it := d.itemAt(br.Pos - 1); it != nil && it.nowrap {
			ok = false
		}
		if it := d.itemAt(br.Pos); it != nil && it.nowrap && br.Pos > it.start {
			ok = false
		}
		d.allowed[k] = ok
	}
}

// nextBreak returns the first break opportunity after off: its position
// and whether it is mandatory.
func (d *ifcData) nextBreak(off int) (int, bool) {
	k := sort.Search(len(d.breaks), func(i int) bool { return d.breaks[i].Pos > off })
	for ; k < len(d.breaks); k++ {
		if d.allowed[k] {
			return d.breaks[k].Pos, d.breaks[k].Mandatory
		}
	}
	return len(d.para), true
}

// hasLangAttr reports whether element n has its own lang or xml:lang
// attribute (so its content language differs from its parent's).
func hasLangAttr(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode {
		return false
	}
	for _, a := range n.Attrs {
		if a.Name == "lang" {
			return true
		}
	}
	return false
}

// itemOpts returns the shaping options of a text item.
func (l *lctx) itemOpts(it *inlineItem) text.ShapeOptions {
	o := l.shapeOpts(it.style, it.level%2 == 1)
	if it.vertical {
		switch it.style.TextOrientation {
		case css.TextOrientationMixed:
			o.Orientation = text.VerticalMixed
		case css.TextOrientationUpright:
			o.Orientation = text.VerticalUpright
		}
	}
	o.Language = it.lang
	return o
}

// shapeItems shapes all unshaped text items of d. Adjacent text items
// with the same font, shaping options and bidi level are shaped together
// (as Blink does), so ligatures, kerning, Arabic joining and Indic
// syllables cross inline element boundaries; the glyphs are then split
// per item by cluster. Where the font changes inside an Arabic-script
// word, the pieces are shaped with a zero width joiner on the joining
// side so that the letters keep their connected forms. Finally, soft wrap
// opportunities inside a glyph cluster are suppressed.
func (l *lctx) shapeItems(d *ifcData) {
	items := d.items
	para := d.para
	changed := false
	for i := 0; i < len(items); {
		l.t.tick()
		it := &items[i]
		if it.kind != itText || it.shaped {
			i++
			continue
		}
		it.font = l.font(it.style)
		if it.font.face == nil || it.symbol != 0 {
			l.shapeItem(it, para)
			i++
			continue
		}
		opts := l.itemOpts(it)
		caps := synthCapsFor(it.style, it.font)
		members := []int{i}
		last := i
		j := i + 1
		for ; j < len(items); j++ {
			nx := &items[j]
			if nx.kind == itOpen || nx.kind == itClose {
				continue
			}
			if nx.kind != itText || nx.shaped || nx.start != items[last].end || nx.level != it.level || nx.symbol != 0 {
				break
			}
			nf := l.font(nx.style)
			if nf != it.font {
				break
			}
			no := l.itemOpts(nx)
			if !sameShaping(&opts, &no) || synthCapsFor(nx.style, nf) != caps {
				break
			}
			members = append(members, j)
			last = j
		}
		gs, ge := it.start, items[last].end
		src := para[gs:ge]
		pre, post := l.joinContext(items, i, last, para)
		shapeSrc := src
		off := 0
		if pre {
			shapeSrc = zwj + shapeSrc
			off = len(zwj)
		}
		if post {
			shapeSrc += zwj
		}
		rtl := it.level%2 == 1
		glyphs := l.shapeLong(it.font, shapeSrc, opts, caps, rtl)
		if rtl {
			// RTL shaping mirrors brackets and returns visual order; keep
			// logical order here (lines reverse RTL runs when emitted)
			for a, b := 0, len(glyphs)-1; a < b; a, b = a+1, b-1 {
				glyphs[a], glyphs[b] = glyphs[b], glyphs[a]
			}
		}
		// split per member by cluster (clusters are non-decreasing now)
		k := 0
		for k < len(glyphs) && glyphs[k].Cluster < off {
			k++ // joiner context
		}
		var pfonts text.GlyphFonts // one face table for the whole shaped run
		for mi, m := range members {
			mt := &items[m]
			mt.shaped = true
			mt.font = it.font
			end := mt.end - gs + off
			if mi == len(members)-1 {
				end = len(src) + off
			}
			k0 := k
			for k < len(glyphs) && glyphs[k].Cluster < end {
				k++
			}
			// glyphs is ours (text.Shape returns a copy of cached
			// results): each member keeps its own disjoint part
			g := glyphs[k0:k:k]
			base := mt.start - gs + off
			x := 0.0
			for q := range g {
				g[q].Cluster -= base
				if g[q].Cluster < 0 {
					g[q].Cluster = 0
				}
				g[q].X = x
				x += g[q].Advance
			}
			mt.glyphs = pfonts.Pack(g)
			if len(mt.glyphs) > 0 {
				mt.gfonts = &pfonts
			}
			l.finishItem(mt, para)
		}
		changed = true
		i = j
	}
	if changed {
		d.clusterBreaks()
	}
}

// zwj is U+200D ZERO WIDTH JOINER.
const zwj = "\u200d"

// joinContext reports whether the text of items first..last must be
// shaped with a joiner before / after it: the neighbouring text (in
// another font) continues an Arabic-script word that joins across the
// boundary.
func (l *lctx) joinContext(items []inlineItem, first, last int, para string) (pre, post bool) {
	it := &items[first]
	// previous text item
	for p := first - 1; p >= 0; p-- {
		pt := &items[p]
		if pt.kind == itOpen || pt.kind == itClose {
			continue
		}
		if pt.kind == itText && pt.end == it.start && pt.level == it.level && pt.end > pt.start {
			r0, _ := utf8.DecodeLastRuneInString(para[pt.start:pt.end])
			r1, _ := utf8.DecodeRuneInString(para[it.start:it.end])
			if isJoiningScript(r0) && isJoiningScript(r1) {
				pre = l.joinsAcross(pt, para[pt.start:pt.end], true) && l.joinsAcross(it, para[it.start:items[last].end], false)
			}
		}
		break
	}
	lt := &items[last]
	for n := last + 1; n < len(items); n++ {
		nt := &items[n]
		if nt.kind == itOpen || nt.kind == itClose {
			continue
		}
		if nt.kind == itText && nt.start == lt.end && nt.level == lt.level && nt.end > nt.start {
			r0, _ := utf8.DecodeLastRuneInString(para[lt.start:lt.end])
			r1, _ := utf8.DecodeRuneInString(para[nt.start:nt.end])
			if isJoiningScript(r0) && isJoiningScript(r1) {
				post = l.joinsAcross(lt, para[it.start:lt.end], true) && l.joinsAcross(nt, para[nt.start:nt.end], false)
			}
		}
		break
	}
	return pre, post
}

// joinsAcross reports whether the end (forward) or the start (!forward)
// of s, in item it's font, takes a connected form next to a joiner: the
// shaper decides, so no joining-type tables are needed here.
func (l *lctx) joinsAcross(it *inlineItem, s string, forward bool) bool {
	f := l.font(it.style)
	if f.face == nil || s == "" {
		return false
	}
	// a short piece of the boundary word is enough
	if forward {
		for n, i := 0, len(s); i > 0; n++ {
			_, sz := utf8.DecodeLastRuneInString(s[:i])
			i -= sz
			if n >= 4 || i == 0 {
				s = s[i:]
				break
			}
		}
	} else {
		for n, i := 0, 0; i < len(s); n++ {
			_, sz := utf8.DecodeRuneInString(s[i:])
			i += sz
			if n >= 4 || i == len(s) {
				s = s[:i]
				break
			}
		}
	}
	o := l.itemOpts(it)
	plain := text.Shape(f.face, f.size, s, o)
	var joined text.Glyphs
	off := 0
	if forward {
		joined = text.Shape(f.face, f.size, s+zwj, o)
	} else {
		joined = text.Shape(f.face, f.size, zwj+s, o)
		off = len(zwj)
	}
	var ids []text.GlyphID
	for _, g := range joined {
		if c := g.Cluster - off; c >= 0 && c < len(s) {
			ids = append(ids, g.ID)
		}
	}
	if len(ids) != len(plain) {
		return true
	}
	for k := range plain {
		if plain[k].ID != ids[k] {
			return true
		}
	}
	return false
}

// isJoiningScript reports whether r belongs to a cursive joining script
// (Arabic, Syriac, N'Ko, Mongolian and related blocks).
func isJoiningScript(r rune) bool {
	return r >= 0x0600 && r <= 0x08FF || r >= 0xFB50 && r <= 0xFDFF || r >= 0xFE70 && r <= 0xFEFF ||
		r >= 0x1800 && r <= 0x18AF || r >= 0x10D00 && r <= 0x10D3F || r >= 0x10F30 && r <= 0x10F6F || r == 0x200C || r == 0x200D
}

// clusterBreaks suppresses soft wrap opportunities that fall inside a
// glyph cluster (a ligature, an Indic syllable, an emoji sequence).
func (d *ifcData) clusterBreaks() {
	for k, br := range d.breaks {
		if br.Mandatory || !d.allowed[k] {
			continue
		}
		it := d.itemAt(br.Pos)
		if it == nil || it.kind != itText || !it.shaped || br.Pos <= it.start {
			continue
		}
		if it.insideCluster(br.Pos-it.start, d.para[it.start:it.end]) {
			d.allowed[k] = false
		}
	}
}

// insideCluster reports whether item-relative byte offset rel is strictly
// inside a glyph cluster of the item (glyphs in logical order).
func (it *inlineItem) insideCluster(rel int, s string) bool {
	g := it.glyphs
	if rel <= 0 || rel >= len(s) || len(g) == 0 {
		return false
	}
	switch s[rel] {
	case ' ', '\n', '\t':
		return false
	}
	k := sort.Search(len(g), func(i int) bool { return int(g[i].Cluster) >= rel })
	if k < len(g) && int(g[k].Cluster) == rel {
		return false
	}
	// no glyph starts at rel: it is covered by the cluster before it
	return k > 0
}

func (l *lctx) shapeItem(it *inlineItem, para string) {
	if it.shaped {
		return
	}
	it.shaped = true
	it.font = l.font(it.style)
	s := para[it.start:it.end]
	if it.symbol != 0 {
		l.symbolItem(it, s)
		return
	}
	if it.font.face != nil {
		rtl := it.level%2 == 1
		g := shapeWith(it.font, s, l.itemOpts(it), synthCapsFor(it.style, it.font))
		if rtl {
			// RTL shaping mirrors brackets and returns visual order; keep
			// logical order here (lines reverse RTL runs when emitted)
			for a, b := 0, len(g)-1; a < b; a, b = a+1, b-1 {
				g[a], g[b] = g[b], g[a]
			}
			x := 0.0
			for k := range g {
				g[k].X = x
				x += g[k].Advance
			}
		}
		it.glyphs, it.gfonts = text.PackGlyphs(g)
	}
	l.finishItem(it, para)
}

// finishItem computes the item's cumulative advances (cum) and applies
// tab stops. Inside a cluster that spans several grapheme clusters (a
// ligature), the cluster's advance is divided evenly among them.
func (l *lctx) finishItem(it *inlineItem, para string) {
	s := para[it.start:it.end]
	n := len(s)
	it.cum = make([]float64, n+1)
	g := 0
	w := 0.0
	for i := 0; i <= n; i++ {
		for g < len(it.glyphs) && int(it.glyphs[g].Cluster) < i {
			w += it.glyphs[g].Advance
			g++
		}
		it.cum[i] = w
	}
	it.splitLigatures(s)
	// tabs: advance to tab stops is approximated as tab-size spaces
	if strings.IndexByte(s, '\t') >= 0 && it.ws != css.WhiteSpaceCollapseCollapse {
		ts := 8.0
		if it.style.TabSize.Unit == css.UnitNumber {
			ts = it.style.TabSize.Value
		} else if v, ok := fc.Length(it.style.TabSize, 0); ok && it.font.space > 0 {
			ts = v / it.font.space
		}
		extra := math.Max(0, ts-1) * it.font.space
		add := 0.0
		gi := 0
		for i := 0; i <= n; i++ {
			it.cum[i] += add
			if i < n && s[i] == '\t' {
				add += extra
				for gi < len(it.glyphs) && int(it.glyphs[gi].Cluster) < i {
					gi++
				}
				for gi < len(it.glyphs) && int(it.glyphs[gi].Cluster) == i {
					it.glyphs[gi].Advance += extra
					gi++
				}
			}
		}
		x := 0.0
		for gi := range it.glyphs {
			it.glyphs[gi].X = x
			x += it.glyphs[gi].Advance
		}
	}
}

// splitLigatures spreads the advance of single-glyph clusters that cover
// several grapheme clusters (ligatures such as "ffi") evenly over their
// grapheme boundaries in cum.
func (it *inlineItem) splitLigatures(s string) {
	g := it.glyphs
	var gb []int
	for k := 0; k < len(g); k++ {
		c := int(g[k].Cluster)
		if k > 0 && int(g[k-1].Cluster) == c || k+1 < len(g) && int(g[k+1].Cluster) == c {
			continue // several glyphs share the cluster: keep it whole
		}
		end := len(s)
		if k+1 < len(g) {
			end = int(g[k+1].Cluster)
		}
		// a newline has no glyph and falls into the cluster before it, but
		// takes no share of that glyph's advance
		for end > c+1 && end <= len(s) && s[end-1] == '\n' {
			end--
		}
		if c < 0 || end > len(s) || end-c < 2 || g[k].Advance == 0 {
			continue
		}
		if utf8.RuneCountInString(s[c:end]) < 2 {
			continue
		}
		if gb == nil {
			gb = text.GraphemeBoundaries(s)
		}
		// grapheme boundaries strictly inside (c, end)
		a := sort.SearchInts(gb, c+1)
		b := sort.SearchInts(gb, end)
		if b <= a {
			continue
		}
		parts := float64(b - a + 1)
		x0 := it.cum[c]
		adv := g[k].Advance
		idx := 0
		for p := c + 1; p < end; p++ {
			for idx < b-a && gb[a+idx] <= p {
				idx++
			}
			it.cum[p] = x0 + adv*float64(idx)/parts
		}
	}
}

// width of item text para[from:to].
func (it *inlineItem) textWidth(from, to int) float64 {
	a, b := from-it.start, to-it.start
	if a < 0 {
		a = 0
	}
	if b > len(it.cum)-1 {
		b = len(it.cum) - 1
	}
	if b <= a {
		return 0
	}
	return it.cum[b] - it.cum[a]
}

// ---------------------------------------------------------------------------
// decorations

func (l *lctx) decoFor(cs *css.ComputedStyle) decoration {
	col := cs.TextDecorationColor
	if col.Current {
		c := cs.Color
		c.Current = false
		col = c
	}
	f := l.font(cs)
	th := 0.0
	if v, ok := fc.Length(cs.TextDecorationThickness, f.size); ok {
		th = v
	}
	off := 0.0
	if v, ok := fc.Length(cs.TextUnderlineOffset, f.size); ok {
		off = v
	}
	return decoration{line: cs.TextDecorationLine, style: cs.TextDecorationStyle, color: col, thickness: th, offset: off,
		offAuto: cs.TextUnderlineOffset.IsAuto(), font: f}
}

// inheritedDecos collects decorations propagated to root's inline content
// from root and its block ancestors.
func (l *lctx) inheritedDecos(root *Box) []decoration {
	var out []decoration
	for b := root; b != nil; b = b.Parent {
		if b.Style.TextDecorationLine != 0 && b.kind != kindMarker {
			out = append([]decoration{l.decoFor(b.Style)}, out...)
		}
		if b.Parent == nil || b.abspos || b.float != css.FloatNone || b.inline || b.kind == kindMarker {
			break
		}
		if b.Parent.kind == kindFlex || b.Parent.kind == kindGrid {
			// propagation continues into flex/grid items in browsers
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// bidi

func needsBidi(s string) bool {
	for _, r := range s {
		if r >= 0x0590 && r <= 0x08FF || r >= 0xFB1D && r <= 0xFDFF || r >= 0xFE70 && r <= 0xFEFF ||
			r >= 0x10800 && r <= 0x10FFF || r >= 0x1E800 && r <= 0x1EFFF || r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 {
			return true
		}
	}
	return false
}

type bidiCtl struct {
	pos int
	s   string
}

// bidiControls returns the bidi control characters that open and close
// an inline box with the box's unicode-bidi and direction (CSS Writing
// Modes §2.4, as Blink inserts them).
func bidiControls(cs *css.ComputedStyle) (open, closing string) {
	rtl := cs.UsedDirection() == css.DirectionRtl
	pick := func(l, r string) string {
		if rtl {
			return r
		}
		return l
	}
	switch cs.UnicodeBidi {
	case css.UnicodeBidiEmbed:
		return pick("\u202a", "\u202b"), "\u202c"
	case css.UnicodeBidiBidiOverride:
		return pick("\u202d", "\u202e"), "\u202c"
	case css.UnicodeBidiIsolate:
		return pick("\u2066", "\u2067"), "\u2069"
	case css.UnicodeBidiIsolateOverride:
		return pick("\u2066\u202d", "\u2067\u202e"), "\u202c\u2069"
	case css.UnicodeBidiPlaintext:
		return "\u2068", "\u2069"
	}
	return "", ""
}

// bidiSource returns the paragraph text with the bidi controls inserted
// and a function mapping a paragraph offset to its shift in that text.
func (d *ifcData) bidiSource() (string, func(int) int) {
	if len(d.bidiCtl) == 0 {
		return d.para, func(int) int { return 0 }
	}
	var sb strings.Builder
	last := 0
	shifts := make([]int, len(d.bidiCtl)) // cumulative inserted bytes after ctl k
	n := 0
	for k, c := range d.bidiCtl {
		sb.WriteString(d.para[last:c.pos])
		sb.WriteString(c.s)
		last = c.pos
		n += len(c.s)
		shifts[k] = n
	}
	sb.WriteString(d.para[last:])
	ctl := d.bidiCtl
	return sb.String(), func(pos int) int {
		// controls inserted at offsets <= pos precede it
		k := sort.Search(len(ctl), func(i int) bool { return ctl[i].pos > pos })
		if k == 0 {
			return 0
		}
		return shifts[k-1]
	}
}

// splitBidi resolves embedding levels and splits text items at level
// boundaries.
func (l *lctx) splitBidi(d *ifcData, vertical bool) {
	base := text.LTR
	if d.rtl {
		base = text.RTL
	}
	src, shift := d.bidiSource()
	if vertical {
		// Only the bidi resolver sees strong L characters. Keep byte
		// offsets, paragraph breaks and inserted CSS controls intact.
		var masked []byte
		for _, it := range d.items {
			if it.kind != itText || it.style.TextOrientation != css.TextOrientationUpright {
				continue
			}
			if masked == nil {
				masked = []byte(src)
			}
			start := it.start + shift(it.start)
			for i := start; i < start+(it.end-it.start); {
				r, n := utf8.DecodeRuneInString(src[i:])
				if r != '\n' && r != '\r' && r != '\u2029' {
					// Use one L character of the same UTF-8 width per rune.
					copy(masked[i:], [...]string{"", "A", "À", "一", "𠀀"}[n])
				}
				i += n
			}
		}
		if masked != nil {
			src = string(masked)
		}
	}
	runs, baseLevel := text.BidiParagraph(src, base)
	levelAt := func(pos int) uint8 {
		pos += shift(pos)
		k := sort.Search(len(runs), func(i int) bool { return runs[i].End > pos })
		if k < len(runs) && runs[k].Start <= pos {
			return runs[k].Level
		}
		return baseLevel
	}
	out := make([]inlineItem, 0, len(d.items))
	for _, it := range d.items {
		if it.kind != itText {
			if it.end > it.start {
				it.level = levelAt(it.start)
			} else {
				it.level = baseLevel
			}
			out = append(out, it)
			continue
		}
		s := it.start
		cur := levelAt(s)
		for p := it.start; p < it.end; {
			_, sz := utf8.DecodeRuneInString(d.para[p:])
			lv := levelAt(p)
			if lv != cur {
				ni := it
				ni.start, ni.end, ni.level = s, p, cur
				out = append(out, ni)
				s, cur = p, lv
			}
			p += sz
		}
		ni := it
		ni.start, ni.end, ni.level = s, it.end, cur
		out = append(out, ni)
	}
	d.items = out
}

// ---------------------------------------------------------------------------
// line breaking

type part struct {
	it       int
	from, to int
	x, w     float64
	tabs     []tabStop // tab widths resolved against the line's tab stops
}

type tabStop struct {
	pos int     // paragraph offset of the tab
	w   float64 // its advance
}

type lineBreaker struct {
	l      *lctx
	root   *Box
	d      *ifcData
	f      *bfc
	bx, by float64
	cx, cy float64
	cw     float64
	cbH    float64
	y      float64 // content-box coordinates
	strut  *fontInfo
	strutH float64
	// firstStyle is the root style derived for ::first-line (nil: none)
	firstStyle *css.ComputedStyle
	first      bool
	open       []int // item indices of inline boxes open at the current line start
	deferred   []int
	flPlaced   map[int]bool // float items placed from a line that later moved down
	lines      []*lineBox
	afterBreak bool // the previous line ended at a forced break
	// fresh: no fragment shared the glyphs of the items when the run
	// started; cow marks the items whose glyphs this run copied
	// (sliceGlyphs)
	fresh bool
	cow   []bool
	// outside list marker extent around the first line's baseline
	markerTop, markerBot float64
	hasMarker            bool
	// text-emphasis line spacing (emphasis.go): emph 0 unknown, 1 the
	// IFC has emphasis marks, 2 not; annoPrev the previous line's under
	// space (>= 0) or overflow (< 0), valid while lb.y == annoEnd
	emph              uint8
	vertical          bool // (with emph) the IFC is in a vertical writing mode root
	annoOK            bool
	annoPrev, annoEnd float64
}

// layoutInlineContent lays out the inline-level content of block container
// root and returns the content height.
func (l *lctx) layoutInlineContent(root *Box, f *bfc, bx, by, cbH float64) float64 {
	if root.ifc == nil || root.ifc.items == nil {
		root.ifc = l.collectInline(root)
	}
	d := root.ifc
	if d.base == nil {
		d.base = d.items
	} else {
		d.items = d.base
	}
	nfl := len(f.floats)
	lb := l.runLines(root, f, bx, by, cbH)
	if fl, bs := l.firstLineStyle(root); fl != nil && len(lb.lines) > 0 {
		cache := map[*css.ComputedStyle]*css.ComputedStyle{}
		derive := func(s *css.ComputedStyle) *css.ComputedStyle {
			if s == nil {
				return nil
			}
			if ds, ok := cache[s]; ok {
				return ds
			}
			ds := firstLineDerived(s, fl, bs)
			cache[s] = ds
			return ds
		}
		d.firstDerive = derive
		var flDecos []decoration
		if fl.TextDecorationLine != 0 && fl.TextDecorationLine != bs.TextDecorationLine {
			flDecos = []decoration{l.decoFor(fl)}
		}
		addDecos := func(ds []decoration) []decoration {
			if flDecos == nil {
				return ds
			}
			return append(ds[:len(ds):len(ds)], flDecos...)
		}
		if firstLineChangesMetrics(fl, bs) {
			end := firstLineEnd(lb.lines[0], d)
			shrunk := false
			for iter := 0; iter < 8 && end > 0; iter++ {
				f.truncate(nfl)
				d.items = d.withFirstLine(end, derive, addDecos)
				lb = l.runLines(root, f, bx, by, cbH, derive(root.Style))
				if len(lb.lines) == 0 {
					break
				}
				ne := firstLineEnd(lb.lines[0], d)
				if ne == end {
					break
				}
				if ne < end {
					// the styled text no longer fits: shrink
					end, shrunk = ne, true
					continue
				}
				if !shrunk && iter < 7 {
					end = ne // the styled text is narrower: grow
					continue
				}
				// unstyled text joined a line that only fits the styled
				// text: end the first line at end
				f.truncate(nfl)
				lb = l.runLinesBreakAt(root, f, bx, by, cbH, end, derive(root.Style))
				break
			}
		} else {
			for _, fr := range lb.lines[0].frags {
				if fr.kind == fragText {
					fr.style = derive(fr.style)
					fr.decos = addDecos(fr.decos)
				}
			}
		}
	}
	d.firstDerive = nil
	root.lines = lb.lines
	l.processInlineCBs(root)
	h := lb.y
	if len(lb.lines) > 0 {
		root.baseline = lb.lines[0].baseline
	}
	return math.Max(0, h)
}

// firstLineEnd returns the paragraph offset where line ln's content
// (text and atomic inlines) ends.
func firstLineEnd(ln *lineBox, d *ifcData) int {
	end := 0
	var atomics map[*Box]bool
	for _, fr := range ln.frags {
		if fr.kind == fragText && int(fr.end) > end && fr.gen == "" {
			end = int(fr.end)
		}
		if fr.kind == fragAtomic {
			if atomics == nil {
				atomics = map[*Box]bool{}
			}
			atomics[fr.box] = true
		}
	}
	if atomics != nil {
		for i := range d.items {
			if it := &d.items[i]; it.kind == itAtomic && atomics[it.box] && it.end > end {
				end = it.end
			}
		}
	}
	return end
}

// withFirstLine returns the base items with text before paragraph offset
// end restyled for ::first-line (items crossing end are split).
func (d *ifcData) withFirstLine(end int, derive func(*css.ComputedStyle) *css.ComputedStyle, decos func([]decoration) []decoration) []inlineItem {
	out := make([]inlineItem, 0, len(d.base)+1)
	reset := func(it inlineItem) inlineItem {
		it.shaped, it.glyphs, it.gfonts, it.cum, it.font = false, nil, nil, nil, nil
		return it
	}
	for _, it := range d.base {
		if it.kind != itText || it.start >= end {
			out = append(out, it)
			continue
		}
		a := reset(it)
		a.style = derive(it.style)
		a.decos = decos(it.decos)
		if it.end <= end {
			out = append(out, a)
			continue
		}
		a.end = end
		b := reset(it)
		b.start = end
		out = append(out, a, b)
	}
	return out
}

// runLinesBreakAt is runLines with a forced line break at paragraph
// offset pos (when pos is a break opportunity).
func (l *lctx) runLinesBreakAt(root *Box, f *bfc, bx, by, cbH float64, pos int, first *css.ComputedStyle) *lineBreaker {
	d := root.ifc
	for pos < len(d.para) && (d.para[pos] == ' ' || d.para[pos] == '\t') {
		pos++ // break opportunities follow the spaces
	}
	k := sort.Search(len(d.breaks), func(i int) bool { return d.breaks[i].Pos >= pos })
	if k >= len(d.breaks) || d.breaks[k].Pos != pos || d.breaks[k].Mandatory {
		return l.runLines(root, f, bx, by, cbH, first)
	}
	saved, savedAllowed := d.breaks, d.allowed
	d.breaks = append([]text.Break(nil), d.breaks...)
	d.allowed = append([]bool(nil), d.allowed...)
	d.breaks[k].Mandatory = true
	d.allowed[k] = true
	lb := l.runLines(root, f, bx, by, cbH, first)
	d.breaks, d.allowed = saved, savedAllowed
	return lb
}

// runLines shapes the items and breaks them into lines.
func (l *lctx) runLines(root *Box, f *bfc, bx, by, cbH float64, first ...*css.ComputedStyle) *lineBreaker {
	d := root.ifc
	lb := &lineBreaker{l: l, root: root, d: d, f: f, bx: bx, by: by, cx: root.contentX(), cy: root.contentY(), cw: root.contentW(), cbH: cbH, first: true, fresh: !d.aliased}
	if !holdsFirstLine(root) {
		lb.first = false
	}
	l.clampStartIFC(root)
	lb.strut = l.font(root.Style)
	lb.strutH = l.lineHeight(root.Style, lb.strut)
	if len(first) > 0 {
		lb.firstStyle = first[0]
	}
	if m := root.marker(); m != nil && m.kind == kindMarker {
		lb.markerTop, lb.markerBot, lb.hasMarker = l.markerExtent(m)
	}
	// prepare items
	l.shapeItems(d)
	for i := range d.items {
		it := &d.items[i]
		switch it.kind {
		case itOpen, itClose:
			b := it.box
			l.resolveEdges(b, lb.cw)
			b.ifcRoot = root
			if it.kind == itOpen {
				it.edge = b.margin.Left + b.border.Left + b.padding.Left
				if b.Style.Direction == css.DirectionRtl {
					it.edge = b.margin.Right + b.border.Right + b.padding.Right
				}
				l.applyRelative(b, lb.cw, cbH)
				b.X, b.Y = b.rel()
			} else {
				it.edge = b.margin.Right + b.border.Right + b.padding.Right
				if b.Style.Direction == css.DirectionRtl {
					it.edge = b.margin.Left + b.border.Left + b.padding.Left
				}
			}
		case itAtomic:
			l.layoutAtomic(it, lb.cw, cbH)
		}
	}
	for _, it := range d.items {
		if it.kind == itText {
			it.box.X, it.box.Y = 0, 0
		}
	}
	lb.run()
	return lb
}

// layoutAtomic lays out an atomic inline box.
func (l *lctx) layoutAtomic(it *inlineItem, cw, cbH float64) {
	c := it.box
	c.lastCBW = cw
	l.resolveEdges(c, cw)
	c.W = l.shrinkWidthCB(c, cw, cw, cbH)
	l.layoutInside(c, nil, 0, 0, cbH, -1)
	it.w = c.marginBoxW()
	base, ok := atomicBaseline(c)
	if ok {
		it.ascent = c.margin.Top + base
	} else {
		it.ascent = c.marginBoxH()
	}
}

// atomicBaseline returns the baseline of an atomic inline from its
// border-box top.
func atomicBaseline(c *Box) (float64, bool) {
	switch c.kind {
	case kindReplaced:
		if c.repl != nil {
			switch c.repl.kind {
			case replTextInput, replButton, replSelect, replFile:
				// text controls align on their text baseline
				return c.baseline, c.hasBase
			}
		}
		return 0, false
	case kindBlock:
		if c.isScrollContainer() {
			return 0, false
		}
		return lastBaseline(c)
	case kindFlex, kindGrid, kindTableWrapper:
		if c.hasBase {
			return c.baseline, true
		}
		return 0, false
	}
	return 0, false
}

const eps = 0.01

func (lb *lineBreaker) lineSpace(y, h float64) (float64, float64) {
	if len(lb.f.floats) == 0 {
		lb.f.noteQuery(lb.by + lb.cy + y) // the answer a cached layout reuses (incremental.go)
		return 0, lb.cw
	}
	x0 := lb.bx + lb.cx
	l, r := lb.f.band(lb.by+lb.cy+y, h, x0, x0+lb.cw)
	if l == x0 && r == x0+lb.cw {
		return 0, lb.cw // no float here: exactly the float-free answer (cached layouts reuse it)
	}
	return l - x0, r - x0
}

// holdsFirstLine reports whether root's first line is the first formatted
// line of its element: an anonymous block after block siblings does not
// hold it, so its first line gets no text-indent (css-text-3).
func holdsFirstLine(root *Box) bool {
	p := root.Parent
	return !root.anon || p == nil || p.Style == nil || len(p.Kids) == 0 || p.Kids[0] == root ||
		p.Style.Display.Inner != css.DisplayInnerFlow && p.Style.Display.Inner != css.DisplayInnerFlowRoot
}

func (lb *lineBreaker) indent() float64 {
	cs := lb.root.Style
	v, ok := fc.Length(cs.TextIndent.Length, lb.cw)
	if !ok {
		return 0
	}
	return v
}

func (lb *lineBreaker) run() {
	d := lb.d
	items := d.items
	i, off := 0, 0
	guard := 0
	for i < len(items) && guard < 10_000_000 {
		guard++
		// block-in-inline
		if items[i].kind == itBlock {
			lb.blockInInline(&items[i])
			i++
			if i < len(items) {
				off = items[i].start
			}
			lb.first = false
			continue
		}
		left, right := lb.lineSpace(lb.y, lb.strutH)
		ind := 0.0
		cs := lb.root.Style
		// text-indent applies to the first line (and, with each-line, to
		// lines after a forced break); hanging inverts that
		indented := lb.first || cs.TextIndent.EachLine && lb.afterBreak
		if indented != cs.TextIndent.Hanging {
			ind = lb.indent()
		}
		avail := right - left - ind
		var parts []part
		lw, trail := 0.0, 0.0
		hasContent := false
		forced := false
		mandatory := false
		i0, off0, nDef := i, off, len(lb.deferred) // to retry the line lower
		shifted := false
		for i < len(items) {
			if items[i].kind == itBlock {
				forced = true
				break
			}
			lb.l.t.tick()
			np, mand := d.nextBreak(off)
			segParts, ni, noff, segW, segTrail, segContent, segFloats := lb.segment(i, off, np)
			if len(segParts) == 0 && ni == i && noff == off {
				// no progress: force consumption of one item
				segParts = []part{{it: i, from: items[i].start, to: items[i].end}}
				ni, noff = i+1, items[i].end
			}
			if !hasContent && len(segFloats) > 0 && lw-trail <= eps {
				// floats at the very start of the line are placed before
				// the content after them is fitted into what they leave
				for _, fi := range segFloats {
					if lb.flPlaced[fi] {
						continue
					}
					if lb.widthBefore(segParts, fi) > eps {
						break
					}
					lb.placeFloatInline(fi, 0, avail)
					lb.markPlaced(fi)
					left, right = lb.lineSpace(lb.y, lb.strutH)
					avail = right - left - ind
				}
			}
			fits := lw+segW-segTrail <= avail+eps
			if hasContent && !fits {
				break
			}
			if !hasContent && !fits && (left > eps || right < lb.cw-eps) && !(segContent && lb.canBreakWord(segParts)) {
				// CSS 2.1 §9.5: a line shortened by floats that cannot
				// hold its first content moves down to the next float
				// edge, until the content fits or no floats are left.
				// Floats already placed from this line stay placed.
				if ny := lb.f.nextEdge(lb.by + lb.cy + lb.y); !math.IsInf(ny, 1) && ny-lb.by-lb.cy > lb.y {
					lb.y = ny - lb.by - lb.cy
					i, off = i0, off0
					lb.deferred = lb.deferred[:nDef]
					shifted = true
					break
				}
			}
			if !hasContent && !fits && segContent && lb.canBreakWord(segParts) {
				// emergency break inside the word
				cut := lb.emergencyCut(segParts, avail-(lw-trail))
				if cut != nil {
					segParts, ni, noff, segW, segTrail = cut.parts, cut.ni, cut.noff, cut.w, 0
					mand = false
				}
			}
			parts = append(parts, segParts...)
			lw0 := lw - trail // line width before this segment
			if segContent {
				lw += segW
				trail = segTrail
				hasContent = true
			} else {
				lw += segW
				trail += segW
				if lb.segHasEdgeOrBR(segParts) {
					hasContent = true
				}
			}
			i, off = ni, noff
			// floats in this segment
			for _, fi := range segFloats {
				if lb.flPlaced[fi] {
					continue
				}
				// the content before the float decides whether it fits on
				// this line, not content after it in the same segment
				fit := lb.placeFloatInline(fi, math.Min(lw-trail, lw0+lb.widthBefore(segParts, fi)), avail)
				if fit {
					lb.markPlaced(fi)
					left, right = lb.lineSpace(lb.y, lb.strutH)
					avail = right - left - ind
				}
			}
			if mand && noff >= np {
				forced = true
				mandatory = true
				break
			}
			if i < len(items) && items[i].start > off {
				off = items[i].start
			}
		}
		if shifted {
			continue
		}
		lb.finish(parts, left, ind, avail, forced || i >= len(items), hasContent)
		lb.first = false
		lb.afterBreak = mandatory
		for _, fi := range lb.deferred {
			lb.placeFloatAt(fi, lb.by+lb.cy+lb.y)
		}
		lb.deferred = lb.deferred[:0]
	}
}

// markPlaced records that float item fi has been placed, so that a line
// retried lower (moved below floats) does not place it again.
func (lb *lineBreaker) markPlaced(fi int) {
	if lb.flPlaced == nil {
		lb.flPlaced = map[int]bool{}
	}
	lb.flPlaced[fi] = true
}

// widthBefore returns the advance of the parts of ps before the part of
// item fi (a float placeholder).
func (lb *lineBreaker) widthBefore(ps []part, fi int) float64 {
	w := 0.0
	for _, p := range ps {
		if p.it == fi {
			break
		}
		it := &lb.d.items[p.it]
		switch it.kind {
		case itText:
			w += it.textWidth(p.from, p.to)
		case itOpen, itClose:
			w += it.edge
		case itAtomic:
			w += it.w
		}
	}
	return w
}

func (lb *lineBreaker) segHasEdgeOrBR(ps []part) bool {
	for _, p := range ps {
		it := &lb.d.items[p.it]
		switch it.kind {
		case itBR:
			return true
		case itOpen, itClose:
			b := it.box
			if b.border.Left+b.border.Right+b.padding.Left+b.padding.Right+math.Abs(b.margin.Left)+math.Abs(b.margin.Right) > 0 {
				return true
			}
		case itText:
			if it.ws != css.WhiteSpaceCollapseCollapse && p.to > p.from {
				return true // preserved white space
			}
		}
	}
	return false
}

// segment collects the items from (i, off) up to break opportunity np.
func (lb *lineBreaker) segment(i, off, np int) (ps []part, ni, noff int, w, trail float64, content bool, floats []int) {
	items := lb.d.items
	para := lb.d.para
	for i < len(items) {
		it := &items[i]
		switch it.kind {
		case itText:
			if off < it.start {
				off = it.start
			}
			if it.start >= np {
				goto done
			}
			to := it.end
			if to > np {
				to = np
			}
			if off < to {
				ps = append(ps, part{it: i, from: off, to: to})
				tw := it.textWidth(off, to)
				w += tw
				// trailing hangable spaces
				sp := 0.0
				k := to
				hang := it.ws == css.WhiteSpaceCollapseCollapse || it.ws == css.WhiteSpaceCollapsePreserveBreaks || (it.ws == css.WhiteSpaceCollapsePreserve && !it.nowrap)
				for hang && k > off && (para[k-1] == ' ' || para[k-1] == '\n') {
					k--
				}
				if hang {
					sp = it.textWidth(k, to)
				}
				if k > off && (it.ws == css.WhiteSpaceCollapseBreakSpaces || !onlyIgnorable(para[off:k])) {
					content = true
					trail = sp
				} else {
					trail += tw
				}
			}
			off = to
			if off >= it.end {
				i++
				continue
			}
			goto done
		case itOpen:
			// an inline box opening at the break goes to the next line
			// (also when this segment's text ends exactly there)
			if it.start >= np && (np > off || len(ps) > 0) {
				goto done
			}
			ps = append(ps, part{it: i, from: it.start, to: it.start})
			w += it.edge
			i++
		case itClose:
			if it.start > np {
				goto done
			}
			ps = append(ps, part{it: i, from: it.start, to: it.start})
			w += it.edge
			i++
		case itAtomic:
			if it.start >= np {
				goto done
			}
			ps = append(ps, part{it: i, from: it.start, to: it.end})
			w += it.w
			content = true
			trail = 0
			off = it.end
			i++
		case itBR:
			if it.start >= np {
				goto done
			}
			ps = append(ps, part{it: i, from: it.start, to: it.end})
			off = it.end
			i++
			goto done
		case itFloat, itAbs:
			if it.start > np {
				goto done
			}
			ps = append(ps, part{it: i, from: it.start, to: it.start})
			if it.kind == itFloat {
				floats = append(floats, i)
			}
			i++
		case itBlock:
			goto done
		}
	}
done:
	return ps, i, off, w, trail, content, floats
}

func onlyIgnorable(s string) bool {
	for _, r := range s {
		if r != 0x200B && r != 0xAD && r != ' ' && r != '\n' {
			return false
		}
	}
	return true
}

func (lb *lineBreaker) canBreakWord(ps []part) bool {
	for _, p := range ps {
		it := &lb.d.items[p.it]
		if it.kind == itText && !it.nowrap {
			cs := it.style
			if cs.OverflowWrap != css.OverflowWrapNormal || cs.WordBreak == css.WordBreakBreakWord {
				return true
			}
		}
	}
	return false
}

type cutResult struct {
	parts    []part
	ni, noff int
	w        float64
}

// emergencyCut breaks a too-long word at a grapheme boundary so that it
// fits avail (at least one grapheme stays on the line).
func (lb *lineBreaker) emergencyCut(ps []part, avail float64) *cutResult {
	w := 0.0
	var out []part
	for _, p := range ps {
		it := &lb.d.items[p.it]
		if it.kind != itText {
			out = append(out, p)
			switch it.kind {
			case itOpen, itClose:
				w += it.edge
			case itAtomic:
				w += it.w
			}
			continue
		}
		s := lb.d.para[p.from:p.to]
		// Segment only as much of the word as the line can need: the
		// boundaries of a prefix are those of the word, except the
		// prefix's end. Segmenting the whole rest of a megabyte word for
		// every line was quadratic.
		best := -1
		for win := 512; ; win *= 4 {
			sub, full := s, true
			if win < len(s) {
				k := win
				for k < len(s) && !utf8.RuneStart(s[k]) {
					k++
				}
				sub, full = s[:k], k >= len(s)
			}
			best = -1
			decided := false
			for _, g := range text.GraphemeBoundaries(sub) {
				if !full && g >= len(sub) {
					break
				}
				if g == 0 || g < len(s) && it.insideCluster(p.from+g-it.start, lb.d.para[it.start:it.end]) {
					continue
				}
				if w+it.textWidth(p.from, p.from+g) <= avail+eps || best < 0 && len(out) == 0 {
					best = g
					if w+it.textWidth(p.from, p.from+g) > avail+eps {
						decided = true
						break
					}
					continue
				}
				decided = true
				break
			}
			if decided || full {
				break
			}
			lb.l.t.tick()
		}
		if best < 0 {
			if len(out) == 0 {
				return nil
			}
			return &cutResult{parts: out, ni: p.it, noff: p.from, w: w}
		}
		if p.from+best >= p.to {
			out = append(out, p)
			w += it.textWidth(p.from, p.to)
			continue
		}
		out = append(out, part{it: p.it, from: p.from, to: p.from + best})
		w += it.textWidth(p.from, p.from+best)
		return &cutResult{parts: out, ni: p.it, noff: p.from + best, w: w}
	}
	return nil
}

// placeFloatInline places a float encountered on the current line: beside
// the content if it fits, otherwise after the line.
func (lb *lineBreaker) placeFloatInline(fi int, used, avail float64) bool {
	it := &lb.d.items[fi]
	c := it.box
	l := lb.l
	l.resolveEdges(c, lb.cw)
	c.lastCBW = lb.cw
	c.W = l.shrinkWidthCB(c, lb.cw, lb.cw, lb.cbH)
	l.layoutInside(c, nil, 0, 0, lb.cbH, -1)
	if used+c.marginBoxW() <= avail+eps || used == 0 {
		lb.placeFloatAt(fi, lb.by+lb.cy+lb.y)
		return true
	}
	lb.deferred = append(lb.deferred, fi)
	return false
}

func (lb *lineBreaker) placeFloatAt(fi int, minY float64) {
	c := lb.d.items[fi].box
	if cl := c.Style.Clear; cl != css.ClearNone {
		if fb := lb.f.bottom(physicalClear(cl, c.Style.Direction)); fb > minY {
			minY = fb
		}
	}
	x0 := lb.bx + lb.cx
	fx, fy := lb.f.place(c.marginBoxW(), c.marginBoxH(), c.float == css.FloatLeft, minY, x0, x0+lb.cw)
	// float positions are relative to its parent box origin; floats inside
	// inline boxes share the IFC root origin (plus inline rel offsets)
	ox, oy := inlineOrigin(c.Parent, lb.root)
	c.X = fx - lb.bx + c.margin.Left - ox
	c.Y = fy - lb.by + c.margin.Top - oy
	lb.l.applyRelative(c, lb.cw, lb.cbH)
}

// inlineOrigin returns the offset of box p's origin relative to IFC root
// (sum of relative offsets of inline ancestors).
func inlineOrigin(p, root *Box) (float64, float64) {
	x, y := 0.0, 0.0
	for b := p; b != nil && b != root; b = b.Parent {
		x += b.X
		y += b.Y
	}
	return x, y
}

func (lb *lineBreaker) blockInInline(it *inlineItem) {
	c := it.box
	l := lb.l
	l.resolveEdges(c, lb.cw)
	c.lastCBW = lb.cw // percentages resolve against the block container
	c.W = l.blockWidthCB(c, lb.cw, lb.cw, lb.cbH)
	ox, oy := inlineOrigin(c.Parent, lb.root)
	lb.y += c.margin.Top
	c.X = lb.cx + c.margin.Left - ox
	c.Y = lb.cy + lb.y - oy
	l.layoutInside(c, lb.f, lb.bx+lb.cx+c.margin.Left, lb.by+lb.cy+lb.y, lb.cbH, -1)
	lb.y += c.H + c.margin.Bottom
	l.applyRelative(c, lb.cw, lb.cbH)
}
