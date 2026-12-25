// Derived from HarfBuzz, MIT; see THIRD_PARTY_NOTICES.md.

package ot

func (c *applyCtx) applyGSUB(typ int, st data) bool {
	switch typ {
	case 1:
		return c.singleSubst(st)
	case 2:
		return c.multipleSubst(st)
	case 3:
		return c.alternateSubst(st)
	case 4:
		return c.ligatureSubst(st)
	case 5:
		return c.contextApply(st)
	case 6:
		return c.chainContextApply(st)
	}
	return false
}

// substitute replaces the current glyph (GSUB bookkeeping included).
func (c *applyCtx) substitute(g uint16) {
	b := c.buf
	cur := &b.Info[b.idx]
	cur.props = c.f.substProps(cur.props, g)
	b.replaceGlyph(g)
}

// substProps updates glyph properties for a substituted glyph.
func (f *Font) substProps(old uint16, g uint16) uint16 {
	p := old&gpPreserve | gpSubst
	if f.hasGlyphClasses {
		p |= f.glyphPropsFor(g)
	} else {
		p |= old & (gpClassMask | 0xFF00)
	}
	return p
}

func (c *applyCtx) singleSubst(st data) bool {
	b := c.buf
	g := b.Info[b.idx].Glyph
	idx := coverageIndex(st.sub16(2), g)
	if idx < 0 {
		return false
	}
	switch st.u16(0) {
	case 1:
		c.substitute(uint16(int(g) + st.i16(4)))
		return true
	case 2:
		if idx >= st.u16(4) || !st.has(6+2*idx, 2) {
			return false
		}
		c.substitute(uint16(st.u16(6 + 2*idx)))
		return true
	}
	return false
}

func (c *applyCtx) multipleSubst(st data) bool {
	if st.u16(0) != 1 {
		return false
	}
	b := c.buf
	g := b.Info[b.idx].Glyph
	idx := coverageIndex(st.sub16(2), g)
	if idx < 0 || idx >= st.u16(4) {
		return false
	}
	seq := st.sub16(6 + 2*idx)
	n := seq.u16(0)
	if !seq.has(2, 2*n) {
		return false
	}
	switch n {
	case 0:
		// deletion
		b.skipGlyph()
		return true
	case 1:
		c.substitute(uint16(seq.u16(2)))
		return true
	}
	if len(b.Info)+b.outLen+n > b.maxLen {
		b.failed = true
		return false
	}
	cur := b.Info[b.idx]
	klass := uint16(0)
	if cur.isLigature() {
		klass = gpBase
	}
	for i := 0; i < n; i++ {
		ng := uint16(seq.u16(2 + 2*i))
		o := b.outputGlyph(ng)
		o.props = c.f.substProps(cur.props, ng) | gpMultiplied
		if klass != 0 && !c.f.hasGlyphClasses {
			o.props = o.props&^gpClassMask | klass
		}
		if cur.ligID() == 0 {
			o.lig = uint8(min(i, 15)) // component index, no ligature id
		}
	}
	b.skipGlyph()
	return true
}

func (c *applyCtx) alternateSubst(st data) bool {
	if st.u16(0) != 1 {
		return false
	}
	b := c.buf
	cur := &b.Info[b.idx]
	idx := coverageIndex(st.sub16(2), cur.Glyph)
	if idx < 0 || idx >= st.u16(4) {
		return false
	}
	set := st.sub16(6 + 2*idx)
	n := set.u16(0)
	if n == 0 || c.lookupMask == 0 {
		return false
	}
	shift := 0
	for c.lookupMask>>shift&1 == 0 {
		shift++
	}
	alt := int((c.lookupMask & cur.Mask) >> shift)
	if alt > n || alt == 0 || !set.has(2+2*(alt-1), 2) {
		return false
	}
	c.substitute(uint16(set.u16(2 + 2*(alt-1))))
	return true
}

func (c *applyCtx) ligatureSubst(st data) bool {
	if st.u16(0) != 1 {
		return false
	}
	b := c.buf
	g := b.Info[b.idx].Glyph
	idx := coverageIndex(st.sub16(2), g)
	if idx < 0 || idx >= st.u16(4) {
		return false
	}
	set := st.sub16(6 + 2*idx)
	n := set.u16(0)
	for i := 0; i < n && i < 4096; i++ {
		if !b.spend(1) {
			return false
		}
		lig := set.sub16(2 + 2*i)
		lg := uint16(lig.u16(0))
		cc := lig.u16(2)
		if cc == 0 || cc > maxContextLen || !lig.has(4, 2*(cc-1)) {
			continue
		}
		if cc == 1 {
			c.substitute(lg)
			return true
		}
		m := matcher{kind: 1, vals: lig[4:]}
		end, total, ok := c.matchInput(cc, &m)
		if !ok {
			continue
		}
		c.ligate(cc, end, total, lg)
		return true
	}
	return false
}

// ligate replaces the matched input (c.matchPos[0:count]) with glyph lg
// (HarfBuzz ligate_input).
func (c *applyCtx) ligate(count, end, totalComps int, lg uint16) {
	b := c.buf
	mp := c.matchPos[:count]
	b.mergeClusters(b.idx, end)
	isBaseLig := b.Info[mp[0]].isBase()
	isMarkLig := b.Info[mp[0]].isMark()
	for i := 1; i < count; i++ {
		if !b.Info[mp[i]].isMark() {
			isBaseLig, isMarkLig = false, false
			break
		}
	}
	isLig := !isBaseLig && !isMarkLig
	var klass uint16
	var ligID uint8
	if isLig {
		klass = gpLigature
		ligID = b.allocLigID()
	}
	cur := &b.Info[b.idx]
	lastLigID := cur.ligID()
	lastNumComps := cur.ligNumComps()
	compsSoFar := lastNumComps
	if isLig {
		cur.setLigPropsBase(ligID, totalComps)
		if cur.gc() == GCMn {
			cur.uprops = cur.uprops&^upGCMask | uint16(GCLo)
		}
	}
	// replace glyph with ligature
	p := c.f.substProps(cur.props, lg) | gpLigated
	if !c.f.hasGlyphClasses && klass != 0 {
		p = p&^gpClassMask | klass
	}
	cur.props = p
	b.replaceGlyph(lg)
	for i := 1; i < count; i++ {
		for b.idx < mp[i] && !b.failed {
			if isLig {
				thisComp := int(b.Info[b.idx].ligComp())
				if thisComp == 0 {
					thisComp = lastNumComps
				}
				nc := compsSoFar - lastNumComps + min(thisComp, lastNumComps)
				b.Info[b.idx].setLigPropsMark(ligID, nc)
			}
			b.nextGlyph()
		}
		if b.idx >= len(b.Info) {
			break
		}
		lastLigID = b.Info[b.idx].ligID()
		lastNumComps = b.Info[b.idx].ligNumComps()
		compsSoFar += lastNumComps
		b.skipGlyph()
	}
	if !isMarkLig && lastLigID != 0 {
		for i := b.idx; i < len(b.Info); i++ {
			if b.Info[i].ligID() != lastLigID {
				break
			}
			thisComp := int(b.Info[i].ligComp())
			if thisComp == 0 {
				break
			}
			nc := compsSoFar - lastNumComps + min(thisComp, lastNumComps)
			b.Info[i].setLigPropsMark(ligID, nc)
		}
	}
}

// ---- contextual (shared by GSUB 5/6 and GPOS 7/8) ----

// ruleApply matches one context rule (input values at in[0:inCount-1],
// optional backtrack/lookahead) and applies its lookup records.
func (c *applyCtx) ruleApply(inCount int, in *matcher, bc int, back *matcher, lc int, ahead *matcher, recs data, nrec int) bool {
	if inCount < 1 || inCount+bc+lc > maxContextLen*2 {
		return false
	}
	end, _, ok := c.matchInput(inCount, in)
	if !ok {
		return false
	}
	if bc > 0 {
		if _, ok := c.matchBacktrack(bc, back); !ok {
			return false
		}
	}
	if lc > 0 {
		if _, ok := c.matchLookahead(lc, ahead, end); !ok {
			return false
		}
	}
	if !c.gpos {
		c.buf.mergeClusters(c.buf.idx, end)
	}
	c.applyLookupRecords(inCount, recs, nrec, end)
	return true
}

func (c *applyCtx) contextApply(st data) bool {
	b := c.buf
	g := b.Info[b.idx].Glyph
	switch st.u16(0) {
	case 1:
		idx := coverageIndex(st.sub16(2), g)
		if idx < 0 || idx >= st.u16(4) {
			return false
		}
		rs := st.sub16(6 + 2*idx)
		n := rs.u16(0)
		for i := 0; i < n && i < 4096; i++ {
			if !b.spend(1) {
				return false
			}
			r := rs.sub16(2 + 2*i)
			gc, lc := r.u16(0), r.u16(2)
			if gc == 0 || !r.has(4, 2*(gc-1)+4*lc) {
				continue
			}
			m := matcher{kind: 1, vals: r[4:]}
			if c.ruleApply(gc, &m, 0, nil, 0, nil, r[4+2*(gc-1):], lc) {
				return true
			}
		}
	case 2:
		if coverageIndex(st.sub16(2), g) < 0 {
			return false
		}
		cd := st.sub16(4)
		cls := classOf(cd, g)
		if cls >= st.u16(6) {
			return false
		}
		rs := st.sub16(8 + 2*cls)
		n := rs.u16(0)
		for i := 0; i < n && i < 4096; i++ {
			if !b.spend(1) {
				return false
			}
			r := rs.sub16(2 + 2*i)
			gc, lc := r.u16(0), r.u16(2)
			if gc == 0 || !r.has(4, 2*(gc-1)+4*lc) {
				continue
			}
			m := matcher{kind: 2, vals: r[4:], cd: cd}
			if c.ruleApply(gc, &m, 0, nil, 0, nil, r[4+2*(gc-1):], lc) {
				return true
			}
		}
	case 3:
		gc, lc := st.u16(2), st.u16(4)
		if gc == 0 || !st.has(6, 2*gc+4*lc) {
			return false
		}
		if coverageIndex(st.sub16(6), g) < 0 {
			return false
		}
		m := matcher{kind: 3, vals: st[8:], base: st}
		return c.ruleApply(gc, &m, 0, nil, 0, nil, st[6+2*gc:], lc)
	}
	return false
}

func (c *applyCtx) chainContextApply(st data) bool {
	b := c.buf
	g := b.Info[b.idx].Glyph
	switch st.u16(0) {
	case 1:
		idx := coverageIndex(st.sub16(2), g)
		if idx < 0 || idx >= st.u16(4) {
			return false
		}
		rs := st.sub16(6 + 2*idx)
		n := rs.u16(0)
		for i := 0; i < n && i < 4096; i++ {
			if !b.spend(1) {
				return false
			}
			r := rs.sub16(2 + 2*i)
			if c.chainRule(r, 1, nil, nil, nil, nil) {
				return true
			}
		}
	case 2:
		if coverageIndex(st.sub16(2), g) < 0 {
			return false
		}
		bcd, icd, lcd := st.sub16(4), st.sub16(6), st.sub16(8)
		cls := classOf(icd, g)
		if cls >= st.u16(10) {
			return false
		}
		rs := st.sub16(12 + 2*cls)
		n := rs.u16(0)
		for i := 0; i < n && i < 4096; i++ {
			if !b.spend(1) {
				return false
			}
			r := rs.sub16(2 + 2*i)
			if c.chainRule(r, 2, bcd, icd, lcd, nil) {
				return true
			}
		}
	case 3:
		bc := st.u16(2)
		o := 4 + 2*bc
		ic := st.u16(o)
		o2 := o + 2 + 2*ic
		lc := st.u16(o2)
		o3 := o2 + 2 + 2*lc
		nrec := st.u16(o3)
		if ic == 0 || !st.has(o3+2, 4*nrec) {
			return false
		}
		if coverageIndex(st.sub16(o+2), g) < 0 {
			return false
		}
		back := matcher{kind: 3, vals: st[4:], base: st}
		in := matcher{kind: 3, vals: st[o+4:], base: st}
		ahead := matcher{kind: 3, vals: st[o2+2:], base: st}
		return c.ruleApply(ic, &in, bc, &back, lc, &ahead, st[o3+2:], nrec)
	}
	return false
}

// chainRule applies a ChainRule / ChainClassRule (formats 1 and 2).
func (c *applyCtx) chainRule(r data, kind int, bcd, icd, lcd data, _ data) bool {
	bc := r.u16(0)
	o := 2 + 2*bc
	ic := r.u16(o)
	if ic == 0 {
		return false
	}
	o2 := o + 2 + 2*(ic-1)
	lc := r.u16(o2)
	o3 := o2 + 2 + 2*lc
	nrec := r.u16(o3)
	if !r.has(o3+2, 4*nrec) {
		return false
	}
	back := matcher{kind: kind, vals: r[2:], cd: bcd}
	in := matcher{kind: kind, vals: r[o+2:], cd: icd}
	ahead := matcher{kind: kind, vals: r[o2+2:], cd: lcd}
	return c.ruleApply(ic, &in, bc, &back, lc, &ahead, r[o3+2:], nrec)
}

// applyReverseChain applies a ReverseChainSingleSubst subtable in place.
func (c *applyCtx) applyReverseChain(st data) bool {
	if st.u16(0) != 1 || c.nesting != maxNesting {
		return false
	}
	b := c.buf
	g := b.Info[b.idx].Glyph
	idx := coverageIndex(st.sub16(2), g)
	if idx < 0 {
		return false
	}
	bc := st.u16(4)
	o := 6 + 2*bc
	lc := st.u16(o)
	o2 := o + 2 + 2*lc
	gc := st.u16(o2)
	if idx >= gc || !st.has(o2+2, 2*gc) {
		return false
	}
	// backtrack: glyphs before idx in Info (in place)
	back := matcher{kind: 3, vals: st[6:], base: st}
	it := skipIter{c: c, arr: b.Info, idx: b.idx, end: len(b.Info), flag: c.lookupFlag, markSet: c.markSet, m: &back, mask: ^uint32(0), ignoreZWJ: true, ignoreZWNJ: c.autoZWNJ}
	for i := 0; i < bc; i++ {
		if !it.prev() {
			return false
		}
	}
	ahead := matcher{kind: 3, vals: st[o+2:], base: st}
	it2 := skipIter{c: c, arr: b.Info, idx: b.idx, end: len(b.Info), flag: c.lookupFlag, markSet: c.markSet, m: &ahead, mask: ^uint32(0), ignoreZWJ: true, ignoreZWNJ: c.autoZWNJ}
	for i := 0; i < lc; i++ {
		if !it2.next() {
			return false
		}
	}
	ng := uint16(st.u16(o2 + 2 + 2*idx))
	cur := &b.Info[b.idx]
	cur.props = c.f.substProps(cur.props, ng)
	cur.Glyph = ng
	return true
}
