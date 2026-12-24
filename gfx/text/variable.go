package text

import (
	"encoding/binary"
	"math"
	"sync"

	"browser/gfx"
	"browser/gfx/text/otvar"
)

// Variable fonts (OpenType font variations).
//
// A variable sfntFace (one with an fvar table) is the default instance; it
// renders exactly like a static font through gfx/text/sfnt. Instances
// at other coordinates are separate *sfntFace values (with their own Face
// ID, so glyph caches keyed by ID stay correct) that share the parsed
// sfnt.Font, the font bytes and the parsed variation tables (varShared)
// with the default face. Their outlines come from the otvar glyf/gvar
// loader (CFF2: sfnt's blend interpreter at the instance coordinates),
// advances from HVAR (or gvar phantom points), and metrics are adjusted by
// MVAR.

// Axis describes one variation axis of a face (user-space values).
type Axis struct {
	Tag               string
	Min, Default, Max float64
	Hidden            bool
}

// NamedInstance is a named instance of a variable face.
type NamedInstance struct {
	Values []Variation // one per axis
}

// maxInstances bounds the per-font instance cache.
const maxInstances = 64

// varShared is the variation data shared by a font and all its instances.
type varShared struct {
	vf      *otvar.Font
	root    *sfntFace // the default instance
	useTypo bool      // ascent/descent come from OS/2 typo metrics (MVAR hasc/hdsc/hlgp apply)

	mu   sync.Mutex
	inst map[string]*sfntFace // keyed by quantized normalized coords
}

// varInst is the per-instance variation state.
type varInst struct {
	user []float64 // user coordinates, one per axis
	norm []float64 // normalized coordinates (never all zero)
}

// varData returns the shared variation data of f (nil if f is not a
// variable font). The tables are parsed once, on first use.
func (f *sfntFace) varData() *varShared {
	if f == nil {
		return nil
	}
	f.vonce.Do(func() {
		if f.vsh == nil && f.vi == nil {
			f.vsh = loadVarShared(f)
		}
	})
	return f.vsh
}

func loadVarShared(f *sfntFace) (vs *varShared) {
	defer func() {
		if recover() != nil {
			vs = nil
		}
	}()
	fvar := f.rawTable("fvar", 1<<16)
	if fvar == nil {
		return nil
	}
	const big = maxFontBytes
	vf, err := otvar.Parse(otvar.Tables{
		Fvar: fvar,
		Avar: f.rawTable("avar", 1<<20),
		Gvar: f.rawTable("gvar", big),
		Glyf: f.rawTable("glyf", big),
		Loca: f.rawTable("loca", big),
		Head: f.rawTable("head", 1<<10),
		Maxp: f.rawTable("maxp", 1<<10),
		Hhea: f.rawTable("hhea", 1<<10),
		Hmtx: f.rawTable("hmtx", big),
		HVAR: f.rawTable("HVAR", big),
		MVAR: f.rawTable("MVAR", 1<<20),
	})
	if err != nil {
		return nil
	}
	vs = &varShared{vf: vf, root: f, inst: map[string]*sfntFace{}}
	if os2 := f.rawTable("OS/2", 4096); len(os2) >= 78 {
		vs.useTypo = binary.BigEndian.Uint16(os2[62:])&(1<<7) != 0 && int16(binary.BigEndian.Uint16(os2[68:])) > 0
	}
	return vs
}

// normCoords returns the normalized variation coordinates of f (one per
// fvar axis, in fvar order, F2Dot14-quantized), or nil for the default
// instance and non-variable faces. Use them for GDEF/GPOS VariationIndex
// deltas (otvar.ItemVariationStore.Delta).
func (f *sfntFace) normCoords() []float64 {
	if f == nil || f.vi == nil {
		return nil
	}
	return f.vi.norm
}

// varRoot returns the default instance of f (f itself unless f is a
// variation instance). Caches of data that does not depend on the
// variation coordinates can be kept on the root and shared.
func (f *sfntFace) varRoot() *sfntFace {
	if f != nil && f.vi != nil && f.vsh != nil {
		return f.vsh.root
	}
	return f
}

// withVariations returns the instance of f with vars applied on top of
// f's current coordinates. Unknown axes are ignored, values are clamped to
// the axis ranges. Non-variable faces are returned unchanged.
func (f *sfntFace) withVariations(vars []Variation) *sfntFace {
	vs := f.varData()
	if vs == nil || len(vars) == 0 {
		return f
	}
	axes := vs.vf.Axes()
	user := make([]float64, len(axes))
	if f.vi != nil {
		copy(user, f.vi.user)
	} else {
		for i, a := range axes {
			user[i] = a.Default
		}
	}
	for _, v := range vars {
		if !finite(v.Value) {
			continue
		}
		for i, a := range axes {
			if a.Tag == v.Tag {
				user[i] = math.Max(a.Min, math.Min(a.Max, v.Value))
			}
		}
	}
	return vs.instanceAt(user)
}

// instanceAt returns the (cached) instance at the user coordinates.
func (vs *varShared) instanceAt(user []float64) *sfntFace {
	norm := vs.vf.Normalize(user)
	if otvar.IsDefault(norm) {
		return vs.root
	}
	key := make([]byte, 2*len(norm))
	for i, v := range norm {
		binary.BigEndian.PutUint16(key[2*i:], uint16(int16(math.Round(v*16384))))
	}
	vs.mu.Lock()
	defer vs.mu.Unlock()
	if f, ok := vs.inst[string(key)]; ok {
		return f
	}
	if len(vs.inst) >= maxInstances {
		clear(vs.inst)
	}
	f := vs.newInstance(user, norm)
	vs.inst[string(key)] = f
	return f
}

// newInstance builds an instance face sharing the immutable parts of the
// root face. Fields added to sfntFace that hold immutable, coordinate-
// independent data should be shared here too (or reached via varRoot).
func (vs *varShared) newInstance(user, norm []float64) *sfntFace {
	r := vs.root
	f := &sfntFace{
		f: r.f, id: faceIDs.Add(1), family: r.family, weight: r.weight, style: r.style, stretch: r.stretch,
		metrics: r.metrics, upem: r.upem, ppem: r.ppem, cover: r.cover,
		runeMap: map[rune]int32{}, advances: map[GlyphID]float64{}, paths: map[GlyphID]*gfx.Path{}, kerns: map[uint32]float64{},
		ligs: r.ligs, data: r.data, index: r.index, adj: r.adj, lazy: r.lazy,
		vsh: vs, vi: &varInst{user: append([]float64(nil), user...), norm: norm},
	}
	r.dirMu.Lock()
	f.dir = r.dir
	r.dirMu.Unlock()
	f.vonce.Do(func() {}) // vsh is preset
	for i, a := range vs.vf.Axes() {
		v := user[i]
		switch a.Tag {
		case "wght":
			f.weight = int(math.Round(math.Max(1, math.Min(1000, v))))
		case "wdth":
			f.stretch = int(math.Round(math.Max(1, math.Min(1000, v))))
		case "ital":
			if v >= 0.5 && r.style == StyleNormal {
				f.style = StyleItalic
			}
		case "slnt":
			if v != 0 && f.style == StyleNormal {
				f.style = StyleOblique
			}
		}
	}
	if r.adj != nil {
		f.metrics = r.adj.apply(vs.varMetrics(r.adj.raw, norm))
	} else {
		f.metrics = vs.varMetrics(r.metrics, norm)
	}
	return f
}

// varMetrics applies MVAR deltas to the default metrics.
func (vs *varShared) varMetrics(m Metrics, norm []float64) Metrics {
	if !vs.vf.HasMVAR() {
		return m
	}
	upem := vs.root.upem
	d := func(tag string) float64 {
		v := vs.vf.MetricDelta(tag, norm) / upem
		if !finite(v) || math.Abs(v) > 2 {
			return 0
		}
		return v
	}
	if vs.useTypo {
		m.Ascent = math.Max(0, m.Ascent+d(otvar.MetricHorizAscender))
		m.Descent = math.Max(0, m.Descent-d(otvar.MetricHorizDescender))
		m.LineGap = math.Max(0, m.LineGap+d(otvar.MetricHorizLineGap))
	}
	if v := m.XHeight + d(otvar.MetricXHeight); v > 0 {
		m.XHeight = v
	}
	if v := m.CapHeight + d(otvar.MetricCapHeight); v > 0 {
		m.CapHeight = v
	}
	// positions are offsets from the baseline, positive downward, to the
	// middle of the line: pos = -offset + thickness/2
	if ut := d(otvar.MetricUnderlineSize); m.UnderlineThickness+ut > 0 {
		m.UnderlineThickness += ut
		m.UnderlinePosition += ut / 2
	}
	m.UnderlinePosition -= d(otvar.MetricUnderlineOffset)
	if st := d(otvar.MetricStrikeoutSize); m.StrikeoutThickness+st > 0 {
		m.StrikeoutThickness += st
		m.StrikeoutPosition += st / 2
	}
	m.StrikeoutPosition -= d(otvar.MetricStrikeoutOffset)
	return m
}

// varAdvance returns the advance (em) of g for a variation instance;
// ok=false falls back to the default advance.
func (f *sfntFace) varAdvance(g GlyphID) (float64, bool) {
	if f.vi == nil { // check vi first: vsh of a root face is set lazily
		return 0, false
	}
	vs := f.vsh
	if vs == nil {
		return 0, false
	}
	a, ok := vs.vf.AdvanceWidth(uint16(g), f.vi.norm)
	if !ok {
		return 0, false
	}
	return a / f.upem, true
}

// varGlyphPath writes the outline of g for a variation instance into p
// (y down, em units, same conventions as the sfnt path). It returns false
// (leaving p untouched) when the variable loader cannot produce the glyph,
// so the caller falls back to the default outline.
func (f *sfntFace) varGlyphPath(g GlyphID, p *gfx.Path) bool {
	if f.vi == nil {
		return false
	}
	vs := f.vsh
	if vs == nil || !vs.vf.HasGlyphVariations() {
		return false
	}
	gl, err := vs.vf.Glyph(uint16(g), f.vi.norm)
	if err != nil || len(gl.Points) > maxGlyphPts {
		return false
	}
	segs := gl.Segments()
	s := 1 / f.upem
	for _, sg := range segs {
		x0, y0 := sg.P[0].X*s, -sg.P[0].Y*s
		if !finite(x0) || !finite(y0) {
			return false
		}
		switch sg.Op {
		case otvar.SegMoveTo:
			p.Close()
			p.MoveTo(x0, y0)
		case otvar.SegLineTo:
			p.LineTo(x0, y0)
		case otvar.SegQuadTo:
			p.QuadTo(x0, y0, sg.P[1].X*s, -sg.P[1].Y*s)
		}
	}
	p.Close()
	return true
}

// Instance returns face with the font-variation-settings vars applied on
// top of the coordinates the face already has (e.g. the weight FontDB.Match
// selected). Synthetic-style wrappers and matched face lists are preserved
// (every listed face is instanced). Unknown axes are ignored and values
// are clamped to the axis ranges; non-variable faces are returned
// unchanged. Instances are cached, so equal requests return equal faces.
func Instance(face Face, vars []Variation) Face {
	if face == nil || len(vars) == 0 {
		return face
	}
	switch f := face.(type) {
	case *sfntFace:
		return f.withVariations(vars)
	case *synthFace:
		inner := Instance(f.Face, vars)
		if inner == f.Face {
			return f
		}
		return &synthFace{Face: inner, bold: f.bold, oblique: f.oblique, id: f.id}
	case *invisibleFace:
		inner := Instance(f.Face, vars)
		if inner == f.Face {
			return f
		}
		return &invisibleFace{Face: inner}
	case *segFace:
		return f // members are instanced when resolved to a run face
	case *MatchedFace:
		changed := false
		list := make([]Face, len(f.list))
		for i, lf := range f.list {
			list[i] = Instance(lf, vars)
			changed = changed || list[i] != lf
		}
		prim := f.primary
		if len(f.list) > 0 && f.primary == f.list[0] {
			prim = list[0]
		} else {
			prim = Instance(f.primary, vars)
		}
		if !changed && prim == f.primary {
			return f
		}
		m := *f
		m.list, m.primary = list, prim
		return &m
	}
	return face
}

// VariationAxes returns the variation axes of face (the primary face of a
// matched list), or nil if it is not a variable font.
func VariationAxes(face Face) []Axis {
	sf, ok := baseFace(face).(*sfntFace)
	if !ok {
		return nil
	}
	vs := sf.varData()
	if vs == nil {
		return nil
	}
	var out []Axis
	for _, a := range vs.vf.Axes() {
		out = append(out, Axis{Tag: a.Tag, Min: a.Min, Default: a.Default, Max: a.Max, Hidden: a.Hidden()})
	}
	return out
}

// NamedInstances returns the named instances of a variable face.
func NamedInstances(face Face) []NamedInstance {
	sf, ok := baseFace(face).(*sfntFace)
	if !ok {
		return nil
	}
	vs := sf.varData()
	if vs == nil {
		return nil
	}
	axes := vs.vf.Axes()
	var out []NamedInstance
	for _, ni := range vs.vf.NamedInstances() {
		var vals []Variation
		for i, a := range axes {
			if i < len(ni.Coords) {
				vals = append(vals, Variation{Tag: a.Tag, Value: ni.Coords[i]})
			}
		}
		out = append(out, NamedInstance{Values: vals})
	}
	return out
}

// VariationCoords returns the user coordinates of face's variation axes
// (nil for non-variable faces; axis defaults for the default instance).
func VariationCoords(face Face) []Variation {
	sf, ok := baseFace(face).(*sfntFace)
	if !ok {
		return nil
	}
	vs := sf.varData()
	if vs == nil {
		return nil
	}
	var out []Variation
	for i, a := range vs.vf.Axes() {
		v := a.Default
		if sf.vi != nil && i < len(sf.vi.user) {
			v = sf.vi.user[i]
		}
		out = append(out, Variation{Tag: a.Tag, Value: v})
	}
	return out
}

// ---- FontDB integration ----

// entryAxes summarizes the registered axes of a variable font for matching.
type entryAxes struct {
	wght, wdth, slnt, ital [2]float64 // min, max
	hasWght, hasWdth       bool
	hasSlnt, hasItal       bool
}

func entryAxesFrom(axes []otvar.Axis) *entryAxes {
	if len(axes) == 0 {
		return nil
	}
	ea := &entryAxes{}
	for _, a := range axes {
		r := [2]float64{a.Min, a.Max}
		switch a.Tag {
		case "wght":
			ea.wght, ea.hasWght = r, a.Max > a.Min
		case "wdth":
			ea.wdth, ea.hasWdth = r, a.Max > a.Min
		case "slnt":
			ea.slnt, ea.hasSlnt = r, a.Min < 0 // right-leaning angles are negative
		case "ital":
			ea.ital, ea.hasItal = r, a.Max >= 1 && a.Min <= 0
		}
	}
	if !ea.hasWght && !ea.hasWdth && !ea.hasSlnt && !ea.hasItal {
		return nil
	}
	return ea
}

// applyVarAxes records the axes of a system font (raw fvar table) on its
// index entry: the wght axis range becomes the entry's weight range and
// the wdth axis range its stretch range.
func (e *faceEntry) applyVarAxes(fvar []byte) {
	if fvar == nil {
		return
	}
	axes, _, err := otvar.ParseFvar(fvar)
	if err != nil {
		return
	}
	ea := entryAxesFrom(axes)
	if ea == nil {
		return
	}
	e.vax = ea
	if ea.hasWght {
		lo := int(math.Round(math.Max(1, math.Min(1000, ea.wght[0]))))
		hi := int(math.Round(math.Max(1, math.Min(1000, ea.wght[1]))))
		if lo <= hi {
			e.weight, e.wmax = lo, hi
		}
	}
	if ea.hasWdth {
		lo := int(math.Round(math.Max(1, math.Min(1000, ea.wdth[0]))))
		hi := int(math.Round(math.Max(1, math.Min(1000, ea.wdth[1]))))
		if lo <= hi {
			e.stretch, e.smax = lo, hi
		}
	}
}

// entryAxes returns the matching summary of a loaded face's axes.
func (f *sfntFace) entryAxes() *entryAxes {
	vs := f.varData()
	if vs == nil {
		return nil
	}
	return entryAxesFrom(vs.vf.Axes())
}

// entryHasStyle reports whether entry e can render style s natively
// (its own style, or through an ital/slnt axis).
func entryHasStyle(e *faceEntry, s Style) bool {
	if e.style == s {
		return true
	}
	if e.vax == nil || e.style != StyleNormal {
		return false
	}
	switch s {
	case StyleItalic:
		return e.vax.hasItal
	case StyleOblique:
		return e.vax.hasSlnt
	}
	return false
}

// obliqueAngle is the CSS default oblique angle; slnt uses negative values
// for right-leaning glyphs.
const obliqueAngle = 14

// varFaceFor returns the instance of a variable entry's face for the
// requested weight, stretch and style, and the synthesis still required.
func varFaceFor(e *faceEntry, f *sfntFace, weight int, style Style, stretch int, bold, obl bool) (Face, bool, bool) {
	ea := e.vax
	var vars []Variation
	if ea.hasWght {
		w := float64(clampRange(weight, e.weight, e.wmax))
		vars = append(vars, Variation{"wght", w})
		if w >= 600 {
			bold = false
		}
	}
	if ea.hasWdth {
		vars = append(vars, Variation{"wdth", float64(clampRange(stretch, e.stretch, e.smax))})
	}
	if style != StyleNormal && e.style == StyleNormal {
		switch {
		case ea.hasItal && (style == StyleItalic || !ea.hasSlnt):
			vars = append(vars, Variation{"ital", 1})
			obl = false
		case ea.hasSlnt:
			vars = append(vars, Variation{"slnt", -obliqueAngle})
			obl = false
		}
	}
	return f.withVariations(vars), bold, obl
}
