package svg

import (
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

// Text layout (SVG 2 §11 simplified): characters are collected from the
// <text> subtree with CSS white-space collapsing, positioned with x/y/dx/dy/
// rotate lists, grouped into anchored chunks, optionally laid along a
// <textPath>, and painted per owning element.

const maxTextChars = 1 << 16

// textElem is a text content element of a <text> subtree.
type textElem struct {
	n      *dom.Node
	cs     *css.ComputedStyle
	parent *textElem
	start  int // first char index
	end    int // one past the last char index
	path   *textPathInfo
}

type textPathPt struct {
	p   geom.Point
	cum float64
	brk bool // starts a new subpath (do not interpolate from previous point)
}

type textPathInfo struct {
	path        *gfx.Path
	pts         []textPathPt
	length      float64
	startOffset float64
	closed      bool
}

const maxTextPathPoints = 65536

func buildTextPathPts(p *gfx.Path) ([]textPathPt, float64) {
	polys, closed := p.Flatten(0.1)
	var pts []textPathPt
	var fallback geom.Point
	hasFallback := false
	cum := 0.0
	for pi, pl := range polys {
		if len(pl) == 0 {
			continue
		}
		if !hasFallback {
			fallback = pl[0]
			hasFallback = true
		}
		// Need room for at least the subpath start and one endpoint.
		if len(pts)+1 >= maxTextPathPoints {
			break
		}
		started := false
		last := pl[0]
		addSeg := func(next geom.Point) bool {
			d := next.Sub(last).Len()
			if !finite(d) || !(d > 0) {
				return true
			}
			newCum := cum + d
			if !finite(newCum) || !(newCum > cum) {
				return true
			}
			if !started {
				if len(pts)+1 >= maxTextPathPoints {
					return false
				}
				pts = append(pts, textPathPt{p: last, cum: cum, brk: true})
				started = true
			}
			if len(pts) >= maxTextPathPoints {
				return false
			}
			cum = newCum
			pts = append(pts, textPathPt{p: next, cum: cum})
			last = next
			return true
		}
		for i := 1; i < len(pl); i++ {
			if !addSeg(pl[i]) {
				break
			}
		}
		if pi < len(closed) && closed[pi] && len(pl) > 1 {
			addSeg(pl[0])
		}
	}
	if len(pts) == 0 && hasFallback {
		pts = []textPathPt{{p: fallback, cum: 0, brk: true}}
	}
	return pts, cum
}

func (tp *textPathInfo) pointAtLength(dist float64) (geom.Point, float64, bool) {
	if len(tp.pts) == 0 || !(dist >= 0) || dist > tp.length {
		return geom.Point{}, 0, false
	}
	if len(tp.pts) == 1 {
		return tp.pts[0].p, 0, true
	}
	// Binary search for the first point with cum >= dist.
	// buildTextPathPts omits zero-length segments and empty subpaths, so
	// every brk point is followed immediately by a non-brk point with
	// strictly larger cum (no linear scan needed).
	i := sort.Search(len(tp.pts), func(i int) bool { return tp.pts[i].cum >= dist })
	if i >= len(tp.pts) {
		i = len(tp.pts) - 1
	}
	if i == 0 || tp.pts[i].brk {
		if i+1 < len(tp.pts) && !tp.pts[i+1].brk {
			a, b := tp.pts[i], tp.pts[i+1]
			ang := math.Atan2(b.p.Y-a.p.Y, b.p.X-a.p.X)
			return a.p, ang, true
		}
		return tp.pts[i].p, 0, true
	}
	a, b := tp.pts[i-1], tp.pts[i]
	dl := b.cum - a.cum
	ang := math.Atan2(b.p.Y-a.p.Y, b.p.X-a.p.X)
	if dl <= 0 {
		return a.p, ang, true
	}
	t := (dist - a.cum) / dl
	return geom.Pt(a.p.X+(b.p.X-a.p.X)*t, a.p.Y+(b.p.Y-a.p.Y)*t), ang, true
}

// tchar is an addressable character.
type tchar struct {
	r     rune
	owner *textElem
}

// placedGlyph is a positioned glyph.
type placedGlyph struct {
	g      text.Glyph
	x, y   float64 // baseline origin
	rot    float64 // radians
	adv    float64
	asc    float64
	desc   float64
	owner  *textElem
	hidden bool // off the end of a textPath
	char   int
	onPath bool
	sx     float64 // horizontal glyph scale (lengthAdjust=spacingAndGlyphs); 0 = 1
	// inline-axis extent (x for horizontal text, y for vertical) used by
	// text-anchor
	inl0, inl1 float64
	upright    bool // upright glyph in vertical text
}

// mat returns the glyph's placement matrix (origin, rotation, scale).
func (g *placedGlyph) mat() geom.Matrix {
	m := geom.Translate(g.x, g.y).Mul(rotM(g.rot))
	if g.sx != 0 && g.sx != 1 {
		m = m.Mul(geom.Scale(g.sx, 1))
	}
	return m
}

type decoLine struct {
	owner     *textElem // decorating element (paint source)
	x0, x1, y float64   // in the glyph frame
	thick     float64
	rot       float64
	ox, oy    float64 // frame origin
	kind      css.TextDecorationLine
}

// textLayout is the result of laying out a <text> element.
type textLayout struct {
	root     *textElem
	glyphs   []placedGlyph
	decos    []decoLine
	bbox     geom.Rect
	elems    []*textElem
	chars    []tchar
	length   float64 // total advance (getComputedTextLength)
	vertical bool
}

// uprightRune reports whether r is set upright in vertical text with
// text-orientation: mixed (UAX #50 Vertical_Orientation U/Tu, simplified).
func uprightRune(r rune) bool {
	switch {
	case r >= 0x1100 && r <= 0x11FF, // Hangul Jamo
		r >= 0x2E80 && r <= 0x2FFF, // CJK radicals, Kangxi, IDC
		r >= 0x3000 && r <= 0x303F, // CJK symbols and punctuation
		r >= 0x3040 && r <= 0x33FF, // Kana, Bopomofo, Hangul compat, Kanbun, CJK strokes, enclosed
		r >= 0x3400 && r <= 0x4DBF, // CJK Ext A
		r >= 0x4E00 && r <= 0x9FFF, // CJK unified
		r >= 0xA960 && r <= 0xA97F,
		r >= 0xAC00 && r <= 0xD7FF, // Hangul
		r >= 0xF900 && r <= 0xFAFF, // CJK compatibility
		r >= 0xFE30 && r <= 0xFE4F, // CJK compatibility forms
		r >= 0xFF00 && r <= 0xFF60, // fullwidth forms
		r >= 0xFFE0 && r <= 0xFFE6,
		r >= 0x1F000 && r <= 0x1FAFF, // symbols, emoji
		r >= 0x20000 && r <= 0x3FFFF: // CJK Ext B+
		return true
	}
	return false
}

type textKey struct {
	n  *dom.Node
	cs *css.ComputedStyle
}

// layoutText lays out a <text> element (cached per element and style).
func (r *renderer) layoutText(cx *ctx, n *dom.Node, cs *css.ComputedStyle) *textLayout {
	if tl, ok := r.textCache[n]; ok && tl != nil && tl.root.cs == cs {
		return tl
	}
	tl := r.doLayoutText(cx, n, cs)
	if len(r.textCache) < 4096 {
		r.textCache[n] = tl
	}
	return tl
}

func (r *renderer) doLayoutText(cx *ctx, n *dom.Node, cs *css.ComputedStyle) *textLayout {
	tl := &textLayout{}
	root := &textElem{n: n, cs: cs}
	tl.root = root
	tl.elems = append(tl.elems, root)
	lastSpace := true // collapse leading spaces
	var collect func(e *textElem, depth int)
	collect = func(e *textElem, depth int) {
		e.start = len(tl.chars)
		defer func() { e.end = len(tl.chars) }()
		if depth > 64 {
			return
		}
		preserve := xmlSpacePreserve(e.n) || e.cs.WhiteSpaceCollapse == css.WhiteSpaceCollapsePreserve ||
			e.cs.WhiteSpaceCollapse == css.WhiteSpaceCollapseBreakSpaces
		for c := e.n.FirstChild; c != nil; c = c.NextSibling {
			if len(tl.chars) >= maxTextChars {
				return
			}
			switch c.Type {
			case dom.TextNode, dom.CDATASectionNode:
				for _, ch := range c.Data {
					if ch == '\n' || ch == '\r' || ch == '\t' {
						ch = ' '
					}
					if ch == ' ' && !preserve {
						if lastSpace {
							continue
						}
						lastSpace = true
					} else {
						lastSpace = false
					}
					tl.chars = append(tl.chars, tchar{r: ch, owner: e})
					if len(tl.chars) >= maxTextChars {
						return
					}
				}
			case dom.ElementNode:
				if c.Namespace != dom.NamespaceSVG {
					continue
				}
				switch c.LocalName {
				case "tspan", "textPath", "a", "tref":
				default:
					continue
				}
				if c.LocalName == "textPath" && e.n.LocalName != "text" && e.n.LocalName != "a" {
					continue // textPath must be a child of text (or a)
				}
				if !r.charge(1) {
					return
				}
				ccs := r.st.compute(c, e.cs)
				if displayNone(ccs) || !conditionsOK(c) {
					continue
				}
				ce := &textElem{n: c, cs: ccs, parent: e}
				if c.LocalName == "textPath" {
					ce.path = r.textPathGeometry(cx, c, ccs)
					if ce.path == nil {
						continue
					}
				} else if c.LocalName == "tref" {
					continue
				}
				tl.elems = append(tl.elems, ce)
				collect(ce, depth+1)
			}
		}
	}
	collect(root, 0)
	// Strip trailing collapsible space.
	if k := len(tl.chars); k > 0 && tl.chars[k-1].r == ' ' {
		last := tl.chars[k-1].owner
		if !(xmlSpacePreserve(last.n) || last.cs.WhiteSpaceCollapse == css.WhiteSpaceCollapsePreserve) {
			tl.chars = tl.chars[:k-1]
			for _, e := range tl.elems {
				if e.end > len(tl.chars) {
					e.end = len(tl.chars)
				}
				if e.start > len(tl.chars) {
					e.start = len(tl.chars)
				}
			}
		}
	}
	nc := len(tl.chars)
	if nc == 0 {
		return tl
	}

	// Positioning attributes (inner elements override outer ones).
	nan := math.NaN()
	xs, ys, dxs, dys, rots := make([]float64, nc), make([]float64, nc), make([]float64, nc), make([]float64, nc), make([]float64, nc)
	for i := range xs {
		xs[i], ys[i], dxs[i], dys[i], rots[i] = nan, nan, 0, 0, nan
	}
	for _, e := range tl.elems {
		if e.n.LocalName != "text" && e.n.LocalName != "tspan" {
			continue
		}
		lc := r.lenCtx(cx, e.cs)
		apply := func(attr string, dst []float64, ax axis) {
			s, ok := r.getAttr(e.n, attr)
			if !ok {
				return
			}
			l, _ := parseLengthList(s)
			for k, v := range l {
				i := e.start + k
				if i >= e.end {
					break
				}
				dst[i] = v.resolve(lc, ax)
			}
		}
		apply("x", xs, axisX)
		apply("y", ys, axisY)
		apply("dx", dxs, axisX)
		apply("dy", dys, axisY)
		if s, ok := r.getAttr(e.n, "rotate"); ok {
			l, _ := parseNumberList(s)
			if len(l) > 0 {
				for i := e.start; i < e.end; i++ {
					k := i - e.start
					if k >= len(l) {
						k = len(l) - 1
					}
					rots[i] = l[k] * math.Pi / 180
				}
			}
		}
	}

	// Shape runs of characters with the same owner.
	type charInfo struct {
		glyphs []text.Glyph
		adv    float64
		asc    float64
		desc   float64
	}
	info := make([]charInfo, nc)
	for i := 0; i < nc; {
		j := i
		owner := tl.chars[i].owner
		for j < nc && tl.chars[j].owner == owner {
			j++
		}
		r.shapeRun(tl.chars[i:j], owner, func(k int, g text.Glyph, asc, desc float64) {
			ci := &info[i+k]
			ci.glyphs = append(ci.glyphs, g)
			ci.adv += g.Advance
			ci.asc, ci.desc = asc, desc
		}, func(k int, asc, desc float64) {
			ci := &info[i+k]
			ci.asc, ci.desc = asc, desc
		})
		i = j
	}

	// textLength / lengthAdjust (SVG 2 §11.8.3): per character extra
	// advance and glyph scale, outer elements first.
	extra := make([]float64, nc)
	gscale := make([]float64, nc)
	for i := range gscale {
		gscale[i] = 1
	}
	for _, e := range tl.elems {
		s, ok := r.getAttr(e.n, "textLength")
		if !ok || e.end <= e.start {
			continue
		}
		l, ok := parseLength(s)
		if !ok {
			continue
		}
		want := l.resolve(r.lenCtx(cx, e.cs), axisX)
		if !(want >= 0) || !finite(want) {
			continue
		}
		total := 0.0
		for i := e.start; i < e.end; i++ {
			total += info[i].adv*gscale[i] + extra[i]
		}
		if strings.TrimSpace(r.getAttrS(e.n, "lengthAdjust")) == "spacingAndGlyphs" {
			if total > 0 {
				k := want / total
				for i := e.start; i < e.end; i++ {
					gscale[i] *= k
					extra[i] *= k
				}
			}
		} else {
			d := (want - total) / float64(e.end-e.start)
			for i := e.start; i < e.end; i++ {
				extra[i] += d
			}
		}
	}

	// Writing mode.
	vertical := tl.root.cs.WritingMode != css.WritingModeHorizontalTb
	sideways := tl.root.cs.WritingMode == css.WritingModeSidewaysRl || tl.root.cs.WritingMode == css.WritingModeSidewaysLr
	tl.vertical = vertical

	// Layout pass.
	px, py := 0.0, 0.0
	type chunk struct {
		start, end int // glyph indices
		anchor     css.TextAnchor
		path       *textElem
	}
	var chunks []chunk
	curPath := (*textElem)(nil)
	pathPos := 0.0
	for i := 0; i < nc; i++ {
		ch := tl.chars[i]
		pe := pathElem(ch.owner)
		newChunk := i == 0
		if pe != curPath {
			if pe != nil {
				// Entering a textPath: start a new chunk at startOffset.
				pathPos = pe.path.startOffset
				newChunk = true
			} else if curPath != nil {
				newChunk = true
			}
			curPath = pe
		}
		if pe == nil {
			if !math.IsNaN(xs[i]) {
				px = xs[i]
				newChunk = true
			}
			if !math.IsNaN(ys[i]) {
				py = ys[i]
				newChunk = true
			}
			px += dxs[i]
			py += dys[i]
		} else {
			if !math.IsNaN(xs[i]) {
				// x on a char inside textPath sets the along-path position.
				pathPos = xs[i]
				newChunk = true
			}
			pathPos += dxs[i]
			py += dys[i]
		}
		if newChunk {
			if len(chunks) > 0 {
				chunks[len(chunks)-1].end = len(tl.glyphs)
			}
			chunks = append(chunks, chunk{start: len(tl.glyphs), anchor: ch.owner.cs.TextAnchor, path: pe})
		}
		shift := baselineShift(ch.owner, info[i].asc, info[i].desc)
		upright := false
		if vertical && pe == nil && !sideways {
			switch ch.owner.cs.TextOrientation {
			case css.TextOrientationUpright:
				upright = true
			case css.TextOrientationMixed:
				upright = uprightRune(ch.r)
			}
		}
		k := gscale[i]
		for gi, g := range info[i].glyphs {
			adv := g.Advance * k
			pg := placedGlyph{g: g, adv: adv, asc: info[i].asc, desc: info[i].desc, owner: ch.owner, char: i, sx: k}
			if !math.IsNaN(rots[i]) {
				pg.rot = rots[i]
			}
			last := gi == len(info[i].glyphs)-1
			step := adv
			if last {
				step += extra[i]
			}
			switch {
			case pe != nil:
				pg.onPath = true
				pg.x = pathPos // along-path start; resolved after anchoring
				pg.y = py + shift
				pg.inl0, pg.inl1 = pathPos, pathPos+adv
				pathPos += step
			case vertical && upright:
				em := info[i].asc + info[i].desc
				if em <= 0 {
					em = ch.owner.cs.FontSize
				}
				pg.upright = true
				pg.x = px - adv/2 - shift
				pg.y = py + info[i].asc
				pg.inl0, pg.inl1 = py, py+em
				if last {
					py += em + extra[i]
				} else {
					py += em
				}
			case vertical:
				// Sideways: rotated 90° clockwise, centered on the
				// vertical line (central baseline).
				pg.rot += math.Pi / 2
				pg.x = px - (info[i].asc-info[i].desc)/2 - shift
				pg.y = py
				pg.inl0, pg.inl1 = py, py+adv
				py += step
			default:
				pg.x = px
				pg.y = py + shift
				pg.inl0, pg.inl1 = px, px+adv
				px += step
			}
			tl.glyphs = append(tl.glyphs, pg)
		}
		if len(info[i].glyphs) == 0 && extra[i] != 0 && pe == nil {
			if vertical {
				py += extra[i]
			} else {
				px += extra[i]
			}
		}
	}
	if len(chunks) > 0 {
		chunks[len(chunks)-1].end = len(tl.glyphs)
	}
	// text-anchor per chunk (along the inline axis).
	for _, c := range chunks {
		if c.end <= c.start {
			continue
		}
		minX, maxX := math.Inf(1), math.Inf(-1)
		for k := c.start; k < c.end; k++ {
			g := &tl.glyphs[k]
			minX = math.Min(minX, g.inl0)
			maxX = math.Max(maxX, g.inl1)
		}
		w := maxX - minX
		d := 0.0
		anchor := c.anchor
		if tl.root.cs.Direction == css.DirectionRtl && !vertical {
			switch anchor {
			case css.TextAnchorStart:
				anchor = css.TextAnchorEnd
			case css.TextAnchorEnd:
				anchor = css.TextAnchorStart
			}
		}
		switch anchor {
		case css.TextAnchorMiddle:
			d = -w / 2
		case css.TextAnchorEnd:
			d = -w
		}
		if d != 0 {
			for k := c.start; k < c.end; k++ {
				g := &tl.glyphs[k]
				if vertical && !g.onPath {
					g.y += d
				} else {
					g.x += d
				}
				g.inl0 += d
				g.inl1 += d
			}
		}
	}
	// Map textPath glyphs onto their paths.
	lastEnd := geom.Point{}
	for k := range tl.glyphs {
		g := &tl.glyphs[k]
		if !g.onPath {
			continue
		}
		tp := pathElem(g.owner).path
		mid := g.x + g.adv/2
		if tp.closed && tp.length > 0 {
			mid = math.Mod(mid, tp.length)
			if mid < 0 {
				mid += tp.length
			}
		}
		if mid < 0 || mid > tp.length {
			g.hidden = true
			continue
		}
		pt, ang, ok := tp.pointAtLength(mid)
		if !ok {
			g.hidden = true
			continue
		}
		cosA, sinA := math.Cos(ang), math.Sin(ang)
		off := g.y // baseline shift + dy: perpendicular offset
		ox := pt.X - cosA*g.adv/2 - sinA*off
		oy := pt.Y - sinA*g.adv/2 + cosA*off
		g.x, g.y = ox, oy
		g.rot += ang
		lastEnd = geom.Pt(ox+cosA*g.adv, oy+sinA*g.adv)
	}
	_ = lastEnd
	// Decorations.
	r.buildDecorations(tl)
	// Bounding box (glyph cells) and total advance.
	first := true
	for k := range tl.glyphs {
		g := &tl.glyphs[k]
		tl.length += g.adv
		if g.hidden {
			continue
		}
		cell := geom.RectXYWH(0, -g.asc, g.adv, g.asc+g.desc)
		m := geom.Translate(g.x, g.y).Mul(rotM(g.rot))
		b := m.TransformRect(cell)
		if g.upright {
			// The upright glyph's inline extent is the em box.
			b = b.Union(geom.RectXYWH(g.x, g.inl0, g.adv, g.inl1-g.inl0))
		}
		if first {
			tl.bbox, first = b, false
		} else {
			tl.bbox = tl.bbox.Union(b)
		}
	}
	return tl
}

func rotM(a float64) geom.Matrix {
	if a == 0 {
		return geom.Identity
	}
	return geom.Rotate(a)
}

func pathElem(e *textElem) *textElem {
	for ; e != nil; e = e.parent {
		if e.path != nil {
			return e
		}
	}
	return nil
}

func xmlSpacePreserve(n *dom.Node) bool {
	for x := n; x != nil && x.Type == dom.ElementNode; x = x.ParentElement() {
		if v, ok := x.GetAttributeNS(dom.NamespaceXML, "space"); ok {
			return v == "preserve"
		}
		if v, ok := x.GetAttribute("xml:space"); ok {
			return v == "preserve"
		}
	}
	return false
}

// faceFor matches the font of a text element.
func (r *renderer) faceFor(cs *css.ComputedStyle) text.Face {
	st := text.StyleNormal
	switch cs.FontStyle.Kind {
	case css.FontStyleKindItalic:
		st = text.StyleItalic
	case css.FontStyleKindOblique:
		st = text.StyleOblique
	}
	return r.fonts.Match(cs.FontFamily, int(cs.FontWeight), st, int(cs.FontStretch))
}

// shapeRun shapes a run of characters with one owner.
func (r *renderer) shapeRun(chars []tchar, owner *textElem, emit func(k int, g text.Glyph, asc, desc float64), empty func(k int, asc, desc float64)) {
	cs := owner.cs
	size := cs.FontSize
	face := r.faceFor(cs)
	m := text.MetricsAt(face, size)
	var sb strings.Builder
	offsets := make([]int, len(chars)+1)
	for k, c := range chars {
		offsets[k] = sb.Len()
		sb.WriteRune(c.r)
	}
	offsets[len(chars)] = sb.Len()
	for k := range chars {
		empty(k, m.Ascent, m.Descent)
	}
	if !(size > 0) {
		return
	}
	lc := &lenCtx{fontSize: size, rootFontSize: cs.RootFontSize()}
	opts := text.ShapeOptions{}
	if !cs.LetterSpacing.IsNormal() {
		opts.LetterSpacing = resolveCSS(cs.LetterSpacing, &lenCtx{vpW: size, vpH: size, fontSize: size, rootFontSize: lc.rootFontSize}, axisX)
	}
	if !cs.WordSpacing.IsNormal() {
		opts.WordSpacing = resolveCSS(cs.WordSpacing, &lenCtx{vpW: size, vpH: size, fontSize: size, rootFontSize: lc.rootFontSize}, axisX)
	}
	if cs.FontKerning == css.FontKerningNone {
		opts.NoKerning = true
	}
	s := sb.String()
	glyphs := text.Shape(face, size, s, opts)
	// Map clusters (byte offsets) back to char indices.
	for _, g := range glyphs {
		k := clusterIndex(offsets, g.Cluster)
		if k < 0 {
			continue
		}
		emit(k, g, m.Ascent, m.Descent)
	}
	_ = utf8.RuneLen
}

func clusterIndex(offsets []int, cl int) int {
	lo, hi := 0, len(offsets)-2
	for lo <= hi {
		mid := (lo + hi) / 2
		if offsets[mid] <= cl && cl < offsets[mid+1] {
			return mid
		}
		if offsets[mid] > cl {
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}
	return -1
}

// baselineShift returns the y offset applied to glyphs of e from
// dominant-baseline / alignment-baseline / baseline-shift.
func baselineShift(e *textElem, asc, desc float64) float64 {
	cs := e.cs
	size := cs.FontSize
	shift := 0.0
	db := cs.DominantBaseline
	ab := cs.AlignmentBaseline
	off := func(kind string) float64 {
		switch kind {
		case "middle":
			return asc * 0.25 // ≈ x-height/2 (x-height ≈ ascent/2)
		case "central":
			return (asc - desc) / 2
		case "hanging":
			return asc * 0.8
		case "mathematical":
			return asc * 0.5
		case "text-top":
			return asc
		case "text-bottom", "ideographic":
			return -desc
		}
		return 0
	}
	kind := ""
	switch db {
	case css.DominantBaselineMiddle:
		kind = "middle"
	case css.DominantBaselineCentral:
		kind = "central"
	case css.DominantBaselineHanging:
		kind = "hanging"
	case css.DominantBaselineMathematical:
		kind = "mathematical"
	case css.DominantBaselineTextTop:
		kind = "text-top"
	case css.DominantBaselineTextBottom:
		kind = "text-bottom"
	case css.DominantBaselineIdeographic:
		kind = "ideographic"
	}
	switch ab {
	case css.AlignmentBaselineMiddle:
		kind = "middle"
	case css.AlignmentBaselineCentral:
		kind = "central"
	case css.AlignmentBaselineHanging:
		kind = "hanging"
	case css.AlignmentBaselineMathematical:
		kind = "mathematical"
	case css.AlignmentBaselineTextTop:
		kind = "text-top"
	case css.AlignmentBaselineTextBottom:
		kind = "text-bottom"
	case css.AlignmentBaselineIdeographic:
		kind = "ideographic"
	case css.AlignmentBaselineAlphabetic:
		kind = ""
	}
	shift += off(kind)
	// baseline-shift accumulates along ancestors (not inherited, but each
	// tspan shifts relative to its parent).
	for x := e; x != nil && x.n.LocalName != "text"; x = x.parent {
		shift += baselineShiftOf(x.cs, x.n)
	}
	_ = size
	return shift
}

func baselineShiftOf(cs *css.ComputedStyle, n *dom.Node) float64 {
	size := cs.FontSize
	if v, ok := n.GetAttribute("baseline-shift"); ok {
		switch strings.TrimSpace(v) {
		case "sub":
			return size * 0.2
		case "super":
			return -size * 0.4
		}
	}
	l := cs.BaselineShift
	if l.IsZero() {
		return 0
	}
	// CSS: positive values raise the baseline.
	return -l.Resolve(size, size, cs.RootFontSize(), css.Viewport{})
}

// textPathGeometry resolves a <textPath>'s path (href to a shape, or the
// SVG 2 path attribute).
func (r *renderer) textPathGeometry(cx *ctx, tp *dom.Node, cs *css.ComputedStyle) *textPathInfo {
	var p *gfx.Path
	var el *dom.Node
	if d, ok := r.getAttr(tp, "path"); ok {
		p = parsePathData(d).path
	} else {
		el = r.hrefElement(tp)
		if el == nil {
			return nil
		}
		switch el.LocalName {
		case "path", "rect", "circle", "ellipse", "line", "polyline", "polygon":
		default:
			return nil
		}
		ecs := r.st.styleOf(el)
		pd := r.shapeGeometry(cx, el, ecs)
		if pd == nil || pd.path == nil {
			return nil
		}
		m := r.localTransform(el, ecs, r.lenCtx(cx, ecs), nil)
		p = pd.path.Transformed(m)
	}
	if p == nil || p.Empty() {
		return nil
	}
	pts, length := buildTextPathPts(p)
	info := &textPathInfo{path: p, pts: pts, length: length}
	vs := p.Verbs()
	info.closed = len(vs) > 0 && vs[len(vs)-1] == gfx.VerbClose && p.SubpathCount() == 1
	if s, ok := r.getAttr(tp, "startOffset"); ok {
		if l, ok := parseLength(s); ok {
			if l.U == uPct {
				info.startOffset = l.V / 100 * info.length
			} else {
				v := l.resolve(r.lenCtx(cx, cs), axisX)
				if el != nil {
					if pl, ok := r.getAttr(el, "pathLength"); ok {
						if plv, ok := parseNumber(pl); ok && plv > 0 {
							v *= info.length / plv
						}
					}
				}
				info.startOffset = v
			}
		}
	}
	return info
}

// buildDecorations computes underline/overline/line-through segments.
func (r *renderer) buildDecorations(tl *textLayout) {
	for k := 0; k < len(tl.glyphs); {
		g := &tl.glyphs[k]
		// Decorating elements of this glyph: owner and ancestors.
		for e := g.owner; e != nil; e = e.parent {
			lines := e.cs.TextDecorationLine
			if lines&(css.TextDecorationUnderline|css.TextDecorationOverline|css.TextDecorationLineThrough) == 0 {
				continue
			}
			face := r.faceFor(e.cs)
			m := text.MetricsAt(face, e.cs.FontSize)
			thick := m.UnderlineThickness
			if thick <= 0 {
				thick = e.cs.FontSize / 14
			}
			for _, kind := range []css.TextDecorationLine{css.TextDecorationUnderline, css.TextDecorationOverline, css.TextDecorationLineThrough} {
				if lines&kind == 0 {
					continue
				}
				var y float64
				switch kind {
				case css.TextDecorationUnderline:
					y = m.UnderlinePosition
					if y == 0 {
						y = e.cs.FontSize * 0.1
					}
				case css.TextDecorationOverline:
					y = -m.Ascent
				default:
					y = m.StrikeoutPosition
					if y == 0 {
						y = -e.cs.FontSize * 0.3
					}
				}
				if g.hidden || g.upright {
					continue
				}
				tl.decos = append(tl.decos, decoLine{owner: e, x0: 0, x1: g.adv, y: y, thick: thick, rot: g.rot, ox: g.x, oy: g.y, kind: kind})
			}
		}
		k++
	}
	// Merge adjacent unrotated segments of the same element and kind.
	var merged []decoLine
	for _, d := range tl.decos {
		if n := len(merged); n > 0 {
			p := &merged[n-1]
			if p.owner == d.owner && p.kind == d.kind && p.rot == 0 && d.rot == 0 && p.oy == d.oy &&
				math.Abs(p.ox+p.x1-d.ox) < 0.01 {
				p.x1 += d.x1
				continue
			}
		}
		merged = append(merged, d)
	}
	tl.decos = merged
}

// outline returns the glyph outlines (for clip paths).
func (tl *textLayout) outline() *gfx.Path {
	p := gfx.NewPath()
	for k := range tl.glyphs {
		g := &tl.glyphs[k]
		if g.hidden || g.owner.cs.Visibility != css.VisibilityVisible {
			continue
		}
		gp := text.Glyphs{g.g}
		gp[0].X, gp[0].Y = 0, 0
		p.Append(gp.Path(geom.Point{}), g.mat())
	}
	for _, d := range tl.decos {
		m := geom.Translate(d.ox, d.oy).Mul(rotM(d.rot))
		q := gfx.NewPath()
		q.Rect(d.x0, d.y-d.thick/2, d.x1-d.x0, d.thick)
		p.Append(q, m)
	}
	return p
}

// renderText renders a <text> element.
func (r *renderer) renderText(cx *ctx, n *dom.Node, cs *css.ComputedStyle) {
	tl := r.layoutText(cx, n, cs)
	if tl == nil || len(tl.glyphs) == 0 {
		return
	}
	lc := r.lenCtx(cx, cs)
	bbox := func() geom.Rect { return tl.bbox }
	local := r.localTransform(n, cs, lc, bbox)
	r.paintElement(cx, n, cs, local, bbox, func(cc *ctx) {
		r.paintText(cc, tl, bbox)
	})
}

// paintText paints glyphs grouped by owner element, in paint order.
func (r *renderer) paintText(cx *ctx, tl *textLayout, bbox func() geom.Rect) {
	c := cx.c
	// Underline and overline are painted before the glyphs, line-through
	// after (CSS Text Decoration 3 §painting order).
	r.paintDecos(cx, tl, bbox, false)
	for k := 0; k < len(tl.glyphs); {
		owner := tl.glyphs[k].owner
		j := k
		for j < len(tl.glyphs) && tl.glyphs[j].owner == owner {
			j++
		}
		gs := tl.glyphs[k:j]
		k = j
		cs := owner.cs
		if cs.Visibility != css.VisibilityVisible {
			continue
		}
		for _, step := range paintOrder(cs.PaintOrder) {
			switch step {
			case 0:
				paint, ok := r.resolvePaint(cx, owner.n, cs.Fill, cs.FillOpacity, bbox, false)
				if !ok {
					continue
				}
				r.drawGlyphs(c, cx.ctm, gs, paint, func(run text.Glyphs, p gfx.Paint) {
					text.DrawText(c, run, geom.Point{}, p)
				})
			case 1:
				st, ok := r.strokeStyle(cx, owner.n, cs, nil)
				if !ok {
					continue
				}
				paint, ok := r.resolvePaint(cx, owner.n, cs.Stroke, cs.StrokeOpacity, bbox, true)
				if !ok {
					continue
				}
				r.drawGlyphs(c, cx.ctm, gs, paint, func(run text.Glyphs, p gfx.Paint) {
					text.StrokeText(c, run, geom.Point{}, st, p)
				})
			}
		}
	}
	r.paintDecos(cx, tl, bbox, true)
}

// drawGlyphs batches unrotated glyphs into one run; rotated glyphs are
// drawn one at a time with a rotated transform (the paint is mapped back
// so paint servers stay in the text's user space).
func (r *renderer) drawGlyphs(c *gfx.Canvas, ctm geom.Matrix, gs []placedGlyph, paint gfx.Paint, draw func(run text.Glyphs, paint gfx.Paint)) {
	var run text.Glyphs
	for i := range gs {
		g := &gs[i]
		if g.hidden || g.g.Face == nil {
			continue
		}
		if g.rot == 0 && (g.sx == 0 || g.sx == 1) {
			gl := g.g
			gl.X, gl.Y = g.x, g.y
			run = append(run, gl)
			continue
		}
		gl := g.g
		gl.X, gl.Y = 0, 0
		lm := g.mat()
		p := paint
		if inv, ok := lm.Invert(); ok {
			p = transformPaint(paint, inv)
		}
		c.SetTransform(ctm.Mul(lm))
		draw(text.Glyphs{gl}, p)
	}
	if len(run) > 0 {
		c.SetTransform(ctm)
		draw(run, paint)
	}
}

func (r *renderer) paintDecos(cx *ctx, tl *textLayout, bbox func() geom.Rect, through bool) {
	c := cx.c
	for _, d := range tl.decos {
		if (d.kind == css.TextDecorationLineThrough) != through {
			continue
		}
		cs := d.owner.cs
		if cs.Visibility != css.VisibilityVisible {
			continue
		}
		p := gfx.NewPath()
		p.Rect(d.x0, d.y-d.thick/2, d.x1-d.x0, d.thick)
		p.Transform(geom.Translate(d.ox, d.oy).Mul(rotM(d.rot)))
		c.SetTransform(cx.ctm)
		for _, step := range paintOrder(cs.PaintOrder) {
			switch step {
			case 0:
				if paint, ok := r.resolvePaint(cx, d.owner.n, cs.Fill, cs.FillOpacity, bbox, false); ok {
					c.Fill(p, gfx.NonZero, paint)
				}
			case 1:
				if st, ok := r.strokeStyle(cx, d.owner.n, cs, nil); ok {
					if paint, ok := r.resolvePaint(cx, d.owner.n, cs.Stroke, cs.StrokeOpacity, bbox, true); ok {
						c.Stroke(p, st, paint)
					}
				}
			}
		}
	}
}
