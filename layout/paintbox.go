package layout

import (
	"image"
	"image/color"
	"math"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout/fc"
	"browser/resource"
)

func rectsIntersect(a, b geom.Rect) bool {
	return a.Min.X < b.Max.X && b.Min.X < a.Max.X && a.Min.Y < b.Max.Y && b.Min.Y < a.Max.Y
}

func roundRectPath(r geom.Rect, radii gfx.CornerRadii) *gfx.Path {
	p := gfx.NewPath()
	if radii.IsZero() {
		p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
	} else {
		p.RoundRect(r.Min.X, r.Min.Y, r.W(), r.H(), radii)
	}
	return p
}

// boxGeom holds the rounded border/padding/content rectangles of a box.
type boxGeom struct {
	border, padding, content    geom.Rect
	rBorder, rPadding, rContent gfx.CornerRadii
	bw                          fc.Edges
}

func makeGeom(cs *css.ComputedStyle, r geom.Rect, bw, pad fc.Edges) boxGeom {
	g := boxGeom{border: r, bw: bw}
	g.rBorder = borderRadii(cs, r.W(), r.H())
	g.padding = insetRect(r, bw)
	g.rPadding = insetRadii(g.rBorder, bw)
	e := bw.Add(pad)
	g.content = insetRect(r, e)
	g.rContent = insetRadii(g.rBorder, e)
	return g
}

func insetRect(r geom.Rect, e fc.Edges) geom.Rect {
	x0, y0 := r.Min.X+e.Left, r.Min.Y+e.Top
	x1, y1 := math.Max(x0, r.Max.X-e.Right), math.Max(y0, r.Max.Y-e.Bottom)
	return geom.Rect{Min: geom.Pt(x0, y0), Max: geom.Pt(x1, y1)}
}

func (g *boxGeom) area(a css.BoxArea) (geom.Rect, gfx.CornerRadii) {
	switch a {
	case css.BoxAreaPaddingBox:
		return g.padding, g.rPadding
	case css.BoxAreaContentBox:
		return g.content, g.rContent
	}
	return g.border, g.rBorder
}

// paintBoxDecorations paints box-shadow, background and border of b.
func (p *painter) paintBoxDecorations(b *Box, r geom.Rect, noBackground bool) {
	cs := b.Style
	if b.kind == kindCol || b.kind == kindColGroup || b.kind == kindRow || b.kind == kindRowGroup {
		p.paintTablePartBackground(b)
		return
	}
	if b.kind == kindTableWrapper {
		return // the grid box paints the table's decorations
	}
	if b.kind == kindCell && cs.EmptyCells == css.EmptyCellsHide && b.Style.BorderCollapse != css.BorderCollapseCollapse && cellEmpty(b) {
		return
	}
	if p.paintThemedControl(b, r) {
		return
	}
	bw := b.border
	collapsed := b.collapsedBorder || (b.kind == kindTable && cs.BorderCollapse == css.BorderCollapseCollapse)
	g := makeGeom(cs, r, bw, b.padding)
	p.paintOuterShadows(cs, g)
	if !noBackground {
		p.paintBackground(b, cs, g, g, nil)
	}
	p.paintInsetShadows(cs, g)
	if !collapsed {
		p.paintBorder(cs, g)
	}
	if b.mc() != nil && len(b.mc().rules) > 0 {
		p.paintColumnRules(b, r)
	}
}

// paintColumnRules paints the column rules of a multicol container (just
// above its background and border, below its content).
func (p *painter) paintColumnRules(b *Box, r geom.Rect) {
	mc := b.mc()
	paint := solid(mc.ruleColor)
	for _, rr := range mc.rules {
		rr = rr.Translate(r.Min.X, r.Min.Y)
		w := rr.W()
		switch mc.ruleStyle {
		case css.BorderStyleDotted, css.BorderStyleDashed:
			seg, gap := w, w
			if mc.ruleStyle == css.BorderStyleDashed {
				seg, gap = 3*w, 2*w
			}
			for y, n := rr.Min.Y, 0; y < rr.Max.Y && n < 10000; y, n = y+seg+gap, n+1 {
				part := geom.Rect{Min: geom.Pt(rr.Min.X, y), Max: geom.Pt(rr.Max.X, math.Min(rr.Max.Y, y+seg))}
				if mc.ruleStyle == css.BorderStyleDotted {
					path := gfx.NewPath()
					path.Circle(part.Min.X+w/2, part.Min.Y+w/2, w/2)
					p.c.Fill(path, gfx.NonZero, paint)
				} else {
					p.c.FillRect(part, paint)
				}
			}
		case css.BorderStyleDouble:
			t := w / 3
			p.c.FillRect(geom.Rect{Min: rr.Min, Max: geom.Pt(rr.Min.X+t, rr.Max.Y)}, paint)
			p.c.FillRect(geom.Rect{Min: geom.Pt(rr.Max.X-t, rr.Min.Y), Max: rr.Max}, paint)
		default:
			p.c.FillRect(rr, paint)
		}
	}
}

func cellEmpty(b *Box) bool {
	for _, k := range b.Kids {
		if k.kind != kindText || k.text != "" {
			return false
		}
	}
	return len(b.lines) == 0
}

// paintTablePartBackground paints a column/row/group background behind the
// cells it covers.
func (p *painter) paintTablePartBackground(b *Box) {
	cs := b.Style
	if !hasBackground(cs) {
		return
	}
	g := makeGeom(cs, borderRect(b), fc.Edges{}, fc.Edges{})
	p.paintBackground(b, cs, g, g, nil)
}

// paintCanvasBackground paints the root background over the whole canvas.
func (p *painter) paintCanvasBackground(it *ditem) {
	src := it.bgBox()
	root := p.t.Root
	cs := src.Style
	area := geom.Rect{Min: geom.Pt(-1e6, -1e6), Max: geom.Pt(1e6, 1e6)}
	pos := makeGeom(root.Style, borderRect(root), root.border, root.padding)
	paint := boxGeom{border: area, padding: area, content: area}
	if p.t.usedDark(root.Style) {
		// the canvas under a dark root is dark, not white (Canvas)
		p.c.FillRect(area, solid(darkCanvas))
	}
	p.paintBackground(src, cs, paint, pos, &area)
}

// paintBackground paints the background layers of style cs. paintG gives
// the painting areas (background-clip), posG the positioning areas
// (background-origin).
func (p *painter) paintBackground(b *Box, cs *css.ComputedStyle, paintG, posG boxGeom, canvas *geom.Rect) {
	if p.t.print != nil && p.t.skipBackground(cs) { // printing without backgrounds (paged.go)
		if canvas == nil {
			p.paintPrintWhiteBackground(cs, paintG)
		}
		return
	}
	layers := cs.BackgroundLayers()
	// background-clip: text layers are painted through a mask of the
	// box's glyphs (nil: no visible text, nothing to paint)
	var textMask *image.Alpha
	textClip := canvas == nil && usesTextClip(cs)
	if textClip {
		textMask = p.textClipMask(b, paintG.border)
	}
	// color, clipped to the bottom layer's clip area
	if !cs.BackgroundColor.IsTransparent() {
		clip := css.BoxAreaBorderBox
		if n := len(layers); n > 0 {
			clip = layers[n-1].Clip
		}
		if len(layers) == 0 && len(cs.BackgroundClip) > 0 {
			clip = cs.BackgroundClip[0]
		}
		if canvas != nil {
			p.c.FillRect(*canvas, solid(cs.BackgroundColor))
		} else if clip == css.BoxAreaText {
			if textMask != nil {
				p.c.PushMask(textMask)
				p.fillRound(paintG.border, paintG.rBorder, solid(cs.BackgroundColor))
				p.c.PopMask()
			}
		} else {
			r, radii := paintG.area(clip)
			p.fillRound(r, radii, solid(cs.BackgroundColor))
		}
	}
	for i := len(layers) - 1; i >= 0; i-- {
		l := layers[i]
		if l.Image == nil {
			continue
		}
		clipR, clipRadii := paintG.area(l.Clip)
		if canvas != nil {
			clipR, clipRadii = *canvas, gfx.CornerRadii{}
		}
		posR, _ := posG.area(l.Origin)
		if l.Attachment == css.BackgroundAttachmentFixed {
			vx, vy := p.t.scrollX, p.t.scrollY
			cvw, cvh := p.t.clientVP()
			posR = geom.RectXYWH(vx, vy, cvw, cvh)
		}
		if textClip && l.Clip == css.BoxAreaText {
			if textMask != nil {
				p.c.PushMask(textMask)
				p.paintBgLayer(b, l, paintG.border, paintG.rBorder, posR)
				p.c.PopMask()
			}
			continue
		}
		p.paintBgLayer(b, l, clipR, clipRadii, posR)
	}
}

// paintPrintWhiteBackground paints the background of a box printed
// without backgrounds: a box with a background color (any alpha) or a
// background image gets a plain opaque white one instead, so what it
// covers stays covered (a fixed cookie banner over the text of every
// page). Chromium: BoxPainterBase::ShouldForceWhiteBackgroundForPrintEconomy.
func (p *painter) paintPrintWhiteBackground(cs *css.ComputedStyle, paintG boxGeom) {
	layers := cs.BackgroundLayers()
	has := !cs.BackgroundColor.IsTransparent()
	for _, l := range layers {
		if l.Image != nil {
			has = true
			break
		}
	}
	if !has {
		return
	}
	clip := css.BoxAreaBorderBox
	if n := len(layers); n > 0 {
		clip = layers[n-1].Clip
	} else if len(cs.BackgroundClip) > 0 {
		clip = cs.BackgroundClip[0]
	}
	if clip == css.BoxAreaText {
		return
	}
	r, radii := paintG.area(clip)
	p.fillRound(r, radii, solid(css.Color{R: 255, G: 255, B: 255, A: 255}))
}

func (p *painter) fillRound(r geom.Rect, radii gfx.CornerRadii, paint gfx.Paint) {
	if r.Empty() {
		return
	}
	if radii.IsZero() {
		p.c.FillRect(r, paint)
		return
	}
	p.c.Fill(roundRectPath(r, radii), gfx.NonZero, paint)
}

// resolveImage returns the raster image (or nil for gradients) and the
// natural size of a CSS image.
func (p *painter) resolveImage(b *Box, im css.Image) (image.Image, css.Image, float64, float64, bool) {
	switch v := im.(type) {
	case *css.URLImage:
		if v.URL == "" || p.t.res == nil {
			return nil, nil, 0, 0, false
		}
		var n = b.Node
		if n == nil && b.Parent != nil {
			n = b.Parent.Node
		}
		url := p.t.resolveURL(v.URL)
		img, ok := p.t.res.Image(n, url)
		if ok && img != nil {
			img = resource.ImageForOrientation(p.t.res, n, url, img, b.Style != nil && b.Style.ImageOrientation == css.ImageOrientationNone)
			sz := img.Bounds().Size()
			return img, nil, float64(sz.X), float64(sz.Y), true
		}
		if doc, ok := p.t.res.SVGImage(url); ok && doc != nil && RenderSVGDocument != nil {
			return nil, &svgImage{doc: doc}, 0, 0, true
		}
		return nil, nil, 0, 0, false
	case *css.ImageSet:
		best := -1
		for i, o := range v.Options {
			if best < 0 || math.Abs(o.Resolution-1) < math.Abs(v.Options[best].Resolution-1) {
				best = i
			}
		}
		if best >= 0 {
			img, g, w, h, ok := p.resolveImage(b, v.Options[best].Image)
			if ok && img != nil && v.Options[best].Resolution > 0 {
				w /= v.Options[best].Resolution
				h /= v.Options[best].Resolution
			}
			return img, g, w, h, ok
		}
		return nil, nil, 0, 0, false
	case *css.LinearGradient, *css.RadialGradient, *css.ConicGradient:
		return nil, im, 0, 0, true
	}
	return nil, nil, 0, 0, false
}

// bgImageSize returns the concrete size of a background image for
// background-size sz in a pw x ph positioning area (CSS Backgrounds 3
// §3.9 and the CSS Images 3 default sizing algorithm). natW/natH are the
// natural width/height (<= 0: none) and ratio the natural ratio (0:
// none): an SVG with only a viewBox has a ratio but no natural size, so
// contain fits that ratio into the area instead of filling it.
func bgImageSize(sz css.BgSize, pw, ph, natW, natH, ratio float64) (float64, float64) {
	hasW, hasH := natW > 0, natH > 0
	if ratio <= 0 && hasW && hasH {
		ratio = natW / natH
	}
	switch sz.Kind {
	case css.BgSizeCover, css.BgSizeContain:
		if ratio <= 0 {
			return pw, ph
		}
		w, h := pw, pw/ratio
		if (sz.Kind == css.BgSizeContain) == (h > ph) {
			w, h = ph*ratio, ph
		}
		return w, h
	}
	w, okW := fc.Length(sz.W, pw)
	h, okH := fc.Length(sz.H, ph)
	switch {
	case okW && okH:
		return w, h
	case okW:
		switch {
		case ratio > 0:
			return w, w / ratio
		case hasH:
			return w, natH
		}
		return w, ph
	case okH:
		switch {
		case ratio > 0:
			return h * ratio, h
		case hasW:
			return natW, h
		}
		return pw, h
	}
	switch {
	case hasW && hasH:
		return natW, natH
	case hasW && ratio > 0:
		return natW, natW / ratio
	case hasH && ratio > 0:
		return natH * ratio, natH
	case hasW:
		return natW, ph
	case hasH:
		return pw, natH
	case ratio > 0:
		// no natural size but a ratio: contain in the area
		w, h := pw, pw/ratio
		if h > ph {
			w, h = ph*ratio, ph
		}
		return w, h
	}
	return pw, ph
}

// svgImage is an SVG document used as a CSS image.
type svgImage struct {
	css.URLImage
	doc *dom.Document
}

// paintBgLayer paints one background image layer.
func (p *painter) paintBgLayer(b *Box, l css.BackgroundLayer, clipR geom.Rect, clipRadii gfx.CornerRadii, posR geom.Rect) {
	img, grad, natW, natH, ok := p.resolveImage(b, l.Image)
	if !ok || clipR.Empty() {
		return
	}
	var svgDoc *dom.Document
	ratio := 0.0
	if img != nil && natH > 0 {
		ratio = natW / natH
	}
	if sv, isSVG := grad.(*svgImage); isSVG {
		grad = nil
		svgDoc = sv.doc
		natW, natH, ratio = svgNaturalSize(svgDoc)
	}
	pw, ph := posR.W(), posR.H()
	// background-size
	tw, th := bgImageSize(l.Size, pw, ph, natW, natH, ratio)
	if l.Repeat.X == css.RepeatStyleRound && tw > 0 {
		n := math.Max(1, math.Round(pw/tw))
		nw := pw / n
		if l.Size.H.IsAuto() && l.Repeat.Y != css.RepeatStyleRound && ratio > 0 {
			th = nw / ratio
		}
		tw = nw
	}
	if l.Repeat.Y == css.RepeatStyleRound && th > 0 {
		n := math.Max(1, math.Round(ph/th))
		th = ph / n
	}
	if !(tw > 0.01) || !(th > 0.01) || tw > 1e6 || th > 1e6 {
		return
	}
	// background-position
	px := posR.Min.X + posOffset(l.Position.X, pw-tw)
	py := posR.Min.Y + posOffset(l.Position.Y, ph-th)
	spaceX, spaceY := 0.0, 0.0
	if l.Repeat.X == css.RepeatStyleSpace {
		n := math.Floor(pw / tw)
		if n > 1 {
			spaceX = (pw - n*tw) / (n - 1)
			px = posR.Min.X
		}
	}
	if l.Repeat.Y == css.RepeatStyleSpace {
		n := math.Floor(ph / th)
		if n > 1 {
			spaceY = (ph - n*th) / (n - 1)
			py = posR.Min.Y
		}
	}
	repX := l.Repeat.X != css.RepeatStyleNoRepeat
	repY := l.Repeat.Y != css.RepeatStyleNoRepeat
	p.c.Save()
	defer p.c.Restore()
	if clipRadii.IsZero() {
		p.c.ClipRect(clipR)
	} else {
		p.c.ClipPath(roundRectPath(clipR, clipRadii), gfx.NonZero)
	}
	if bm := blendOp(l.BlendMode); bm != gfx.SourceOver {
		p.c.SetCompositeOp(bm)
	}
	// visible tile range
	vis := clipR
	if cb := p.clipUser(); !cb.Empty() {
		vis = vis.Intersect(cb)
	}
	if vis.Empty() {
		return
	}
	x0, x1 := px, px+tw
	y0, y1 := py, py+th
	stepX, stepY := tw+spaceX, th+spaceY
	if repX {
		k := math.Floor((vis.Min.X - px) / stepX)
		x0 = px + k*stepX
		x1 = vis.Max.X
	}
	if repY {
		k := math.Floor((vis.Min.Y - py) / stepY)
		y0 = py + k*stepY
		y1 = vis.Max.Y
	}
	if grad != nil {
		// a single gradient tile covering the clip: fill directly
		// (decided on the painting area, not the visible part, so that a
		// box renders the same whatever part of it is repainted)
		if !repX && !repY || (px <= clipR.Min.X && py <= clipR.Min.Y && px+tw >= clipR.Max.X && py+th >= clipR.Max.Y) {
			paint := p.gradientPaint(grad, geom.RectXYWH(px, py, tw, th))
			if paint != nil {
				p.c.FillRect(geom.RectXYWH(px, py, tw, th).Intersect(clipR), paint)
			}
			return
		}
		// rasterize the tile once and repeat it
		img = p.rasterizeGradient(grad, tw, th)
		if img == nil {
			return
		}
		natW, natH = float64(img.Bounds().Dx()), float64(img.Bounds().Dy())
	}
	if svgDoc != nil {
		s := p.deviceScale()
		img = nil
		// device size as a float: the tile may be up to 1e6 CSS px a side
		// under any transform; svgRaster caps the raster (mask.go)
		if r := p.t.svgRaster(svgDoc, tw*s-0.01, th*s-0.01); r != nil {
			img = r
		}
	}
	if img == nil {
		return
	}
	sb := img.Bounds()
	src := geom.Rect{Min: geom.Pt(float64(sb.Min.X), float64(sb.Min.Y)), Max: geom.Pt(float64(sb.Max.X), float64(sb.Max.Y))}
	smooth := b.Style.ImageRendering != css.ImageRenderingPixelated && b.Style.ImageRendering != css.ImageRenderingCrispEdges
	nx := (x1 - x0) / stepX
	ny := (y1 - y0) / stepY
	if nx*ny > 4096 && spaceX == 0 && spaceY == 0 {
		// many tiles: use a pattern paint
		pat := gfx.NewPattern(img, patRepeat(repX, repY))
		sx, sy := tw/float64(sb.Dx()), th/float64(sb.Dy())
		pat.Transform = geom.Translate(px, py).Mul(geom.Scale(sx, sy)).Mul(geom.Translate(-float64(sb.Min.X), -float64(sb.Min.Y)))
		fill := vis
		if !repX {
			fill.Min.X, fill.Max.X = math.Max(fill.Min.X, px), math.Min(fill.Max.X, px+tw)
		}
		if !repY {
			fill.Min.Y, fill.Max.Y = math.Max(fill.Min.Y, py), math.Min(fill.Max.Y, py+th)
		}
		p.c.FillRect(fill, pat)
		return
	}
	count := 0
	for y := y0; y < y1 || (!repY && y == y0); y += stepY {
		for x := x0; x < x1 || (!repX && x == x0); x += stepX {
			p.c.DrawImage(img, src, geom.RectXYWH(x, y, tw, th), smooth)
			count++
			if !repX || count > 20000 {
				break
			}
		}
		if !repY || count > 20000 {
			break
		}
	}
}

func patRepeat(x, y bool) gfx.RepeatMode {
	switch {
	case x && y:
		return gfx.Repeat
	case x:
		return gfx.RepeatX
	case y:
		return gfx.RepeatY
	}
	return gfx.NoRepeat
}

// clipUser returns the current clip bounds in user space.
func (p *painter) clipUser() geom.Rect {
	cb := p.c.ClipBounds()
	inv, ok := p.c.Transform().Invert()
	if !ok {
		return geom.Rect{}
	}
	return inv.TransformRect(cb)
}

func posOffset(l css.Length, free float64) float64 {
	// percentages resolve against the signed free space: a 50% position
	// of an image larger than its area (cover) centres it at a negative
	// offset (CSS Backgrounds §3.6), where fc.Length treats a negative
	// base as indefinite
	switch {
	case l.Unit == css.UnitPercent:
		return fc.Clamp(l.Value * free / 100)
	case l.Unit == css.UnitCalc && free < 0:
		return fc.Clamp(l.ResolvePx(free))
	}
	v, ok := fc.Length(l, free)
	if !ok {
		return 0
	}
	return v
}

// rasterizeGradient renders a gradient tile into an image (device scale).
// A tile (up to 1e6 CSS px a side, under any transform) beyond 4 Mpx is
// rendered scaled down (gfx.FitRaster: sizes in float64, no int product
// can wrap) and drawn scaled into the tile.
func (p *painter) rasterizeGradient(g css.Image, w, h float64) image.Image {
	s := p.deviceScale()
	iw, ih, ok := gfx.FitRaster(w*s, h*s, gfx.MaxRasterSide, 4<<20)
	if !ok {
		return nil
	}
	img := image.NewRGBA(image.Rect(0, 0, iw, ih))
	c := gfx.NewCanvas(img)
	c.SetTransform(geom.Scale(float64(iw)/w, float64(ih)/h))
	paint := p.gradientPaint(g, geom.RectXYWH(0, 0, w, h))
	if paint == nil {
		return nil
	}
	c.FillRect(geom.RectXYWH(0, 0, w, h), paint)
	return img
}

// gradientPaint converts a CSS gradient to a gfx paint for a box r.
func (p *painter) gradientPaint(im css.Image, r geom.Rect) gfx.Paint {
	w, h := r.W(), r.H()
	switch g := im.(type) {
	case *css.LinearGradient:
		ang := g.AngleFor(w, h) * math.Pi / 180
		dx, dy := math.Sin(ang), -math.Cos(ang)
		l := math.Abs(w*dx) + math.Abs(h*dy)
		cx, cy := r.Min.X+w/2, r.Min.Y+h/2
		lg := &gfx.LinearGradient{X0: cx - dx*l/2, Y0: cy - dy*l/2, X1: cx + dx*l/2, Y1: cy + dy*l/2}
		lg.Stops = gradStops(g.Stops, l, g.Repeating, &lg.Gradient)
		return lg
	case *css.RadialGradient:
		cx := r.Min.X + posOffset(g.Position.X, w)
		cy := r.Min.Y + posOffset(g.Position.Y, h)
		px, py := cx-r.Min.X, cy-r.Min.Y
		dl, dr := px, w-px
		dt, db := py, h-py
		var rx, ry float64
		circle := g.Shape == css.RadialCircle
		switch g.Extent {
		case css.ExtentExplicit:
			rx = fc.LengthOr(g.RX, w, 0)
			ry = rx
			if !circle {
				ry = fc.LengthOr(g.RY, h, rx)
			}
		case css.ExtentClosestSide:
			if circle {
				rx = math.Min(math.Min(math.Abs(dl), math.Abs(dr)), math.Min(math.Abs(dt), math.Abs(db)))
				ry = rx
			} else {
				rx, ry = math.Min(math.Abs(dl), math.Abs(dr)), math.Min(math.Abs(dt), math.Abs(db))
			}
		case css.ExtentFarthestSide:
			if circle {
				rx = math.Max(math.Max(math.Abs(dl), math.Abs(dr)), math.Max(math.Abs(dt), math.Abs(db)))
				ry = rx
			} else {
				rx, ry = math.Max(math.Abs(dl), math.Abs(dr)), math.Max(math.Abs(dt), math.Abs(db))
			}
		case css.ExtentClosestCorner, css.ExtentFarthestCorner:
			far := g.Extent == css.ExtentFarthestCorner
			sx := math.Min(math.Abs(dl), math.Abs(dr))
			sy := math.Min(math.Abs(dt), math.Abs(db))
			if far {
				sx = math.Max(math.Abs(dl), math.Abs(dr))
				sy = math.Max(math.Abs(dt), math.Abs(db))
			}
			if circle {
				rx = math.Hypot(sx, sy)
				ry = rx
			} else {
				rx, ry = sx*math.Sqrt2, sy*math.Sqrt2
			}
		}
		if !(rx > 0) {
			rx = 0.01
		}
		if !(ry > 0) {
			ry = 0.01
		}
		rg := &gfx.RadialGradient{X0: 0, Y0: 0, R0: 0, X1: 0, Y1: 0, R1: rx}
		rg.Stops = gradStops(g.Stops, rx, g.Repeating, &rg.Gradient)
		rg.Transform = geom.Translate(cx, cy).Mul(geom.Scale(1, ry/rx))
		return rg
	case *css.ConicGradient:
		cx := r.Min.X + posOffset(g.Position.X, w)
		cy := r.Min.Y + posOffset(g.Position.Y, h)
		cg := &gfx.ConicGradient{CX: cx, CY: cy, Angle: (g.From - 90) * math.Pi / 180}
		cg.Stops = gradStops(g.Stops, 1, g.Repeating, &cg.Gradient)
		return cg
	}
	return nil
}

// gradStops resolves CSS color stops along a gradient line of length l
// (CSS Images 3 §3.5), including transition hints.
func gradStops(stops []css.ColorStop, l float64, repeating bool, g *gfx.Gradient) []gfx.GradientStop {
	_ = g
	type st struct {
		pos  float64
		set  bool
		col  css.Color
		hint bool
	}
	ss := make([]st, 0, len(stops))
	for _, s := range stops {
		x := st{col: s.Color, hint: s.Hint}
		if s.Pos.Unit != css.UnitAuto {
			if l > 0 {
				x.pos = fc.LengthOr(s.Pos, l, 0) / l
			}
			if s.Pos.Unit == css.UnitPercent {
				x.pos = s.Pos.Value / 100
			}
			x.set = true
		}
		ss = append(ss, x)
	}
	if len(ss) == 0 {
		return nil
	}
	// first/last default positions
	firstC := -1
	for i := range ss {
		if !ss[i].hint {
			firstC = i
			break
		}
	}
	if firstC < 0 {
		return nil
	}
	if !ss[firstC].set {
		ss[firstC].pos, ss[firstC].set = 0, true
	}
	lastC := firstC
	for i := len(ss) - 1; i >= 0; i-- {
		if !ss[i].hint {
			lastC = i
			break
		}
	}
	if !ss[lastC].set {
		ss[lastC].pos, ss[lastC].set = 1, true
	}
	// monotonic
	maxp := math.Inf(-1)
	for i := range ss {
		if ss[i].set {
			if ss[i].pos < maxp {
				ss[i].pos = maxp
			}
			maxp = ss[i].pos
		}
	}
	// distribute unset
	for i := 0; i < len(ss); i++ {
		if ss[i].set {
			continue
		}
		j := i
		for j < len(ss) && !ss[j].set {
			j++
		}
		a := ss[i-1].pos
		bpos := ss[j].pos
		n := j - i + 1
		for k := i; k < j; k++ {
			ss[k].pos = a + (bpos-a)*float64(k-i+1)/float64(n)
			ss[k].set = true
		}
		i = j
	}
	var out []gfx.GradientStop
	add := func(pos float64, c css.Color) {
		out = append(out, gfx.GradientStop{Offset: pos, Color: nrgba(c)})
	}
	for i := range ss {
		if !ss[i].hint {
			add(ss[i].pos, ss[i].col)
			continue
		}
		if i == 0 || i == len(ss)-1 {
			continue
		}
		// transition hint: approximate the curve with intermediate stops
		a, bb := ss[i-1], ss[i+1]
		if a.hint || bb.hint || bb.pos <= a.pos {
			continue
		}
		h := (ss[i].pos - a.pos) / (bb.pos - a.pos)
		if h <= 0 || h >= 1 {
			continue
		}
		for k := 1; k < 8; k++ {
			t := float64(k) / 8
			e := math.Pow(t, math.Log(0.5)/math.Log(h))
			add(a.pos+(bb.pos-a.pos)*t, lerpColor(a.col, bb.col, e))
		}
	}
	if len(out) == 0 {
		return nil
	}
	if repeating {
		first, last := out[0].Offset, out[len(out)-1].Offset
		span := last - first
		n := len(out)
		if !(span > 1e-6) {
			c := out[n-1].Color
			return []gfx.GradientStop{{Offset: 0, Color: c}, {Offset: 1, Color: c}}
		}
		k0 := math.Floor((0 - first) / span)
		k1 := math.Ceil((1 - first) / span)
		if (k1-k0+1)*float64(n) > 8192 {
			k1 = k0 + math.Floor(8192/float64(n)) - 1
		}
		var rep []gfx.GradientStop
		for k := k0; k <= k1; k++ {
			for _, s := range out {
				rep = append(rep, gfx.GradientStop{Offset: s.Offset + k*span, Color: s.Color})
			}
		}
		out = rep
	}
	return clipStops(out)
}

// clipStops restricts stops to [0,1], interpolating the boundary colors.
func clipStops(in []gfx.GradientStop) []gfx.GradientStop {
	if len(in) == 0 {
		return nil
	}
	if in[0].Offset >= 0 && in[len(in)-1].Offset <= 1 {
		return in
	}
	nc := func(c color.Color) color.NRGBA { return color.NRGBAModel.Convert(c).(color.NRGBA) }
	at := func(t float64) color.NRGBA {
		if t <= in[0].Offset {
			return nc(in[0].Color)
		}
		for i := 1; i < len(in); i++ {
			if t <= in[i].Offset {
				a, b := in[i-1], in[i]
				d := b.Offset - a.Offset
				if d <= 0 {
					return nc(b.Color)
				}
				f := (t - a.Offset) / d
				l := func(x, y uint8) uint8 { return uint8(math.Round(float64(x) + (float64(y)-float64(x))*f)) }
				ac, bc := nc(a.Color), nc(b.Color)
				return color.NRGBA{l(ac.R, bc.R), l(ac.G, bc.G), l(ac.B, bc.B), l(ac.A, bc.A)}
			}
		}
		return nc(in[len(in)-1].Color)
	}
	out := []gfx.GradientStop{{Offset: 0, Color: at(0)}}
	for _, s := range in {
		if s.Offset > 0 && s.Offset < 1 {
			out = append(out, s)
		}
	}
	out = append(out, gfx.GradientStop{Offset: 1, Color: at(1)})
	return out
}

func lerpColor(a, b css.Color, t float64) css.Color {
	f := func(x, y uint8) uint8 { return uint8(math.Round(float64(x) + (float64(y)-float64(x))*t)) }
	return css.Color{R: f(a.R, b.R), G: f(a.G, b.G), B: f(a.B, b.B), A: f(a.A, b.A)}
}

// paintThemedControl paints form controls that still have their UA
// border (appearance: auto) the way current browsers theme them: a thin
// gray rounded frame instead of the CSS 2 inset/outset look.
func (p *painter) paintThemedControl(b *Box, r geom.Rect) bool {
	cs := b.Style
	if cs.Appearance == css.AppearanceNone || b.Node == nil {
		return false
	}
	isButton := b.Node.IsHTMLElement("button") || (b.repl != nil && (b.repl.kind == replButton))
	isField := b.repl != nil && (b.repl.kind == replTextInput || b.repl.kind == replTextarea || b.repl.kind == replSelect)
	if !isButton && !isField {
		return false
	}
	st := cs.BorderTopStyle
	if isButton && !(st == css.BorderStyleOutset && cs.BorderTopWidth == 2) {
		return false
	}
	if isField && !((st == css.BorderStyleInset && cs.BorderTopWidth == 2) || (st == css.BorderStyleSolid && cs.BorderTopWidth == 1 &&
		(sameRGBA(cs.BorderTopColor, ctlLight.border) || sameRGBA(cs.BorderTopColor, ctlDark.border)))) {
		return false
	}
	if !borderRadii(cs, r.W(), r.H()).IsZero() || len(cs.BoxShadow) > 0 {
		return false
	}
	radii := gfx.UniformRadii(2)
	if isButton {
		radii = gfx.UniformRadii(3)
	}
	bg := cs.BackgroundColor
	if !bg.IsTransparent() {
		p.c.Fill(roundRectPath(r, radii), gfx.NonZero, solid(bg))
	}
	frame := p.t.ctl(cs).border // colorscheme.go
	if isButton && p.t.usedDark(cs) {
		frame = ctlDark.face // ButtonBorder is the face colour in dark mode
	}
	p.ring(r, radii, insetRect(r, fc.Edges{Top: 1, Right: 1, Bottom: 1, Left: 1}), gfx.UniformRadii(1), solid(frame))
	return true
}

// resolveURL resolves a CSS url() against the document base URL.
func (t *Tree) resolveURL(url string) string {
	if t.doc != nil && !strings.HasPrefix(url, "data:") {
		if u, ok := t.doc.ResolveURL(url); ok && u != "" {
			return u
		}
	}
	return url
}

// prefetchImages asks the resource provider for every CSS image (url()
// backgrounds, masks, list-style and border images) used by a box, so that
// the engine starts loading them at layout time instead of at the first
// paint.
//
// Subtrees kept from the previous tree with their styles (keptStyles) were
// seen by an earlier call and are skipped. only, when non-nil, lists the
// boxes to look at instead (those whose style changed).
func (t *Tree) prefetchImages(only []*Box) {
	if t.res == nil || t.Root == nil {
		return
	}
	seen := map[string]bool{}
	var touch func(n *dom.Node, im css.Image, depth int)
	touch = func(n *dom.Node, im css.Image, depth int) {
		switch v := im.(type) {
		case *css.URLImage:
			if v.URL == "" || strings.HasPrefix(v.URL, "#") || len(seen) > 4096 {
				return
			}
			u := t.resolveURL(v.URL)
			if seen[u] {
				return
			}
			seen[u] = true
			if _, ok := t.res.Image(n, u); !ok {
				t.res.SVGImage(u)
			}
		case *css.ImageSet:
			if depth < 4 && len(v.Options) > 0 {
				best := 0
				for i, o := range v.Options {
					if math.Abs(o.Resolution-1) < math.Abs(v.Options[best].Resolution-1) {
						best = i
					}
				}
				touch(n, v.Options[best].Image, depth+1)
			}
		}
	}
	visit := func(b *Box) bool {
		cs := b.Style
		if cs == nil || b.kind == kindText {
			return true
		}
		if only == nil && t.keptStyles(b) {
			return false
		}
		for _, im := range cs.BackgroundImage {
			touch(nil, im, 0)
		}
		for _, im := range cs.MaskImage {
			touch(nil, im, 0)
		}
		return true
	}
	if only == nil {
		walkBoxes(t.Root, visit)
		return
	}
	for _, b := range only {
		visit(b)
	}
}
