package pdfrender

import (
	"errors"
	"image"
	"math"

	"browser/gfx"
	"browser/internal/geom"
	"browser/pdfread"
)

// Tiling and shading patterns (PDF 32000-1 8.7.3). A tiling pattern's
// cell is rendered once at device resolution and repeated with a
// gfx.Pattern; a shading pattern clips to the path and paints the
// shading.

const maxTilePixels = 4 << 20

// fillWithPattern fills path (user space, canvas transform = CTM) with
// the pattern of ps.
func (in *interp) fillWithPattern(path *gfx.Path, rule gfx.FillRule, ps *paintSource) {
	d := in.r.doc
	po := d.Resolve(ps.pattern)
	pd := d.Dict(po)
	if pd == nil || in.depth+1 > maxDepth {
		return
	}
	pm := geom.Identity
	if m, ok := matrixFromObj(d, pd["Matrix"]); ok {
		pm = m
	}
	// pattern space -> device: the page's base matrix, not the CTM
	toDev := in.base.Mul(pm)
	switch t, _ := d.Int(pd["PatternType"]); t {
	case 2:
		sh, err := in.r.loadShading(pd["Shading"], in.res, in.b)
		if err != nil {
			if errors.Is(err, pdfread.ErrBudget) || errors.Is(err, pdfread.ErrInterrupted) {
				in.fail(err)
			}
			return
		}
		in.c.Save()
		in.c.SetTransform(in.gs.ctm)
		in.c.ClipPath(path, rule)
		in.paintShading(sh, toDev)
		in.c.Restore()
	case 1:
		s, ok := po.(*pdfread.Stream)
		if !ok {
			return
		}
		paint := in.tilePaint(s, pd, toDev, ps)
		if paint == nil {
			return
		}
		in.c.SetTransform(in.gs.ctm)
		in.c.Fill(path, rule, paint)
	}
}

// tilePaint renders one cell of a tiling pattern and returns a repeating
// gfx paint for the current CTM.
func (in *interp) tilePaint(s *pdfread.Stream, pd pdfread.Dict, toDev geom.Matrix, ps *paintSource) gfx.Paint {
	d := in.r.doc
	bbox, ok := d.Rect(pd["BBox"])
	if !ok || bbox.W() <= 0 || bbox.H() <= 0 {
		return nil
	}
	xs, _ := d.Num(pd["XStep"])
	ys, _ := d.Num(pd["YStep"])
	if xs == 0 || math.IsNaN(xs) || math.Abs(xs) > 1e7 {
		xs = bbox.W()
	}
	if ys == 0 || math.IsNaN(ys) || math.Abs(ys) > 1e7 {
		ys = bbox.H()
	}
	xs, ys = math.Abs(xs), math.Abs(ys)
	// device size of one step
	sx := math.Hypot(toDev.A, toDev.B) * xs
	sy := math.Hypot(toDev.C, toDev.D) * ys
	if !(sx > 0) || !(sy > 0) || math.IsInf(sx, 0) || math.IsInf(sy, 0) {
		return nil
	}
	// keep the tile bounded in float64 before converting to int so huge
	// steps or transforms cannot overflow int64(tw)*int64(th)
	if prod := sx * sy; math.IsInf(prod, 0) || prod > float64(maxTilePixels) {
		if math.IsInf(prod, 0) {
			return nil
		}
		sc := math.Sqrt(float64(maxTilePixels) / prod)
		sx *= sc
		sy *= sc
	}
	if sx > float64(maxTilePixels) {
		sy *= float64(maxTilePixels) / sx
		sx = float64(maxTilePixels)
	}
	if sy > float64(maxTilePixels) {
		sx *= float64(maxTilePixels) / sy
		sy = float64(maxTilePixels)
	}
	tw, th := max(1, min(maxTilePixels, int(math.Ceil(sx)))), max(1, min(maxTilePixels, int(math.Ceil(sy))))
	scale := 1.0
	for int64(tw)*int64(th) > maxTilePixels {
		scale /= 2
		tw, th = max(1, int(math.Ceil(sx*scale))), max(1, int(math.Ceil(sy*scale)))
	}
	if err := in.b.ChargePixels(int64(tw) * int64(th)); err != nil {
		in.fail(err)
		return nil
	}
	content, err := d.Decode(s, in.b)
	if err != nil && (errors.Is(err, pdfread.ErrBudget) || errors.Is(err, pdfread.ErrInterrupted)) {
		in.fail(err)
		return nil
	}
	img := image.NewRGBA(image.Rect(0, 0, tw, th))
	c := gfx.NewCanvas(img)
	// tile space: the cell [bbox.X0, bbox.X0+xs] x [bbox.Y0, bbox.Y0+ys]
	// maps to [0,tw]x[0,th] keeping the orientation of toDev
	tm := geom.Scale(float64(tw)/xs, float64(th)/ys).Mul(geom.Translate(-bbox.X0, -bbox.Y0))
	// flip y when the pattern space is y-up in device space
	flipY := toDev.D > 0 || (toDev.D == 0 && toDev.C > 0)
	if !flipY {
		tm = geom.Matrix{A: 1, D: -1, F: float64(th)}.Mul(tm)
	}
	flipX := toDev.A < 0 || (toDev.A == 0 && toDev.B < 0)
	if flipX {
		tm = geom.Matrix{A: -1, D: 1, E: float64(tw)}.Mul(tm)
	}
	ngs := &gstate{
		ctm:        tm,
		fill:       paintSource{cs: deviceGray{}, comps: []float64{0}},
		stroke:     paintSource{cs: deviceGray{}, comps: []float64{0}},
		lineWidth:  1,
		miterLimit: 10,
		fillAlpha:  1, strokeAlpha: 1,
		blend:  gfx.SourceOver,
		hscale: 1,
	}
	sub := in.sub(c, ngs)
	sub.tc = nil
	sub.base = tm
	if pt, _ := d.Int(pd["PaintType"]); pt == 2 {
		// uncoloured: the cell is painted with the colour given to scn
		sub.uncolored = true
		under := ps.cs.(*patternSpace).under
		if under == nil {
			under = deviceGray{}
		}
		sub.uncoloredPaint = solidColor(&paintSource{cs: under, comps: ps.comps}, 1)
	}
	res := d.Dict(pd["Resources"])
	if res == nil {
		res = in.res
	}
	// clip the cell to its bounding box
	c.SetTransform(tm)
	clip := gfx.NewPath()
	clip.Rect(bbox.X0, bbox.Y0, bbox.W(), bbox.H())
	c.ClipPath(clip, gfx.NonZero)
	if err := sub.run(content, res); err != nil {
		if errors.Is(err, pdfread.ErrBudget) || errors.Is(err, pdfread.ErrInterrupted) {
			in.fail(err)
			return nil
		}
	}
	// pattern image space -> device: toDev * inverse(tm)
	tinv, ok := tm.Invert()
	if !ok {
		return nil
	}
	imgToDev := toDev.Mul(tinv)
	ctmInv, ok := in.gs.ctm.Invert()
	if !ok {
		return nil
	}
	p := gfx.NewPattern(img, gfx.Repeat)
	p.Transform = ctmInv.Mul(imgToDev)
	p.Filter = gfx.FilterBilinear
	return p
}
