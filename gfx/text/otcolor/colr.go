package otcolor

import (
	"fmt"
	"math"
)

// ForegroundIndex is the palette index meaning "the current text color".
const ForegroundIndex = 0xFFFF

// Layer is one COLR v0 layer: a glyph filled with a palette color.
type Layer struct {
	Glyph        uint16
	PaletteIndex uint16 // ForegroundIndex = current color
}

// Box is a clip box in font units (y up).
type Box struct {
	XMin, YMin, XMax, YMax float64
}

// COLR is a parsed COLR table. Paint graphs are decoded on demand by
// Paint; the table bytes are retained (read-only).
type COLR struct {
	data    []byte
	Version int

	baseRecs  []byte // v0 BaseGlyphRecords
	layerRecs []byte // v0 LayerRecords
	numLayers int

	baseList  []byte // v1 BaseGlyphList (from its start)
	numBase   int
	layerList []byte // v1 LayerList
	numV1Lay  int
	clipList  []byte // v1 ClipList
	numClips  int
}

// Limits for COLR record counts.
const maxV0Layers = 1 << 16

// ParseCOLR parses the header of a COLR table (version 0 or 1).
func ParseCOLR(b []byte) (t *COLR, err error) {
	defer func() {
		if r := recover(); r != nil {
			t, err = nil, fmt.Errorf("otcolor: COLR panic: %v", r)
		}
	}()
	c := &cursor{b: b}
	version := int(c.u16())
	numBase := int(c.u16())
	baseOff := int64(c.u32())
	layerOff := int64(c.u32())
	numLayers := int(c.u16())
	if c.bad || version > 1 {
		return nil, ErrMalformed
	}
	t = &COLR{data: b, Version: version}
	if numBase > 0 {
		t.baseRecs = subLen(b, baseOff, int64(numBase)*6)
		t.layerRecs = subLen(b, layerOff, int64(numLayers)*4)
		if t.baseRecs == nil || t.layerRecs == nil {
			// tolerate a broken v0 part in a v1 table
			t.baseRecs, t.layerRecs = nil, nil
			if version == 0 {
				return nil, ErrMalformed
			}
		}
		t.numLayers = numLayers
	}
	if version == 0 {
		return t, nil
	}
	baseListOff := int64(c.u32())
	layerListOff := int64(c.u32())
	clipListOff := int64(c.u32())
	if c.bad {
		return nil, ErrMalformed
	}
	if baseListOff != 0 {
		bl := sub(b, baseListOff)
		n, ok := u32(bl, 0)
		if ok && int64(n)*6+4 <= int64(len(bl)) {
			t.baseList, t.numBase = bl, int(n)
		}
	}
	if layerListOff != 0 {
		ll := sub(b, layerListOff)
		n, ok := u32(ll, 0)
		if ok && int64(n)*4+4 <= int64(len(ll)) {
			t.layerList, t.numV1Lay = ll, int(n)
		}
	}
	if clipListOff != 0 {
		cl := sub(b, clipListOff)
		f, ok1 := u8(cl, 0)
		n, ok2 := u32(cl, 1)
		if ok1 && ok2 && f == 1 && int64(n)*7+5 <= int64(len(cl)) {
			t.clipList, t.numClips = cl, int(n)
		}
	}
	return t, nil
}

// Layers returns the COLR v0 layers of base glyph gid (nil if none).
func (t *COLR) Layers(gid uint16) (out []Layer) {
	if t == nil || t.baseRecs == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	n := len(t.baseRecs) / 6
	lo, hi := 0, n
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		g, _ := u16(t.baseRecs, 6*m)
		switch {
		case g < gid:
			lo = m + 1
		case g > gid:
			hi = m
		default:
			first, _ := u16(t.baseRecs, 6*m+2)
			num, _ := u16(t.baseRecs, 6*m+4)
			if int(first)+int(num) > t.numLayers || num == 0 {
				return nil
			}
			nLayers := min(int(num), 1024)
			out = make([]Layer, nLayers)
			for i := range out {
				o := 4 * (int(first) + i)
				out[i].Glyph, _ = u16(t.layerRecs, o)
				out[i].PaletteIndex, _ = u16(t.layerRecs, o+2)
			}
			return out
		}
	}
	return nil
}

// HasV0 reports whether gid has COLR v0 layers.
func (t *COLR) HasV0(gid uint16) bool {
	return t.v0Index(gid) >= 0
}

func (t *COLR) v0Index(gid uint16) int {
	if t == nil || t.baseRecs == nil {
		return -1
	}
	n := len(t.baseRecs) / 6
	lo, hi := 0, n
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		g, _ := u16(t.baseRecs, 6*m)
		switch {
		case g < gid:
			lo = m + 1
		case g > gid:
			hi = m
		default:
			return m
		}
	}
	return -1
}

// v1PaintOffset returns the offset (within baseList) of gid's root paint.
func (t *COLR) v1PaintOffset(gid uint16) (int64, bool) {
	if t == nil || t.baseList == nil {
		return 0, false
	}
	lo, hi := 0, t.numBase
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		g, _ := u16(t.baseList, 4+6*m)
		switch {
		case g < gid:
			lo = m + 1
		case g > gid:
			hi = m
		default:
			off, ok := u32(t.baseList, 4+6*m+2)
			return int64(off), ok
		}
	}
	return 0, false
}

// HasV1 reports whether gid has a COLR v1 paint graph.
func (t *COLR) HasV1(gid uint16) bool {
	_, ok := t.v1PaintOffset(gid)
	return ok
}

// Has reports whether gid is a color glyph (v1 or v0).
func (t *COLR) Has(gid uint16) bool { return t.HasV1(gid) || t.HasV0(gid) }

// ClipBox returns the v1 clip box of gid, if any.
func (t *COLR) ClipBox(gid uint16) (b Box, ok bool) {
	if t == nil || t.clipList == nil {
		return Box{}, false
	}
	defer func() {
		if recover() != nil {
			b, ok = Box{}, false
		}
	}()
	lo, hi := 0, t.numClips
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		o := 5 + 7*m
		start, _ := u16(t.clipList, o)
		end, _ := u16(t.clipList, o+2)
		switch {
		case end < gid:
			lo = m + 1
		case start > gid:
			hi = m
		default:
			boxOff, _ := u24(t.clipList, o+4)
			c := &cursor{b: t.clipList, off: int(boxOff)}
			f := c.u8()
			b.XMin = float64(c.i16())
			b.YMin = float64(c.i16())
			b.XMax = float64(c.i16())
			b.YMax = float64(c.i16())
			if c.bad || (f != 1 && f != 2) || boxOff == 0 {
				return Box{}, false
			}
			return b, true
		}
	}
	return Box{}, false
}

// ---- COLR v1 paint graph ----

// Paint is a node of a COLR v1 paint graph. Concrete types:
// *PaintLayers, *PaintSolid, *PaintLinear, *PaintRadial, *PaintSweep,
// *PaintGlyph, *PaintColrGlyph, *PaintTransform, *PaintComposite.
type Paint interface{ isPaint() }

// ColorRef is a palette color with an alpha multiplier.
type ColorRef struct {
	PaletteIndex uint16 // ForegroundIndex = current color
	Alpha        float64
}

// Extend is a color line extend mode.
type Extend uint8

const (
	ExtendPad Extend = iota
	ExtendRepeat
	ExtendReflect
)

// ColorStop is one stop of a color line.
type ColorStop struct {
	Offset float64
	Color  ColorRef
}

// ColorLine is a gradient color line (stops sorted by offset).
type ColorLine struct {
	Extend Extend
	Stops  []ColorStop
}

// Affine is a 2×3 transform in font units: x' = XX·x + XY·y + DX,
// y' = YX·x + YY·y + DY (y up).
type Affine struct {
	XX, YX, XY, YY, DX, DY float64
}

// Mul returns a∘b (b applied first).
func (a Affine) Mul(b Affine) Affine {
	return Affine{
		XX: a.XX*b.XX + a.XY*b.YX,
		YX: a.YX*b.XX + a.YY*b.YX,
		XY: a.XX*b.XY + a.XY*b.YY,
		YY: a.YX*b.XY + a.YY*b.YY,
		DX: a.XX*b.DX + a.XY*b.DY + a.DX,
		DY: a.YX*b.DX + a.YY*b.DY + a.DY,
	}
}

// CompositeMode is a PaintComposite mode.
type CompositeMode uint8

const (
	CompositeClear CompositeMode = iota
	CompositeSrc
	CompositeDest
	CompositeSrcOver
	CompositeDestOver
	CompositeSrcIn
	CompositeDestIn
	CompositeSrcOut
	CompositeDestOut
	CompositeSrcAtop
	CompositeDestAtop
	CompositeXor
	CompositePlus
	CompositeScreen
	CompositeOverlay
	CompositeDarken
	CompositeLighten
	CompositeColorDodge
	CompositeColorBurn
	CompositeHardLight
	CompositeSoftLight
	CompositeDifference
	CompositeExclusion
	CompositeMultiply
	CompositeHue
	CompositeSaturation
	CompositeColor
	CompositeLuminosity
)

// PaintLayers paints its layers in order (PaintColrLayers).
type PaintLayers struct{ Layers []Paint }

// PaintSolid fills with one color.
type PaintSolid struct{ Color ColorRef }

// PaintLinear is a linear gradient: the color line runs from P0 to P1;
// lines of equal color are parallel to P0→P2.
type PaintLinear struct {
	Line                   ColorLine
	X0, Y0, X1, Y1, X2, Y2 float64
}

// PaintRadial is a two-circle radial gradient.
type PaintRadial struct {
	Line                   ColorLine
	X0, Y0, R0, X1, Y1, R1 float64
}

// PaintSweep is a sweep (conic) gradient around (CX, CY); angles are in
// degrees, counter-clockwise (y up), color line 0 at Start and 1 at End.
type PaintSweep struct {
	Line       ColorLine
	CX, CY     float64
	Start, End float64
}

// PaintGlyph clips Paint to the outline of Glyph.
type PaintGlyph struct {
	Glyph uint16
	Paint Paint
}

// PaintColrGlyph renders the paint graph of another base glyph, clipped
// to its clip box when it has one.
type PaintColrGlyph struct {
	Glyph uint16
	Clip  *Box
	Paint Paint
}

// PaintTransform applies M to Paint (all transform formats are
// normalized to an affine matrix).
type PaintTransform struct {
	M     Affine
	Paint Paint
}

// PaintComposite composites Source onto Backdrop with Mode.
type PaintComposite struct {
	Mode             CompositeMode
	Source, Backdrop Paint
}

func (*PaintLayers) isPaint()    {}
func (*PaintSolid) isPaint()     {}
func (*PaintLinear) isPaint()    {}
func (*PaintRadial) isPaint()    {}
func (*PaintSweep) isPaint()     {}
func (*PaintGlyph) isPaint()     {}
func (*PaintColrGlyph) isPaint() {}
func (*PaintTransform) isPaint() {}
func (*PaintComposite) isPaint() {}

const maxColorStops = 1024

type paintDecoder struct {
	t     *COLR
	nodes int
	// active base glyphs (PaintColrGlyph cycle detection)
	active map[uint16]bool
}

// Paint decodes the COLR v1 paint graph of base glyph gid. Variation
// deltas (Var* formats) are ignored: the default instance is returned.
// Graphs that are cyclic, deeper than MaxPaintDepth or larger than
// MaxPaintNodes return ErrLimit.
func (t *COLR) Paint(gid uint16) (p Paint, err error) {
	defer func() {
		if r := recover(); r != nil {
			p, err = nil, fmt.Errorf("otcolor: COLR paint panic: %v", r)
		}
	}()
	off, ok := t.v1PaintOffset(gid)
	if !ok {
		return nil, nil
	}
	d := &paintDecoder{t: t, active: map[uint16]bool{gid: true}}
	return d.paint(t.baseList, off, 0)
}

func (d *paintDecoder) paint(base []byte, off int64, depth int) (Paint, error) {
	if depth > MaxPaintDepth {
		return nil, ErrLimit
	}
	d.nodes++
	if d.nodes > MaxPaintNodes {
		return nil, ErrLimit
	}
	if off <= 0 || off >= int64(len(base)) {
		return nil, ErrMalformed
	}
	b := base[off:]
	c := &cursor{b: b}
	format := c.u8()
	switch format {
	case 1: // PaintColrLayers
		n := int(c.u8())
		first := int64(c.u32())
		if c.bad {
			return nil, ErrMalformed
		}
		if d.t.layerList == nil || first+int64(n) > int64(d.t.numV1Lay) {
			return nil, ErrMalformed
		}
		pl := &PaintLayers{Layers: make([]Paint, 0, n)}
		for i := 0; i < n; i++ {
			lo, _ := u32(d.t.layerList, 4+4*int(first+int64(i)))
			p, err := d.paint(d.t.layerList, int64(lo), depth+1)
			if err != nil {
				return nil, err
			}
			if p != nil {
				pl.Layers = append(pl.Layers, p)
			}
		}
		return pl, nil
	case 2, 3: // PaintSolid, PaintVarSolid
		idx := c.u16()
		a := c.f2dot14()
		if c.bad {
			return nil, ErrMalformed
		}
		return &PaintSolid{Color: ColorRef{idx, clamp01(a)}}, nil
	case 4, 5: // PaintLinearGradient
		cl, err := d.colorLine(b, &c.off, format == 5)
		if err != nil {
			return nil, err
		}
		p := &PaintLinear{Line: cl}
		p.X0, p.Y0, p.X1, p.Y1, p.X2, p.Y2 = float64(c.i16()), float64(c.i16()), float64(c.i16()), float64(c.i16()), float64(c.i16()), float64(c.i16())
		if c.bad {
			return nil, ErrMalformed
		}
		return p, nil
	case 6, 7: // PaintRadialGradient
		cl, err := d.colorLine(b, &c.off, format == 7)
		if err != nil {
			return nil, err
		}
		p := &PaintRadial{Line: cl}
		p.X0, p.Y0, p.R0 = float64(c.i16()), float64(c.i16()), float64(c.u16())
		p.X1, p.Y1, p.R1 = float64(c.i16()), float64(c.i16()), float64(c.u16())
		if c.bad {
			return nil, ErrMalformed
		}
		return p, nil
	case 8, 9: // PaintSweepGradient
		cl, err := d.colorLine(b, &c.off, format == 9)
		if err != nil {
			return nil, err
		}
		p := &PaintSweep{Line: cl}
		p.CX, p.CY = float64(c.i16()), float64(c.i16())
		p.Start = c.f2dot14()*180 + 180
		p.End = c.f2dot14()*180 + 180
		if c.bad {
			return nil, ErrMalformed
		}
		return p, nil
	case 10: // PaintGlyph
		o := int64(c.u24())
		g := c.u16()
		if c.bad {
			return nil, ErrMalformed
		}
		ch, err := d.paint(b, o, depth+1)
		if err != nil {
			return nil, err
		}
		return &PaintGlyph{Glyph: g, Paint: ch}, nil
	case 11: // PaintColrGlyph
		g := c.u16()
		if c.bad {
			return nil, ErrMalformed
		}
		if d.active[g] {
			return nil, ErrLimit // cycle
		}
		off, ok := d.t.v1PaintOffset(g)
		if !ok {
			return nil, nil // referenced glyph has no paint: draws nothing
		}
		d.active[g] = true
		ch, err := d.paint(d.t.baseList, off, depth+1)
		delete(d.active, g)
		if err != nil {
			return nil, err
		}
		pc := &PaintColrGlyph{Glyph: g, Paint: ch}
		if box, ok := d.t.ClipBox(g); ok {
			pc.Clip = &box
		}
		return pc, nil
	case 12, 13: // PaintTransform, PaintVarTransform
		o := int64(c.u24())
		to := int64(c.u24())
		if c.bad {
			return nil, ErrMalformed
		}
		tc := &cursor{b: sub(b, to)}
		if to <= 0 {
			return nil, ErrMalformed
		}
		var m Affine
		m.XX, m.YX, m.XY, m.YY, m.DX, m.DY = tc.fixed(), tc.fixed(), tc.fixed(), tc.fixed(), tc.fixed(), tc.fixed()
		if tc.bad {
			return nil, ErrMalformed
		}
		return d.transformed(b, o, depth, m)
	}
	if format >= 14 && format <= 31 {
		o := int64(c.u24())
		var m Affine
		var cx, cy float64
		center := false
		switch format {
		case 14, 15: // Translate
			m = Affine{XX: 1, YY: 1, DX: float64(c.i16()), DY: float64(c.i16())}
		case 16, 17: // Scale
			m = Affine{XX: c.f2dot14(), YY: c.f2dot14()}
		case 18, 19: // ScaleAroundCenter
			m = Affine{XX: c.f2dot14(), YY: c.f2dot14()}
			cx, cy, center = float64(c.i16()), float64(c.i16()), true
		case 20, 21: // ScaleUniform
			s := c.f2dot14()
			m = Affine{XX: s, YY: s}
		case 22, 23: // ScaleUniformAroundCenter
			s := c.f2dot14()
			m = Affine{XX: s, YY: s}
			cx, cy, center = float64(c.i16()), float64(c.i16()), true
		case 24, 25, 26, 27: // Rotate (+AroundCenter)
			a := c.f2dot14() * math.Pi
			sn, cs := math.Sincos(a)
			m = Affine{XX: cs, YX: sn, XY: -sn, YY: cs}
			if format >= 26 {
				cx, cy, center = float64(c.i16()), float64(c.i16()), true
			}
		case 28, 29, 30, 31: // Skew (+AroundCenter)
			xa := c.f2dot14() * math.Pi
			ya := c.f2dot14() * math.Pi
			m = Affine{XX: 1, YX: math.Tan(ya), XY: -math.Tan(xa), YY: 1}
			if format >= 30 {
				cx, cy, center = float64(c.i16()), float64(c.i16()), true
			}
		}
		if c.bad {
			return nil, ErrMalformed
		}
		if center {
			m = Affine{XX: 1, YY: 1, DX: cx, DY: cy}.Mul(m).Mul(Affine{XX: 1, YY: 1, DX: -cx, DY: -cy})
		}
		return d.transformed(b, o, depth, m)
	}
	if format == 32 { // PaintComposite
		so := int64(c.u24())
		mode := c.u8()
		bo := int64(c.u24())
		if c.bad {
			return nil, ErrMalformed
		}
		src, err := d.paint(b, so, depth+1)
		if err != nil {
			return nil, err
		}
		bd, err := d.paint(b, bo, depth+1)
		if err != nil {
			return nil, err
		}
		if mode > uint8(CompositeLuminosity) {
			mode = uint8(CompositeSrcOver)
		}
		return &PaintComposite{Mode: CompositeMode(mode), Source: src, Backdrop: bd}, nil
	}
	// Unknown formats paint nothing (forward compatibility).
	return nil, nil
}

func (d *paintDecoder) transformed(b []byte, o int64, depth int, m Affine) (Paint, error) {
	if !finiteAffine(m) {
		return nil, ErrMalformed
	}
	ch, err := d.paint(b, o, depth+1)
	if err != nil {
		return nil, err
	}
	return &PaintTransform{M: m, Paint: ch}, nil
}

func finiteAffine(m Affine) bool {
	for _, v := range [...]float64{m.XX, m.YX, m.XY, m.YY, m.DX, m.DY} {
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1e7 {
			return false
		}
	}
	return true
}

// colorLine reads the Offset24 at *off (relative to b) and decodes the
// (Var)ColorLine it points to.
func (d *paintDecoder) colorLine(b []byte, off *int, isVar bool) (ColorLine, error) {
	o, ok := u24(b, *off)
	*off += 3
	if !ok || o == 0 {
		return ColorLine{}, ErrMalformed
	}
	c := &cursor{b: sub(b, int64(o))}
	ext := c.u8()
	n := int(c.u16())
	if c.bad {
		return ColorLine{}, ErrMalformed
	}
	if ext > 2 {
		ext = 0
	}
	stride := 6
	if isVar {
		stride = 10
	}
	if c.off+n*stride > len(c.b) {
		return ColorLine{}, ErrMalformed
	}
	if n > maxColorStops {
		n = maxColorStops
	}
	d.nodes += n / 8
	if d.nodes > MaxPaintNodes {
		return ColorLine{}, ErrLimit
	}
	cl := ColorLine{Extend: Extend(ext), Stops: make([]ColorStop, n)}
	for i := 0; i < n; i++ {
		s := &cl.Stops[i]
		s.Offset = c.f2dot14()
		s.Color.PaletteIndex = c.u16()
		s.Color.Alpha = clamp01(c.f2dot14())
		if isVar {
			c.u32()
		}
	}
	// stable insertion sort by offset (stops should already be sorted)
	for i := 1; i < len(cl.Stops); i++ {
		for j := i; j > 0 && cl.Stops[j].Offset < cl.Stops[j-1].Offset; j-- {
			cl.Stops[j], cl.Stops[j-1] = cl.Stops[j-1], cl.Stops[j]
		}
	}
	return cl, nil
}

func clamp01(v float64) float64 {
	if !(v > 0) {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// Walk calls fn for p and every node below it (pre-order), stopping
// early when fn returns false. Depth is bounded by MaxPaintDepth.
func Walk(p Paint, fn func(Paint) bool) {
	walk(p, fn, 0)
}

func walk(p Paint, fn func(Paint) bool, depth int) bool {
	if p == nil || depth > MaxPaintDepth+2 {
		return true
	}
	if !fn(p) {
		return false
	}
	switch v := p.(type) {
	case *PaintLayers:
		for _, l := range v.Layers {
			if !walk(l, fn, depth+1) {
				return false
			}
		}
	case *PaintGlyph:
		return walk(v.Paint, fn, depth+1)
	case *PaintColrGlyph:
		return walk(v.Paint, fn, depth+1)
	case *PaintTransform:
		return walk(v.Paint, fn, depth+1)
	case *PaintComposite:
		if !walk(v.Backdrop, fn, depth+1) {
			return false
		}
		return walk(v.Source, fn, depth+1)
	}
	return true
}
