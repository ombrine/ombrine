// Derived from HarfBuzz, MIT; see THIRD_PARTY_NOTICES.md.

package ot

// ---- Khmer (HarfBuzz hb-ot-shaper-khmer) ----

func khmerCategory(r rune) uint8 {
	switch r {
	case 0x200C:
		return icZWNJ
	case 0x200D:
		return icZWJ
	case 0x25CC:
		return icDottedCircle
	case 0x00A0, 0x2012, 0x2013, 0x2014, 0x2015, 0x2022, 0x25FB, 0x25FC, 0x25FD, 0x25FE:
		return icPlaceholder
	case 0x179A:
		return icRa
	case 0x17CC:
		return icRobatic
	case 0x17C9, 0x17CA:
		return icRS
	case 0x17C6, 0x17CB, 0x17CD, 0x17CE, 0x17CF, 0x17D0, 0x17D1, 0x17DD:
		return icXgroup
	case 0x17C7, 0x17C8, 0x17D3:
		return icYgroup
	case 0x17D2:
		return icH
	}
	switch insc(r) {
	case inscConsonant:
		return icC
	case inscVowelIndependent:
		return icV
	case inscVowelDependent:
		switch inpc(r) {
		case inpcLeft:
			return icVPre
		case inpcTop:
			return icVAbv
		case inpcBottom:
			return icVBlw
		default:
			return icVPst
		}
	}
	return icX
}

const (
	kfPref = iota
	kfBlwf
	kfAbvf
	kfPstf
	kfCfar
	kfPres
	kfAbvs
	kfBlws
	kfPsts
	kfCount
	kfBasic = kfCfar + 1
)

var khmerFeatureTags = [kfCount]string{"pref", "blwf", "abvf", "pstf", "cfar", "pres", "abvs", "blws", "psts"}

var khmerShaper = &shaperDef{
	name:         "khmer",
	normMode:     normComposedNoShortCircuit,
	reorderMarks: true,
	zeroMarks:    zeroMarksNone,
	collect: func(m *mapBuilder, p *plan) {
		m.addGSUBPause(nil)
		m.addGSUBPause(khmerReorder)
		m.enable("locl", fPerSyllable)
		m.enable("ccmp", fPerSyllable)
		for i := 0; i < kfBasic; i++ {
			m.add(khmerFeatureTags[i], 1, fManualJoiners|fPerSyllable)
		}
		m.addGSUBPause(nil)
		for i := kfBasic; i < kfCount; i++ {
			m.enable(khmerFeatureTags[i], fManualJoiners)
		}
	},
	override: func(m *mapBuilder, p *plan) {
		m.enable("clig", 0)
		m.disable("liga")
	},
	decompose: func(sc *shapeCtx, r rune) []rune {
		switch r {
		case 0x17BE, 0x17BF, 0x17C0, 0x17C4, 0x17C5:
			return []rune{0x17C1, r}
		}
		return nil
	},
	mustDecomposeFn: func(r rune) bool {
		switch r {
		case 0x17BE, 0x17BF, 0x17C0, 0x17C4, 0x17C5:
			return true
		}
		return false
	},
	setupMasks: func(sc *shapeCtx) {
		for i := range sc.buf.Info {
			sc.buf.Info[i].cat = khmerCategory(sc.buf.Info[i].Codepoint)
		}
		findSyllables(sc, khmerSyllable, sylBroken, icDottedCircle, posBaseC)
	},
}

func isZJ(c uint8) bool { return c == icZWJ || c == icZWNJ }

// khmerSyllable implements the Khmer syllable grammar.
func khmerSyllable(p *indicParser, i int) (int, int) {
	isC := func(c uint8) bool { return c == icC || c == icRa || c == icV }
	cn := func(j int) int {
		if !isC(p.at(j)) {
			return -1
		}
		j++
		k := j
		if isZJ(p.at(k)) {
			k++
		}
		if p.at(k) == icRobatic {
			j = k + 1
		}
		return j
	}
	xgroup := func(j int) int {
		for {
			k := j
			for isZJ(p.at(k)) {
				k++
			}
			if p.at(k) != icXgroup {
				return j
			}
			j = k + 1
		}
	}
	matra := func(j int) int {
		if p.at(j) == icVPre {
			j++
		}
		j = xgroup(j)
		if p.at(j) == icVBlw {
			j++
		}
		j = xgroup(j)
		k := j
		if isZJ(p.at(k)) {
			k++
		}
		if p.at(k) == icVAbv {
			j = k + 1
		}
		j = xgroup(j)
		if p.at(j) == icVPst {
			j++
		}
		return j
	}
	tail := func(j int) int {
		j = xgroup(j)
		j = matra(j)
		j = xgroup(j)
		if p.at(j) == icH && isC(p.at(j+1)) {
			j += 2
		}
		for p.at(j) == icYgroup {
			j++
		}
		return j
	}
	broken := func(j int) int {
		for p.at(j) == icH {
			k := cn(j + 1)
			if k < 0 {
				break
			}
			j = k
		}
		if p.at(j) == icH {
			return j + 1
		}
		return tail(j)
	}
	c := p.at(i)
	if isC(c) || c == icPlaceholder || c == icDottedCircle {
		j := i + 1
		if isC(c) {
			j = cn(i)
		}
		return broken(j), sylConsonant
	}
	if end := broken(i); end > i {
		return end, sylBroken
	}
	return i + 1, sylNonIndic
}

func khmerReorder(sc *shapeCtx) {
	buf := sc.buf
	p := sc.plan
	var masks [kfCount]uint32
	for i := range masks {
		masks[i] = p.oneMask(khmerFeatureTags[i])
	}
	forEachSyllable(buf, func(start, end int) {
		t := sylType(&buf.Info[start])
		if t != sylConsonant && t != sylBroken {
			return
		}
		info := buf.Info
		m := masks[kfBlwf] | masks[kfAbvf] | masks[kfPstf]
		for i := start + 1; i < end; i++ {
			info[i].Mask |= m
		}
		coengs := 0
		for i := start + 1; i < end; i++ {
			if info[i].cat == icH && coengs <= 2 && i+1 < end {
				coengs++
				if info[i+1].cat == icRa {
					info[i].Mask |= masks[kfPref]
					info[i+1].Mask |= masks[kfPref]
					buf.mergeClusters(start, i+2)
					t0, t1 := info[i], info[i+1]
					copy(info[start+2:i+2], info[start:i])
					info[start], info[start+1] = t0, t1
					for j := i + 2; j < end; j++ {
						info[j].Mask |= masks[kfCfar]
					}
					coengs = 2
				}
			} else if info[i].cat == icVPre {
				buf.mergeClusters(start, i+1)
				t := info[i]
				copy(info[start+1:i+1], info[start:i])
				info[start] = t
			}
		}
	})
}

// ---- Myanmar (HarfBuzz hb-ot-shaper-myanmar) ----

func myanmarCategory(r rune) uint8 {
	switch {
	case r == 0x200C:
		return icZWNJ
	case r == 0x200D:
		return icZWJ
	case r == 0x25CC, r == 0x00A0, r >= 0x2012 && r <= 0x2015, r == 0x2022, r >= 0x25FB && r <= 0x25FE:
		return icGB
	case r == 0x1004, r == 0x101B, r == 0x105A:
		return icRa
	case r == 0x103A:
		return icAs
	case r == 0x1039:
		return icH
	case r == 0x103B, r == 0x105E, r == 0x105F:
		return icMY
	case r == 0x103C:
		return icMR
	case r == 0x103D, r == 0x1082:
		return icMW
	case r == 0x103E, r == 0x1060:
		return icMH
	case r == 0x1036, r == 0x1032:
		if r == 0x1032 {
			return icVAbv
		}
		return icA
	case r == 0x1037:
		return icN // dot below
	case r == 0x1038:
		return icSM
	case r == 0x1040:
		return icD0
	case r >= 0x1041 && r <= 0x1049, r >= 0x1090 && r <= 0x1099:
		return icD
	case r >= 0xFE00 && r <= 0xFE0F:
		return icVS
	case r == 0x1063, r == 0x1064, r >= 0x1069 && r <= 0x106D, r >= 0x1087 && r <= 0x108D, r == 0x108F, r >= 0x109A && r <= 0x109C:
		return icPT
	}
	switch insc(r) {
	case inscConsonant, inscConsonantPlaceholder:
		return icC
	case inscVowelIndependent:
		return icV
	case inscVowelDependent:
		switch inpc(r) {
		case inpcLeft:
			return icVPre
		case inpcTop:
			return icVAbv
		case inpcBottom:
			return icVBlw
		default:
			return icVPst
		}
	case inscBindu, inscVisarga, inscToneMark:
		return icA
	}
	return icX
}

var myanmarShaper = &shaperDef{
	name:         "myanmar",
	normMode:     normComposedNoShortCircuit,
	reorderMarks: true,
	zeroMarks:    zeroMarksEarly,
	collect: func(m *mapBuilder, p *plan) {
		m.addGSUBPause(nil)
		m.enable("locl", fPerSyllable)
		m.enable("ccmp", fPerSyllable)
		m.addGSUBPause(myanmarReorder)
		for _, t := range []string{"rphf", "pref", "blwf", "pstf"} {
			m.enable(t, fManualZWJ|fPerSyllable)
			m.addGSUBPause(nil)
		}
		for _, t := range []string{"pres", "abvs", "blws", "psts"} {
			m.enable(t, fManualZWJ)
		}
	},
	setupMasks: func(sc *shapeCtx) {
		for i := range sc.buf.Info {
			sc.buf.Info[i].cat = myanmarCategory(sc.buf.Info[i].Codepoint)
		}
		findSyllables(sc, myanmarSyllable, sylBroken, icGB, posBaseC)
	},
}

func myanmarSyllable(p *indicParser, i int) (int, int) {
	isC := func(c uint8) bool { return c == icC || c == icRa }
	vs := func(j int) int {
		if p.at(j) == icVS {
			return j + 1
		}
		return j
	}
	medial := func(j int) int {
		if p.at(j) == icMY {
			j++
		}
		if p.at(j) == icAs {
			j++
		}
		if p.at(j) == icMR {
			j++
		}
		switch p.at(j) {
		case icMW:
			j++
			if p.at(j) == icMH {
				j++
			}
			if p.at(j) == icAs {
				j++
			}
		case icMH:
			j++
			if p.at(j) == icAs {
				j++
			}
		}
		return j
	}
	mainVowel := func(j int) int {
		for p.at(j) == icVPre {
			j = vs(j + 1)
		}
		for p.at(j) == icVAbv {
			j++
		}
		for p.at(j) == icVBlw {
			j++
		}
		for p.at(j) == icA {
			j++
		}
		if p.at(j) == icN {
			j++
			if p.at(j) == icAs {
				j++
			}
		}
		return j
	}
	postVowel := func(j int) int {
		for p.at(j) == icVPst {
			j++
			if p.at(j) == icMH {
				j++
			}
			for p.at(j) == icAs {
				j++
			}
			for p.at(j) == icVAbv {
				j++
			}
			for p.at(j) == icA {
				j++
			}
			if p.at(j) == icN {
				j++
				if p.at(j) == icAs {
					j++
				}
			}
		}
		return j
	}
	complexTail := func(j int) int {
		for p.at(j) == icAs {
			j++
		}
		j = medial(j)
		j = mainVowel(j)
		j = postVowel(j)
		for p.at(j) == icPT {
			j++
			for p.at(j) == icA {
				j++
			}
			if p.at(j) == icN {
				j++
			}
			if p.at(j) == icAs {
				j++
			}
		}
		for p.at(j) == icV {
			j++
		}
		for p.at(j) == icSM {
			j++
		}
		if isZJ(p.at(j)) {
			j++
		}
		return j
	}
	tail := func(j int) int {
		for p.at(j) == icH && (isC(p.at(j+1)) || p.at(j+1) == icV) {
			j = vs(j + 2)
		}
		if p.at(j) == icH {
			return j + 1
		}
		return complexTail(j)
	}
	j := i
	if p.at(j) == icRa && p.at(j+1) == icAs && p.at(j+2) == icH {
		j += 3
	}
	c := p.at(j)
	if isC(c) || c == icV || c == icD || c == icD0 || c == icGB {
		return tail(vs(j + 1)), sylConsonant
	}
	if end := tail(vs(j)); end > i {
		return end, sylBroken
	}
	return i + 1, sylNonIndic
}

func myanmarReorder(sc *shapeCtx) {
	buf := sc.buf
	forEachSyllable(buf, func(start, end int) {
		t := sylType(&buf.Info[start])
		if t != sylConsonant && t != sylBroken {
			return
		}
		info := buf.Info
		base := end
		hasReph := false
		limit := start
		if start+3 <= end && info[start].cat == icRa && info[start+1].cat == icAs && info[start+2].cat == icH {
			limit += 3
			base = start
			hasReph = true
		}
		if !hasReph {
			base = limit
		}
		for i := limit; i < end; i++ {
			if c := info[i].cat; c == icC || c == icRa || c == icV || c == icD || c == icD0 || c == icGB || c == icDottedCircle {
				base = i
				break
			}
		}
		i := start
		if hasReph {
			for ; i < start+3; i++ {
				info[i].pos = posAfterMain
			}
		}
		for ; i < base; i++ {
			info[i].pos = posPreC
		}
		if i < end {
			info[i].pos = posBaseC
			i++
		}
		pos := uint8(posAfterMain)
		for ; i < end; i++ {
			c := info[i].cat
			switch {
			case c == icMR:
				info[i].pos = posPreC
				continue
			case c == icVPre:
				info[i].pos = posPreM
				continue
			case c == icVS:
				info[i].pos = info[i-1].pos
				continue
			case pos == posAfterMain && c == icVBlw:
				pos = posBelowC
				info[i].pos = pos
				continue
			case pos == posBelowC && c == icA:
				info[i].pos = posBeforeSub
				continue
			case pos == posBelowC && c == icVBlw:
				info[i].pos = pos
				continue
			case pos == posBelowC && c != icA:
				pos = posAfterSub
				info[i].pos = pos
				continue
			}
			info[i].pos = pos
		}
		// stable sort by position, merging the whole syllable if moved
		moved := false
		for k := start + 1; k < end; k++ {
			tt := info[k]
			j := k
			for j > start && info[j-1].pos > tt.pos {
				info[j] = info[j-1]
				j--
				moved = true
			}
			info[j] = tt
		}
		if moved {
			buf.mergeClusters(start, end)
		}
	})
}
