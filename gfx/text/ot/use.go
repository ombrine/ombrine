// Derived from HarfBuzz, MIT; see THIRD_PARTY_NOTICES.md.

package ot

// Universal Shaping Engine subset (HarfBuzz hb-ot-shaper-use): clusters of
// a base with its marks, conjuncts through halant, repha and pre-base
// vowel reordering, and the USE feature groups. Categories are derived
// from Indic_Syllabic_Category / Indic_Positional_Category.

const (
	ucO = iota
	ucB
	ucH
	ucN
	ucR
	ucSUB
	ucM
	ucF
	ucVPre
	ucVPost // above, below or right
	ucVMPre
	ucVMPost
	ucZWJ
	ucZWNJ
	ucGB
	ucCGJ
)

func useCategory(r rune) uint8 {
	switch r {
	case 0x200C:
		return ucZWNJ
	case 0x200D:
		return ucZWJ
	case 0x034F:
		return ucCGJ
	case 0x25CC, 0x00A0, 0x2012, 0x2013, 0x2014, 0x2015, 0x2022, 0x25FB, 0x25FC, 0x25FD, 0x25FE:
		return ucGB
	}
	pre := inpc(r) == inpcLeft || inpc(r) == inpcVisualOrderLeft
	switch insc(r) {
	case inscConsonant, inscConsonantDead, inscVowelIndependent, inscVowel, inscConsonantPlaceholder, inscNumber,
		inscConsonantHeadLetter, inscConsonantInitialPostfixed, inscBrahmiJoiningNumber, inscConsonantWithStacker, inscAvagraha:
		return ucB
	case inscConsonantPrecedingRepha, inscConsonantPrefixed:
		return ucR
	case inscConsonantSubjoined:
		return ucSUB
	case inscConsonantMedial:
		if pre {
			return ucVPre
		}
		return ucM
	case inscConsonantFinal, inscConsonantSucceedingRepha:
		return ucF
	case inscVirama, inscInvisibleStacker, inscConsonantKiller, inscReorderingKiller:
		return ucH
	case inscPureKiller:
		return ucVMPost
	case inscNukta:
		return ucN
	case inscVowelDependent:
		if pre {
			return ucVPre
		}
		return ucVPost
	case inscBindu, inscVisarga, inscSyllableModifier, inscCantillationMark, inscToneMark, inscGeminationMark, inscRegisterShifter, inscModifyingLetter, inscToneLetter:
		if pre {
			return ucVMPre
		}
		return ucVMPost
	case inscJoiner:
		return ucZWJ
	case inscNonJoiner:
		return ucZWNJ
	}
	if IsMark(r) {
		return ucVMPost
	}
	return ucO
}

var useShaper = &shaperDef{
	name:         "use",
	normMode:     normComposedNoShortCircuit,
	reorderMarks: true,
	zeroMarks:    zeroMarksEarly,
	collect: func(m *mapBuilder, p *plan) {
		m.addGSUBPause(nil)
		m.enable("locl", fPerSyllable)
		m.enable("ccmp", fPerSyllable)
		m.enable("nukt", fPerSyllable)
		m.enable("akhn", fManualZWJ|fPerSyllable)
		m.addGSUBPause(useClearSubst)
		m.add("rphf", 1, fManualZWJ|fPerSyllable)
		m.addGSUBPause(useRecordRphf)
		m.addGSUBPause(useClearSubst)
		m.enable("pref", fManualZWJ|fPerSyllable)
		m.addGSUBPause(useRecordPref)
		for _, t := range []string{"rkrf", "abvf", "blwf", "half", "pstf", "vatu", "cjct"} {
			m.enable(t, fManualZWJ|fPerSyllable)
		}
		m.addGSUBPause(useReorder)
		m.addGSUBPause(nil)
		for _, t := range []string{"abvs", "blws", "haln", "pres", "psts"} {
			m.enable(t, fManualZWJ)
		}
	},
	setupMasks: useSetupMasks,
}

func isUSEPost(c uint8) bool {
	return c == ucSUB || c == ucM || c == ucF || c == ucVPost || c == ucVMPost || c == ucN
}

func useSyllable(p *indicParser, i int) (int, int) {
	c := p.at(i)
	j := i
	if c == ucR {
		j++
		c = p.at(j)
	}
	isBase := c == ucB || c == ucGB
	if isBase {
		j++
	} else if j == i && !(c == ucH || c == ucN || isUSEPost(c) || c == ucVPre || c == ucVMPre) {
		return i + 1, sylNonIndic
	}
	for {
		c := p.at(j)
		switch {
		case c == ucH:
			j++
			k := j
			for p.at(k) == ucZWJ || p.at(k) == ucZWNJ {
				k++
			}
			if b := p.at(k); b == ucB || b == ucSUB {
				j = k + 1
			}
		case c == ucZWJ || c == ucZWNJ || c == ucCGJ || c == ucVPre || c == ucVMPre || isUSEPost(c):
			j++
		default:
			if isBase {
				return j, sylConsonant
			}
			return j, sylBroken
		}
	}
}

func useSetupMasks(sc *shapeCtx) {
	for i := range sc.buf.Info {
		sc.buf.Info[i].cat = useCategory(sc.buf.Info[i].Codepoint)
	}
	findSyllables(sc, useSyllable, sylBroken, ucGB, posBaseC)
	// rphf candidates: an explicit repha, or the first up to 3 glyphs
	m := sc.plan.oneMask("rphf")
	if m == 0 {
		return
	}
	forEachSyllable(sc.buf, func(start, end int) {
		info := sc.buf.Info
		t := sylType(&info[start])
		if t != sylConsonant && t != sylBroken {
			return
		}
		limit := min(3, end-start)
		if info[start].cat == ucR {
			limit = 1
		}
		for i := start; i < start+limit; i++ {
			info[i].Mask |= m
		}
	})
}

func useClearSubst(sc *shapeCtx) {
	for i := range sc.buf.Info {
		sc.buf.Info[i].props &^= gpSubst
	}
}

func useRecordRphf(sc *shapeCtx) {
	m := sc.plan.oneMask("rphf")
	if m == 0 {
		return
	}
	forEachSyllable(sc.buf, func(start, end int) {
		info := sc.buf.Info
		for i := start; i < end && info[i].Mask&m != 0; i++ {
			if info[i].substituted() {
				info[i].cat = ucR
				break
			}
		}
	})
}

func useRecordPref(sc *shapeCtx) {
	forEachSyllable(sc.buf, func(start, end int) {
		info := sc.buf.Info
		for i := start; i < end; i++ {
			if info[i].substituted() {
				info[i].cat = ucVPre
				break
			}
		}
	})
}

func useReorder(sc *shapeCtx) {
	buf := sc.buf
	forEachSyllable(buf, func(start, end int) {
		info := buf.Info
		t := sylType(&info[start])
		if t != sylConsonant && t != sylBroken {
			return
		}
		if info[start].cat == ucR && end-start > 1 {
			for i := start + 1; i < end; i++ {
				post := isUSEPost(info[i].cat) || info[i].cat == ucH
				if post || i == end-1 {
					if post {
						i--
					}
					buf.mergeClusters(start, i+1)
					r := info[start]
					copy(info[start:i], info[start+1:i+1])
					info[i] = r
					break
				}
			}
		}
		j := start
		for i := start; i < end; i++ {
			c := info[i].cat
			if c == ucH {
				j = i + 1
			} else if (c == ucVPre || c == ucVMPre) && info[i].ligComp() == 0 && j < i {
				buf.mergeClusters(j, i+1)
				t := info[i]
				copy(info[j+1:i+1], info[j:i])
				info[j] = t
			}
		}
	})
}
