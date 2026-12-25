// Derived from HarfBuzz, MIT; see THIRD_PARTY_NOTICES.md.

package ot

import (
	"sync"
	"sync/atomic"
)

// Indic shaper (Devanagari, Bengali, Gurmukhi, Gujarati, Oriya, Tamil,
// Telugu, Kannada, Malayalam), following HarfBuzz hb-ot-shaper-indic and
// the Microsoft OpenType Indic specifications: syllable segmentation,
// base consonant detection, reph and pre-base matra reordering, and the
// basic (nukt, akhn, rphf, rkrf, pref, blwf, abvf, half, pstf, vatu,
// cjct) and presentation (init, pres, abvs, blws, psts, haln) features.

// categories
const (
	icX = iota
	icC
	icV
	icN
	icH
	icZWNJ
	icZWJ
	icM
	icSM
	icA            = 10
	icPlaceholder  = 11
	icDottedCircle = 12
	icRS           = 13
	icRepha        = 15
	icRa           = 16
	icCM           = 17
	icSymbol       = 18
	icCS           = 19
	// Khmer / Myanmar extras
	icVAbv = 20 + iota - 15
	icVBlw
	icVPre
	icVPst
	icRobatic
	icXgroup
	icYgroup
	icMR // Myanmar medial ra
	icMW
	icMY
	icMH
	icAs // asat
	icD0 // digit zero
	icD  // digits
	icGB // generic base
	icMPst
	icPT // pwo/tone
	icVS
	icML
)

// positions
const (
	posStart = iota
	posRaToBecomeReph
	posPreM
	posPreC
	posBaseC
	posAfterMain
	posAboveC
	posBeforeSub
	posBelowC
	posAfterSub
	posBeforePost
	posPostC
	posAfterPost
	posFinalC
	posSMVD
	posEnd
)

// Indic_Syllabic_Category values (gen_ucd.go inscNames order)
const (
	inscOther = iota
	inscAvagraha
	inscBindu
	inscBrahmiJoiningNumber
	inscCantillationMark
	inscConsonant
	inscConsonantDead
	inscConsonantFinal
	inscConsonantHeadLetter
	inscConsonantInitialPostfixed
	inscConsonantKiller
	inscConsonantMedial
	inscConsonantPlaceholder
	inscConsonantPrecedingRepha
	inscConsonantPrefixed
	inscConsonantSubjoined
	inscConsonantSucceedingRepha
	inscConsonantWithStacker
	inscGeminationMark
	inscInvisibleStacker
	inscJoiner
	inscModifyingLetter
	inscNonJoiner
	inscNukta
	inscNumber
	inscNumberJoiner
	inscPureKiller
	inscRegisterShifter
	inscSyllableModifier
	inscToneLetter
	inscToneMark
	inscVirama
	inscVisarga
	inscVowel
	inscVowelDependent
	inscVowelIndependent
	inscReorderingKiller
)

// Indic_Positional_Category values (gen_ucd.go inpcNames order)
const (
	inpcNA = iota
	inpcBottom
	inpcBottomAndLeft
	inpcBottomAndRight
	inpcLeft
	inpcLeftAndRight
	inpcOverstruck
	inpcRight
	inpcTop
	inpcTopAndBottom
	inpcTopAndBottomAndLeft
	inpcTopAndBottomAndRight
	inpcTopAndLeft
	inpcTopAndLeftAndRight
	inpcTopAndRight
	inpcVisualOrderLeft
)

func insc(r rune) uint8 { return lookupRng(inscTable, r) }
func inpc(r rune) uint8 { return lookupRng(inpcTable, r) }

func isRa(r rune) bool {
	switch r {
	case 0x0930, 0x09B0, 0x09F0, 0x0A30, 0x0AB0, 0x0B30, 0x0BB0, 0x0C30, 0x0CB0, 0x0D30, 0x0DBB, 0x179A:
		return true
	}
	return false
}

// indicCategory returns the shaping category of r.
func indicCategory(r rune) uint8 {
	switch r {
	case 0x200C:
		return icZWNJ
	case 0x200D:
		return icZWJ
	case 0x25CC:
		return icDottedCircle
	case 0x00A0, 0x00D7, 0x2012, 0x2013, 0x2014, 0x2015, 0x2022, 0x25FB, 0x25FC, 0x25FD, 0x25FE:
		return icPlaceholder
	case 0x0951, 0x0952, 0x0953, 0x0954:
		return icA
	case 0x0A71: // Gurmukhi addak
		return icSM
	case 0x0B83: // Tamil aytham
		return icSM
	}
	switch insc(r) {
	case inscConsonant, inscConsonantDead, inscConsonantHeadLetter, inscConsonantSubjoined, inscConsonantFinal:
		if isRa(r) {
			return icRa
		}
		return icC
	case inscConsonantMedial:
		return icCM
	case inscConsonantPlaceholder, inscNumber:
		return icPlaceholder
	case inscConsonantPrecedingRepha:
		return icRepha
	case inscConsonantWithStacker:
		return icCS
	case inscVowelIndependent, inscVowel:
		return icV
	case inscVowelDependent:
		return icM
	case inscNukta:
		return icN
	case inscVirama, inscInvisibleStacker, inscPureKiller:
		return icH
	case inscBindu, inscVisarga, inscSyllableModifier, inscGeminationMark:
		return icSM
	case inscAvagraha:
		return icSymbol
	case inscCantillationMark, inscToneMark:
		return icA
	case inscRegisterShifter:
		return icRS
	case inscJoiner:
		return icZWJ
	case inscNonJoiner:
		return icZWNJ
	}
	return icX
}

func isIndicConsonantCat(c uint8) bool {
	switch c {
	case icC, icCS, icRa, icCM, icV, icPlaceholder, icDottedCircle:
		return true
	}
	return false
}

type indicCfg struct {
	virama   rune
	rephPos  uint8
	rephMode int // 0 implicit, 1 explicit, 2 log repha
	blwfPre  bool
}

var indicConfigs = map[Script]indicCfg{
	"Deva": {0x094D, posBeforePost, 0, true},
	"Beng": {0x09CD, posAfterSub, 0, true},
	"Guru": {0x0A4D, posBeforeSub, 0, true},
	"Gujr": {0x0ACD, posBeforePost, 0, true},
	"Orya": {0x0B4D, posAfterMain, 0, true},
	"Taml": {0x0BCD, posAfterPost, 0, true},
	"Telu": {0x0C4D, posAfterPost, 1, false},
	"Knda": {0x0CCD, posAfterPost, 0, false},
	"Mlym": {0x0D4D, posAfterMain, 2, true},
}

// matraPosition maps a dependent vowel to its reordering position.
func matraPosition(s Script, r rune, ip uint8) uint8 {
	switch ip {
	case inpcLeft, inpcVisualOrderLeft, inpcTopAndLeft, inpcBottomAndLeft, inpcTopAndBottomAndLeft, inpcLeftAndRight, inpcTopAndLeftAndRight:
		return posPreM
	case inpcRight, inpcTopAndRight, inpcBottomAndRight, inpcTopAndBottomAndRight:
		switch s {
		case "Deva":
			return posAfterSub
		case "Telu":
			if r <= 0x0C42 {
				return posBeforeSub
			}
			return posAfterSub
		case "Knda":
			if r < 0x0CC3 || r > 0x0CD6 {
				return posBeforeSub
			}
			return posAfterSub
		}
		return posAfterPost
	case inpcTop, inpcTopAndBottom:
		switch s {
		case "Guru":
			return posAfterPost
		case "Orya":
			return posAfterMain
		case "Telu", "Knda":
			return posBeforeSub
		}
		return posAfterSub
	case inpcBottom:
		switch s {
		case "Guru", "Gujr", "Taml", "Mlym":
			return posAfterPost
		case "Telu", "Knda":
			return posBeforeSub
		}
		return posAfterSub
	}
	return posEnd
}

const (
	ifNukt = iota
	ifAkhn
	ifRphf
	ifRkrf
	ifPref
	ifBlwf
	ifAbvf
	ifHalf
	ifPstf
	ifVatu
	ifCjct
	ifInit
	ifPres
	ifAbvs
	ifBlws
	ifPsts
	ifHaln
	ifCount
	ifBasicCount = ifCjct + 1
)

var indicFeatureTags = [ifCount]string{"nukt", "akhn", "rphf", "rkrf", "pref", "blwf", "abvf", "half", "pstf", "vatu", "cjct", "init", "pres", "abvs", "blws", "psts", "haln"}

// global (applied to all glyphs) vs. masked features
var indicFeatureGlobal = [ifCount]bool{ifNukt: true, ifAkhn: true, ifRkrf: true, ifVatu: true, ifCjct: true, ifPres: true, ifAbvs: true, ifBlws: true, ifPsts: true, ifHaln: true}

type indicData struct {
	cfg         indicCfg
	oldSpec     bool
	viramaGlyph atomic.Uint32
	masks       [ifCount]uint32
	lookups     [ifCount][]int
	consPos     sync.Map // glyph -> uint8 position
}

var indicShaper = &shaperDef{
	name:            "indic",
	normMode:        normComposedNoShortCircuit,
	reorderMarks:    true,
	zeroMarks:       zeroMarksNone,
	collect:         indicCollect,
	override:        func(m *mapBuilder, p *plan) { m.disable("liga") },
	dataCreate:      indicDataCreate,
	setupMasks:      indicSetupMasks,
	mustDecomposeFn: indicMustDecompose,
	compose:         indicCompose,
}

func indicMustDecompose(r rune) bool {
	switch r {
	case 0x0931, 0x09DC, 0x09DD, 0x0B94:
		return false
	}
	return r >= 0x0900 && r <= 0x0DFF && decompose(r) != nil
}

func indicCompose(sc *shapeCtx, a, b rune) rune {
	if IsMark(a) {
		return 0
	}
	if a == 0x09AF && b == 0x09BC {
		return 0x09DF
	}
	return compose(a, b)
}

func indicCollect(m *mapBuilder, p *plan) {
	m.addGSUBPause(nil) // syllables are set up in setupMasks
	m.enable("locl", fPerSyllable)
	m.enable("ccmp", fPerSyllable)
	m.addGSUBPause(indicInitialReordering)
	for i := 0; i < ifBasicCount; i++ {
		fl := fManualJoiners | fPerSyllable
		if indicFeatureGlobal[i] {
			m.enable(indicFeatureTags[i], fl)
		} else {
			m.add(indicFeatureTags[i], 1, fl)
		}
		m.addGSUBPause(nil)
	}
	m.addGSUBPause(indicFinalReordering)
	for i := ifBasicCount; i < ifCount; i++ {
		fl := fManualJoiners | fPerSyllable
		if indicFeatureGlobal[i] {
			m.enable(indicFeatureTags[i], fl)
		} else {
			m.add(indicFeatureTags[i], 1, fl)
		}
	}
}

func indicDataCreate(f *Font, p *plan) any {
	d := &indicData{cfg: indicConfigs[p.key.script]}
	t := p.scriptTag[0].String()
	d.oldSpec = len(t) == 4 && t[3] != '2' && t != "DFLT" && t != "dflt"
	if d.oldSpec && p.key.script != "Mlym" {
		// old-spec fonts expect pre-base forms not to get blwf
		d.cfg.blwfPre = false
	}
	for i := 0; i < ifCount; i++ {
		d.masks[i] = p.mask(indicFeatureTags[i])
		d.lookups[i] = f.featureLookupIndices(p, indicFeatureTags[i])
	}
	return d
}

// consonantPosition determines from the font whether consonant glyph g
// takes a below-base, post-base or pre-base-reordering form.
func (d *indicData) consonantPosition(f *Font, g uint16) uint8 {
	if v, ok := d.consPos.Load(g); ok {
		return v.(uint8)
	}
	pos := uint8(posBaseC)
	if v := uint16(d.viramaGlyph.Load()); v != 0 {
		switch {
		case f.wouldSubstitute(d.lookups[ifBlwf], v, g) || f.wouldSubstitute(d.lookups[ifBlwf], g, v) ||
			f.wouldSubstitute(d.lookups[ifVatu], v, g) || f.wouldSubstitute(d.lookups[ifVatu], g, v):
			pos = posBelowC
		case f.wouldSubstitute(d.lookups[ifPstf], v, g) || f.wouldSubstitute(d.lookups[ifPstf], g, v):
			pos = posPostC
		case f.wouldSubstitute(d.lookups[ifPref], v, g) || f.wouldSubstitute(d.lookups[ifPref], g, v):
			pos = posPostC
		}
	}
	d.consPos.Store(g, pos)
	return pos
}

// syllable types
const (
	sylConsonant = iota
	sylVowel
	sylStandalone
	sylSymbol
	sylBroken
	sylNonIndic
)

// indicParser segments a category sequence into syllables.
type indicParser struct {
	cat []uint8
}

func (p *indicParser) at(i int) uint8 {
	if i < 0 || i >= len(p.cat) {
		return 0xFF
	}
	return p.cat[i]
}

func (p *indicParser) isZ(i int) bool { c := p.at(i); return c == icZWJ || c == icZWNJ }

// n = (ZWNJ? RS)? (N N?)?
func (p *indicParser) n(i int) int {
	if p.at(i) == icZWNJ && p.at(i+1) == icRS {
		i += 2
	} else if p.at(i) == icRS {
		i++
	}
	if p.at(i) == icN {
		i++
		if p.at(i) == icN {
			i++
		}
	}
	return i
}

// cn = c ZWJ? n?
func (p *indicParser) cn(i int) int {
	if c := p.at(i); c != icC && c != icRa {
		return -1
	}
	i++
	if p.at(i) == icZWJ {
		i++
	}
	return p.n(i)
}

// halant_group = z? H (ZWJ N?)?
func (p *indicParser) halantGroup(i int) int {
	if p.isZ(i) {
		i++
	}
	if p.at(i) != icH {
		return -1
	}
	i++
	if p.at(i) == icZWJ {
		i++
		if p.at(i) == icN {
			i++
		}
	}
	return i
}

func (p *indicParser) finalHalantGroup(i int) int {
	if p.at(i) == icH && p.at(i+1) == icZWNJ {
		return i + 2
	}
	return p.halantGroup(i)
}

// matra_group = z* M N? (H)?
func (p *indicParser) matraGroup(i int) int {
	for p.isZ(i) {
		i++
	}
	if p.at(i) != icM {
		return -1
	}
	i++
	if p.at(i) == icN {
		i++
	}
	if p.at(i) == icH {
		i++
	}
	return i
}

// syllable_tail = (z? SM SM? ZWNJ?)? A*
func (p *indicParser) tail(i int) int {
	k := i
	if p.isZ(k) {
		k++
	}
	if p.at(k) == icSM {
		k++
		if p.at(k) == icSM {
			k++
		}
		if p.at(k) == icZWNJ {
			k++
		}
		i = k
	}
	for p.at(i) == icA {
		i++
	}
	return i
}

func (p *indicParser) complexTail(i int) int {
	for {
		k := p.halantGroup(i)
		if k < 0 {
			break
		}
		k2 := p.cn(k)
		if k2 < 0 {
			break
		}
		i = k2
	}
	if p.at(i) == icCM {
		i++
	}
	if k := p.finalHalantGroup(i); k >= 0 {
		i = k
	} else {
		for {
			k := p.matraGroup(i)
			if k < 0 {
				break
			}
			i = k
		}
	}
	return p.tail(i)
}

// syllable returns the end and type of the syllable starting at i.
func (p *indicParser) syllable(i int) (int, int) {
	best, typ := i+1, sylNonIndic
	try := func(end, t int) {
		if end > best || (end == best && typ == sylNonIndic && end > i) {
			best, typ = end, t
		}
	}
	// consonant syllable: (Repha|CS)? cn complex_syllable_tail
	j := i
	if c := p.at(j); c == icRepha || c == icCS {
		j++
	}
	if k := p.cn(j); k >= 0 {
		try(p.complexTail(k), sylConsonant)
	}
	// vowel syllable: reph? V n? (ZWJ | complex_syllable_tail)
	j = i
	if p.at(j) == icRa && p.at(j+1) == icH {
		j += 2
	} else if p.at(j) == icRepha {
		j++
	}
	if p.at(j) == icV {
		k := p.n(j + 1)
		if p.at(k) == icZWJ {
			try(k+1, sylVowel)
		} else {
			try(p.complexTail(k), sylVowel)
		}
	}
	// standalone: ((Repha|CS)? PLACEHOLDER | reph? DOTTEDCIRCLE) n? complex_tail
	j = i
	if c := p.at(j); c == icRepha || c == icCS {
		j++
	}
	if p.at(j) == icPlaceholder {
		try(p.complexTail(p.n(j+1)), sylStandalone)
	}
	j = i
	if p.at(j) == icRa && p.at(j+1) == icH {
		j += 2
	} else if p.at(j) == icRepha {
		j++
	}
	if p.at(j) == icDottedCircle {
		try(p.complexTail(p.n(j+1)), sylStandalone)
	}
	// symbol cluster
	if p.at(i) == icSymbol {
		k := i + 1
		if p.at(k) == icN {
			k++
		}
		try(p.tail(k), sylSymbol)
	}
	// broken cluster: reph? n? complex_syllable_tail
	j = i
	if p.at(j) == icRa && p.at(j+1) == icH {
		j += 2
	} else if p.at(j) == icRepha {
		j++
	}
	if k := p.complexTail(p.n(j)); k > i && typ == sylNonIndic {
		c := p.at(i)
		if c == icN || c == icH || c == icM || c == icSM || c == icA || c == icZWJ || c == icZWNJ || c == icRS || c == icCM || c == icRepha {
			try(k, sylBroken)
		}
	}
	return best, typ
}

func indicSetupMasks(sc *shapeCtx) {
	buf := sc.buf
	d := sc.plan.shaperData.(*indicData)
	if d.viramaGlyph.Load() == 0 && d.cfg.virama != 0 {
		if g, ok := sc.ff.NominalGlyph(d.cfg.virama); ok {
			d.viramaGlyph.Store(uint32(g))
		}
	}
	for i := range buf.Info {
		g := &buf.Info[i]
		g.cat = indicCategory(g.Codepoint)
		g.pos = posEnd
		switch {
		case isIndicConsonantCat(g.cat):
			g.pos = posBaseC
		case g.cat == icM:
			g.pos = matraPosition(sc.script, g.Codepoint, inpc(g.Codepoint))
		case g.cat == icSM || g.cat == icA:
			g.pos = posSMVD
		}
		if g.Codepoint == 0x0B01 {
			g.pos = posBeforeSub
		}
	}
	findSyllables(sc, func(p *indicParser, i int) (int, int) { return p.syllable(i) }, sylBroken, icDottedCircle, posBaseC)
}

// findSyllables segments the buffer into syllables (syllable byte =
// serial<<4 | type), inserting dotted circles before broken clusters.
func findSyllables(sc *shapeCtx, next func(p *indicParser, i int) (int, int), brokenType int, dcCat, dcPos uint8) {
	buf := sc.buf
	cats := make([]uint8, len(buf.Info))
	for i := range buf.Info {
		cats[i] = buf.Info[i].cat
	}
	p := &indicParser{cat: cats}
	serial := uint8(1)
	var dc uint16
	hasDC := false
	if g, ok := sc.ff.NominalGlyph(0x25CC); ok {
		dc, hasDC = g, true
	}
	var out []GlyphInfo
	inserted := false
	for i := 0; i < len(cats); {
		end, typ := next(p, i)
		if end <= i {
			end = i + 1
		}
		if end-i > 128 {
			end = i + 128
		}
		syl := serial<<4 | uint8(typ)
		if typ == brokenType && hasDC && !inserted {
			out = append([]GlyphInfo(nil), buf.Info[:i]...)
			inserted = true
		} else if inserted {
			// nothing
		}
		if inserted {
			if typ == brokenType && hasDC {
				// keep a leading reph (Ra,H / Repha) before the dotted circle
				k := i
				if cats[k] == icRepha {
					out = append(out, buf.Info[k])
					k++
				} else if k+1 < end && cats[k] == icRa && cats[k+1] == icH {
					out = append(out, buf.Info[k], buf.Info[k+1])
					k += 2
				}
				d := buf.Info[i]
				d.Codepoint = 0x25CC
				d.Glyph = dc
				setCharProps(&d)
				d.cat = dcCat
				d.pos = dcPos
				out = append(out, d)
				for ; k < end; k++ {
					out = append(out, buf.Info[k])
				}
				for x := len(out) - (end - i) - 1; x < len(out); x++ {
					out[x].syllable = serial<<4 | sylStandalone
				}
			} else {
				for k := i; k < end; k++ {
					g := buf.Info[k]
					g.syllable = syl
					out = append(out, g)
				}
			}
		} else {
			for k := i; k < end; k++ {
				buf.Info[k].syllable = syl
			}
		}
		serial++
		if serial == 16 {
			serial = 1
		}
		i = end
	}
	if inserted {
		buf.Info = out
	}
}

func sylType(g *GlyphInfo) int { return int(g.syllable & 0x0F) }

// forEachSyllable calls fn for each syllable range.
func forEachSyllable(buf *Buffer, fn func(start, end int)) {
	info := buf.Info
	for start := 0; start < len(info); {
		end := start + 1
		for end < len(info) && info[end].syllable == info[start].syllable {
			end++
		}
		fn(start, end)
		start = end
	}
}

func indicInitialReordering(sc *shapeCtx) {
	d := sc.plan.shaperData.(*indicData)
	forEachSyllable(sc.buf, func(start, end int) {
		switch sylType(&sc.buf.Info[start]) {
		case sylConsonant, sylVowel, sylStandalone, sylBroken:
			indicReorderConsonantSyllable(sc, d, start, end)
		}
	})
}

func indicReorderConsonantSyllable(sc *shapeCtx, d *indicData, start, end int) {
	buf := sc.buf
	info := buf.Info
	f := sc.f
	// consonant positions from the font
	for i := start; i < end; i++ {
		if info[i].pos == posBaseC && (info[i].cat == icC || info[i].cat == icRa || info[i].cat == icCS) {
			info[i].pos = d.consonantPosition(f, info[i].Glyph)
		}
	}
	base := end
	hasReph := false
	limit := start
	// reph: Ra,H at the start, not followed by ZWJ
	if d.masks[ifRphf] != 0 && start+3 <= end {
		if (d.cfg.rephMode == 0 && !(info[start+2].cat == icZWJ)) || (d.cfg.rephMode == 1 && info[start+2].cat == icZWJ) {
			if info[start].cat == icRa && info[start+1].cat == icH {
				gl := []uint16{info[start].Glyph, info[start+1].Glyph}
				if d.cfg.rephMode == 1 {
					gl = append(gl, info[start+2].Glyph)
				}
				if f.wouldSubstitute(d.lookups[ifRphf], gl...) {
					limit += 2
					for limit < end && (info[limit].cat == icZWJ || info[limit].cat == icZWNJ) {
						limit++
					}
					base = start
					hasReph = true
				}
			}
		}
	} else if d.cfg.rephMode == 2 && info[start].cat == icRepha {
		limit++
		for limit < end && (info[limit].cat == icZWJ || info[limit].cat == icZWNJ) {
			limit++
		}
		base = start
		hasReph = true
	}
	// base consonant: last consonant not in below/post form
	{
		i := end
		seenBelow := false
		for i > limit {
			i--
			if isIndicConsonantCat(info[i].cat) {
				if info[i].pos != posBelowC && (info[i].pos != posPostC || seenBelow) {
					base = i
					break
				}
				if info[i].pos == posBelowC {
					seenBelow = true
				}
				base = i
			} else if start < i && info[i].cat == icZWJ && info[i-1].cat == icH {
				break
			}
		}
	}
	if hasReph && base == start && limit-base <= 2 {
		hasReph = false
	}
	if base >= end && !hasReph {
		// no consonant: vowel/standalone base is the first consonant-like
		for i := start; i < end; i++ {
			if isIndicConsonantCat(info[i].cat) {
				base = i
				break
			}
		}
	}
	for i := start; i < base && i < end; i++ {
		if info[i].pos > posPreC {
			info[i].pos = posPreC
		}
	}
	if base < end {
		info[base].pos = posBaseC
	}
	// final consonants after a matra
	for i := base + 1; i < end; i++ {
		if info[i].cat == icM {
			for j := i + 1; j < end; j++ {
				if isIndicConsonantCat(info[j].cat) {
					info[j].pos = posFinalC
					break
				}
			}
			break
		}
	}
	if hasReph {
		info[start].pos = posRaToBecomeReph
	}
	// old spec: move the first post-base halant after the last consonant
	if d.oldSpec {
		for i := base + 1; i < end; i++ {
			if info[i].cat == icH {
				j := end - 1
				for ; j > i; j-- {
					if isIndicConsonantCat(info[j].cat) || (sc.script == "Knda" && info[j].cat == icH) {
						break
					}
				}
				if info[j].cat != icH && j > i {
					t := info[i]
					copy(info[i:j], info[i+1:j+1])
					info[j] = t
				}
				break
			}
		}
	}
	// attach misc marks to the previous character
	{
		lastPos := uint8(posStart)
		for i := start; i < end; i++ {
			c := info[i].cat
			if c == icZWJ || c == icZWNJ || c == icN || c == icRS || c == icCM || c == icH {
				info[i].pos = lastPos
				if c == icH && info[i].pos == posPreM {
					for j := i; j > start; j-- {
						if info[j-1].pos != posPreM {
							info[i].pos = info[j-1].pos
							break
						}
					}
				}
			} else if info[i].pos != posSMVD {
				lastPos = info[i].pos
			}
		}
	}
	// post-base consonants own the marks before them
	{
		last := base
		for i := base + 1; i < end; i++ {
			if isIndicConsonantCat(info[i].cat) {
				for j := last + 1; j < i; j++ {
					if info[j].pos < posSMVD {
						info[j].pos = info[i].pos
					}
				}
				last = i
			} else if info[i].cat == icM {
				last = i
			}
		}
	}
	reorderByPosition(buf, start, end, d.oldSpec)
	// find base again; flip left-matra sequences
	base = end
	firstLeft, lastLeft := end, end
	for i := start; i < end; i++ {
		if info[i].pos == posBaseC {
			base = i
			break
		} else if info[i].pos == posPreM {
			if firstLeft == end {
				firstLeft = i
			}
			lastLeft = i
		}
	}
	if firstLeft < lastLeft {
		buf.reverseRange(firstLeft, lastLeft+1)
		k := firstLeft
		for j := k; j <= lastLeft; j++ {
			if info[j].cat == icM {
				buf.reverseRange(k, j+1)
				k = j + 1
			}
		}
	}
	// masks
	for i := start; i < end && info[i].pos == posRaToBecomeReph; i++ {
		info[i].Mask |= d.masks[ifRphf]
	}
	m := d.masks[ifHalf]
	if !d.oldSpec && d.cfg.blwfPre {
		m |= d.masks[ifBlwf]
	}
	for i := start; i < base && i < end; i++ {
		info[i].Mask |= m
	}
	m = d.masks[ifBlwf] | d.masks[ifAbvf] | d.masks[ifPstf]
	for i := base + 1; i < end; i++ {
		info[i].Mask |= m
	}
	// pref: find a Halant,Ra pair after the base that the font reorders
	if d.masks[ifPref] != 0 && base+2 < end {
		for i := base + 1; i+1 < end; i++ {
			if f.wouldSubstitute(d.lookups[ifPref], info[i].Glyph, info[i+1].Glyph) {
				info[i].Mask |= d.masks[ifPref]
				info[i+1].Mask |= d.masks[ifPref]
				break
			}
		}
	}
	// ZWNJ disables half forms of the preceding consonant
	for i := start + 1; i < end; i++ {
		if info[i].cat == icZWNJ {
			j := i
			for {
				j--
				info[j].Mask &^= d.masks[ifHalf]
				if j <= start || isIndicConsonantCat(info[j].cat) {
					break
				}
			}
		}
	}
}

// reorderByPosition stable-sorts a syllable by position and merges the
// clusters of glyphs that moved (relative to the original order).
func reorderByPosition(buf *Buffer, start, end int, mergeAll bool) {
	info := buf.Info
	n := end - start
	if n < 2 {
		return
	}
	if n > 127 {
		mergeAll = true
	}
	orig := make([]int, n)
	for i := range orig {
		orig[i] = i
		info[start+i].aux = uint8(i)
	}
	// insertion sort (stable, syllables are short)
	for i := start + 1; i < end; i++ {
		t := info[i]
		j := i
		for j > start && info[j-1].pos > t.pos {
			info[j] = info[j-1]
			j--
		}
		info[j] = t
	}
	// base index after sort
	base := end
	for i := start; i < end; i++ {
		if info[i].pos == posBaseC {
			base = i
			break
		}
	}
	if base == end {
		base = start
	}
	if mergeAll {
		buf.mergeClusters(base, end)
		return
	}
	// merge each moved range after the base
	for i := base; i < end; i++ {
		o := start + int(info[i].aux)
		if o != i {
			lo, hi := min(o, i), max(o, i)
			if lo < base {
				lo = base
			}
			buf.mergeClusters(lo, hi+1)
		}
	}
}

func isHalantInfo(g *GlyphInfo) bool { return g.cat == icH }

func indicFinalReordering(sc *shapeCtx) {
	d := sc.plan.shaperData.(*indicData)
	buf := sc.buf
	// restore halant category lost through ligation+multiplication
	if vg := uint16(d.viramaGlyph.Load()); vg != 0 {
		for i := range buf.Info {
			g := &buf.Info[i]
			if g.Glyph == vg && g.isLigated() && g.isMultiplied() {
				g.cat = icH
				g.props &^= gpLigated | gpMultiplied
			}
		}
	}
	forEachSyllable(buf, func(start, end int) {
		switch sylType(&buf.Info[start]) {
		case sylConsonant, sylVowel, sylStandalone, sylBroken:
			indicFinalReorderSyllable(sc, d, start, end)
		}
	})
}

func ligatedNotMultiplied(g *GlyphInfo) bool { return g.isLigated() && !g.isMultiplied() }

func indicFinalReorderSyllable(sc *shapeCtx, d *indicData, start, end int) {
	buf := sc.buf
	info := buf.Info
	tryPref := d.masks[ifPref] != 0
	isMlymTaml := sc.script == "Mlym" || sc.script == "Taml"
	base := start
	for ; base < end; base++ {
		if info[base].pos >= posBaseC {
			if tryPref && base+1 < end {
				for i := base + 1; i < end; i++ {
					if info[i].Mask&d.masks[ifPref] != 0 {
						if !(info[i].substituted() && ligatedNotMultiplied(&info[i])) {
							base = i
							for base < end && isHalantInfo(&info[base]) {
								base++
							}
							if base < end {
								info[base].pos = posBaseC
							}
							tryPref = false
						}
						break
					}
				}
			}
			if sc.script == "Mlym" {
				for i := base + 1; i < end; i++ {
					for i < end && (info[i].cat == icZWJ || info[i].cat == icZWNJ) {
						i++
					}
					if i == end || !isHalantInfo(&info[i]) {
						break
					}
					i++
					for i < end && (info[i].cat == icZWJ || info[i].cat == icZWNJ) {
						i++
					}
					if i < end && isIndicConsonantCat(info[i].cat) && info[i].pos == posBelowC {
						base = i
						info[base].pos = posBaseC
					}
				}
			}
			if start < base && info[base].pos > posBaseC {
				base--
			}
			break
		}
	}
	if base == end && start < base && info[base-1].cat == icZWJ {
		base--
	}
	if base < end {
		for start < base && (info[base].cat == icN || info[base].cat == icH) {
			base--
		}
	}
	// reorder pre-base matras
	if start+1 < end && start < base {
		newPos := base - 1
		if base == end {
			newPos = base - 2
		}
		if newPos < start {
			newPos = start
		}
		if !isMlymTaml {
		search:
			for newPos > start && !(info[newPos].cat == icM || info[newPos].cat == icH) {
				newPos--
			}
			if isHalantInfo(&info[newPos]) && info[newPos].pos != posPreM {
				if newPos+1 < end && info[newPos+1].cat == icZWJ && newPos > start {
					newPos--
					goto search
				}
			} else {
				newPos = start
			}
		}
		if start < newPos && info[newPos].pos != posPreM {
			for i := newPos; i > start; i-- {
				if info[i-1].pos == posPreM {
					old := i - 1
					if old < base && base <= newPos {
						base--
					}
					t := info[old]
					copy(info[old:newPos], info[old+1:newPos+1])
					info[newPos] = t
					buf.mergeClusters(newPos, min(end, base+1))
					newPos--
				}
			}
		} else {
			for i := start; i < base; i++ {
				if info[i].pos == posPreM {
					buf.mergeClusters(i, min(end, base+1))
					break
				}
			}
		}
	}
	// reorder reph
	if start+1 < end && info[start].pos == posRaToBecomeReph &&
		((info[start].cat == icRepha) != ligatedNotMultiplied(&info[start])) {
		rephPos := d.cfg.rephPos
		newReph := -1
		step2 := func() bool {
			newReph = start + 1
			for newReph < base && !isHalantInfo(&info[newReph]) {
				newReph++
			}
			if newReph < base && isHalantInfo(&info[newReph]) {
				if newReph+1 < base && (info[newReph+1].cat == icZWJ || info[newReph+1].cat == icZWNJ) {
					newReph++
				}
				return true
			}
			return false
		}
		found := false
		if rephPos != posAfterPost {
			found = step2()
			if !found && rephPos == posAfterMain {
				newReph = base
				for newReph+1 < end && info[newReph+1].pos <= posAfterMain {
					newReph++
				}
				found = newReph < end
			}
			if !found && rephPos == posAfterSub {
				newReph = base
				for newReph+1 < end {
					p := info[newReph+1].pos
					if p == posPostC || p == posAfterPost || p == posSMVD {
						break
					}
					newReph++
				}
				found = newReph < end
			}
		}
		if !found {
			found = step2()
		}
		if !found {
			newReph = end - 1
			for newReph > start && info[newReph].pos == posSMVD {
				newReph--
			}
			if isHalantInfo(&info[newReph]) {
				for i := base + 1; i < newReph; i++ {
					if info[i].cat == icM {
						newReph--
					}
				}
			}
		}
		if newReph > start && newReph < end {
			buf.mergeClusters(start, newReph+1)
			r := info[start]
			copy(info[start:newReph], info[start+1:newReph+1])
			info[newReph] = r
			if start < base && base <= newReph {
				base--
			}
		}
	}
	// reorder pre-base-reordering consonants
	if tryPref && base+1 < end {
		for i := base + 1; i < end; i++ {
			if info[i].Mask&d.masks[ifPref] != 0 {
				if ligatedNotMultiplied(&info[i]) {
					newPos := base
					if !isMlymTaml {
						for newPos > start && !(info[newPos-1].cat == icM || info[newPos-1].cat == icH) {
							newPos--
						}
					}
					if newPos > start && isHalantInfo(&info[newPos-1]) {
						if newPos < end && (info[newPos].cat == icZWJ || info[newPos].cat == icZWNJ) {
							newPos++
						}
					}
					old := i
					buf.mergeClusters(newPos, old+1)
					t := info[old]
					copy(info[newPos+1:old+1], info[newPos:old])
					info[newPos] = t
				}
				break
			}
		}
	}
	// init on a word-initial left matra
	if info[start].pos == posPreM {
		if start == 0 {
			info[start].Mask |= d.masks[ifInit]
		} else {
			gc := info[start-1].gc()
			if !(gc == GCCf || gc == GCCn || gc == GCCo || gc == GCCs || gc == GCLl || gc == GCLm || gc == GCLo || gc == GCLt || gc == GCLu || gc == GCMc || gc == GCMe || gc == GCMn) {
				info[start].Mask |= d.masks[ifInit]
			}
		}
	}
}
