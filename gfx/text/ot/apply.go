// Derived from HarfBuzz, MIT; see THIRD_PARTY_NOTICES.md.

package ot

// applyCtx carries the state of applying one lookup to a buffer.
type applyCtx struct {
	f       *Font
	lt      *layoutTable
	buf     *Buffer
	gpos    bool
	rtl     bool
	nesting int

	lookupIndex int
	lookupMask  uint32
	lookupFlag  uint16
	markSet     int
	autoZWJ     bool
	autoZWNJ    bool
	perSyllable bool
	random      bool

	lastBase      int
	lastBaseUntil int

	matchPos [maxContextLen]int
}

func (c *applyCtx) setLookup(lk *lookup) {
	c.lookupFlag = lk.flag
	c.markSet = lk.markSet
}

// checkGlyph reports whether info takes part in the current lookup
// according to the lookup flags.
func (c *applyCtx) checkGlyph(info *GlyphInfo, flag uint16, markSet int) bool {
	p := info.props
	if p&uint16(flag)&lfIgnoreFlags != 0 {
		return false
	}
	if p&gpMark != 0 {
		if flag&lfUseMarkFilterSet != 0 {
			return c.f.inMarkSet(markSet, info.Glyph)
		}
		if flag&lfMarkAttachTypeMsk != 0 {
			return flag&lfMarkAttachTypeMsk == p&0xFF00
		}
	}
	return true
}

const (
	skipNo = iota
	skipYes
	skipMaybe
)

// matcher matches glyph i of a rule sequence.
type matcher struct {
	kind int  // 0 none, 1 glyph, 2 class, 3 coverage
	vals data // u16 array of values / coverage offsets
	cd   data // class def
	base data // coverage offset base
}

func (m *matcher) match(i int, g uint16) bool {
	switch m.kind {
	case 1:
		return uint16(m.vals.u16(2*i)) == g
	case 2:
		return classOf(m.cd, g) == m.vals.u16(2*i)
	case 3:
		return coverageIndex(m.base.sub16Value(m.vals.u16(2*i)), g) >= 0
	}
	return true
}

// sub16Value follows a raw 16-bit offset value.
func (d data) sub16Value(off int) data { return d.sub(off) }

// skipIter walks the buffer skipping glyphs per lookup flags.
type skipIter struct {
	c          *applyCtx
	arr        []GlyphInfo
	idx        int
	end        int
	mask       uint32
	flag       uint16
	markSet    int
	ignoreZWJ  bool
	ignoreZWNJ bool
	syllable   uint8
	m          *matcher
	mi         int // index of the next rule element
}

func (it *skipIter) maySkip(info *GlyphInfo) int {
	if !it.c.checkGlyph(info, it.flag, it.markSet) {
		return skipYes
	}
	if info.isIgnorableNotHidden() && (it.ignoreZWNJ || !info.isZWNJ()) && (it.ignoreZWJ || !info.isZWJ()) {
		return skipMaybe
	}
	return skipNo
}

const (
	matchNo = iota
	matchYes
	matchMaybe
)

func (it *skipIter) mayMatch(info *GlyphInfo) int {
	if info.Mask&it.mask == 0 {
		return matchNo
	}
	if it.syllable != 0 && info.syllable != it.syllable {
		return matchNo
	}
	if it.m != nil && it.m.kind != 0 {
		if it.m.match(it.mi, info.Glyph) {
			return matchYes
		}
		return matchNo
	}
	return matchMaybe
}

func (it *skipIter) next() bool {
	for it.idx+1 < it.end {
		if !it.c.buf.spend(1) {
			return false
		}
		it.idx++
		info := &it.arr[it.idx]
		skip := it.maySkip(info)
		if skip == skipYes {
			continue
		}
		m := it.mayMatch(info)
		if m == matchYes || (m == matchMaybe && skip == skipNo) {
			it.mi++
			return true
		}
		if skip == skipNo {
			return false
		}
	}
	return false
}

func (it *skipIter) prev() bool {
	for it.idx > 0 {
		if !it.c.buf.spend(1) {
			return false
		}
		it.idx--
		info := &it.arr[it.idx]
		skip := it.maySkip(info)
		if skip == skipYes {
			continue
		}
		m := it.mayMatch(info)
		if m == matchYes || (m == matchMaybe && skip == skipNo) {
			it.mi++
			return true
		}
		if skip == skipNo {
			return false
		}
	}
	return false
}

// inputIter returns an iterator over the input after the current glyph.
func (c *applyCtx) inputIter(m *matcher, contextMatch bool) skipIter {
	b := c.buf
	it := skipIter{c: c, arr: b.Info, idx: b.idx, end: len(b.Info), flag: c.lookupFlag, markSet: c.markSet, m: m}
	it.ignoreZWNJ = c.gpos || (contextMatch && c.autoZWNJ)
	it.ignoreZWJ = contextMatch || c.autoZWJ
	if contextMatch {
		it.mask = ^uint32(0)
	} else {
		it.mask = c.lookupMask
	}
	if c.perSyllable && b.idx < len(b.Info) {
		it.syllable = b.Info[b.idx].syllable
	}
	return it
}

// backtrackIter iterates backwards over already-processed glyphs.
func (c *applyCtx) backtrackIter(m *matcher) skipIter {
	b := c.buf
	it := skipIter{c: c, flag: c.lookupFlag, markSet: c.markSet, m: m, mask: ^uint32(0)}
	if c.gpos {
		it.arr = b.Info
		it.idx = b.idx
	} else {
		it.arr = b.outInfo()[:b.outLen]
		it.idx = b.outLen
	}
	it.end = len(it.arr)
	it.ignoreZWNJ = c.gpos || c.autoZWNJ
	it.ignoreZWJ = true
	if c.perSyllable && b.idx < len(b.Info) {
		it.syllable = b.Info[b.idx].syllable
	}
	return it
}

// matchInput matches the input sequence (count elements including the
// current glyph; m matches elements 1..count-1 as indices 0..count-2).
// Fills c.matchPos[0:count] with absolute Info indices and returns the end
// index (exclusive) and the total ligature component count.
func (c *applyCtx) matchInput(count int, m *matcher) (end int, totalComps int, ok bool) {
	if count > maxContextLen || count < 1 {
		return 0, 0, false
	}
	b := c.buf
	it := c.inputIter(m, false)
	first := &b.Info[b.idx]
	firstLigID := first.ligID()
	firstLigComp := first.ligComp()
	totalComps = first.ligNumComps()
	c.matchPos[0] = b.idx
	const (
		ligbaseNotChecked = iota
		ligbaseMayNotSkip
		ligbaseMaySkip
	)
	ligbase := ligbaseNotChecked
	for i := 1; i < count; i++ {
		if !it.next() {
			return 0, 0, false
		}
		c.matchPos[i] = it.idx
		info := &b.Info[it.idx]
		thisLigID := info.ligID()
		thisLigComp := info.ligComp()
		if firstLigID != 0 && firstLigComp != 0 {
			// first is a mark attached to a ligature component: only
			// ligate with marks on the same component
			if firstLigID != thisLigID || firstLigComp != thisLigComp {
				if ligbase == ligbaseNotChecked {
					found := false
					out := b.outInfo()
					j := b.outLen
					for j > 0 && out[j-1].ligID() == firstLigID {
						j--
						if out[j].ligComp() == 0 {
							found = true
							break
						}
					}
					if found && c.checkGlyph(&out[j], uint16(c.lookupFlag)|lfIgnoreMarks, c.markSet) {
						ligbase = ligbaseMaySkip
					} else {
						ligbase = ligbaseMayNotSkip
					}
				}
				if ligbase == ligbaseMayNotSkip {
					return 0, 0, false
				}
			}
		} else if thisLigID != 0 && thisLigComp != 0 && thisLigID != firstLigID {
			// don't ligate a mark of another ligature
			return 0, 0, false
		}
		totalComps += info.ligNumComps()
	}
	return it.idx + 1, totalComps, true
}

func (c *applyCtx) matchBacktrack(count int, m *matcher) (start int, ok bool) {
	it := c.backtrackIter(m)
	for i := 0; i < count; i++ {
		if !it.prev() {
			return 0, false
		}
	}
	return it.idx, true
}

func (c *applyCtx) matchLookahead(count int, m *matcher, startIndex int) (end int, ok bool) {
	it := c.inputIter(m, true)
	it.idx = startIndex - 1
	for i := 0; i < count; i++ {
		if !it.next() {
			return 0, false
		}
	}
	return it.idx + 1, true
}

// ---- lookup application ----

// applyLookupPass applies lookup index li to the whole buffer with mask.
func (c *applyCtx) applyLookupPass(li int, mask uint32, autoZWJ, autoZWNJ, perSyllable, random bool) {
	lt := c.lt
	if li < 0 || li >= len(lt.lookups) {
		return
	}
	lk := &lt.lookups[li]
	if len(lk.subs) == 0 {
		return
	}
	b := c.buf
	c.lookupIndex = li
	c.lookupMask = mask
	c.autoZWJ, c.autoZWNJ = autoZWJ, autoZWNJ
	c.perSyllable = perSyllable
	c.random = random
	c.setLookup(lk)
	c.nesting = maxNesting
	c.lastBase, c.lastBaseUntil = -1, 0
	if lk.reverse {
		// reverse chaining single substitution: in place, end to start
		b.idx = len(b.Info) - 1
		for b.idx >= 0 && !b.failed {
			info := &b.Info[b.idx]
			if info.Mask&mask != 0 && lk.digest.may(info.Glyph) && c.checkGlyph(info, lk.flag, lk.markSet) {
				for _, st := range lk.subs {
					if !b.spend(1) {
						break
					}
					if c.applyReverseChain(st) {
						break
					}
				}
			}
			b.idx--
		}
		b.idx = 0
		return
	}
	if c.gpos {
		b.idx = 0
		for b.idx < len(b.Info) && !b.failed {
			info := &b.Info[b.idx]
			if info.Mask&mask != 0 && lk.digest.may(info.Glyph) && c.checkGlyph(info, lk.flag, lk.markSet) {
				if c.applySubtables(lk) {
					continue
				}
			}
			b.idx++
		}
		b.idx = 0
		return
	}
	b.clearOutput()
	for b.idx < len(b.Info) && !b.failed {
		info := &b.Info[b.idx]
		if info.Mask&mask != 0 && lk.digest.may(info.Glyph) && c.checkGlyph(info, lk.flag, lk.markSet) {
			if c.applySubtables(lk) {
				continue
			}
		}
		b.nextGlyph()
	}
	b.swap()
}

func (c *applyCtx) applySubtables(lk *lookup) bool {
	g := c.buf.Info[c.buf.idx].Glyph
	for i, st := range lk.subs {
		if i < len(lk.subDig) && !lk.subDig[i].may(g) {
			continue
		}
		if !c.buf.spend(1) {
			return false
		}
		var ok bool
		if c.gpos {
			ok = c.applyGPOS(lk.typ, st)
		} else {
			ok = c.applyGSUB(lk.typ, st)
		}
		if ok {
			return true
		}
	}
	return false
}

// recurse applies lookup li once at the current position (nested lookup
// of a contextual rule).
func (c *applyCtx) recurse(li int) bool {
	if c.nesting <= 0 || li < 0 || li >= len(c.lt.lookups) {
		return false
	}
	lk := &c.lt.lookups[li]
	b := c.buf
	if b.idx >= len(b.Info) || len(lk.subs) == 0 || lk.reverse {
		return false
	}
	info := &b.Info[b.idx]
	if !lk.digest.may(info.Glyph) || !c.checkGlyph(info, lk.flag, lk.markSet) {
		return false
	}
	saveFlag, saveSet, saveIdx := c.lookupFlag, c.markSet, c.lookupIndex
	saveLB, saveLBU := c.lastBase, c.lastBaseUntil
	c.lookupFlag, c.markSet, c.lookupIndex = lk.flag, lk.markSet, li
	c.lastBase, c.lastBaseUntil = -1, 0
	c.nesting--
	ok := c.applySubtables(lk)
	c.nesting++
	c.lookupFlag, c.markSet, c.lookupIndex = saveFlag, saveSet, saveIdx
	c.lastBase, c.lastBaseUntil = saveLB, saveLBU
	return ok
}

func (c *applyCtx) backtrackLen() int {
	if c.gpos {
		return c.buf.idx
	}
	return c.buf.outLen
}

func (c *applyCtx) lookaheadLen() int { return len(c.buf.Info) - c.buf.idx }

func (c *applyCtx) moveTo(i int) bool {
	if c.gpos {
		if i < 0 || i > len(c.buf.Info) {
			return false
		}
		c.buf.idx = i
		return true
	}
	return c.buf.moveTo(i)
}

// applyLookupRecords runs the nested lookups of a matched contextual rule
// (HarfBuzz apply_lookup). count elements matched, ending at matchEnd.
func (c *applyCtx) applyLookupRecords(count int, recs data, nrec int, matchEnd int) {
	b := c.buf
	bl := c.backtrackLen()
	end := bl + matchEnd - b.idx
	delta := bl - b.idx
	mp := c.matchPos[:]
	for j := 0; j < count; j++ {
		mp[j] += delta
	}
	for i := 0; i < nrec && !b.failed; i++ {
		seq := recs.u16(4 * i)
		li := recs.u16(4*i + 2)
		if seq >= count {
			continue
		}
		origLen := c.backtrackLen() + c.lookaheadLen()
		if mp[seq] >= origLen {
			continue
		}
		if !c.moveTo(mp[seq]) {
			break
		}
		if !b.spend(1) {
			break
		}
		if !c.recurse(li) {
			continue
		}
		newLen := c.backtrackLen() + c.lookaheadLen()
		d := newLen - origLen
		if d == 0 {
			continue
		}
		end += d
		if end < mp[seq] {
			d += mp[seq] - end
			end = mp[seq]
		}
		next := seq + 1
		if d > 0 {
			if d+count > maxContextLen {
				break
			}
		} else {
			if d < next-count {
				d = next - count
			}
			next -= d
		}
		copy(mp[next+d:count+d], mp[next:count])
		next += d
		count += d
		for j := seq + 1; j < next; j++ {
			mp[j] = mp[j-1] + 1
		}
		for ; next < count; next++ {
			mp[next] += d
		}
	}
	c.moveTo(end)
}

// wouldSubstitute reports whether applying lookups (GSUB indices) to the
// glyph sequence changes it, with no surrounding context (HarfBuzz
// would_substitute, approximated by running the lookups).
func (f *Font) wouldSubstitute(lookups []int, glyphs ...uint16) bool {
	if f.gsub == nil || len(lookups) == 0 {
		return false
	}
	f.gsub.init()
	b := &Buffer{maxOps: 4096, maxLen: 64}
	for _, g := range glyphs {
		gi := GlyphInfo{Glyph: g, Mask: ^uint32(0)}
		gi.props = f.glyphPropsFor(g)
		if !f.hasGlyphClasses {
			gi.props = gpBase
		}
		b.Info = append(b.Info, gi)
	}
	c := &applyCtx{f: f, lt: f.gsub, buf: b}
	for _, li := range lookups {
		c.applyLookupPass(li, ^uint32(0), true, true, false, false)
		if b.failed {
			return false
		}
	}
	if len(b.Info) != len(glyphs) {
		return true
	}
	for i, g := range glyphs {
		if b.Info[i].Glyph != g {
			return true
		}
	}
	return false
}

// featureLookupIndices returns the GSUB lookups of feature tag for the
// plan's language system.
func (f *Font) featureLookupIndices(p *plan, tag string) []int {
	if f.gsub == nil || p.langSys[0] == nil {
		return nil
	}
	l, _ := f.gsub.featureLookups(p.langSys[0], MakeTag(tag), f.coords)
	return l
}
