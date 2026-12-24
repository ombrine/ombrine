// Derived from HarfBuzz, MIT; see THIRD_PARTY_NOTICES.md.

package ot

import "math/bits"

func (c *applyCtx) applyGPOS(typ int, st data) bool {
	switch typ {
	case 1:
		return c.singlePos(st)
	case 2:
		return c.pairPos(st)
	case 3:
		return c.cursivePos(st)
	case 4:
		return c.markBasePos(st)
	case 5:
		return c.markLigPos(st)
	case 6:
		return c.markMarkPos(st)
	case 7:
		return c.contextApply(st)
	case 8:
		return c.chainContextApply(st)
	}
	return false
}

func valueSize(format int) int { return 2 * bits.OnesCount16(uint16(format&0xFF)) }

// applyValue adds a ValueRecord at v (format fmt, device offsets relative
// to base) to pos.
func (c *applyCtx) applyValue(base data, v data, format int, pos *GlyphPos) {
	o := 0
	rd := func() int { x := v.i16(o); o += 2; return x }
	if format&1 != 0 {
		pos.XOffset += float64(rd())
	}
	if format&2 != 0 {
		pos.YOffset += float64(rd())
	}
	if format&4 != 0 {
		pos.XAdvance += float64(rd())
	}
	if format&8 != 0 {
		pos.YAdvance += float64(rd())
	}
	if format&0xF0 == 0 || c.f.varStore == nil {
		return
	}
	dev := func() data { x := v.u16(o); o += 2; return base.sub(x) }
	if format&0x10 != 0 {
		pos.XOffset += c.f.deviceDelta(dev())
	}
	if format&0x20 != 0 {
		pos.YOffset += c.f.deviceDelta(dev())
	}
	if format&0x40 != 0 {
		pos.XAdvance += c.f.deviceDelta(dev())
	}
	if format&0x80 != 0 {
		pos.YAdvance += c.f.deviceDelta(dev())
	}
}

func (c *applyCtx) singlePos(st data) bool {
	b := c.buf
	idx := coverageIndex(st.sub16(2), b.Info[b.idx].Glyph)
	if idx < 0 {
		return false
	}
	vf := st.u16(4)
	switch st.u16(0) {
	case 1:
		c.applyValue(st, st[min(6, len(st)):], vf, &b.Pos[b.idx])
	case 2:
		if idx >= st.u16(6) {
			return false
		}
		off := 8 + idx*valueSize(vf)
		if !st.has(off, valueSize(vf)) {
			return false
		}
		c.applyValue(st, st[off:], vf, &b.Pos[b.idx])
	default:
		return false
	}
	b.idx++
	return true
}

func (c *applyCtx) pairPos(st data) bool {
	b := c.buf
	first := b.Info[b.idx].Glyph
	idx := coverageIndex(st.sub16(2), first)
	if idx < 0 {
		return false
	}
	it := c.inputIter(nil, false)
	if !it.next() {
		return false
	}
	j := it.idx
	second := b.Info[j].Glyph
	vf1, vf2 := st.u16(4), st.u16(6)
	s1, s2 := valueSize(vf1), valueSize(vf2)
	switch st.u16(0) {
	case 1:
		if idx >= st.u16(8) {
			return false
		}
		ps := st.sub16(10 + 2*idx)
		n := ps.u16(0)
		rec := 2 + s1 + s2
		if !ps.has(2, n*rec) {
			n = (len(ps) - 2) / max(rec, 1)
		}
		lo, hi := 0, n
		for lo < hi {
			m := (lo + hi) / 2
			r := 2 + m*rec
			g := uint16(ps.u16(r))
			switch {
			case g < second:
				lo = m + 1
			case g > second:
				hi = m
			default:
				c.applyValue(ps, ps[r+2:], vf1, &b.Pos[b.idx])
				c.applyValue(ps, ps[r+2+s1:], vf2, &b.Pos[j])
				if vf2 != 0 {
					j++
				}
				b.idx = j
				return true
			}
		}
		return false
	case 2:
		c1 := classOf(st.sub16(8), first)
		c2 := classOf(st.sub16(10), second)
		n1, n2 := st.u16(12), st.u16(14)
		if c1 >= n1 || c2 >= n2 {
			return false
		}
		rec := s1 + s2
		off := 16 + (c1*n2+c2)*rec
		if !st.has(off, rec) {
			return false
		}
		c.applyValue(st, st[off:], vf1, &b.Pos[b.idx])
		c.applyValue(st, st[off+s1:], vf2, &b.Pos[j])
		if vf2 != 0 {
			j++
		}
		b.idx = j
		return true
	}
	return false
}

// anchor returns the coordinates of an Anchor table.
func (c *applyCtx) anchor(a data) (x, y float64) {
	x, y = float64(a.i16(2)), float64(a.i16(4))
	if a.u16(0) == 3 && c.f.varStore != nil {
		x += c.f.deviceDelta(a.sub16(6))
		y += c.f.deviceDelta(a.sub16(8))
	}
	return
}

func (c *applyCtx) cursivePos(st data) bool {
	if st.u16(0) != 1 {
		return false
	}
	b := c.buf
	cov := st.sub16(2)
	n := st.u16(4)
	ti := coverageIndex(cov, b.Info[b.idx].Glyph)
	if ti < 0 || ti >= n {
		return false
	}
	entry := st.sub16(6 + 4*ti)
	if entry == nil {
		return false
	}
	it := c.inputIter(nil, false)
	if !it.prev() {
		return false
	}
	pi := coverageIndex(cov, b.Info[it.idx].Glyph)
	if pi < 0 || pi >= n {
		return false
	}
	exit := st.sub16(6 + 4*pi + 2)
	if exit == nil {
		return false
	}
	i, j := it.idx, b.idx
	exitX, exitY := c.anchor(exit)
	entryX, entryY := c.anchor(entry)
	pos := b.Pos
	if !c.rtl {
		pos[i].XAdvance = exitX + pos[i].XOffset
		d := entryX + pos[j].XOffset
		pos[j].XAdvance -= d
		pos[j].XOffset -= d
	} else {
		d := exitX + pos[i].XOffset
		pos[i].XAdvance -= d
		pos[i].XOffset -= d
		pos[j].XAdvance = entryX + pos[j].XOffset
	}
	child, parent := i, j
	yOff := entryY - exitY
	if c.lookupFlag&lfRightToLeft == 0 {
		child, parent = parent, child
		yOff = -yOff
	}
	if parent-child > 32000 || child-parent > 32000 {
		b.idx++
		return true
	}
	reverseCursiveMinorOffset(pos, child, parent, 1<<14)
	pos[child].attachType = attachCursive
	pos[child].attachChain = int16(parent - child)
	pos[child].YOffset = yOff
	if int(pos[parent].attachChain) == -int(pos[child].attachChain) {
		pos[parent].attachChain = 0
		pos[parent].YOffset = 0
	}
	b.idx++
	return true
}

func reverseCursiveMinorOffset(pos []GlyphPos, i, newParent, depth int) {
	chain, typ := int(pos[i].attachChain), pos[i].attachType
	if chain == 0 || typ&attachCursive == 0 || depth <= 0 {
		return
	}
	pos[i].attachChain = 0
	j := i + chain
	if j == newParent || j < 0 || j >= len(pos) {
		return
	}
	reverseCursiveMinorOffset(pos, j, newParent, depth-1)
	pos[j].YOffset = -pos[i].YOffset
	pos[j].attachChain = int16(-chain)
	pos[j].attachType = typ
}

// markArrayApply attaches the current mark to the glyph at glyphPos using
// mark record markIndex and anchor row/column from the anchor matrix.
func (c *applyCtx) markArrayApply(markArray data, markIndex int, anchors data, row, classCount int, glyphPos int) bool {
	b := c.buf
	if markIndex >= markArray.u16(0) {
		return false
	}
	rec := 2 + 4*markIndex
	klass := markArray.u16(rec)
	markAnchor := markArray.sub16(rec + 2)
	if klass >= classCount || markAnchor == nil || b.idx-glyphPos > 32000 {
		return false
	}
	if row >= anchors.u16(0) {
		return false
	}
	ao := anchors.u16(2 + 2*(row*classCount+klass))
	if ao == 0 {
		return false
	}
	ga := anchors.sub(ao)
	if ga == nil {
		return false
	}
	mx, my := c.anchor(markAnchor)
	bx, by := c.anchor(ga)
	o := &b.Pos[b.idx]
	o.XOffset = bx - mx
	o.YOffset = by - my
	o.attachType = attachMark
	o.attachChain = int16(glyphPos - b.idx)
	b.idx++
	return true
}

// acceptBase implements HarfBuzz's MultipleSubst first-component rule.
func acceptBase(info []GlyphInfo, idx int) bool {
	g := &info[idx]
	if !g.isMultiplied() || g.ligComp() == 0 || idx == 0 {
		return true
	}
	p := &info[idx-1]
	return p.isMark() || !p.isMultiplied() || g.ligID() != p.ligID() || g.ligComp() != p.ligComp()+1
}

// findBase searches backwards for the base a mark attaches to.
func (c *applyCtx) findBase(baseCov data) int {
	b := c.buf
	if c.lastBaseUntil > b.idx {
		c.lastBaseUntil = 0
		c.lastBase = -1
	}
	it := skipIter{c: c, arr: b.Info, flag: lfIgnoreMarks, markSet: c.markSet, mask: c.lookupMask, ignoreZWJ: c.autoZWJ, ignoreZWNJ: true}
	for j := b.idx; j > c.lastBaseUntil; j-- {
		if !b.spend(1) {
			return -1
		}
		info := &b.Info[j-1]
		skip := it.maySkip(info)
		if skip == skipYes {
			continue
		}
		m := it.mayMatch(info)
		if m == matchYes || (m == matchMaybe && skip == skipNo) {
			if !acceptBase(b.Info, j-1) && coverageIndex(baseCov, info.Glyph) < 0 {
				continue
			}
			c.lastBase = j - 1
			break
		}
	}
	c.lastBaseUntil = b.idx
	return c.lastBase
}

func (c *applyCtx) markBasePos(st data) bool {
	if st.u16(0) != 1 {
		return false
	}
	b := c.buf
	mi := coverageIndex(st.sub16(2), b.Info[b.idx].Glyph)
	if mi < 0 {
		return false
	}
	baseCov := st.sub16(4)
	j := c.findBase(baseCov)
	if j < 0 {
		return false
	}
	bi := coverageIndex(baseCov, b.Info[j].Glyph)
	if bi < 0 {
		return false
	}
	return c.markArrayApply(st.sub16(8), mi, st.sub16(10), bi, st.u16(6), j)
}

func (c *applyCtx) markLigPos(st data) bool {
	if st.u16(0) != 1 {
		return false
	}
	b := c.buf
	mi := coverageIndex(st.sub16(2), b.Info[b.idx].Glyph)
	if mi < 0 {
		return false
	}
	ligCov := st.sub16(4)
	j := c.findBase(ligCov)
	if j < 0 {
		return false
	}
	li := coverageIndex(ligCov, b.Info[j].Glyph)
	if li < 0 {
		return false
	}
	la := st.sub16(10)
	if li >= la.u16(0) {
		return false
	}
	attach := la.sub16(2 + 2*li)
	comps := attach.u16(0)
	if comps == 0 {
		return false
	}
	ligID := b.Info[j].ligID()
	markID := b.Info[b.idx].ligID()
	markComp := int(b.Info[b.idx].ligComp())
	comp := comps - 1
	if ligID != 0 && ligID == markID && markComp > 0 {
		comp = min(comps, markComp) - 1
	}
	return c.markArrayApply(st.sub16(8), mi, attach, comp, st.u16(6), j)
}

func (c *applyCtx) markMarkPos(st data) bool {
	if st.u16(0) != 1 {
		return false
	}
	b := c.buf
	mi := coverageIndex(st.sub16(2), b.Info[b.idx].Glyph)
	if mi < 0 {
		return false
	}
	it := c.inputIter(nil, false)
	it.flag = c.lookupFlag &^ lfIgnoreFlags
	if !it.prev() {
		return false
	}
	j := it.idx
	if !b.Info[j].isMark() {
		return false
	}
	id1, id2 := b.Info[b.idx].ligID(), b.Info[j].ligID()
	c1, c2 := b.Info[b.idx].ligComp(), b.Info[j].ligComp()
	good := false
	if id1 == id2 {
		good = id1 == 0 || c1 == c2
	} else {
		good = (id1 > 0 && c1 == 0) || (id2 > 0 && c2 == 0)
	}
	if !good {
		return false
	}
	m2 := coverageIndex(st.sub16(4), b.Info[j].Glyph)
	if m2 < 0 {
		return false
	}
	return c.markArrayApply(st.sub16(8), mi, st.sub16(10), m2, st.u16(6), j)
}

// propagateAttachments resolves mark and cursive attachment chains into
// offsets (after all GPOS lookups).
func propagateAttachments(pos []GlyphPos, rtl bool) {
	for i := range pos {
		propagateOne(pos, i, rtl, 64)
	}
}

func propagateOne(pos []GlyphPos, i int, rtl bool, nesting int) {
	chain, typ := int(pos[i].attachChain), pos[i].attachType
	if chain == 0 {
		return
	}
	pos[i].attachChain = 0
	j := i + chain
	if j < 0 || j >= len(pos) || nesting <= 0 {
		return
	}
	propagateOne(pos, j, rtl, nesting-1)
	if typ&attachCursive != 0 {
		pos[i].YOffset += pos[j].YOffset
		return
	}
	pos[i].XOffset += pos[j].XOffset
	pos[i].YOffset += pos[j].YOffset
	if j >= i {
		return
	}
	if !rtl {
		for k := j; k < i; k++ {
			pos[i].XOffset -= pos[k].XAdvance
			pos[i].YOffset -= pos[k].YAdvance
		}
	} else {
		for k := j + 1; k < i+1; k++ {
			pos[i].XOffset += pos[k].XAdvance
			pos[i].YOffset += pos[k].YAdvance
		}
	}
}
