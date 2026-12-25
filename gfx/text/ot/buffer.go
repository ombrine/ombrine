package ot

// GlyphInfo is one entry of a shaping buffer. Before shaping it holds a
// character (Codepoint, Cluster); after shaping, a glyph.
type GlyphInfo struct {
	Codepoint rune   // character (the first character of a ligature)
	Glyph     uint16 // glyph ID
	Cluster   int    // caller-defined cluster value (e.g. byte offset)
	Mask      uint32 // feature mask

	props    uint16 // glyph properties (see gp* constants) | mark attach class << 8
	lig      uint8  // ligature id << 5 | component index (1-based) or 0
	syllable uint8  // syllable serial (complex shapers), 0 = none
	uprops   uint16 // unicode properties (general category, flags)
	ccc      uint8  // canonical combining class (possibly modified)
	cat      uint8  // complex shaper category
	pos      uint8  // complex shaper position
	aux      uint8  // complex shaper scratch
}

// GlyphPos is the position of a glyph in font units (y up).
type GlyphPos struct {
	XAdvance, YAdvance float64
	XOffset, YOffset   float64

	attachChain int16 // relative index of the glyph this one attaches to
	attachType  uint8
}

// glyph properties (match the lookup-flag bits so ignoring is a mask test)
const (
	gpBase       = 0x02
	gpLigature   = 0x04
	gpMark       = 0x08
	gpClassMask  = 0x0E
	gpLigated    = 0x10
	gpMultiplied = 0x20
	gpSubst      = 0x40
	gpPreserve   = gpLigated | gpMultiplied | gpSubst
)

// unicode property flags (low 5 bits: general category)
const (
	upGCMask     = 0x1F
	upIgnorable  = 0x20  // default ignorable
	upHidden     = 0x40  // ignorable that must not be skipped by matching (CGJ, Mongolian FVS, TAG)
	upZWJ        = 0x80  //
	upZWNJ       = 0x100 //
	upContinues  = 0x200 // grapheme continuation
	upEmojiExtra = 0x400
)

// attachment types
const (
	attachMark    = 1
	attachCursive = 2
)

func (g *GlyphInfo) isMark() bool     { return g.props&gpMark != 0 }
func (g *GlyphInfo) isBase() bool     { return g.props&gpBase != 0 }
func (g *GlyphInfo) isLigature() bool { return g.props&gpLigature != 0 }
func (g *GlyphInfo) isLigated() bool  { return g.props&gpLigated != 0 }
func (g *GlyphInfo) isMultiplied() bool {
	return g.props&gpMultiplied != 0
}
func (g *GlyphInfo) substituted() bool { return g.props&gpSubst != 0 }
func (g *GlyphInfo) ligID() uint8      { return g.lig >> 5 }
func (g *GlyphInfo) ligComp() uint8 {
	if g.lig&0x10 != 0 { // ligature base itself
		return 0
	}
	return g.lig & 0x0F
}
func (g *GlyphInfo) ligNumComps() int {
	if g.lig&0x10 != 0 && g.isLigature() {
		return int(g.lig & 0x0F)
	}
	return 1
}
func (g *GlyphInfo) setLigPropsBase(id uint8, n int) {
	if n > 15 {
		n = 15
	}
	g.lig = id<<5 | 0x10 | uint8(n)
}
func (g *GlyphInfo) setLigPropsMark(id uint8, comp int) {
	if comp > 15 {
		comp = 15
	}
	g.lig = id<<5 | uint8(comp)
}
func (g *GlyphInfo) gc() GC            { return GC(g.uprops & upGCMask) }
func (g *GlyphInfo) isIgnorable() bool { return g.uprops&upIgnorable != 0 }
func (g *GlyphInfo) isIgnorableNotHidden() bool {
	return g.uprops&(upIgnorable|upHidden) == upIgnorable
}
func (g *GlyphInfo) isZWJ() bool  { return g.uprops&upZWJ != 0 }
func (g *GlyphInfo) isZWNJ() bool { return g.uprops&upZWNJ != 0 }
func (g *GlyphInfo) isUnicodeMark() bool {
	c := g.gc()
	return c == GCMn || c == GCMc || c == GCMe
}

// Buffer is a shaping buffer. Fill it with AddRune (logical order), shape
// it with Font.Shape, then read Info and Pos (visual order after shaping).
type Buffer struct {
	Info []GlyphInfo
	Pos  []GlyphPos

	// GSUB output state (HarfBuzz-style in-place/out-of-place buffer).
	out    []GlyphInfo
	idx    int
	outLen int
	sep    bool // out is a separate slice (else it aliases Info)

	ops, maxOps int
	maxLen      int
	failed      bool // budget exhausted or length cap hit
	serial      uint8
	scratch     []GlyphInfo
	rtl         bool
}

// Reset empties the buffer for reuse.
func (b *Buffer) Reset() {
	b.Info = b.Info[:0]
	b.Pos = b.Pos[:0]
	b.out = b.out[:0]
	b.idx, b.outLen, b.sep = 0, 0, false
	b.failed = false
	b.ops = 0
}

// AddRune appends a character with its cluster value.
func (b *Buffer) AddRune(r rune, cluster int) {
	b.Info = append(b.Info, GlyphInfo{Codepoint: r, Cluster: cluster})
}

// Len returns the number of entries.
func (b *Buffer) Len() int { return len(b.Info) }

func (b *Buffer) allocLigID() uint8 {
	b.serial++
	if b.serial&7 == 0 {
		b.serial++
	}
	return b.serial & 7
}

// ---- GSUB in/out cursor operations ----

func (b *Buffer) clearOutput() {
	b.idx, b.outLen, b.sep = 0, 0, false
}

// cur returns the current input glyph.
func (b *Buffer) cur() *GlyphInfo { return &b.Info[b.idx] }

func (b *Buffer) outInfo() []GlyphInfo {
	if b.sep {
		return b.out
	}
	return b.Info
}

// makeRoom switches to a separate output slice when the output would
// overtake the unread input. With a separate output, len(out) == outLen.
func (b *Buffer) makeRoom(n int) {
	if !b.sep && b.outLen+n > b.idx {
		b.out = append(b.out[:0], b.Info[:b.outLen]...)
		b.sep = true
	}
}

func (b *Buffer) putOut(g GlyphInfo) {
	if b.sep {
		b.out = append(b.out[:b.outLen], g)
	} else {
		b.Info[b.outLen] = g
	}
	b.outLen++
}

// nextGlyph copies the current glyph to the output.
func (b *Buffer) nextGlyph() {
	if b.sep || b.outLen != b.idx {
		g := b.Info[b.idx]
		b.makeRoom(1)
		b.putOut(g)
	} else {
		b.outLen++
	}
	b.idx++
}

// nextGlyphs copies n glyphs.
func (b *Buffer) nextGlyphs(n int) {
	for i := 0; i < n && b.idx < len(b.Info); i++ {
		b.nextGlyph()
	}
}

// skipGlyph drops the current glyph.
func (b *Buffer) skipGlyph() { b.idx++ }

// replaceGlyph outputs the current glyph with a new glyph ID and consumes it.
func (b *Buffer) replaceGlyph(g uint16) {
	cur := b.Info[b.idx]
	cur.Glyph = g
	b.makeRoom(1)
	b.putOut(cur)
	b.idx++
}

// outputGlyph outputs a copy of the current glyph with glyph ID g without
// consuming input.
func (b *Buffer) outputGlyph(g uint16) *GlyphInfo {
	cur := b.Info[b.idx]
	cur.Glyph = g
	b.makeRoom(1)
	b.putOut(cur)
	return &b.outInfo()[b.outLen-1]
}

// moveTo moves the cursor so that the output has exactly i entries (i is
// an index in the virtual buffer out[:outLen] + Info[idx:]).
func (b *Buffer) moveTo(i int) bool {
	if i == b.outLen {
		return true
	}
	if i > b.outLen {
		n := i - b.outLen
		if b.idx+n > len(b.Info) {
			return false
		}
		b.makeRoom(n)
		for k := 0; k < n; k++ {
			b.putOut(b.Info[b.idx])
			b.idx++
		}
		return true
	}
	// move back: return out[i:outLen] to the input before idx
	n := b.outLen - i
	if b.idx < n {
		// grow Info at the front
		grow := n - b.idx
		if len(b.Info)+grow > b.maxLen || !b.spend(len(b.Info)-b.idx) {
			b.failed = true
			return false
		}
		b.Info = append(b.Info, make([]GlyphInfo, grow)...)
		copy(b.Info[b.idx+grow:], b.Info[b.idx:len(b.Info)-grow])
		b.idx += grow
	}
	b.idx -= n
	copy(b.Info[b.idx:b.idx+n], b.outInfo()[i:b.outLen])
	b.outLen = i
	if b.sep {
		b.out = b.out[:i]
	}
	return true
}

// swap finishes a GSUB pass: the output becomes the new content.
func (b *Buffer) swap() {
	// copy remaining input
	for b.idx < len(b.Info) {
		b.nextGlyph()
	}
	if b.sep {
		b.Info, b.out = b.out[:b.outLen], b.Info[:0]
	} else {
		b.Info = b.Info[:b.outLen]
	}
	b.idx, b.outLen, b.sep = 0, 0, false
}

// mergeClusters gives entries [start, end) of Info the minimum cluster.
func (b *Buffer) mergeClusters(start, end int) {
	if end-start < 2 {
		return
	}
	if start < 0 {
		start = 0
	}
	if end > len(b.Info) {
		end = len(b.Info)
	}
	m := b.Info[start].Cluster
	for i := start + 1; i < end; i++ {
		if b.Info[i].Cluster < m {
			m = b.Info[i].Cluster
		}
	}
	// extend to neighbours sharing the old clusters
	for start > 0 && b.Info[start-1].Cluster == b.Info[start].Cluster {
		start--
	}
	for end < len(b.Info) && b.Info[end-1].Cluster == b.Info[end].Cluster {
		end++
	}
	for i := start; i < end; i++ {
		b.Info[i].Cluster = m
	}
}

// mergeOutClusters merges clusters of out[start:end) during a GSUB pass.
func (b *Buffer) mergeOutClusters(start, end int) {
	o := b.outInfo()
	if end-start < 2 || end > b.outLen {
		return
	}
	m := o[start].Cluster
	for i := start + 1; i < end; i++ {
		if o[i].Cluster < m {
			m = o[i].Cluster
		}
	}
	for start > 0 && o[start-1].Cluster == o[start].Cluster {
		start--
	}
	for i := start; i < end; i++ {
		o[i].Cluster = m
	}
}

// reverseRange reverses Info (and Pos when present) in [start, end).
func (b *Buffer) reverseRange(start, end int) {
	for i, j := start, end-1; i < j; i, j = i+1, j-1 {
		b.Info[i], b.Info[j] = b.Info[j], b.Info[i]
		if len(b.Pos) == len(b.Info) {
			b.Pos[i], b.Pos[j] = b.Pos[j], b.Pos[i]
		}
	}
}

// spend charges n operations against the budget; false when exhausted.
func (b *Buffer) spend(n int) bool {
	b.ops += n
	if b.ops > b.maxOps {
		b.failed = true
		return false
	}
	return true
}
