package ot

import (
	"sort"
	"sync"
)

// Limits for hostile fonts.
const (
	maxLookups       = 4096
	maxSubtables     = 4096
	maxNesting       = 16 // contextual lookup recursion depth
	maxContextLen    = 64 // glyphs matched by one rule (input+backtrack+lookahead)
	maxOpsFactor     = 64 // operations budget per buffer entry
	minOps           = 16384
	maxLenFactor     = 32 // buffer growth cap
	minMaxLen        = 8192
	maxFeatureTables = 2048
)

// Font holds the layout tables of one face. It is safe for concurrent use
// (the parsed state is immutable after construction); Shape uses a
// separate Buffer per call.
type Font struct {
	*tables
	coords   []float64 // normalized variation coordinates (nil = default)
	varStore func(outer, inner uint16, coords []float64) float64
}

type tables struct {
	gdef            data
	glyphClassDef   data
	markAttachDef   data
	markGlyphSets   data
	gdefVarStore    data
	gsub, gpos      *layoutTable
	morx            *morxTable // used when there is no GSUB (morx.go)
	planMu          sync.Mutex
	plans           map[planKey]*plan
	hasGlyphClasses bool
	propsOnce       sync.Once
	props           []uint16 // cached GDEF glyph properties by glyph ID
}

type layoutTable struct {
	d         data
	scripts   data
	features  data
	lookups   []lookup
	featVar   data
	isGPOS    bool
	once      sync.Once
	lookupLst data
}

type lookup struct {
	typ     int
	flag    uint16
	markSet int
	subs    []data
	subDig  []digest // per subtable, parallel to subs
	digest  digest
	reverse bool
}

// lookup flags
const (
	lfRightToLeft       = 0x0001
	lfIgnoreBase        = 0x0002
	lfIgnoreLigatures   = 0x0004
	lfIgnoreMarks       = 0x0008
	lfIgnoreFlags       = 0x000E
	lfUseMarkFilterSet  = 0x0010
	lfMarkAttachTypeMsk = 0xFF00
)

// New parses the layout tables (any may be nil). Malformed tables are
// treated as absent.
func New(gdef, gsub, gpos []byte) *Font {
	t := &tables{plans: map[planKey]*plan{}}
	func() {
		defer func() {
			if recover() != nil {
				t.gdef = nil
			}
		}()
		g := data(gdef)
		if g.u16(0) == 1 {
			t.gdef = g
			t.glyphClassDef = g.sub16(4)
			t.markAttachDef = g.sub16(10)
			minor := g.u16(2)
			if minor >= 2 {
				t.markGlyphSets = g.sub16(12)
			}
			if minor >= 3 {
				t.gdefVarStore = g.sub32(14)
			}
			t.hasGlyphClasses = t.glyphClassDef != nil
		}
	}()
	t.gsub = newLayoutTable(gsub, false)
	t.gpos = newLayoutTable(gpos, true)
	return &Font{tables: t}
}

// WithVariations returns a Font sharing f's tables with variation
// coordinates (normalized, axis order) and an ItemVariationStore lookup
// for the GDEF variation store (used by Device/VariationIndex tables).
func (f *Font) WithVariations(coords []float64, store func(outer, inner uint16, coords []float64) float64) *Font {
	nf := *f
	nf.coords = coords
	nf.varStore = store
	return &nf
}

// GDEFVarStore returns the raw ItemVariationStore of GDEF (nil if none).
func (f *Font) GDEFVarStore() []byte { return f.gdefVarStore }

// HasGSUB / HasGPOS report whether the tables are present.
func (f *Font) HasGSUB() bool { return f.gsub != nil }
func (f *Font) HasGPOS() bool { return f.gpos != nil }

func newLayoutTable(b []byte, gpos bool) (lt *layoutTable) {
	defer func() {
		if recover() != nil {
			lt = nil
		}
	}()
	d := data(b)
	if d.u16(0) != 1 || len(d) < 10 {
		return nil
	}
	lt = &layoutTable{d: d, isGPOS: gpos}
	lt.scripts = d.sub16(4)
	lt.features = d.sub16(6)
	lt.lookupLst = d.sub16(8)
	if d.u16(2) >= 1 {
		lt.featVar = d.sub32(10)
	}
	return lt
}

// init parses lookup headers and digests once.
func (lt *layoutTable) init() {
	lt.once.Do(func() {
		defer func() { recover() }()
		ll := lt.lookupLst
		n := ll.u16(0)
		if n > maxLookups {
			n = maxLookups
		}
		lt.lookups = make([]lookup, n)
		total := 0
		budget := digestBudget
		for i := 0; i < n; i++ {
			l := ll.sub16(2 + 2*i)
			lk := &lt.lookups[i]
			lk.typ = l.u16(0)
			lk.flag = uint16(l.u16(2))
			ns := l.u16(4)
			if lk.flag&lfUseMarkFilterSet != 0 {
				lk.markSet = l.u16(6 + 2*ns)
			}
			extType := 7
			if lt.isGPOS {
				extType = 9
			}
			for s := 0; s < ns && total < maxSubtables*4; s++ {
				st := l.sub16(6 + 2*s)
				if st == nil {
					continue
				}
				typ := lk.typ
				if typ == extType {
					if st.u16(0) != 1 {
						continue
					}
					typ = st.u16(2)
					st = st.sub32(4)
					if st == nil || typ == extType {
						continue
					}
					if lk.typ == extType || len(lk.subs) == 0 {
						lk.typ = typ
					}
					if typ != lk.typ {
						continue // mixed extension types are invalid
					}
				}
				lk.subs = append(lk.subs, st)
				total++
			}
			if lk.typ == extType {
				lk.subs = nil
			}
			lk.reverse = !lt.isGPOS && lk.typ == 8
			lk.subDig = make([]digest, len(lk.subs))
			for i, st := range lk.subs {
				lk.subDig[i] = subtableDigest(lt.isGPOS, lk.typ, st, &budget)
				lk.digest.union(lk.subDig[i])
			}
		}
	})
}

// subtableDigest returns the set of glyphs a subtable can start matching at.
func subtableDigest(gpos bool, typ int, st data, budget *int) digest {
	var d digest
	cov := func(off int) { d.addCoverage(st.sub16(off), budget) }
	format := st.u16(0)
	if gpos {
		switch typ {
		case 1, 2, 3, 4, 5, 6:
			cov(2)
		case 7, 8:
			return contextDigest(st, typ == 8, budget)
		default:
			return fullDigest()
		}
		return d
	}
	switch typ {
	case 1, 2, 3, 4:
		cov(2)
	case 5, 6:
		return contextDigest(st, typ == 6, budget)
	case 8:
		cov(2)
	default:
		return fullDigest()
	}
	_ = format
	return d
}

func contextDigest(st data, chain bool, budget *int) digest {
	var d digest
	switch st.u16(0) {
	case 1, 2:
		d.addCoverage(st.sub16(2), budget)
	case 3:
		if !chain {
			// GlyphCount, SeqLookupCount, coverage offsets
			if st.u16(2) > 0 {
				d.addCoverage(st.sub16(6), budget)
			}
		} else {
			bc := st.u16(2)
			ic := st.u16(4 + 2*bc)
			if ic > 0 {
				d.addCoverage(st.sub16(6+2*bc), budget)
			}
		}
	default:
		return fullDigest()
	}
	return d
}

// glyphClass returns the GDEF glyph class (0 if unknown).
func (f *Font) glyphClass(g uint16) int { return classOf(f.glyphClassDef, g) }

// glyphPropsFor returns the GDEF properties of g.
func (f *Font) glyphPropsFor(g uint16) uint16 {
	f.propsOnce.Do(f.buildProps)
	if int(g) < len(f.props) {
		return f.props[g]
	}
	return 0
}

// buildProps precomputes glyph properties for all glyphs the class
// definitions mention.
func (f *Font) buildProps() {
	defer func() { recover() }()
	maxG := 0
	forEachClass(f.glyphClassDef, func(g, c int) {
		if c != 0 && g > maxG {
			maxG = g
		}
	})
	props := make([]uint16, maxG+1)
	for g := range props {
		props[g] = f.computeProps(uint16(g))
	}
	f.props = props
}

// forEachClass calls fn for each glyph with a class in ClassDef c.
func forEachClass(c data, fn func(g, cls int)) {
	switch c.u16(0) {
	case 1:
		start, n := c.u16(2), c.u16(4)
		for i := 0; i < n && c.has(6+2*i, 2) && start+i < 65536; i++ {
			fn(start+i, c.u16(6+2*i))
		}
	case 2:
		n := c.u16(2)
		cnt := 0
		for i := 0; i < n && c.has(4+6*i, 6); i++ {
			s, e, cl := c.u16(4+6*i), c.u16(6+6*i), c.u16(8+6*i)
			for g := s; g <= e && cnt < 1<<17; g++ {
				fn(g, cl)
				cnt++
			}
		}
	}
}

func (f *Font) computeProps(g uint16) uint16 {
	switch f.glyphClass(g) {
	case 1:
		return gpBase
	case 2:
		return gpLigature
	case 3:
		mc := classOf(f.markAttachDef, g)
		return gpMark | uint16(mc&0xFF)<<8
	}
	return 0
}

func (f *Font) inMarkSet(set int, g uint16) bool {
	ms := f.markGlyphSets
	if ms.u16(0) != 1 || set >= ms.u16(2) {
		return false
	}
	return coverageIndex(ms.sub32(4+4*set), g) >= 0
}

// ---- script / language / feature selection ----

// langSys returns the LangSys table for script tags (tried in order) and
// language tags, and the chosen script tag.
func (lt *layoutTable) langSys(scriptTags []Tag, langTags []Tag) (data, Tag, bool) {
	if lt == nil {
		return nil, 0, false
	}
	sl := lt.scripts
	n := sl.u16(0)
	find := func(tag Tag) data {
		lo, hi := 0, n
		for lo < hi {
			m := (lo + hi) / 2
			t := sl.tag(2 + 6*m)
			switch {
			case t < tag:
				lo = m + 1
			case t > tag:
				hi = m
			default:
				return sl.sub16(2 + 6*m + 4)
			}
		}
		// tolerate unsorted lists
		for i := 0; i < n && i < 1024; i++ {
			if sl.tag(2+6*i) == tag {
				return sl.sub16(2 + 6*i + 4)
			}
		}
		return nil
	}
	var script data
	var chosen Tag
	found := false
	for _, t := range scriptTags {
		if s := find(t); s != nil {
			script, chosen, found = s, t, true
			break
		}
	}
	if script == nil {
		for _, t := range []Tag{MakeTag("DFLT"), MakeTag("dflt"), MakeTag("latn")} {
			if s := find(t); s != nil {
				script, chosen = s, t
				break
			}
		}
	}
	if script == nil {
		return nil, 0, false
	}
	nl := script.u16(2)
	for _, lang := range langTags {
		for i := 0; i < nl && i < 1024; i++ {
			if script.tag(4+6*i) == lang {
				if ls := script.sub16(4 + 6*i + 4); ls != nil {
					return ls, chosen, found
				}
			}
		}
	}
	if ls := script.sub16(0); ls != nil {
		return ls, chosen, found
	}
	// some fonts only have a dflt language entry
	for i := 0; i < nl && i < 1024; i++ {
		if script.tag(4+6*i) == MakeTag("dflt") {
			return script.sub16(4 + 6*i + 4), chosen, found
		}
	}
	return nil, chosen, found
}

// featureLookups returns the lookup indices of feature tag in langSys
// (required feature included when tag matches it), with feature
// variations applied.
func (lt *layoutTable) featureLookups(ls data, tag Tag, coords []float64) ([]int, bool) {
	if lt == nil || ls == nil {
		return nil, false
	}
	fl := lt.features
	nf := fl.u16(0)
	var out []int
	found := false
	seenFeat := map[int]struct{}{}
	seenLookup := map[int]struct{}{}
	add := func(fi int) {
		if fi >= nf {
			return
		}
		if _, dup := seenFeat[fi]; dup {
			return
		}
		seenFeat[fi] = struct{}{}
		if fl.tag(2+6*fi) != tag {
			return
		}
		ft := lt.featureTable(fi, coords)
		found = true
		n := ft.u16(2)
		for k := 0; k < n && k < maxLookups && len(out) < maxLookups; k++ {
			li := ft.u16(4 + 2*k)
			if _, dup := seenLookup[li]; !dup {
				seenLookup[li] = struct{}{}
				out = append(out, li)
			}
		}
	}
	if req := ls.u16(2); req != 0xFFFF {
		add(req)
	}
	n := ls.u16(4)
	for i := 0; i < n && i < maxFeatureTables; i++ {
		add(ls.u16(6 + 2*i))
	}
	sort.Ints(out)
	// dedupe
	w := 0
	for i, v := range out {
		if i == 0 || v != out[w-1] {
			out[w] = v
			w++
		}
	}
	return out[:w], found
}

// requiredFeatureTag returns the tag of the required feature (0 if none).
func (lt *layoutTable) requiredFeatureTag(ls data) Tag {
	if lt == nil || ls == nil {
		return 0
	}
	req := ls.u16(2)
	if req == 0xFFFF || req >= lt.features.u16(0) {
		return 0
	}
	return lt.features.tag(2 + 6*req)
}

// featureTable returns feature fi's table, substituted by FeatureVariations
// when a condition set matches coords.
func (lt *layoutTable) featureTable(fi int, coords []float64) data {
	fl := lt.features
	ft := fl.sub16(2 + 6*fi + 4)
	if lt.featVar == nil || len(coords) == 0 {
		return ft
	}
	fv := lt.featVar
	n := int(fv.u32(4))
	if n > 1024 {
		n = 1024
	}
	for i := 0; i < n; i++ {
		rec := 8 + 8*i
		cs := fv.sub32(rec)
		if !conditionsMatch(cs, coords) {
			continue
		}
		fts := fv.sub32(rec + 4)
		ns := fts.u16(4)
		for k := 0; k < ns && k < 1024; k++ {
			if fts.u16(6+6*k) == fi {
				if alt := fts.sub32(6 + 6*k + 2); alt != nil {
					return alt
				}
			}
		}
		return ft
	}
	return ft
}

func conditionsMatch(cs data, coords []float64) bool {
	if cs == nil {
		return false
	}
	n := cs.u16(0)
	for i := 0; i < n && i < 64; i++ {
		c := cs.sub32(2 + 4*i)
		if c.u16(0) != 1 {
			return false
		}
		axis := c.u16(2)
		lo := float64(c.i16(4)) / 16384
		hi := float64(c.i16(6)) / 16384
		v := 0.0
		if axis < len(coords) {
			v = coords[axis]
		}
		if v < lo || v > hi {
			return false
		}
	}
	return true
}

// HasFeature reports whether the font has feature tag for the script.
func (f *Font) HasFeature(gpos bool, script Script, tag string) bool {
	lt := f.gsub
	if gpos {
		lt = f.gpos
	}
	ls, _, _ := lt.langSys(scriptTags(script), nil)
	_, ok := lt.featureLookups(ls, MakeTag(tag), f.coords)
	return ok
}
