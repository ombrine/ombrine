package pdfrender

import (
	"errors"
	"image"
	"image/color"
	"math"

	"browser/gfx"
	"browser/internal/geom"
	"browser/pdfread"
)

// Form XObjects, transparency groups and soft masks.

func (in *interp) xobject(name pdfread.Name) {
	d := in.r.doc
	xd := d.Dict(in.res["XObject"])
	if xd == nil {
		return
	}
	s := d.Stream(xd[name])
	if s == nil {
		return
	}
	if oc, ok := s.Dict["OC"]; ok && !in.r.ocVisible(oc) {
		return // hidden optional content
	}
	switch d.Name(s.Dict["Subtype"]) {
	case "Image":
		in.drawImage(s, false)
	case "Form":
		in.drawForm(s, in.res)
	case "PS":
		// PostScript XObjects are never executed
	}
}

// drawForm paints a form XObject (with its transparency group, if any).
func (in *interp) drawForm(s *pdfread.Stream, parentRes pdfread.Dict) {
	if in.depth+1 > maxDepth {
		return
	}
	d := in.r.doc
	content, err := d.Decode(s, in.b)
	if err != nil {
		if errors.Is(err, pdfread.ErrBudget) || errors.Is(err, pdfread.ErrInterrupted) {
			in.fail(err)
			return
		}
		if len(content) == 0 {
			return
		}
	}
	res := d.Dict(s.Dict["Resources"])
	if res == nil {
		res = parentRes
	}
	in.save()
	defer in.restore()
	gs := in.gs
	if m, ok := matrixFromObj(d, s.Dict["Matrix"]); ok {
		gs.ctm = gs.ctm.Mul(m)
	}
	if bbox, ok := d.Rect(s.Dict["BBox"]); ok && in.c != nil {
		in.c.SetTransform(gs.ctm)
		p := gfx.NewPath()
		p.Rect(bbox.X0, bbox.Y0, bbox.W(), bbox.H())
		in.c.ClipPath(p, gfx.NonZero)
	}
	group := d.Dict(s.Dict["Group"])
	isGroup := group != nil && d.Name(group["S"]) == "Transparency"
	if isGroup && in.c != nil && (gs.fillAlpha < 1 || gs.blend != gfx.SourceOver || truthy(d.Resolve(group["K"]))) {
		if !in.chargePaint(nil, geom.Identity, 0) {
			return
		}
		in.c.PushLayerWith(gfx.LayerOptions{Opacity: gs.fillAlpha, Op: gs.blend})
		gs.layers++
		gs.fillAlpha, gs.strokeAlpha, gs.blend = 1, 1, gfx.SourceOver
	} else if isGroup {
		// the group's result is composited with the current alpha;
		// drawn without a layer, inner objects keep their own alpha
		gs.blend = gfx.SourceOver
	}
	sub := in.sub(in.c, gs)
	if err := sub.run(content, res); err != nil {
		in.fail(err)
	}
}

func truthy(o pdfread.Object) bool {
	b, _ := o.(bool)
	return b
}

func matrixFromObj(d *pdfread.Document, o pdfread.Object) (geom.Matrix, bool) {
	a := numArray(d, o)
	if len(a) != 6 {
		return geom.Matrix{}, false
	}
	m := geom.Matrix{A: a[0], B: a[1], C: a[2], D: a[3], E: a[4], F: a[5]}
	if m.Det() == 0 || math.IsNaN(m.Det()) {
		// degenerate matrices draw nothing visible; keep identity-like
		// behaviour for the clip but avoid NaNs
		return m, true
	}
	return m, true
}

// setSoftMask installs (or removes) the soft mask of the current state:
// the mask group is rendered now, with the current CTM, into a device
// space alpha mask; subsequent painting at this state level goes into a
// layer composited through it.
func (in *interp) setSoftMask(v pdfread.Object) {
	if in.c == nil {
		return
	}
	gs := in.gs
	// a new mask replaces the one set at this level
	for gs.layers > 0 && gs.softMask {
		in.c.PopLayer()
		gs.layers--
	}
	gs.softMask = false
	d := in.r.doc
	if n, ok := v.(pdfread.Name); ok && n == "None" {
		return
	}
	sm := d.Dict(v)
	if sm == nil || in.depth+1 > maxDepth {
		return
	}
	g := d.Stream(sm["G"])
	if g == nil {
		return
	}
	mask := in.renderMask(sm, g)
	if mask == nil {
		return
	}
	in.c.PushMask(mask)
	gs.layers++
	gs.softMask = true
}

// renderMask renders a soft-mask group into an alpha mask the size of
// the canvas target.
func (in *interp) renderMask(sm pdfread.Dict, g *pdfread.Stream) *image.Alpha {
	d := in.r.doc
	tgt := in.c.Target()
	bnds := tgt.Bounds()
	if err := in.b.ChargePixels(int64(bnds.Dx()) * int64(bnds.Dy())); err != nil {
		in.fail(err)
		return nil
	}
	img := image.NewRGBA(bnds)
	c := gfx.NewCanvas(img)
	lum := d.Name(sm["S"]) != "Alpha"
	if lum {
		// backdrop colour (default black) in the group's colour space
		bg := color.NRGBA{A: 255}
		if bc := numArray(d, sm["BC"]); len(bc) > 0 {
			var cs colorSpace = deviceGray{}
			if grp := d.Dict(g.Dict["Group"]); grp != nil && grp["CS"] != nil {
				cs = in.r.resolveColorSpace(grp["CS"], in.res, in.b)
			}
			r, gg, b := cs.toRGB(bc)
			bg = color.NRGBA{uint8(r * 255), uint8(gg * 255), uint8(b * 255), 255}
		}
		c.FillRect(geom.RectXYWH(float64(bnds.Min.X), float64(bnds.Min.Y), float64(bnds.Dx()), float64(bnds.Dy())), gfx.Solid(bg))
	}
	// the mask group is drawn with the state's CTM and default
	// parameters
	ngs := &gstate{
		ctm:        in.gs.ctm,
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
	sub.uncolored = false
	sub.drawForm(g, in.res)
	if sub.err != nil {
		in.fail(sub.err)
		return nil
	}
	var mask *image.Alpha
	if lum {
		mask = gfx.LuminanceToAlpha(img)
	} else {
		mask = gfx.AlphaOf(img)
	}
	if tr := sm["TR"]; tr != nil {
		if n, ok := d.Resolve(tr).(pdfread.Name); !ok || n != "Identity" {
			if f, err := in.r.loadFunction(tr, in.b); err == nil && f.nOut() >= 1 {
				var lut [256]uint8
				out := make([]float64, f.nOut())
				for i := range lut {
					f.eval([]float64{float64(i) / 255}, out)
					lut[i] = uint8(clamp01(out[0])*255 + 0.5)
				}
				for i, v := range mask.Pix {
					mask.Pix[i] = lut[v]
				}
			}
		}
	}
	return mask
}
