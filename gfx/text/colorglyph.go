package text

import (
	"container/list"
	"image"
	"image/color"
	"math"
	"sort"
	"sync"

	"browser/gfx"
	"browser/gfx/text/otcolor"
	"browser/internal/geom"
)

// Color glyphs: COLR v0/v1 (vector layers and paint graphs with CPAL
// palettes), CBDT/CBLC and sbix (embedded PNG bitmaps). DrawText routes
// color glyphs here; all other glyphs keep the coverage-mask path.

// ColorGlyphFace is implemented by faces that can tell whether a glyph is
// drawn in color (COLR, CBDT or sbix).
type ColorGlyphFace interface {
	HasColorGlyph(g GlyphID) bool
}

// IsColorGlyph reports whether glyph g of f is a color glyph.
func IsColorGlyph(f Face, g GlyphID) bool {
	if cf, ok := f.(ColorGlyphFace); ok {
		return cf.HasColorGlyph(g)
	}
	if sf, ok := baseFace(f).(*sfntFace); ok {
		return sf.HasColorGlyph(g)
	}
	return false
}

// HasColorGlyph implements ColorGlyphFace.
func (f *sfntFace) HasColorGlyph(g GlyphID) bool {
	ct := f.colorTables()
	return ct != nil && ct.has(g)
}

// HasColorGlyph forwards to the wrapped face.
func (s *synthFace) HasColorGlyph(g GlyphID) bool { return IsColorGlyph(s.Face, g) }

// HasColorGlyph forwards to the primary face.
func (m *MatchedFace) HasColorGlyph(g GlyphID) bool { return IsColorGlyph(m.primary, g) }

// Table size caps for color tables.
const (
	maxCOLRBytes = 16 << 20
	maxCPALBytes = 1 << 20
	maxCBLCBytes = 8 << 20
	maxPaintMemo = 2048
)

// colorTables holds the parsed color tables of one sfntFace.
type colorTables struct {
	colr *otcolor.COLR
	cpal *otcolor.CPAL
	cbdt *otcolor.CBDT
	sbix *otcolor.Sbix

	// lazy: the bitmap records are read from the font file per lookup
	// (lazyfont.go), so resolved bitmap metrics are memoized in bmMeta
	// to find decoded glyphs in the cache without reading the file.
	lazy bool

	// sbixShift moves sbix bitmaps down (em): appleEmojiShift for Apple
	// Color Emoji, else 0.
	sbixShift float64

	mu     sync.Mutex
	paints map[GlyphID]paintMemo
	hasMap map[GlyphID]bool
	bmMeta map[bmMetaKey]otcolor.Bitmap // lazy only; PNG is nil
}

type bmMetaKey struct {
	gid  GlyphID
	ppem int // ceil of the device ppem: strike choice only compares integer strike sizes
}

type paintMemo struct {
	p   otcolor.Paint
	err error
}

// colorTables parses the face's color tables once; nil if it has none.
func (f *sfntFace) colorTables() *colorTables {
	if f == nil {
		return nil
	}
	f.colorOnce.Do(func() {
		defer func() { recover() }()
		ct := &colorTables{}
		if b := f.rawTable("COLR", maxCOLRBytes); b != nil {
			ct.colr, _ = otcolor.ParseCOLR(b)
			if b := f.rawTable("CPAL", maxCPALBytes); b != nil {
				ct.cpal, _ = otcolor.ParseCPAL(b)
			}
		}
		if lc, dt := f.rawTable("CBLC", maxCBLCBytes), f.rawTable("CBDT", maxFontBytes); lc != nil && dt != nil {
			ct.cbdt, _ = otcolor.ParseCBDT(lc, dt)
		} else if r, n, ok := f.lazy.section("CBDT"); ok && lc != nil {
			ct.cbdt, _ = otcolor.ParseCBDTAt(lc, r, n)
			ct.lazy = ct.cbdt != nil
		}
		if b := f.rawTable("sbix", maxFontBytes); b != nil {
			if n := f.numGlyphs(); n > 0 {
				ct.sbix, _ = otcolor.ParseSbix(b, n)
			}
		} else if r, size, ok := f.lazy.section("sbix"); ok {
			if n := f.numGlyphs(); n > 0 {
				ct.sbix, _ = otcolor.ParseSbixAt(r, size, n)
				ct.lazy = ct.lazy || ct.sbix != nil
			}
		}
		if ct.sbix != nil && f.Family() == "Apple Color Emoji" {
			ct.sbixShift = appleEmojiShift
		}
		if ct.colr != nil || ct.cbdt != nil || ct.sbix != nil {
			ct.paints = map[GlyphID]paintMemo{}
			ct.hasMap = map[GlyphID]bool{}
			f.color = ct
		}
	})
	return f.color
}

// appleEmojiShift is how much lower than its sbix data says CoreText
// draws Apple Color Emoji (em). The font's origin offsets and glyf boxes
// put each 1 em bitmap on the baseline; Safari and every CoreText app
// draw it 0.125 em lower (20 px at 160 px, single emoji and flags alike,
// measured on macOS 26), so emoji line up with text as elsewhere on the
// system. Advances need no change (1 em, as in Safari).
const appleEmojiShift = 0.125

func (f *sfntFace) numGlyphs() (n int) {
	defer func() {
		if recover() != nil {
			n = 0
		}
	}()
	return f.f.NumGlyphs()
}

func (ct *colorTables) has(g GlyphID) bool {
	ct.mu.Lock()
	v, ok := ct.hasMap[g]
	ct.mu.Unlock()
	if ok {
		return v
	}
	id := uint16(g)
	v = ct.colr.Has(id) || ct.cbdt.Has(id) || ct.sbix.Has(id)
	ct.mu.Lock()
	if len(ct.hasMap) >= maxRuneCache {
		clear(ct.hasMap)
	}
	ct.hasMap[g] = v
	ct.mu.Unlock()
	return v
}

// paint returns the (memoized) COLR v1 paint graph of g.
func (ct *colorTables) paint(g GlyphID) (otcolor.Paint, error) {
	ct.mu.Lock()
	m, ok := ct.paints[g]
	ct.mu.Unlock()
	if ok {
		return m.p, m.err
	}
	p, err := ct.colr.Paint(uint16(g))
	ct.mu.Lock()
	if len(ct.paints) >= maxPaintMemo {
		clear(ct.paints)
	}
	ct.paints[g] = paintMemo{p, err}
	ct.mu.Unlock()
	return p, err
}

// bitmap returns the PNG bitmap of g for a device ppem.
func (ct *colorTables) bitmap(g GlyphID, ppem float64) (otcolor.Bitmap, bool) {
	if bm, ok := ct.cbdt.Glyph(uint16(g), ppem); ok {
		return bm, true
	}
	return ct.sbix.Glyph(uint16(g), ppem)
}

// bitmapImage returns the bitmap glyph of g for a device ppem and its
// decoded image (nil if it does not decode). For lazy tables a memo of
// the resolved metrics lets cached images be found without file reads.
func (ct *colorTables) bitmapImage(face uint64, g GlyphID, ppem float64) (otcolor.Bitmap, *image.RGBA, bool) {
	var mk bmMetaKey
	if ct.lazy {
		mk = bmMetaKey{g, int(math.Ceil(math.Min(math.Max(ppem, 0), 1<<16)))}
		ct.mu.Lock()
		bm, ok := ct.bmMeta[mk]
		ct.mu.Unlock()
		if ok {
			if img, hit := cachedBitmap(face, g, bm.PPEM); hit {
				return bm, img, bm.PPEM > 0
			}
		}
	}
	bm, ok := ct.bitmap(g, ppem)
	if !ok || bm.PPEM <= 0 {
		if ct.lazy {
			ct.memoMeta(mk, otcolor.Bitmap{})
		}
		return otcolor.Bitmap{}, nil, false
	}
	img := decodedBitmap(face, g, bm)
	if ct.lazy {
		meta := bm
		meta.PNG = nil
		ct.memoMeta(mk, meta)
	}
	return bm, img, true
}

func (ct *colorTables) memoMeta(k bmMetaKey, bm otcolor.Bitmap) {
	ct.mu.Lock()
	if ct.bmMeta == nil || len(ct.bmMeta) >= maxBitmapCacheEntries {
		ct.bmMeta = map[bmMetaKey]otcolor.Bitmap{}
	}
	ct.bmMeta[k] = bm
	ct.mu.Unlock()
}

// colorFace returns the sfntFace and color tables behind f, if any.
func colorFace(f Face) (*sfntFace, *colorTables) {
	if f == nil || isInvisible(f) {
		return nil, nil
	}
	sf, ok := baseFace(f).(*sfntFace)
	if !ok {
		return nil, nil
	}
	ct := sf.colorTables()
	if ct == nil {
		return nil, nil
	}
	return sf, ct
}

func isColorGlyph(g Glyph) bool {
	_, ct := colorFace(g.Face)
	return ct != nil && ct.has(g.ID)
}

// drawColorRun is DrawText's hook: when run contains color glyphs it draws
// the run in order (plain stretches through DrawText, color glyphs here)
// and returns true; otherwise it returns false and draws nothing.
func drawColorRun(c *gfx.Canvas, run ShapedRun, origin geom.Point, paint gfx.Paint) bool {
	first := -1
	for i, g := range run {
		if isColorGlyph(g) {
			first = i
			break
		}
	}
	if first < 0 {
		return false
	}
	start := 0
	for i := first; i < len(run); i++ {
		if !isColorGlyph(run[i]) {
			continue
		}
		if i > start {
			DrawText(c, run[start:i], origin, paint)
		}
		drawColorGlyph(c, run[i], origin, paint)
		start = i + 1
	}
	if start < len(run) {
		DrawText(c, run[start:], origin, paint)
	}
	return true
}

// drawColorGlyph draws one color glyph with its pen at origin+(g.X, g.Y).
func drawColorGlyph(c *gfx.Canvas, g Glyph, origin geom.Point, paint gfx.Paint) {
	sf, ct := colorFace(g.Face)
	if ct == nil || !(g.Size > 0) || !finite(g.Size) {
		return
	}
	x, y := origin.X+g.X+g.XOffset, origin.Y+g.Y+g.YOffset
	if !finite(x) || !finite(y) {
		return
	}
	gm := glyphTransform(g.Face, g.Size, x, y)
	id := uint16(g.ID)
	if ct.colr.HasV1(id) {
		if p, err := ct.paint(g.ID); err == nil {
			if p != nil {
				drawCOLRv1(c, g, sf, ct, p, gm, paint)
			}
			return
		}
		// Broken graphs fall back to the outline below.
	} else if layers := ct.colr.Layers(id); layers != nil {
		drawCOLRv0(c, g, ct, layers, gm, paint)
		return
	} else if drawBitmapGlyph(c, g, sf, ct, gm) {
		return
	}
	if p := layerPath(g, g.ID, gm); p != nil {
		c.Fill(p, gfx.NonZero, paint)
	}
}

// foreground returns the text color used for palette index 0xFFFF.
func foreground(p gfx.Paint) color.NRGBA {
	switch v := p.(type) {
	case nil:
		return color.NRGBA{A: 255}
	case gfx.Solid:
		return color.NRGBA(v)
	case color.NRGBA:
		return v
	case color.Color:
		return color.NRGBAModel.Convert(v).(color.NRGBA)
	}
	return color.NRGBA{A: 255}
}

func (ct *colorTables) color(idx uint16, alpha float64, fg color.NRGBA) color.NRGBA {
	var c color.NRGBA
	if idx == otcolor.ForegroundIndex {
		c = fg
	} else if v, ok := ct.cpal.Color(0, int(idx)); ok {
		c = v
	} else {
		return color.NRGBA{}
	}
	if alpha < 1 {
		c.A = uint8(math.Round(float64(c.A) * math.Max(0, alpha)))
	}
	return c
}

// isolate reports whether a multi-layer color glyph must be drawn into an
// offscreen group so that global alpha and the operator apply to the
// glyph as a whole.
func isolate(c *gfx.Canvas) bool {
	return c.GlobalAlpha() < 1 || c.CompositeOp() != gfx.SourceOver
}

// beginGlyph prepares the canvas for drawing a multi-part color glyph:
// shadows are disabled (they would be drawn per layer), and with global
// alpha or a non-default operator the glyph is drawn into a group clipped
// to bounds (user space).
func beginGlyph(c *gfx.Canvas, bounds geom.Rect) (layered bool) {
	c.Save()
	sh := c.Shadow()
	sh.Color = nil
	c.SetShadow(sh)
	if isolate(c) {
		c.ClipRect(bounds)
		c.PushLayerWith(gfx.LayerOptions{Opacity: c.GlobalAlpha(), Op: c.CompositeOp()})
		return true
	}
	return false
}

func endGlyph(c *gfx.Canvas, layered bool) {
	if layered {
		c.PopLayer()
	}
	c.Restore()
}

// layerPath returns the outline of glyph id of g.Face placed by gm, with
// synthetic bold applied.
func layerPath(g Glyph, id GlyphID, m geom.Matrix) *gfx.Path {
	p := g.Face.GlyphPath(id)
	if p.Empty() {
		return nil
	}
	tp := p.Transformed(m)
	if bold, _ := syntheticFlags(g.Face); bold {
		tp = embolden(tp, emboldenWidth(g.Size), gfx.DefaultTolerance)
	}
	return tp
}

func drawCOLRv0(c *gfx.Canvas, g Glyph, ct *colorTables, layers []otcolor.Layer, gm geom.Matrix, paint gfx.Paint) {
	fg := foreground(paint)
	paths := make([]*gfx.Path, len(layers))
	var bounds geom.Rect
	for i, l := range layers {
		paths[i] = layerPath(g, GlyphID(l.Glyph), gm)
		if paths[i] != nil {
			bounds = unionRect(bounds, paths[i].ControlBounds())
		}
	}
	layered := beginGlyph(c, padRect(bounds, 1))
	defer endGlyph(c, layered)
	for i, l := range layers {
		if paths[i] == nil {
			continue
		}
		var pt gfx.Paint
		if l.PaletteIndex == otcolor.ForegroundIndex {
			pt = paint
		} else {
			pt = gfx.Solid(ct.color(l.PaletteIndex, 1, fg))
		}
		c.Fill(paths[i], gfx.NonZero, pt)
	}
}

func unionRect(a, b geom.Rect) geom.Rect {
	if a.Empty() {
		return b
	}
	if b.Empty() {
		return a
	}
	return a.Union(b)
}

func padRect(r geom.Rect, d float64) geom.Rect {
	return geom.Rect{Min: geom.Point{X: r.Min.X - d, Y: r.Min.Y - d}, Max: geom.Point{X: r.Max.X + d, Y: r.Max.Y + d}}
}

// ---- COLR v1 ----

// maxCompositeLayers bounds offscreen groups per glyph.
const maxCompositeLayers = 64

type colrRenderer struct {
	c          *gfx.Canvas
	g          Glyph
	ct         *colorTables
	paint      gfx.Paint // the text paint
	fg         color.NRGBA
	emFromFont geom.Matrix // font units (y up) → em units (y down)
	bounds     geom.Rect   // user-space area unbounded paints fill
	composites int
}

func drawCOLRv1(c *gfx.Canvas, g Glyph, sf *sfntFace, ct *colorTables, p otcolor.Paint, gm geom.Matrix, paint gfx.Paint) {
	upem := sf.upem
	r := &colrRenderer{c: c, g: g, ct: ct, paint: paint, fg: foreground(paint),
		emFromFont: geom.Matrix{A: 1 / upem, D: -1 / upem}}
	m := gm.Mul(r.emFromFont) // font units → user space
	clip, hasClip := ct.colr.ClipBox(uint16(g.ID))
	if hasClip {
		r.bounds = m.TransformRect(boxRect(clip))
	} else {
		r.bounds = r.paintBounds(p, m, 0)
		if r.bounds.Empty() {
			// em box around the pen
			r.bounds = gm.TransformRect(geom.Rect{Min: geom.Point{X: -0.5, Y: -1.5}, Max: geom.Point{X: 2, Y: 1}})
		}
	}
	layered := beginGlyph(c, padRect(r.bounds, 1))
	defer endGlyph(c, layered)
	if hasClip {
		c.ClipPath(boxPath(clip, m), gfx.NonZero)
	}
	r.draw(p, m, nil, 0)
}

func boxRect(b otcolor.Box) geom.Rect {
	return geom.Rect{Min: geom.Point{X: b.XMin, Y: b.YMin}, Max: geom.Point{X: b.XMax, Y: b.YMax}}
}

func boxPath(b otcolor.Box, m geom.Matrix) *gfx.Path {
	p := &gfx.Path{}
	p.Rect(b.XMin, b.YMin, b.XMax-b.XMin, b.YMax-b.YMin)
	return p.Transformed(m)
}

func affine(a otcolor.Affine) geom.Matrix {
	return geom.Matrix{A: a.XX, B: a.YX, C: a.XY, D: a.YY, E: a.DX, F: a.DY}
}

// glyphPath returns the outline of glyph id in user space for the
// font→user transform m.
func (r *colrRenderer) glyphPath(id uint16, m geom.Matrix) *gfx.Path {
	return layerPath(r.g, GlyphID(id), m.Mul(geom.Matrix{A: 1 / r.emFromFont.A, D: 1 / r.emFromFont.D}))
}

// paintBounds returns the user-space bounds of the glyph outlines in p.
func (r *colrRenderer) paintBounds(p otcolor.Paint, m geom.Matrix, depth int) geom.Rect {
	if depth > otcolor.MaxPaintDepth+2 {
		return geom.Rect{}
	}
	switch v := p.(type) {
	case *otcolor.PaintLayers:
		var b geom.Rect
		for _, l := range v.Layers {
			b = unionRect(b, r.paintBounds(l, m, depth+1))
		}
		return b
	case *otcolor.PaintGlyph:
		if gp := r.glyphPath(v.Glyph, m); gp != nil {
			return gp.ControlBounds()
		}
	case *otcolor.PaintColrGlyph:
		if v.Clip != nil {
			return m.TransformRect(boxRect(*v.Clip))
		}
		return r.paintBounds(v.Paint, m, depth+1)
	case *otcolor.PaintTransform:
		return r.paintBounds(v.Paint, m.Mul(affine(v.M)), depth+1)
	case *otcolor.PaintComposite:
		return unionRect(r.paintBounds(v.Source, m, depth+1), r.paintBounds(v.Backdrop, m, depth+1))
	}
	return geom.Rect{}
}

// draw renders p with font→user transform m, clipped to the intersection
// of clips (user-space paths).
func (r *colrRenderer) draw(p otcolor.Paint, m geom.Matrix, clips []*gfx.Path, depth int) {
	if p == nil || depth > otcolor.MaxPaintDepth+2 {
		return
	}
	switch v := p.(type) {
	case *otcolor.PaintLayers:
		for _, l := range v.Layers {
			r.draw(l, m, clips, depth+1)
		}
	case *otcolor.PaintGlyph:
		gp := r.glyphPath(v.Glyph, m)
		if gp == nil {
			return
		}
		r.draw(v.Paint, m, append(clips[:len(clips):len(clips)], gp), depth+1)
	case *otcolor.PaintColrGlyph:
		if v.Clip != nil {
			clips = append(clips[:len(clips):len(clips)], boxPath(*v.Clip, m))
		}
		r.draw(v.Paint, m, clips, depth+1)
	case *otcolor.PaintTransform:
		r.draw(v.Paint, m.Mul(affine(v.M)), clips, depth+1)
	case *otcolor.PaintComposite:
		r.composite(v, m, clips, depth)
	case *otcolor.PaintSolid:
		if v.Color.PaletteIndex == otcolor.ForegroundIndex && v.Color.Alpha >= 1 {
			if _, isColor := r.paint.(color.Color); !isColor && r.paint != nil {
				r.fill(clips, r.paint) // gradient/pattern text paint
				return
			}
		}
		r.fill(clips, gfx.Solid(r.ct.color(v.Color.PaletteIndex, v.Color.Alpha, r.fg)))
	case *otcolor.PaintLinear:
		if gp := r.linear(v, m); gp != nil {
			r.fill(clips, gp)
		}
	case *otcolor.PaintRadial:
		if gp := r.radial(v, m); gp != nil {
			r.fill(clips, gp)
		}
	case *otcolor.PaintSweep:
		if gp := r.sweep(v, m); gp != nil {
			r.fill(clips, gp)
		}
	}
}

// fill paints the intersection of clips (or the glyph bounds) with pt.
func (r *colrRenderer) fill(clips []*gfx.Path, pt gfx.Paint) {
	c := r.c
	switch len(clips) {
	case 0:
		c.FillRect(r.bounds, pt)
	case 1:
		c.Fill(clips[0], gfx.NonZero, pt)
	default:
		c.Save()
		for _, cp := range clips[:len(clips)-1] {
			c.ClipPath(cp, gfx.NonZero)
		}
		c.Fill(clips[len(clips)-1], gfx.NonZero, pt)
		c.Restore()
	}
}

var compositeOps = [...]gfx.CompositeOp{
	otcolor.CompositeClear:      gfx.Clear,
	otcolor.CompositeSrc:        gfx.Copy,
	otcolor.CompositeDest:       gfx.SourceOver, // handled specially
	otcolor.CompositeSrcOver:    gfx.SourceOver,
	otcolor.CompositeDestOver:   gfx.DestinationOver,
	otcolor.CompositeSrcIn:      gfx.SourceIn,
	otcolor.CompositeDestIn:     gfx.DestinationIn,
	otcolor.CompositeSrcOut:     gfx.SourceOut,
	otcolor.CompositeDestOut:    gfx.DestinationOut,
	otcolor.CompositeSrcAtop:    gfx.SourceAtop,
	otcolor.CompositeDestAtop:   gfx.DestinationAtop,
	otcolor.CompositeXor:        gfx.Xor,
	otcolor.CompositePlus:       gfx.Lighter,
	otcolor.CompositeScreen:     gfx.Screen,
	otcolor.CompositeOverlay:    gfx.Overlay,
	otcolor.CompositeDarken:     gfx.Darken,
	otcolor.CompositeLighten:    gfx.Lighten,
	otcolor.CompositeColorDodge: gfx.ColorDodge,
	otcolor.CompositeColorBurn:  gfx.ColorBurn,
	otcolor.CompositeHardLight:  gfx.HardLight,
	otcolor.CompositeSoftLight:  gfx.SoftLight,
	otcolor.CompositeDifference: gfx.Difference,
	otcolor.CompositeExclusion:  gfx.Exclusion,
	otcolor.CompositeMultiply:   gfx.Multiply,
	otcolor.CompositeHue:        gfx.Hue,
	otcolor.CompositeSaturation: gfx.Saturation,
	otcolor.CompositeColor:      gfx.Color,
	otcolor.CompositeLuminosity: gfx.Luminosity,
}

// composite draws the backdrop into a group, then the source into a
// nested group composited onto it with the mode.
func (r *colrRenderer) composite(v *otcolor.PaintComposite, m geom.Matrix, clips []*gfx.Path, depth int) {
	switch v.Mode {
	case otcolor.CompositeDest:
		r.draw(v.Backdrop, m, clips, depth+1)
		return
	case otcolor.CompositeSrcOver:
		r.draw(v.Backdrop, m, clips, depth+1)
		r.draw(v.Source, m, clips, depth+1)
		return
	}
	r.composites++
	if r.composites > maxCompositeLayers || int(v.Mode) >= len(compositeOps) {
		r.draw(v.Backdrop, m, clips, depth+1)
		r.draw(v.Source, m, clips, depth+1)
		return
	}
	c := r.c
	c.Save()
	// Restrict the groups to the glyph area (and the current clips).
	c.ClipRect(padRect(r.bounds, 1))
	for _, cp := range clips {
		c.ClipPath(cp, gfx.NonZero)
	}
	c.PushLayer(1)
	r.draw(v.Backdrop, m, nil, depth+1)
	c.PushLayerWith(gfx.LayerOptions{Opacity: 1, Op: compositeOps[v.Mode]})
	r.draw(v.Source, m, nil, depth+1)
	c.PopLayer()
	c.PopLayer()
	c.Restore()
}

// stopColor is a color-line stop resolved to a straight-alpha color.
type stopColor struct {
	off float64
	c   color.NRGBA
}

func (r *colrRenderer) resolveStops(cl otcolor.ColorLine) []stopColor {
	out := make([]stopColor, 0, len(cl.Stops))
	for _, s := range cl.Stops {
		if !finite(s.Offset) {
			continue
		}
		out = append(out, stopColor{s.Offset, r.ct.color(s.Color.PaletteIndex, s.Color.Alpha, r.fg)})
	}
	return out
}

// lerpColor interpolates premultiplied and returns straight alpha.
func lerpColor(a, b color.NRGBA, t float64) color.NRGBA {
	pa := [4]float64{float64(a.R) * float64(a.A), float64(a.G) * float64(a.A), float64(a.B) * float64(a.A), float64(a.A)}
	pb := [4]float64{float64(b.R) * float64(b.A), float64(b.G) * float64(b.A), float64(b.B) * float64(b.A), float64(b.A)}
	var p [4]float64
	for i := range p {
		p[i] = pa[i] + (pb[i]-pa[i])*t
	}
	if p[3] <= 0 {
		return color.NRGBA{}
	}
	cl := func(v float64) uint8 { return uint8(math.Max(0, math.Min(255, math.Round(v)))) }
	return color.NRGBA{cl(p[0] / p[3]), cl(p[1] / p[3]), cl(p[2] / p[3]), cl(p[3])}
}

// colorAt evaluates sorted stops at t (clamped to the stop range).
func colorAt(st []stopColor, t float64) color.NRGBA {
	if t <= st[0].off {
		return st[0].c
	}
	for i := 1; i < len(st); i++ {
		if t < st[i].off {
			a, b := st[i-1], st[i]
			if b.off-a.off <= 0 {
				return b.c
			}
			return lerpColor(a.c, b.c, (t-a.off)/(b.off-a.off))
		}
	}
	return st[len(st)-1].c
}

// rebase maps the stop range [a, b] onto [0, 1]: stops outside are
// dropped and boundary stops are interpolated.
func rebase(st []stopColor, a, b float64) []gfx.GradientStop {
	out := make([]gfx.GradientStop, 0, len(st)+2)
	d := b - a
	out = append(out, gfx.GradientStop{Offset: 0, Color: colorAt(st, a)})
	for _, s := range st {
		if s.off > a && s.off < b {
			out = append(out, gfx.GradientStop{Offset: (s.off - a) / d, Color: s.c})
		} else if s.off == a && len(out) == 1 {
			out[0].Color = s.c
		} else if s.off == b {
			out = append(out, gfx.GradientStop{Offset: 1, Color: s.c})
		}
	}
	if out[len(out)-1].Offset < 1 {
		out = append(out, gfx.GradientStop{Offset: 1, Color: colorAt(st, b)})
	}
	return out
}

func spreadOf(e otcolor.Extend) gfx.Spread {
	switch e {
	case otcolor.ExtendRepeat:
		return gfx.SpreadRepeat
	case otcolor.ExtendReflect:
		return gfx.SpreadReflect
	}
	return gfx.SpreadPad
}

// minStopRange is the smallest color-line extent treated as a gradient;
// narrower lines paint the last stop's color.
const minStopRange = 1e-5

func (r *colrRenderer) linear(v *otcolor.PaintLinear, m geom.Matrix) gfx.Paint {
	st := r.resolveStops(v.Line)
	if len(st) == 0 {
		return nil
	}
	o0, o1 := st[0].off, st[len(st)-1].off
	if o1-o0 < minStopRange {
		return gfx.Solid(st[len(st)-1].c)
	}
	// Lines of equal color are parallel to p0→p2: project p1 onto the
	// normal of p0p2.
	p0 := geom.Point{X: v.X0, Y: v.Y0}
	p1 := geom.Point{X: v.X1, Y: v.Y1}
	n := geom.Point{X: -(v.Y2 - v.Y0), Y: v.X2 - v.X0}
	if nn := n.Dot(n); nn > 0 {
		p1 = p0.Add(n.Mul(p1.Sub(p0).Dot(n) / nn))
	}
	if p1.Eq(p0) {
		return nil
	}
	a := p0.Lerp(p1, o0)
	b := p0.Lerp(p1, o1)
	g := gfx.NewLinearGradient(a.X, a.Y, b.X, b.Y)
	g.Stops = rebase(st, o0, o1)
	g.Spread = spreadOf(v.Line.Extend)
	g.Transform = m
	return g
}

func (r *colrRenderer) radial(v *otcolor.PaintRadial, m geom.Matrix) gfx.Paint {
	st := r.resolveStops(v.Line)
	if len(st) == 0 {
		return nil
	}
	o0, o1 := st[0].off, st[len(st)-1].off
	if o1-o0 < minStopRange {
		return gfx.Solid(st[len(st)-1].c)
	}
	at := func(t float64) (x, y, rad float64) {
		return v.X0 + t*(v.X1-v.X0), v.Y0 + t*(v.Y1-v.Y0), v.R0 + t*(v.R1-v.R0)
	}
	// Keep both circles at non-negative radii: move a negative end to
	// where the radius reaches zero (the cone beyond it is not drawn).
	if _, _, ra := at(o0); ra < 0 {
		if v.R1 == v.R0 {
			return nil
		}
		o0 = -v.R0 / (v.R1 - v.R0)
	}
	if _, _, rb := at(o1); rb < 0 {
		if v.R1 == v.R0 {
			return nil
		}
		o1 = -v.R0 / (v.R1 - v.R0)
	}
	if !(o1-o0 >= minStopRange) {
		return nil
	}
	x0, y0, r0 := at(o0)
	x1, y1, r1 := at(o1)
	g := gfx.NewRadialGradient(x0, y0, math.Max(0, r0), x1, y1, math.Max(0, r1))
	g.Stops = rebase(st, o0, o1)
	g.Spread = spreadOf(v.Line.Extend)
	g.Transform = m
	return g
}

// maxSweepStops bounds the stops generated for a sweep gradient.
const maxSweepStops = 1024

func (r *colrRenderer) sweep(v *otcolor.PaintSweep, m geom.Matrix) gfx.Paint {
	st := r.resolveStops(v.Line)
	if len(st) == 0 || !finite(v.Start) || !finite(v.End) || math.Abs(v.End-v.Start) < 1e-6 {
		return nil
	}
	o0, o1 := st[0].off, st[len(st)-1].off
	if o1-o0 < minStopRange {
		return gfx.Solid(st[len(st)-1].c)
	}
	// angle → normalized color-line position
	a0 := v.Start + o0*(v.End-v.Start)
	a1 := v.Start + o1*(v.End-v.Start)
	span := a1 - a0
	norm := make([]stopColor, len(st))
	for i, s := range st {
		norm[i] = stopColor{(s.off - o0) / (o1 - o0), s.c}
	}
	spread := spreadOf(v.Line.Extend)
	colorFor := func(deg float64) color.NRGBA {
		t := (deg - a0) / span
		switch spread {
		case gfx.SpreadRepeat:
			t -= math.Floor(t)
		case gfx.SpreadReflect:
			t = math.Mod(math.Abs(t), 2)
			if t > 1 {
				t = 2 - t
			}
		}
		return colorAt(norm, t)
	}
	// Breakpoints: seams and stop positions of every period in [0, 360],
	// plus uniform samples.
	pts := []float64{0, 360}
	for i := 1; i < 64; i++ {
		pts = append(pts, float64(i)*360/64)
	}
	periods := 1.0
	if spread != gfx.SpreadPad {
		periods = 360/math.Abs(span) + 2
	}
	if periods*float64(len(norm)) < maxSweepStops/2 {
		kmin, kmax := 0.0, 0.0
		if spread != gfx.SpreadPad {
			kmin = math.Floor((0 - a0) / span)
			kmax = math.Ceil((360 - a0) / span)
			if kmin > kmax {
				kmin, kmax = kmax, kmin
			}
		}
		for k := kmin; k <= kmax; k++ {
			for _, s := range norm {
				for _, t := range []float64{k + s.off, k + 1 - s.off} {
					if d := a0 + t*span; d > 0 && d < 360 {
						pts = append(pts, d)
					}
				}
			}
		}
	}
	sort.Float64s(pts)
	stops := make([]gfx.GradientStop, 0, 2*len(pts))
	const eps = 1e-7
	last := -1.0
	for _, d := range pts {
		if d == last {
			continue
		}
		last = d
		l, rgt := colorFor(d-eps), colorFor(d+eps)
		if d == 0 {
			l = rgt
		}
		if d == 360 {
			rgt = l
		}
		stops = append(stops, gfx.GradientStop{Offset: d / 360, Color: l})
		if rgt != l {
			stops = append(stops, gfx.GradientStop{Offset: d / 360, Color: rgt})
		}
		if len(stops) >= maxSweepStops {
			break
		}
	}
	g := gfx.NewConicGradient(0, v.CX, v.CY)
	g.Stops = stops
	g.Transform = m
	return g
}

// ---- bitmap glyphs (CBDT, sbix) ----

func drawBitmapGlyph(c *gfx.Canvas, g Glyph, sf *sfntFace, ct *colorTables, gm geom.Matrix) bool {
	if ct.cbdt == nil && ct.sbix == nil {
		return false
	}
	devPPEM := g.Size * c.Transform().ScaleFactor()
	if !finite(devPPEM) {
		return false
	}
	bm, img, ok := ct.bitmapImage(sf.id, g.ID, devPPEM)
	if !ok || img == nil {
		return false
	}
	w, h := float64(bm.Width), float64(bm.Height)
	ib := img.Bounds()
	if w <= 0 || h <= 0 {
		w, h = float64(ib.Dx()), float64(ib.Dy())
	}
	s := 1 / float64(bm.PPEM)
	dst := geom.Rect{Min: geom.Point{X: float64(bm.BearingX) * s, Y: -float64(bm.BearingY) * s}}
	if ct.cbdt == nil {
		dst.Min.Y += ct.sbixShift // sbix only (bitmap prefers CBDT)
	}
	dst.Max = geom.Point{X: dst.Min.X + w*s, Y: dst.Min.Y + h*s}
	src := geom.Rect{Min: geom.Point{X: float64(ib.Min.X), Y: float64(ib.Min.Y)}, Max: geom.Point{X: float64(ib.Max.X), Y: float64(ib.Max.Y)}}
	c.Save()
	c.ConcatTransform(gm)
	c.DrawImageFilter(img, src, dst, gfx.FilterBilinear)
	c.Restore()
	return true
}

// Decoded bitmap glyph cache (LRU bounded by pixel bytes and entries).
const (
	maxBitmapCacheBytes   = 64 << 20
	maxBitmapCacheEntries = 4096
)

type bitmapKey struct {
	face uint64
	gid  GlyphID
	ppem int
}

type bitmapEntry struct {
	key bitmapKey
	img *image.RGBA // nil = failed to decode
}

var bitmapCache = struct {
	mu    sync.Mutex
	lru   *list.List
	m     map[bitmapKey]*list.Element
	bytes int
}{lru: list.New(), m: map[bitmapKey]*list.Element{}}

// cachedBitmap looks a decoded bitmap glyph up without decoding (hit
// false when it is not cached; a cached failure is a hit with nil). A
// failed lookup (ppem 0) is a hit with nil too.
func cachedBitmap(face uint64, gid GlyphID, ppem int) (*image.RGBA, bool) {
	if ppem <= 0 {
		return nil, true
	}
	bc := &bitmapCache
	bc.mu.Lock()
	defer bc.mu.Unlock()
	if e, ok := bc.m[bitmapKey{face, gid, ppem}]; ok {
		bc.lru.MoveToFront(e)
		return e.Value.(*bitmapEntry).img, true
	}
	return nil, false
}

func decodedBitmap(face uint64, gid GlyphID, bm otcolor.Bitmap) *image.RGBA {
	key := bitmapKey{face, gid, bm.PPEM}
	bc := &bitmapCache
	bc.mu.Lock()
	if e, ok := bc.m[key]; ok {
		bc.lru.MoveToFront(e)
		img := e.Value.(*bitmapEntry).img
		bc.mu.Unlock()
		return img
	}
	bc.mu.Unlock()
	var img *image.RGBA
	if w, h, ok := otcolor.PNGSize(bm.PNG); ok && w <= 1024 && h <= 1024 {
		if m, _, err := gfx.DecodeImageBytes(bm.PNG); err == nil && m != nil {
			img = gfx.ToRGBA(m)
		}
	}
	size := 64
	if img != nil {
		size += len(img.Pix)
	}
	bc.mu.Lock()
	defer bc.mu.Unlock()
	if e, ok := bc.m[key]; ok { // decoded concurrently
		return e.Value.(*bitmapEntry).img
	}
	bc.m[key] = bc.lru.PushFront(&bitmapEntry{key, img})
	bc.bytes += size
	for (bc.bytes > maxBitmapCacheBytes || bc.lru.Len() > maxBitmapCacheEntries) && bc.lru.Len() > 1 {
		e := bc.lru.Back()
		be := e.Value.(*bitmapEntry)
		bc.lru.Remove(e)
		delete(bc.m, be.key)
		bc.bytes -= 64
		if be.img != nil {
			bc.bytes -= len(be.img.Pix)
		}
	}
	return img
}

// clearBitmapCache drops decoded bitmap glyphs.
func clearBitmapCache() {
	bc := &bitmapCache
	bc.mu.Lock()
	bc.lru.Init()
	clear(bc.m)
	bc.bytes = 0
	bc.mu.Unlock()
}

// hasRenderableGlyphs reports whether a font has outlines sfnt can load
// or color glyph tables (used when indexing system fonts).
func hasRenderableGlyphs(d *sfntDir) bool {
	has := func(tag string) bool { _, ok := d.tables[tag]; return ok }
	return has("glyf") || has("CFF ") || (has("CBLC") && has("CBDT")) || has("sbix") || has("COLR")
}
