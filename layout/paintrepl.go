package layout

import (
	"browser/resource"
	"image"
	"math"
	"strconv"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/layout/fc"
)

// ctlGray is the placeholder colour without a ::placeholder style; the
// other native control colours are per color-scheme (colorscheme.go).
var ctlGray = css.Color{R: 169, G: 169, B: 169, A: 255}

// objectRect computes the destination rect of replaced content with
// natural size nw×nh inside content box r (object-fit, object-position).
func objectRect(cs *css.ComputedStyle, r geom.Rect, nw, nh float64) geom.Rect {
	cw, ch := r.W(), r.H()
	if !(nw > 0) || !(nh > 0) {
		return r
	}
	w, h := cw, ch
	switch cs.ObjectFit {
	case css.ObjectFitContain, css.ObjectFitCover:
		s := math.Min(cw/nw, ch/nh)
		if cs.ObjectFit == css.ObjectFitCover {
			s = math.Max(cw/nw, ch/nh)
		}
		w, h = nw*s, nh*s
	case css.ObjectFitNone:
		w, h = nw, nh
	case css.ObjectFitScaleDown:
		s := math.Min(1, math.Min(cw/nw, ch/nh))
		w, h = nw*s, nh*s
	}
	x := r.Min.X + posOffset(cs.ObjectPosition.X, cw-w)
	y := r.Min.Y + posOffset(cs.ObjectPosition.Y, ch-h)
	return geom.RectXYWH(x, y, w, h)
}

func imgRect(img image.Image) geom.Rect {
	b := img.Bounds()
	return geom.Rect{Min: geom.Pt(float64(b.Min.X), float64(b.Min.Y)), Max: geom.Pt(float64(b.Max.X), float64(b.Max.Y))}
}

// replSVGRaster renders SVG image document doc for destination rectangle
// dst (user space) at the device scale. CSS sizes and transforms can ask
// for any size: the raster is scaled down to gfx.MaxRasterSide per side and
// maxMaskPixels in area (gfx.FitRaster, as Chromium caps raster sizes) and
// drawn scaled into dst; the area is never computed in a type that wraps.
func (p *painter) replSVGRaster(doc *dom.Document, dst geom.Rect) *image.RGBA {
	s := p.deviceScale()
	w, h, ok := gfx.FitRaster(dst.W()*s, dst.H()*s, gfx.MaxRasterSide, maxMaskPixels)
	if !ok {
		return nil
	}
	return RenderSVGDocument(doc, w, h, p.t.res)
}

// A retained box may still point at an evicted bitmap. Give the
// provider a chance to restore it and pin it for this page.
func (p *painter) drawReplacedImage(img image.Image, dst geom.Rect, smooth bool) {
	if m, ok := img.(*image.RGBA); ok {
		if pr, ok := p.t.res.(interface{ PrepareImage(*Tree, *image.RGBA) }); ok {
			pr.PrepareImage(p.t, m)
		}
		if m.Stride == 0 {
			return
		}
	}
	p.c.DrawImage(img, imgRect(img), dst, smooth)
}

// paintReplaced paints the content of a replaced box.
func (p *painter) paintReplaced(b *Box) {
	r := b.repl
	if r == nil {
		return
	}
	cs := b.Style
	g := makeGeom(cs, borderRect(b), b.border, b.padding)
	content := g.content
	smooth := cs.ImageRendering != css.ImageRenderingPixelated && cs.ImageRendering != css.ImageRenderingCrispEdges
	p.c.Save()
	defer p.c.Restore()
	switch r.kind {
	case replImage:
		if r.img != nil {
			p.clipContent(g)
			dst := objectRect(cs, content, r.natW, r.natH)
			p.drawReplacedImage(r.img, dst, smooth)
			return
		}
		if r.svgDoc != nil && RenderSVGDocument != nil {
			p.clipContent(g)
			dst := objectRect(cs, content, r.natW, r.natH)
			if img := p.replSVGRaster(r.svgDoc, dst); img != nil {
				p.c.DrawImage(img, imgRect(img), dst, true)
			}
			return
		}
		p.paintBrokenImage(b, content)
	case replCanvas:
		if p.t.res != nil {
			if img := p.t.res.Canvas(b.Node); img != nil && !img.Rect.Empty() {
				p.clipContent(g)
				dst := objectRect(cs, content, float64(img.Rect.Dx()), float64(img.Rect.Dy()))
				p.c.DrawImage(img, imgRect(img), dst, smooth)
			}
		}
	case replSVG:
		if RenderSVG != nil && b.Node != nil {
			p.clipContent(g)
			RenderSVG(p.c, b.Node, p.t.r, p.t.res, content)
		}
	case replVideo:
		// the current frame (MediaProvider), else the poster; without
		// either the element is transparent, plus captions and controls
		p.clipContent(g)
		mp, hasMedia := p.t.res.(MediaProvider)
		if hasMedia && b.Node != nil && p.c.VectorSink() == nil && r.vidW > 0 && r.vidH > 0 {
			if hl, ok := p.t.res.(MediaHardwareLayerer); ok && hl.MediaHardwareLayer(b.Node) {
				// Punch a transparent hole matching the snapped device rect
				// of the hardware video SurfaceView behind GoView; overlays
				// (controls, captions, later DOM items) paint over this hole.
				m := p.c.Transform()
				dst := objectRect(cs, content, r.vidW, r.vidH)
				if axisAligned(m) {
					sr := snapDeviceRect(m.TransformRect(dst))
					if !sr.Empty() {
						p.c.Save()
						p.c.SetTransform(geom.Identity)
						p.c.ClearRect(geom.Rect{
							Min: geom.Pt(float64(sr.Min.X), float64(sr.Min.Y)),
							Max: geom.Pt(float64(sr.Max.X), float64(sr.Max.Y)),
						})
						p.c.Restore()
					}
				} else {
					p.c.ClearRect(dst)
				}
				mp.PaintMediaOverlay(p.c, b.Node, content)
				return
			}
		}
		var frame image.Image
		painted := false
		if hasMedia && b.Node != nil {
			if smooth && r.vidW > 0 && r.vidH > 0 {
				frame, painted = p.paintVideoFrame(mp, b.Node, objectRect(cs, content, r.vidW, r.vidH)) // media.go
			} else {
				frame = mp.MediaFrame(b.Node)
			}
		}
		dst := objectRect(cs, content, r.natW, r.natH)
		if painted {
			// drawn at the painted size
		} else if frame != nil {
			fr := imgRect(frame)
			if r.vidW > 0 && r.vidH > 0 {
				dst = objectRect(cs, content, r.vidW, r.vidH)
			} else {
				dst = objectRect(cs, content, fr.W(), fr.H())
			}
			p.c.DrawImage(frame, fr, dst, smooth)
		} else if r.img != nil {
			p.drawReplacedImage(r.img, dst, smooth)
		} else if r.svgDoc != nil && RenderSVGDocument != nil {
			if img := p.replSVGRaster(r.svgDoc, dst); img != nil {
				p.c.DrawImage(img, imgRect(img), dst, true)
			}
		}
		if hasMedia && b.Node != nil && mp.PaintMediaOverlay(p.c, b.Node, content) {
			return
		}
		if b.Node != nil && b.Node.HasAttribute("controls") && content.H() >= 16 {
			// controls strip with a play symbol
			bh := math.Min(32, content.H())
			bar := geom.Rect{Min: geom.Pt(content.Min.X, content.Max.Y-bh), Max: content.Max}
			p.c.FillRect(bar, solid(css.Color{R: 0, G: 0, B: 0, A: 128}))
			cx, cy := bar.Min.X+bh/2+4, bar.Min.Y+bh/2
			s := bh / 4
			path := gfx.NewPath()
			path.MoveTo(cx-s*0.6, cy-s)
			path.LineTo(cx+s, cy)
			path.LineTo(cx-s*0.6, cy+s)
			path.Close()
			p.c.Fill(path, gfx.NonZero, solid(css.Color{R: 255, G: 255, B: 255, A: 255}))
		}
	case replIframe, replEmbed:
		if b.Node != nil {
			// nested browsing context: the embedder paints the child
			// document (resource.FrameProvider, including PDF <embed>)
			if fp, ok := p.t.res.(resource.FrameProvider); ok && content.W() > 0 && content.H() > 0 {
				p.clipContent(g)
				if fp.PaintFrame(p.c, b.Node, content) {
					return
				}
			}
		}
		p.c.FillRect(content, solid(css.Color{R: 255, G: 255, B: 255, A: 255}))
	case replAudio:
		if mp, ok := p.t.res.(MediaProvider); ok && b.Node != nil {
			p.clipContent(g)
			if mp.PaintMediaOverlay(p.c, b.Node, content) {
				return
			}
		}
		p.c.FillRect(content, solid(css.Color{R: 241, G: 243, B: 244, A: 255}))
	case replTextInput:
		p.clipContent(g)
		p.paintInputText(b, content, r.label, r.isPlace, false)
	case replTextarea:
		p.clipContent(g)
		p.paintInputText(b, content, r.label, r.isPlace, true)
	case replButton, replFile:
		p.clipContent(g)
		label := r.label
		if r.kind == replFile {
			bw := p.labelWidth(cs, "Choose File") + 12
			bh := math.Min(content.H(), 21)
			br := geom.RectXYWH(content.Min.X, content.Min.Y+(content.H()-bh)/2, bw, bh)
			pal := p.t.ctl(cs)
			p.c.Fill(roundRectPath(br, gfx.UniformRadii(2)), gfx.NonZero, solid(pal.face))
			p.ring(br, gfx.UniformRadii(2), insetRect(br, edges(1)), gfx.UniformRadii(1), solid(pal.border))
			p.textCentered(cs, "Choose File", br, cs.Color)
			p.textLeft(cs, label, geom.Rect{Min: geom.Pt(br.Max.X+4, content.Min.Y), Max: content.Max}, cs.Color)
			return
		}
		// text-indent shifts the label's line start (the image-
		// replacement idiom text-indent:-9999px hides it, as in Blink)
		tr := content
		if v, ok := fc.Length(cs.TextIndent.Length, content.W()); ok && v == v && math.Abs(v) < 1e6 {
			if cs.Direction == css.DirectionRtl {
				tr.Max.X -= v
			} else {
				tr.Min.X += v
			}
		}
		switch cs.TextAlign {
		case css.TextAlignLeft, css.TextAlignStart:
			p.textLeft(cs, label, tr, cs.Color)
		default:
			p.textCentered(cs, label, tr, cs.Color)
		}
	case replCheckbox:
		p.paintCheckbox(b, content)
	case replRadio:
		p.paintRadio(b, content)
	case replRange:
		p.paintRange(b, content)
	case replColor:
		v := "#000000"
		if b.Node != nil {
			if s := b.Node.Value(); s != "" {
				v = s
			}
		}
		col, ok := css.ParseColor(v)
		if !ok {
			col = css.Color{A: 255}
		}
		sw := insetRect(content, edges(2))
		p.c.FillRect(sw, solid(col))
		p.ring(sw, gfx.CornerRadii{}, insetRect(sw, edges(1)), gfx.CornerRadii{}, solid(p.t.ctl(cs).border))
	case replSelect:
		if IsListBox(b.Node) {
			p.clipContent(g)
			p.paintListBox(b, content) // listbox.go
			break
		}
		if cs.Appearance == css.AppearanceNone {
			// no native drop-down arrow (pages draw their own)
			p.clipContent(g)
			p.textLeft(cs, r.label, content, cs.Color)
			break
		}
		arrowW := 16.0
		// the selected value sits in Blink's internal menu-list
		// padding: 4 px at the start, the arrow area (selectArrowArea)
		// at the end; a longer value is clipped there, not painted
		// under the arrow (Blink clips without an ellipsis, even with
		// text-overflow: ellipsis on the select)
		tr := content
		tr.Min.X = math.Min(tr.Max.X, tr.Min.X+selectPadStart)
		tr.Max.X = math.Max(tr.Min.X, tr.Max.X-selectArrowArea)
		p.c.Save()
		p.clipContent(g)
		p.c.ClipRect(geom.Rect{Min: geom.Point{X: tr.Min.X, Y: content.Min.Y}, Max: geom.Point{X: tr.Max.X, Y: content.Max.Y}})
		p.textLeft(cs, r.label, tr, cs.Color)
		p.c.Restore()
		// the arrow sits at the end of the padding box, as Blink's
		// theme paints it from the border box (the select's own
		// padding-right does not push it inwards)
		if g.rPadding.IsZero() {
			p.c.ClipRect(g.padding)
		} else {
			p.c.ClipPath(roundRectPath(g.padding, g.rPadding), gfx.NonZero)
		}
		cx := math.Max(content.Min.X, g.padding.Max.X-arrowW/2)
		cy := content.Min.Y + content.H()/2
		path := gfx.NewPath()
		path.MoveTo(cx-4, cy-2)
		path.LineTo(cx, cy+2)
		path.LineTo(cx+4, cy-2)
		p.c.Stroke(path, gfx.StrokeStyle{Width: 1.5, Cap: gfx.RoundCap, Join: gfx.RoundJoin}, solid(cs.Color))
	case replMeter, replProgress:
		p.paintMeter(b, content)
	}
}

// Blink's internal padding of a drop-down select (LayoutThemeDefault
// PopupInternalPaddingStart/End on Linux): the selected value starts 4 px
// in, and the last 16 px hold the arrow (the select's intrinsic width is
// its widest option plus these 20 px; replaced.go).
const (
	selectPadStart  = 4.0
	selectArrowArea = 16.0
)

func edges(v float64) fc.Edges { return fc.Edges{Top: v, Right: v, Bottom: v, Left: v} }

func (p *painter) clipContent(g boxGeom) {
	if g.rContent.IsZero() {
		p.c.ClipRect(g.content)
	} else {
		p.c.ClipPath(roundRectPath(g.content, g.rContent), gfx.NonZero)
	}
}

func (p *painter) textLeft(cs *css.ComputedStyle, s string, r geom.Rect, col css.Color) {
	if s == "" || p.t.lc == nil {
		return
	}
	f := p.t.lc.font(cs)
	y := r.Min.Y + (r.H()-(f.ascent+f.descent))/2 + f.ascent
	p.drawLabel(cs, s, r.Min.X, y, col)
}

func (p *painter) textCentered(cs *css.ComputedStyle, s string, r geom.Rect, col css.Color) {
	if s == "" || p.t.lc == nil {
		return
	}
	f := p.t.lc.font(cs)
	w := p.labelWidth(cs, s)
	y := r.Min.Y + (r.H()-(f.ascent+f.descent))/2 + f.ascent
	p.drawLabel(cs, s, r.Min.X+(r.W()-w)/2, y, col)
}

func (p *painter) paintInputText(b *Box, r geom.Rect, label string, placeholder, multi bool) {
	cs := b.Style
	col := cs.Color
	if placeholder {
		col = ctlGray
		if b.Node != nil {
			if ps := p.t.r.PseudoStyle(b.Node, css.PseudoPlaceholder); ps != nil {
				col = ps.Color
			}
		}
	}
	if p.t.lc == nil {
		return
	}
	f := p.t.lc.font(cs)
	if f.face == nil {
		return
	}
	rtl := cs.Direction == css.DirectionRtl
	sx, sy := 0.0, 0.0
	if multi {
		sx, sy = b.scrollX(), b.scrollY()
	}
	// value and placeholder are laid out like a line of text: bidi
	// reordering and shaping (Arabic joining) in the field's direction,
	// aligned by text-align relative to it
	draw := func(s string, y float64) {
		runs, w := p.t.lc.shapeBidiLine(cs, f, s, rtl)
		x := r.Min.X - sx + FieldAlignOffset(cs, r.W()-w)
		for _, g := range runs {
			text.DrawText(p.c, g, geom.Pt(x, y), solid(col))
			x += g.Width()
		}
	}
	if !multi {
		draw(label, r.Min.Y+(r.H()-(f.ascent+f.descent))/2+f.ascent)
		return
	}
	lh := p.t.lc.lineHeight(cs, f)
	y := r.Min.Y - sy + (lh-(f.ascent+f.descent))/2 + f.ascent
	// only the lines that start inside the field are drawn: wrapping the
	// rest (a code view's whole file in a hidden textarea) is wasted
	maxLines := maxWrapLines
	if lh > 0 {
		bottom := r.Max.Y
		// nor those below the region being painted (a tile band of a
		// tall field), with a margin for glyphs reaching up into it
		if inv, ok := b.sp.worldMatrix(p.gen).Invert(); ok && finiteRect(p.dirty) {
			if d := inv.TransformRect(p.dirty); finiteRect(d) {
				bottom = math.Min(bottom, d.Max.Y+2*lh+f.ascent+f.descent)
			}
		}
		if k := (bottom-y+f.ascent)/lh + 1; k >= 0 && k < float64(maxLines) {
			maxLines = int(k) + 1
		} else if k < 0 {
			maxLines = 1
		}
	}
	var lines []string
	if m := b.repl.text; m.matches(label, b.contentW(), cs, f) {
		// wrapped by the layout already (fieldtext.go)
		first := 0
		if k := sy/lh - 1; lh > 0 && k > 0 {
			first = min(int(k), len(m.lines)) // scrolled out above
		}
		for _, ln := range m.lines[first:max(first, min(maxLines, len(m.lines)))] {
			lines = append(lines, label[ln[0]:ln[1]])
		}
		y += float64(first) * lh
	} else {
		lines = wrapText(p, cs, label, r.W(), maxLines)
	}
	for _, line := range lines {
		if y-f.ascent > r.Max.Y {
			break
		}
		if y+f.descent+lh >= r.Min.Y { // (else scrolled out above)
			draw(line, y)
		}
		y += lh
	}
}

// FieldAlignOffset is the x offset of a form control's text line given
// the free space (negative when the text overflows) and text-align,
// relative to the control's direction.
func FieldAlignOffset(cs *css.ComputedStyle, free float64) float64 {
	rtl := cs.Direction == css.DirectionRtl
	switch cs.TextAlign {
	case css.TextAlignCenter, css.TextAlignWebkitCenter:
		return free / 2
	case css.TextAlignRight, css.TextAlignWebkitRight:
		return free
	case css.TextAlignLeft, css.TextAlignWebkitLeft:
		return 0
	case css.TextAlignEnd:
		if !rtl {
			return free
		}
		return 0
	default: // start, justify
		if rtl {
			return free
		}
		return 0
	}
}

// shapeBidiLine shapes a one-line string with the Unicode bidi algorithm
// in paragraph direction rtl: glyph runs in visual order and their total
// width.
func (l *lctx) shapeBidiLine(cs *css.ComputedStyle, f *fontInfo, s string, rtl bool) ([]text.Glyphs, float64) {
	if s == "" {
		return nil, 0
	}
	if !rtl && !needsBidi(s) {
		g := l.shape(cs, f, s, false, "")
		return []text.Glyphs{g}, g.Width()
	}
	base := text.LTR
	if rtl {
		base = text.RTL
	}
	runs, _ := text.BidiParagraph(s, base)
	if len(runs) > 4096 {
		g := l.shape(cs, f, s, rtl, "")
		return []text.Glyphs{g}, g.Width()
	}
	out := make([]text.Glyphs, 0, len(runs))
	w := 0.0
	for _, k := range text.ReorderRuns(runs) {
		ru := runs[k]
		if ru.Start < 0 || ru.End > len(s) || ru.End <= ru.Start {
			continue
		}
		g := l.shape(cs, f, s[ru.Start:ru.End], ru.Level%2 == 1, "")
		out = append(out, g)
		w += g.Width()
	}
	return out, w
}

// maxWrapLines bounds the lines of a wrapped form control text.
const maxWrapLines = 10001

// wrapText breaks s into the visual lines of a textarea of content width
// w (WrapFieldLines: newlines, UAX #14 opportunities, words broken under
// overflow-wrap: break-word, the textarea default), at most maxLines of
// them.
func wrapText(p *painter, cs *css.ComputedStyle, s string, w float64, maxLines int) []string {
	var shape func(string) text.Glyphs
	if lc := p.t.lc; lc != nil {
		if f := lc.font(cs); f.face != nil {
			shape = func(x string) text.Glyphs { return lc.shape(cs, f, x, false, "") }
		}
	}
	lines := WrapFieldLines(s, w, FieldWrapOf(cs), maxLines, shape)
	out := make([]string, len(lines))
	for i, ln := range lines {
		out[i] = s[ln[0]:ln[1]]
	}
	return out
}

func (p *painter) paintBrokenImage(b *Box, r geom.Rect) {
	rp := b.repl
	cs := b.Style
	if rp.alt == "" || rp.pending {
		return
	}
	if r.W() >= 16 && r.H() >= 16 {
		p.ring(r, gfx.CornerRadii{}, insetRect(r, edges(1)), gfx.CornerRadii{}, solid(ctlGray))
	}
	alt := rp.alt
	if alt == "\x00" {
		alt = ""
	}
	if alt == "" {
		return
	}
	p.c.ClipRect(r)
	if p.t.lc == nil {
		return
	}
	f := p.t.lc.font(cs)
	p.drawLabel(cs, alt, r.Min.X+2, r.Min.Y+2+f.ascent, cs.Color)
}

func (p *painter) checked(b *Box) bool {
	return b.Node != nil && b.Node.Checked()
}

func (p *painter) paintCheckbox(b *Box, r geom.Rect) {
	s := math.Min(r.W(), r.H())
	if s <= 0 {
		return
	}
	box := geom.RectXYWH(r.Min.X+(r.W()-s)/2, r.Min.Y+(r.H()-s)/2, s, s)
	radii := gfx.UniformRadii(math.Min(2, s/4))
	pal := p.t.ctl(b.Style)
	accent := pal.accentOf(b.Style)
	if p.checked(b) {
		p.c.Fill(roundRectPath(box, radii), gfx.NonZero, solid(accent))
		// Chromium's check mark: (0.2, 0.5) → (0.4, 0.7) → (0.8, 0.2),
		// 16% of the size wide
		path := gfx.NewPath()
		path.MoveTo(box.Min.X+s*0.2, box.Min.Y+s*0.5)
		path.LineTo(box.Min.X+s*0.4, box.Min.Y+s*0.7)
		path.LineTo(box.Min.X+s*0.8, box.Min.Y+s*0.2)
		p.c.Stroke(path, gfx.StrokeStyle{Width: math.Max(1.5, s*0.16), Cap: gfx.ButtCap, Join: gfx.MiterJoin, MiterLimit: 4}, solid(pal.mark))
		return
	}
	p.c.Fill(roundRectPath(box, radii), gfx.NonZero, solid(pal.fill))
	p.ring(box, radii, insetRect(box, edges(1)), gfx.UniformRadii(math.Max(0, radii[0].X-1)), solid(pal.border))
}

func (p *painter) paintRadio(b *Box, r geom.Rect) {
	s := math.Min(r.W(), r.H())
	if s <= 0 {
		return
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	pal := p.t.ctl(b.Style)
	accent := pal.accentOf(b.Style)
	circle := func(rad float64) *gfx.Path {
		path := gfx.NewPath()
		path.Circle(cx, cy, rad)
		return path
	}
	if p.checked(b) {
		// Chromium: a 1px accent ring, the gap, a dot of 60% the radius
		p.c.Fill(circle(s/2), gfx.NonZero, solid(accent))
		p.c.Fill(circle(math.Max(0, s/2-1)), gfx.NonZero, solid(pal.mark))
		p.c.Fill(circle(s*0.3), gfx.NonZero, solid(accent))
		return
	}
	p.c.Fill(circle(s/2), gfx.NonZero, solid(pal.border))
	p.c.Fill(circle(s/2-1), gfx.NonZero, solid(pal.fill))
}

func attrFloat(b *Box, name string, def float64) float64 {
	if b.Node == nil {
		return def
	}
	v, ok := b.Node.GetAttribute(name)
	if !ok {
		return def
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || !finite(f) {
		return def
	}
	return f
}

func (p *painter) paintRange(b *Box, r geom.Rect) {
	mn := attrFloat(b, "min", 0)
	mx := attrFloat(b, "max", 100)
	if mx < mn {
		mx = mn
	}
	val := (mn + mx) / 2
	if b.Node != nil {
		if f, err := strconv.ParseFloat(strings.TrimSpace(b.Node.Value()), 64); err == nil && finite(f) {
			val = f
		}
	}
	val = math.Max(mn, math.Min(mx, val))
	t := 0.5
	if mx > mn {
		t = (val - mn) / (mx - mn)
	}
	cy := r.Min.Y + r.H()/2
	pal := p.t.ctl(b.Style)
	accent := pal.accentOf(b.Style)
	tx := r.Min.X + 8 + (r.W()-16)*t
	if b.Style.Appearance == css.AppearanceNone {
		// appearance: none removes the native track (the element's own
		// background shows instead); the thumb keeps its default
		// appearance, as ::-webkit-slider-thumb styles are not supported
		path := gfx.NewPath()
		path.Circle(tx, cy, 8)
		p.c.Fill(path, gfx.NonZero, solid(accent))
		return
	}
	// Chromium: an 8px pill track with a 1px border, whatever the box
	// height; in light mode the value covers the border, in dark mode
	// the border is drawn over it
	th := 8.0
	tr := geom.Rect{Min: geom.Pt(r.Min.X, cy-th/2), Max: geom.Pt(r.Max.X, cy+th/2)}
	rad := gfx.UniformRadii(th / 2)
	ring := func() {
		p.ring(tr, rad, insetRect(tr, edges(1)), gfx.UniformRadii(th/2-1), solid(pal.trackBorder))
	}
	p.c.Fill(roundRectPath(tr, rad), gfx.NonZero, solid(pal.track))
	if pal == &ctlLight {
		ring()
	}
	if filled := (geom.Rect{Min: tr.Min, Max: geom.Pt(tx, tr.Max.Y)}); !filled.Empty() {
		p.c.Save()
		p.c.ClipRect(filled)
		p.c.Fill(roundRectPath(tr, rad), gfx.NonZero, solid(accent))
		p.c.Restore()
	}
	if pal != &ctlLight {
		ring()
	}
	path := gfx.NewPath()
	path.Circle(tx, cy, 8)
	p.c.Fill(path, gfx.NonZero, solid(accent))
}

func (p *painter) paintMeter(b *Box, r geom.Rect) {
	// Chromium: a pill half the box height, centred, with a 1px border
	pal := p.t.ctl(b.Style)
	progress := b.repl.kind == replProgress
	var t float64
	var col, border css.Color
	if progress {
		mx := attrFloat(b, "max", 1)
		if !(mx > 0) {
			mx = 1
		}
		val := attrFloat(b, "value", 0)
		t = math.Max(0, math.Min(1, val/mx))
		col, border = pal.accentOf(b.Style), pal.trackBorder
	} else {
		mn := attrFloat(b, "min", 0)
		mx := attrFloat(b, "max", 1)
		if mx < mn {
			mx = mn
		}
		val := math.Max(mn, math.Min(mx, attrFloat(b, "value", 0)))
		if mx > mn {
			t = (val - mn) / (mx - mn)
		}
		low := math.Max(mn, math.Min(mx, attrFloat(b, "low", mn)))
		high := math.Max(low, math.Min(mx, attrFloat(b, "high", mx)))
		opt := math.Max(mn, math.Min(mx, attrFloat(b, "optimum", (mn+mx)/2)))
		col, border = meterRegionColor(pal, val, low, high, opt), pal.meterBorder
	}
	cy, bh := r.Min.Y+r.H()/2, r.H()/2
	bar := geom.Rect{Min: geom.Pt(r.Min.X, cy-bh/2), Max: geom.Pt(r.Max.X, cy+bh/2)}
	if bar.Empty() {
		return
	}
	radii := gfx.UniformRadii(math.Min(bh, bar.W()) / 2)
	ring := func() {
		p.ring(bar, radii, insetRect(bar, edges(1)), gfx.UniformRadii(math.Max(0, radii[0].X-1)), solid(border))
	}
	p.c.Fill(roundRectPath(bar, radii), gfx.NonZero, solid(pal.track))
	valueOnTop := progress && pal == &ctlLight // light progress value covers its border
	if !valueOnTop {
		defer ring()
	} else {
		ring()
	}
	fr := geom.Rect{Min: bar.Min, Max: geom.Pt(bar.Min.X+bar.W()*t, bar.Max.Y)}
	if !fr.Empty() {
		p.c.Save()
		p.c.ClipRect(fr)
		p.c.Fill(roundRectPath(bar, radii), gfx.NonZero, solid(col))
		p.c.Restore()
	}
}

// meterRegionColor selects the optimum, suboptimal or even-less-good
// bar colour for a <meter> (HTML §4.10.14 / Blink GetGaugeRegion).
func meterRegionColor(pal *ctlColors, val, low, high, opt float64) css.Color {
	if opt < low {
		if val <= low {
			return pal.meterGood
		}
		if val <= high {
			return pal.meterWarn
		}
		return pal.meterBad
	}
	if opt > high {
		if val >= high {
			return pal.meterGood
		}
		if val >= low {
			return pal.meterWarn
		}
		return pal.meterBad
	}
	if val >= low && val <= high {
		return pal.meterGood
	}
	return pal.meterWarn
}

// ---------------------------------------------------------------------------
// scrollbars (overlay style: they do not take layout space)

const scrollbarW = 8.0

func (p *painter) paintScrollbars(b *Box) {
	if b == nil {
		p.paintViewportScrollbars()
		return
	}
	cs := b.Style
	if cs.ScrollbarWidth == css.ScrollbarWidthNone || p.t.vp.OverlayScrollbars {
		return
	}
	pad, _ := paddingBoxClip(b)
	cw, ch := b.clientSize()
	sw, sh := math.Max(b.scrollW(), cw), math.Max(b.scrollH(), ch)
	if sp := b.customSB(); sp != nil {
		p.paintCustomScrollbars(b, sp, pad, cw, ch, sw, sh) // ::-webkit-scrollbar (webkitscrollbar.go)
		return
	}
	pal := p.t.sbPal(cs) // light or dark (colorscheme.go), scrollbar-color
	if b.sbW() > 0 || b.sbH() > 0 {
		p.drawClassicBars(pal, pad, b.sbW(), b.sbH(), cw, ch, sw, sh, b.scrollX(), b.scrollY(), nil)
		return
	}
	showY := cs.OverflowY == css.OverflowScroll || (cs.OverflowY == css.OverflowAuto && sh > ch+0.5)
	showX := cs.OverflowX == css.OverflowScroll || (cs.OverflowX == css.OverflowAuto && sw > cw+0.5)
	p.drawBars(pal, pad, sw, sh, b.scrollX(), b.scrollY(), showX, showY, nil)
}

// drawClassicBars paints space-reserving scrollbars in the gutters of the
// padding box pad: a vertical bar of width vw at the right and a
// horizontal bar of height hh at the bottom, with arrow buttons; ticks
// mark find-in-page matches on the vertical one.
func (p *painter) drawClassicBars(pal *sbColors, pad geom.Rect, vw, hh, cw, ch, sw, sh, sx, sy float64, ticks []ScrollTick) {
	if vw > 0 {
		track := geom.Rect{Min: geom.Pt(pad.Max.X-vw, pad.Min.Y), Max: geom.Pt(pad.Max.X, pad.Max.Y-hh)}
		paintClassicBar(p.c, pal, track, true, ch, sh, sy, ticks)
	}
	if hh > 0 {
		track := geom.Rect{Min: geom.Pt(pad.Min.X, pad.Max.Y-hh), Max: geom.Pt(pad.Max.X-vw, pad.Max.Y)}
		p.classicBar(pal, track, false, cw, sw, sx)
	}
	if vw > 0 && hh > 0 {
		p.c.FillRect(geom.Rect{Min: geom.Pt(pad.Max.X-vw, pad.Max.Y-hh), Max: pad.Max}, solid(pal.corner))
	}
}

// classicBar paints one space-reserving scrollbar the way Chromium's
// Fluent scrollbars look: arrow buttons with small triangles, a rounded
// thumb inset by a fifth of the thickness.
func (p *painter) classicBar(pal *sbColors, track geom.Rect, vertical bool, client, total, pos float64) {
	paintClassicBar(p.c, pal, track, vertical, client, total, pos, nil)
}

// PaintClassicScrollbar paints a space-reserving scrollbar in track
// exactly as layout paints the viewport's (the engine's compositor
// repaints the viewport bar off the event loop with it); dark selects
// the dark palette (Tree.ViewportScrollbarDark); ticks are the find
// match marks (Tree.ViewportTicks).
func PaintClassicScrollbar(c *gfx.Canvas, track geom.Rect, vertical bool, client, total, pos float64, dark bool, ticks []ScrollTick) {
	pal := &sbLight
	if dark {
		pal = &sbDark
	}
	paintClassicBar(c, pal, track, vertical, client, total, pos, ticks)
}

// PaintOverlayScrollbar paints an overlay (no space reserved) vertical
// scrollbar of width w at the right of pad as layout does.
func PaintOverlayScrollbar(c *gfx.Canvas, pad geom.Rect, sh, sy float64, dark bool, ticks []ScrollTick) {
	pal := &sbLight
	if dark {
		pal = &sbDark
	}
	(&painter{c: c}).drawBars(pal, pad, pad.W(), sh, 0, sy, false, true, ticks)
}

// ViewportScrollbarDark reports whether the viewport scrollbars use the
// dark palette (the root's used color-scheme is dark).
func (t *Tree) ViewportScrollbarDark() bool { return t.Root != nil && t.usedDark(t.Root.Style) }

func paintClassicBar(c *gfx.Canvas, pal *sbColors, track geom.Rect, vertical bool, client, total, pos float64, ticks []ScrollTick) {
	if track.Empty() {
		return
	}
	c.FillRect(track, solid(pal.track))
	thick := track.W()
	length := track.H()
	if !vertical {
		thick, length = track.H(), track.W()
	}
	btn := math.Min(thick, length/2)
	// arrow buttons
	arrow := func(cx, cy float64, dir int) {
		// a 15px button has a triangle 10px wide and 5px tall
		s := thick / 3
		h := thick / 6
		path := gfx.NewPath()
		switch dir {
		case 0: // up
			path.MoveTo(cx-s, cy+h)
			path.LineTo(cx+s, cy+h)
			path.LineTo(cx, cy-h)
		case 1: // down
			path.MoveTo(cx-s, cy-h)
			path.LineTo(cx+s, cy-h)
			path.LineTo(cx, cy+h)
		case 2: // left
			path.MoveTo(cx+h, cy-s)
			path.LineTo(cx+h, cy+s)
			path.LineTo(cx-h, cy)
		case 3: // right
			path.MoveTo(cx-h, cy-s)
			path.LineTo(cx-h, cy+s)
			path.LineTo(cx+h, cy)
		}
		path.Close()
		c.Fill(path, gfx.NonZero, solid(pal.arrow))
	}
	if btn >= 6 {
		if vertical {
			arrow(track.Min.X+thick/2, track.Min.Y+btn/2, 0)
			arrow(track.Min.X+thick/2, track.Max.Y-btn/2, 1)
		} else {
			arrow(track.Min.X+btn/2, track.Min.Y+thick/2, 2)
			arrow(track.Max.X-btn/2, track.Min.Y+thick/2, 3)
		}
	}
	if vertical && len(ticks) > 0 {
		paintTicks(c, geom.Rect{Min: geom.Pt(track.Min.X, track.Min.Y+btn), Max: geom.Pt(track.Max.X, track.Max.Y-btn)}, ticks, total)
	}
	inset := math.Round(thick / 5) // 3px in a 15px bar
	avail := length - 2*btn - 2*inset
	if total <= client+0.5 || avail < 10 {
		return // nothing to scroll: no thumb
	}
	tl := math.Max(math.Min(avail, 17), avail*client/total)
	off := 0.0
	if total > client {
		off = (avail - tl) * pos / (total - client)
	}
	var thumb geom.Rect
	if vertical {
		thumb = geom.RectXYWH(track.Min.X+inset, track.Min.Y+btn+inset+off, thick-2*inset, tl)
	} else {
		thumb = geom.RectXYWH(track.Min.X+btn+inset+off, track.Min.Y+inset, tl, thick-2*inset)
	}
	if thumb.Empty() {
		return
	}
	rad := math.Min(thumb.W(), thumb.H()) / 2
	c.Fill(roundRectPath(thumb, gfx.UniformRadii(rad)), gfx.NonZero, solid(pal.thumb))
}

func (p *painter) drawBars(pal *sbColors, pad geom.Rect, sw, sh, sx, sy float64, showX, showY bool, ticks []ScrollTick) {
	cw, ch := pad.W(), pad.H()
	thumbCol, trackCol := pal.overlayThumb, pal.overlayTrack
	if showY && ch > 2*scrollbarW {
		track := geom.Rect{Min: geom.Pt(pad.Max.X-scrollbarW, pad.Min.Y), Max: geom.Pt(pad.Max.X, pad.Max.Y)}
		p.c.FillRect(track, solid(trackCol))
		if len(ticks) > 0 {
			paintTicks(p.c, track, ticks, sh)
		}
		th := math.Max(20, ch*ch/sh)
		ty := 0.0
		if sh > ch {
			ty = (ch - th) * sy / (sh - ch)
		}
		thumb := geom.RectXYWH(track.Min.X+1.5, pad.Min.Y+ty+1.5, scrollbarW-3, th-3)
		p.c.Fill(roundRectPath(thumb, gfx.UniformRadii((scrollbarW-3)/2)), gfx.NonZero, solid(thumbCol))
	}
	if showX && cw > 2*scrollbarW {
		track := geom.Rect{Min: geom.Pt(pad.Min.X, pad.Max.Y-scrollbarW), Max: geom.Pt(pad.Max.X, pad.Max.Y)}
		p.c.FillRect(track, solid(trackCol))
		tw := math.Max(20, cw*cw/sw)
		tx := 0.0
		if sw > cw {
			tx = (cw - tw) * sx / (sw - cw)
		}
		thumb := geom.RectXYWH(pad.Min.X+tx+1.5, track.Min.Y+1.5, tw-3, scrollbarW-3)
		p.c.Fill(roundRectPath(thumb, gfx.UniformRadii((scrollbarW-3)/2)), gfx.NonZero, solid(thumbCol))
	}
}

// paintViewportScrollbars paints the root scroller's scrollbars (in the
// fixed spatial node, i.e. viewport coordinates offset by the scroll).
func (p *painter) paintViewportScrollbars() {
	t := p.t
	if t.Root == nil {
		return
	}
	cs := t.Root.Style
	if cs.ScrollbarWidth == css.ScrollbarWidthNone || t.vp.NoScrollbars {
		return
	}
	cvw, cvh := t.clientVP()
	showY := t.docH > cvh+0.5 && cs.OverflowY != css.OverflowHidden && cs.OverflowY != css.OverflowClip
	showX := t.docW > cvw+0.5 && cs.OverflowX != css.OverflowHidden && cs.OverflowX != css.OverflowClip
	if cs.OverflowY == css.OverflowScroll {
		showY = true
	}
	pad := geom.RectXYWH(0, 0, t.vp.W, t.vp.H)
	if sp := t.vsbp; sp != nil {
		// custom scrollbars (webkitscrollbar.go): the vertical one in its
		// gutter, the horizontal one as an overlay bar unless hidden
		if t.vsb > 0 {
			bar := geom.Rect{Min: geom.Pt(t.vp.W-t.vsb, 0), Max: geom.Pt(t.vp.W, t.vp.H)}
			p.customBar(t.Root, sp, bar, true, cvh, t.docH, t.scrollY)
		}
		showY = showY && t.vsb == 0 && sp.v > 0
		showX = showX && sp.h > 0
		if showX || showY {
			p.drawBars(t.sb(cs), geom.RectXYWH(0, 0, cvw, cvh), t.docW, t.docH, t.scrollX, t.scrollY, showX, showY, nil)
		}
		return
	}
	pal := t.sbPal(cs)         // the root's color-scheme (colorscheme.go), scrollbar-color
	ticks := t.ViewportTicks() // find in page (find.go)
	if t.vsb > 0 {
		p.drawClassicBars(pal, pad, t.vsb, 0, cvw, cvh, t.docW, t.docH, t.scrollX, t.scrollY, ticks)
		if showX {
			p.drawBars(pal, geom.RectXYWH(0, 0, cvw, cvh), t.docW, t.docH, t.scrollX, t.scrollY, true, false, nil)
		}
		return
	}
	if !showX && !showY {
		return
	}
	p.drawBars(pal, pad, t.docW, t.docH, t.scrollX, t.scrollY, showX, showY, ticks)
}
