// Derived from HarfBuzz, MIT; see THIRD_PARTY_NOTICES.md.

package ot

// ---- Thai / Lao ----

func isThaiAboveMark(r rune) bool {
	switch {
	case r == 0x0E31, r >= 0x0E34 && r <= 0x0E37, r >= 0x0E47 && r <= 0x0E4E:
		return true
	case r == 0x0EB1, r >= 0x0EB4 && r <= 0x0EB7, r == 0x0EBB, r >= 0x0EC8 && r <= 0x0ECD:
		return true
	}
	return false
}

var thaiShaper = &shaperDef{
	name:         "thai",
	normMode:     normComposed,
	reorderMarks: true,
	zeroMarks:    zeroMarksLate,
	preprocess:   thaiPreprocess,
}

// thaiPreprocess decomposes SARA AM into NIKHAHIT + SARA AA and moves the
// NIKHAHIT before preceding above-base marks (tone marks).
func thaiPreprocess(sc *shapeCtx) {
	buf := sc.buf
	in := buf.Info
	has := false
	for i := range in {
		if r := in[i].Codepoint; r == 0x0E33 || r == 0x0EB3 {
			has = true
			break
		}
	}
	if !has {
		return
	}
	out := make([]GlyphInfo, 0, len(in)+8)
	for _, g := range in {
		r := g.Codepoint
		if r != 0x0E33 && r != 0x0EB3 {
			out = append(out, g)
			continue
		}
		nik, aa := rune(0x0E4D), rune(0x0E32)
		if r == 0x0EB3 {
			nik, aa = 0x0ECD, 0x0EB2
		}
		n := g
		n.Codepoint = nik
		setCharProps(&n)
		a := g
		a.Codepoint = aa
		setCharProps(&a)
		// find start of preceding above marks
		end := len(out)
		start := end
		for start > 0 && isThaiAboveMark(out[start-1].Codepoint) && end-start < 16 {
			start--
		}
		out = append(out, GlyphInfo{})
		copy(out[start+1:], out[start:end])
		out[start] = n
		out = append(out, a)
		// merge clusters of the moved range
		cl := g.Cluster
		if start > 0 && start < len(out) {
			for k := start; k < len(out); k++ {
				if out[k].Cluster < cl {
					cl = out[k].Cluster
				}
			}
		}
		for k := start; k < len(out); k++ {
			out[k].Cluster = cl
		}
	}
	buf.Info = out
}

// ---- Hebrew ----

var hebrewDageshForms = [...]rune{0xFB30, 0xFB31, 0xFB32, 0xFB33, 0xFB34, 0xFB35, 0xFB36, 0, 0xFB38, 0xFB39, 0xFB3A,
	0xFB3B, 0xFB3C, 0, 0xFB3E, 0, 0xFB40, 0xFB41, 0, 0xFB43, 0xFB44, 0, 0xFB46, 0xFB47, 0xFB48, 0xFB49, 0xFB4A}

var hebrewShaper = &shaperDef{
	name:         "hebrew",
	normMode:     normComposed,
	reorderMarks: true,
	zeroMarks:    zeroMarksLate,
	fallbackPos:  true,
	compose:      hebrewCompose,
}

func hebrewCompose(sc *shapeCtx, a, b rune) rune {
	if c := compose(a, b); c != 0 {
		return c
	}
	if sc.plan.hasGPOSMark {
		return 0
	}
	switch b {
	case 0x05B4:
		if a == 0x05D9 {
			return 0xFB1D
		}
	case 0x05B7:
		if a == 0x05F2 {
			return 0xFB1F
		} else if a == 0x05D0 {
			return 0xFB2E
		}
	case 0x05B8:
		if a == 0x05D0 {
			return 0xFB2F
		}
	case 0x05B9:
		if a == 0x05D5 {
			return 0xFB4B
		}
	case 0x05BC:
		if a >= 0x05D0 && a <= 0x05EA {
			return hebrewDageshForms[a-0x05D0]
		} else if a == 0xFB2A {
			return 0xFB2C
		} else if a == 0xFB2B {
			return 0xFB2D
		}
	case 0x05BF:
		switch a {
		case 0x05D1:
			return 0xFB4C
		case 0x05DB:
			return 0xFB4D
		case 0x05E4:
			return 0xFB4E
		}
	case 0x05C1:
		if a == 0x05E9 {
			return 0xFB2A
		} else if a == 0xFB49 {
			return 0xFB2C
		}
	case 0x05C2:
		if a == 0x05E9 {
			return 0xFB2B
		} else if a == 0xFB49 {
			return 0xFB2D
		}
	}
	return 0
}

// ---- Hangul ----

const (
	hLBase  = 0x1100
	hVBase  = 0x1161
	hTBase  = 0x11A7
	hSBase  = 0xAC00
	hLCount = 19
	hVCount = 21
	hTCount = 28
	hNCount = hVCount * hTCount
	hSCount = hLCount * hNCount
)

const (
	jamoNone = iota
	jamoL
	jamoV
	jamoT
)

func isHangulL(r rune) bool { return (r >= 0x1100 && r <= 0x115F) || (r >= 0xA960 && r <= 0xA97C) }
func isHangulV(r rune) bool { return (r >= 0x1160 && r <= 0x11A7) || (r >= 0xD7B0 && r <= 0xD7C6) }
func isHangulT(r rune) bool { return (r >= 0x11A8 && r <= 0x11FF) || (r >= 0xD7CB && r <= 0xD7FB) }
func isHangulS(r rune) bool { return r >= hSBase && r < hSBase+hSCount }

var hangulShaper = &shaperDef{
	name:     "hangul",
	normMode: normNone,
	collect: func(m *mapBuilder, p *plan) {
		m.add("ljmo", 1, 0)
		m.add("vjmo", 1, 0)
		m.add("tjmo", 1, 0)
	},
	override: func(m *mapBuilder, p *plan) {
		m.disable("calt") // HarfBuzz: calt interferes with jamo shaping
	},
	preprocess: hangulPreprocess,
	setupMasks: func(sc *shapeCtx) {
		masks := [4]uint32{0, sc.plan.oneMask("ljmo"), sc.plan.oneMask("vjmo"), sc.plan.oneMask("tjmo")}
		for i := range sc.buf.Info {
			g := &sc.buf.Info[i]
			if g.pos <= jamoT {
				g.Mask |= masks[g.pos]
			}
		}
	},
}

// hangulPreprocess composes conjoining jamo into precomposed syllables
// when the font has them, decomposes syllables the font lacks, and tags
// remaining jamo for the ljmo/vjmo/tjmo features.
func hangulPreprocess(sc *shapeCtx) {
	buf := sc.buf
	in := buf.Info
	out := make([]GlyphInfo, 0, len(in))
	has := func(r rune) bool { _, ok := sc.ff.NominalGlyph(r); return ok }
	for i := 0; i < len(in); i++ {
		g := in[i]
		r := g.Codepoint
		switch {
		case r >= hLBase && r < hLBase+hLCount && i+1 < len(in) && in[i+1].Codepoint >= hVBase && in[i+1].Codepoint < hVBase+hVCount:
			l := r - hLBase
			v := in[i+1].Codepoint - hVBase
			t := rune(0)
			n := 2
			if i+2 < len(in) && in[i+2].Codepoint > hTBase && in[i+2].Codepoint < hTBase+hTCount {
				t = in[i+2].Codepoint - hTBase
				n = 3
			}
			s := hSBase + (l*hVCount+v)*hTCount + t
			if has(s) {
				ng := g
				ng.Codepoint = s
				setCharProps(&ng)
				for k := 1; k < n; k++ {
					ng.Cluster = min(ng.Cluster, in[i+k].Cluster)
				}
				out = append(out, ng)
				i += n - 1
				continue
			}
			if n == 3 && has(s-t) {
				// compose LV, keep T as a jamo
				ng := g
				ng.Codepoint = s - t
				setCharProps(&ng)
				ng.Cluster = min(ng.Cluster, in[i+1].Cluster)
				out = append(out, ng)
				tg := in[i+2]
				tg.pos = jamoT
				out = append(out, tg)
				i += 2
				continue
			}
		case isHangulS(r):
			sIdx := r - hSBase
			isLV := sIdx%hTCount == 0
			if isLV && i+1 < len(in) && in[i+1].Codepoint > hTBase && in[i+1].Codepoint < hTBase+hTCount {
				s := r + in[i+1].Codepoint - hTBase
				if has(s) {
					ng := g
					ng.Codepoint = s
					setCharProps(&ng)
					ng.Cluster = min(ng.Cluster, in[i+1].Cluster)
					out = append(out, ng)
					i++
					continue
				}
			}
			if !has(r) {
				l := hLBase + sIdx/hNCount
				v := hVBase + (sIdx%hNCount)/hTCount
				t := hTBase + sIdx%hTCount
				if has(l) && has(v) && (t == hTBase || has(t)) {
					for k, jr := range []rune{l, v, t} {
						if k == 2 && t == hTBase {
							break
						}
						ng := g
						ng.Codepoint = jr
						setCharProps(&ng)
						ng.pos = uint8(jamoL + k)
						out = append(out, ng)
					}
					continue
				}
			}
		}
		switch {
		case isHangulL(r):
			g.pos = jamoL
		case isHangulV(r):
			g.pos = jamoV
		case isHangulT(r):
			g.pos = jamoT
		default:
			g.pos = jamoNone
		}
		out = append(out, g)
	}
	buf.Info = out
}
