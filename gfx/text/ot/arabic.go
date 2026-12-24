// Derived from HarfBuzz, MIT; see THIRD_PARTY_NOTICES.md.

package ot

// Arabic/Syriac joining shaper (HarfBuzz hb-ot-shaper-arabic).

const (
	actNone = iota
	actIsol
	actFina
	actFin2
	actFin3
	actMedi
	actMed2
	actInit
)

var arabicFeatureTags = [...]string{"", "isol", "fina", "fin2", "fin3", "medi", "med2", "init"}

// joining classes for the state machine
const (
	jcU = iota
	jcL
	jcR
	jcD
	jcAlaph
	jcDalathRish
	jcT = 7
)

type arabicEntry struct{ prev, cur, next uint8 }

var arabicStates = [7][6]arabicEntry{
	{{actNone, actNone, 0}, {actNone, actIsol, 2}, {actNone, actIsol, 1}, {actNone, actIsol, 2}, {actNone, actIsol, 1}, {actNone, actIsol, 6}},
	{{actNone, actNone, 0}, {actNone, actIsol, 2}, {actNone, actIsol, 1}, {actNone, actIsol, 2}, {actNone, actFin2, 5}, {actNone, actIsol, 6}},
	{{actNone, actNone, 0}, {actNone, actIsol, 2}, {actInit, actFina, 1}, {actInit, actFina, 3}, {actInit, actFina, 4}, {actInit, actFina, 6}},
	{{actNone, actNone, 0}, {actNone, actIsol, 2}, {actMedi, actFina, 1}, {actMedi, actFina, 3}, {actMedi, actFina, 4}, {actMedi, actFina, 6}},
	{{actNone, actNone, 0}, {actNone, actIsol, 2}, {actMed2, actIsol, 1}, {actMed2, actIsol, 2}, {actMed2, actFin2, 5}, {actMed2, actIsol, 6}},
	{{actNone, actNone, 0}, {actNone, actIsol, 2}, {actIsol, actIsol, 1}, {actIsol, actIsol, 2}, {actIsol, actFin2, 5}, {actIsol, actIsol, 6}},
	{{actNone, actNone, 0}, {actNone, actIsol, 2}, {actNone, actIsol, 1}, {actNone, actIsol, 2}, {actNone, actFin3, 5}, {actNone, actIsol, 6}},
}

func joiningClass(r rune) int {
	switch r {
	case 0x0710:
		return jcAlaph
	case 0x0715, 0x0716, 0x072A, 0x072F:
		return jcDalathRish
	}
	switch joiningType(r) {
	case jtL:
		return jcL
	case jtR:
		return jcR
	case jtD, jtC:
		return jcD
	case jtT:
		return jcT
	}
	return jcU
}

var arabicShaper = &shaperDef{
	name:         "arabic",
	normMode:     normComposed,
	reorderMarks: true,
	zeroMarks:    zeroMarksLate,
	fallbackPos:  true,
	collect: func(m *mapBuilder, p *plan) {
		m.enable("stch", 0)
		m.addGSUBPause(nil)
		m.enable("ccmp", fManualZWJ)
		m.enable("locl", fManualZWJ)
		m.addGSUBPause(nil)
		arabic := p.key.script == "Arab"
		for _, t := range arabicFeatureTags[1:] {
			fl := 0
			if arabic && t != "fin2" && t != "fin3" && t != "med2" {
				fl = fHasFallback
			}
			m.add(t, 1, fl)
			m.addGSUBPause(nil)
		}
		m.enable("rlig", fManualZWJ|fHasFallback)
		if arabic {
			m.addGSUBPause(arabicFallbackShape)
		}
		m.enable("rclt", fManualZWJ)
		m.enable("calt", fManualZWJ)
		m.addGSUBPause(nil)
		m.enable("mset", 0)
	},
	setupMasks: arabicSetupMasks,
}

func arabicSetupMasks(sc *shapeCtx) {
	info := sc.buf.Info
	prev := -1
	state := 0
	for i := range info {
		jc := joiningClass(info[i].Codepoint)
		if jc == jcT {
			info[i].pos = actNone
			continue
		}
		e := arabicStates[state][jc]
		if e.prev != actNone && prev >= 0 {
			info[prev].pos = e.prev
		}
		info[i].pos = e.cur
		prev = i
		state = int(e.next)
	}
	var masks [8]uint32
	for a := actIsol; a <= actInit; a++ {
		masks[a] = sc.plan.oneMask(arabicFeatureTags[a])
	}
	for i := range info {
		info[i].Mask |= masks[info[i].pos]
	}
}

// arabicFallbackShape substitutes Unicode presentation forms when the font
// lacks the joining features (old fonts with only FBxx/FExx glyphs).
func arabicFallbackShape(sc *shapeCtx) {
	p := sc.plan
	if p.featFound("init", 0) || p.featFound("medi", 0) || p.featFound("fina", 0) || p.featFound("isol", 0) {
		return
	}
	buf := sc.buf
	info := buf.Info
	for i := range info {
		g := &info[i]
		if g.substituted() {
			continue
		}
		f, ok := arabicPresForms[g.Codepoint]
		if !ok {
			continue
		}
		var form rune
		switch g.pos {
		case actIsol:
			form = f[0]
		case actFina:
			form = f[1]
		case actInit:
			form = f[2]
		case actMedi:
			form = f[3]
		}
		if form == 0 {
			continue
		}
		if gid, ok := sc.ff.NominalGlyph(form); ok {
			g.Glyph = gid
			g.props = sc.f.substProps(g.props, gid)
		}
	}
	if p.featFound("rlig", 0) {
		return
	}
	// mandatory lam-alef ligatures
	w := 0
	for i := 0; i < len(info); i++ {
		g := info[i]
		if g.Codepoint == 0x0644 && i+1 < len(info) {
			// skip transparent marks between lam and alef? keep it simple: adjacent only
			if lf, ok := lamAlefForms[info[i+1].Codepoint]; ok {
				form := lf[0]
				if g.pos == actInit || g.pos == actIsol {
					form = lf[0]
				} else {
					form = lf[1]
				}
				if gid, ok := sc.ff.NominalGlyph(form); ok {
					g.Glyph = gid
					g.props = sc.f.substProps(g.props, gid) | gpLigated
					g.Cluster = min(g.Cluster, info[i+1].Cluster)
					info[w] = g
					w++
					i++
					continue
				}
			}
		}
		info[w] = g
		w++
	}
	buf.Info = info[:w]
}
