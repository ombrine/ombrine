// Derived from HarfBuzz, MIT; see THIRD_PARTY_NOTICES.md.

package ot

// Apple Advanced Typography glyph metamorphosis ('morx'), the minimal
// part needed by fonts that have no GSUB and form sequences through morx:
// Apple Color Emoji (ZWJ sequences, skin tones, flags, keycaps) and other
// Apple system fonts. Supported subtables: contextual (type 1),
// ligature (2) and noncontextual (4), with each chain's default feature
// flags (feature settings are not mapped to morx features).
// Rearrangement (0) and insertion (5) subtables are skipped.
//
// It follows the state machine semantics of the AAT specification as
// HarfBuzz implements them (hb-aat-layout-morx-table.hh). Glyphs work in
// place: a ligature takes the position of its first component and the
// other components become deletedGlyph, dropped after the last subtable.
// Every read is bounds checked, the walk is charged against the buffer's
// operation budget, and a malformed table is treated as absent.

const (
	maxMorxBytes     = 16 << 20
	maxMorxChains    = 64
	maxMorxSubtables = 1024
	deletedGlyph     = 0xFFFF
	ligStackLen      = 64 // HarfBuzz's component stack, used modulo
)

type morxTable struct {
	chains []morxChain
}

type morxChain struct {
	flags uint32
	subs  []morxSubtable
}

type morxSubtable struct {
	typ      uint8
	coverage uint32
	flags    uint32
	d        data // body (after the 12-byte subtable header)
}

// SetMorx adds a 'morx' table (nil or malformed: none). Shape applies it
// instead of GSUB when the font has no GSUB table. Call it before the
// Font is shared.
func (f *Font) SetMorx(b []byte) {
	if f == nil || f.tables == nil {
		return
	}
	f.morx = parseMorx(b)
}

// HasMorx reports whether a usable 'morx' table was set.
func (f *Font) HasMorx() bool { return f != nil && f.tables != nil && f.morx != nil }

func parseMorx(b []byte) (t *morxTable) {
	defer func() {
		if recover() != nil {
			t = nil
		}
	}()
	if len(b) < 8 || len(b) > maxMorxBytes {
		return nil
	}
	d := data(b)
	if v := d.u16(0); v != 2 && v != 3 {
		return nil
	}
	n := int(d.u32(4))
	if n <= 0 || n > maxMorxChains {
		return nil
	}
	t = &morxTable{}
	off := 8
	nsubs := 0
	for c := 0; c < n; c++ {
		if off+16 > len(d) {
			break
		}
		flags := d.u32(off)
		length := int(d.u32(off + 4))
		nFeat := int(d.u32(off + 8))
		nSub := int(d.u32(off + 12))
		if length < 16 || off+length > len(d) || length > len(d) {
			break
		}
		chain := morxChain{flags: flags}
		so := off + 16 + nFeat*12
		if nFeat < 0 || nFeat > length/12 || so > off+length {
			break
		}
		for s := 0; s < nSub && nsubs < maxMorxSubtables; s++ {
			if so+12 > off+length {
				break
			}
			sl := int(d.u32(so))
			cov := d.u32(so + 4)
			if sl < 12 || so+sl > off+length {
				break
			}
			chain.subs = append(chain.subs, morxSubtable{typ: uint8(cov & 0xFF), coverage: cov, flags: d.u32(so + 8),
				d: d[so+12 : so+sl : so+sl]})
			nsubs++
			so += sl
		}
		t.chains = append(t.chains, chain)
		off += length
	}
	if len(t.chains) == 0 {
		return nil
	}
	return t
}

// applyMorx runs the morx chains over the glyphs of sc.buf (logical
// order) and removes deleted glyphs.
func (sc *shapeCtx) applyMorx() {
	buf := sc.buf
	m := sc.f.morx
	deleted := false
	func() {
		defer func() {
			if recover() != nil {
				buf.failed = true
			}
		}()
		for _, ch := range m.chains {
			for i := range ch.subs {
				st := &ch.subs[i]
				if st.flags&ch.flags == 0 {
					continue
				}
				cov := st.coverage
				if cov&0x80000000 != 0 && cov&0x20000000 == 0 {
					continue // vertical text only
				}
				reverse := cov&0x40000000 != 0
				if cov&0x10000000 == 0 { // not logical order: relative to the direction
					reverse = reverse != sc.rtl
				}
				if reverse {
					buf.reverseRange(0, len(buf.Info))
				}
				switch st.typ {
				case 1:
					morxContextual(st.d, buf)
				case 2:
					if morxLigature(st.d, buf) {
						deleted = true
					}
				case 4:
					morxNoncontextual(st.d, buf)
				}
				if reverse {
					buf.reverseRange(0, len(buf.Info))
				}
				if buf.failed {
					return
				}
			}
		}
	}()
	if deleted {
		w := 0
		for _, g := range buf.Info {
			if g.Glyph != deletedGlyph {
				buf.Info[w] = g
				w++
			}
		}
		buf.Info = buf.Info[:w]
	}
	for i := range buf.Info { // a failed walk may leave markers behind
		if buf.Info[i].Glyph == deletedGlyph {
			buf.Info[i].Glyph = 0
		}
	}
}

// ---- lookup tables ----

// aatLookup returns the 16-bit value of glyph gid in an AAT lookup table.
func aatLookup(t data, gid uint16) (uint16, bool) {
	if len(t) < 2 {
		return 0, false
	}
	g := int(gid)
	switch t.u16(0) {
	case 0: // simple array
		o := 2 + 2*g
		if o+2 > len(t) {
			return 0, false
		}
		return uint16(t.u16(o)), true
	case 2, 4: // segment single / segment array (binary search header)
		unit, n := t.u16(2), t.u16(4)
		if unit < 6 {
			return 0, false
		}
		lo, hi := 0, n-1
		for lo <= hi {
			mid := (lo + hi) / 2
			o := 12 + mid*unit
			if o+6 > len(t) {
				hi = mid - 1
				continue
			}
			last, first := t.u16(o), t.u16(o+2)
			switch {
			case last == 0xFFFF && first == 0xFFFF:
				hi = mid - 1
			case g < first:
				hi = mid - 1
			case g > last:
				lo = mid + 1
			default:
				if t.u16(0) == 2 {
					return uint16(t.u16(o + 4)), true
				}
				vo := t.u16(o+4) + 2*(g-first)
				if vo+2 > len(t) {
					return 0, false
				}
				return uint16(t.u16(vo)), true
			}
		}
	case 6: // single table
		unit, n := t.u16(2), t.u16(4)
		if unit < 4 {
			return 0, false
		}
		lo, hi := 0, n-1
		for lo <= hi {
			mid := (lo + hi) / 2
			o := 12 + mid*unit
			if o+4 > len(t) {
				hi = mid - 1
				continue
			}
			switch k := t.u16(o); {
			case k == 0xFFFF || g < k:
				hi = mid - 1
			case g > k:
				lo = mid + 1
			default:
				return uint16(t.u16(o + 2)), true
			}
		}
	case 8: // trimmed array
		first, n := t.u16(2), t.u16(4)
		if g < first || g-first >= n {
			return 0, false
		}
		o := 6 + 2*(g-first)
		if o+2 > len(t) {
			return 0, false
		}
		return uint16(t.u16(o)), true
	case 10: // extended trimmed array (1-, 2- or 4-byte values)
		unit, first, n := t.u16(2), t.u16(4), t.u16(6)
		if g < first || g-first >= n {
			return 0, false
		}
		o := 8 + unit*(g-first)
		switch unit {
		case 1:
			if o+1 <= len(t) {
				return uint16(t[o]), true
			}
		case 2:
			if o+2 <= len(t) {
				return uint16(t.u16(o)), true
			}
		case 4:
			if o+4 <= len(t) {
				return uint16(t.u32(o)), true
			}
		}
	}
	return 0, false
}

// ---- extended state tables ----

const (
	classEndOfText  = 0
	classOutOfBound = 1
	classDeleted    = 2
)

type stxTable struct {
	nClasses int
	classes  data
	states   data
	entries  data
	entSize  int // bytes per entry (4 + per-type data)
}

func newSTX(d data, entSize int) (stxTable, bool) {
	if len(d) < 16 {
		return stxTable{}, false
	}
	t := stxTable{nClasses: int(d.u32(0)), entSize: entSize}
	co, so, eo := int(d.u32(4)), int(d.u32(8)), int(d.u32(12))
	if t.nClasses < 4 || t.nClasses > 0xFFFF || co <= 0 || so <= 0 || eo <= 0 || co >= len(d) || so >= len(d) || eo >= len(d) {
		return stxTable{}, false
	}
	t.classes, t.states, t.entries = d[co:], d[so:], d[eo:]
	return t, true
}

func (t *stxTable) class(g uint16) int {
	if g == deletedGlyph {
		return classDeleted
	}
	if c, ok := aatLookup(t.classes, g); ok && int(c) < t.nClasses {
		return int(c)
	}
	return classOutOfBound
}

// entry returns the entry offset (into t.entries) for state and class.
func (t *stxTable) entry(state, class int) (int, bool) {
	o := (state*t.nClasses + class) * 2
	if state < 0 || o+2 > len(t.states) {
		return 0, false
	}
	e := t.states.u16(o) * t.entSize
	if e+t.entSize > len(t.entries) {
		return 0, false
	}
	return e, true
}

// drive runs the state machine over buf; transition gets the entry offset
// and the current index (len(buf.Info) at end of text) and returns the
// entry's flags. It stops on a broken table or an exhausted budget.
func (t *stxTable) drive(buf *Buffer, transition func(e, idx int) uint16) {
	state := 0 // start of text
	n := len(buf.Info)
	for idx := 0; ; {
		if !buf.spend(1) {
			return
		}
		class := classEndOfText
		if idx < n {
			class = t.class(buf.Info[idx].Glyph)
		}
		e, ok := t.entry(state, class)
		if !ok {
			return
		}
		next := t.entries.u16(e)
		flags := transition(e, idx)
		state = next
		if idx >= n {
			return
		}
		if flags&0x4000 == 0 { // DontAdvance
			idx++
		}
	}
}

// morxContextual applies a contextual substitution subtable.
func morxContextual(d data, buf *Buffer) {
	t, ok := newSTX(d, 8)
	if !ok || len(d) < 20 {
		return
	}
	subsOff := int(d.u32(16))
	if subsOff <= 0 || subsOff >= len(d) {
		return
	}
	subs := d[subsOff:]
	lookupAt := func(i int) data {
		if 4*i+4 > len(subs) {
			return nil
		}
		o := int(subs.u32(4 * i))
		if o < 0 || subsOff+o >= len(d) {
			return nil
		}
		return d[subsOff+o:]
	}
	n := len(buf.Info)
	mark, markSet := 0, false
	t.drive(buf, func(e, idx int) uint16 {
		flags := uint16(t.entries.u16(e + 2))
		markIdx, curIdx := t.entries.u16(e+4), t.entries.u16(e+6)
		if idx >= n && !markSet {
			return flags
		}
		if markIdx != 0xFFFF && markSet && mark < n {
			if v, ok := aatLookup(lookupAt(markIdx), buf.Info[mark].Glyph); ok {
				buf.Info[mark].Glyph = v
			}
		}
		if curIdx != 0xFFFF && n > 0 {
			i := min(idx, n-1)
			if v, ok := aatLookup(lookupAt(curIdx), buf.Info[i].Glyph); ok {
				buf.Info[i].Glyph = v
			}
		}
		if flags&0x8000 != 0 { // SetMark
			mark, markSet = idx, true
		}
		return flags
	})
}

// morxLigature applies a ligature subtable; it reports whether any glyph
// was deleted.
func morxLigature(d data, buf *Buffer) bool {
	t, ok := newSTX(d, 6)
	if !ok || len(d) < 28 {
		return false
	}
	actOff, compOff, ligOff := int(d.u32(16)), int(d.u32(20)), int(d.u32(24))
	if actOff <= 0 || compOff <= 0 || ligOff <= 0 || actOff >= len(d) || compOff >= len(d) || ligOff >= len(d) {
		return false
	}
	actions, comps, ligs := d[actOff:], d[compOff:], d[ligOff:]
	var stack [ligStackLen]int
	sp := 0 // match length (may exceed ligStackLen: used modulo)
	n := len(buf.Info)
	deleted := false
	t.drive(buf, func(e, idx int) uint16 {
		flags := uint16(t.entries.u16(e + 2))
		if flags&0x8000 != 0 { // SetComponent
			if sp > 0 && stack[(sp-1)%ligStackLen] == idx {
				sp-- // the same glyph again (DontAdvance)
			}
			stack[sp%ligStackLen] = idx
			sp++
		}
		if flags&0x2000 == 0 || sp == 0 || idx >= n { // PerformAction
			return flags
		}
		ai := t.entries.u16(e + 4)
		cursor := sp
		ligIdx := 0
		for steps := 0; steps < ligStackLen+1; steps++ {
			if cursor == 0 {
				sp = 0 // stack underflow
				break
			}
			cursor--
			pos := stack[cursor%ligStackLen]
			if pos < 0 || pos >= n || 4*ai+4 > len(actions) {
				return flags
			}
			action := actions.u32(4 * ai)
			off := int32(action & 0x3FFFFFFF)
			if off&0x20000000 != 0 {
				off |= -0x40000000 // sign-extend the 30-bit offset
			}
			ci := int(buf.Info[pos].Glyph) + int(off)
			if ci < 0 || 2*ci+2 > len(comps) {
				return flags
			}
			ligIdx += comps.u16(2 * ci)
			if action&0xC0000000 != 0 { // Store or Last
				if ligIdx < 0 || 2*ligIdx+2 > len(ligs) {
					return flags
				}
				buf.Info[pos].Glyph = uint16(ligs.u16(2 * ligIdx))
				clusterMin := buf.Info[pos].Cluster
				for sp-1 > cursor {
					sp--
					p := stack[sp%ligStackLen]
					if p >= 0 && p < n {
						if c := buf.Info[p].Cluster; c < clusterMin {
							clusterMin = c
						}
						buf.Info[p].Glyph = deletedGlyph
						deleted = true
					}
				}
				buf.Info[pos].Cluster = clusterMin
			}
			ai++
			if action&0x80000000 != 0 { // Last
				break
			}
		}
		return flags
	})
	return deleted
}

// morxNoncontextual applies a noncontextual (one-to-one) subtable.
func morxNoncontextual(d data, buf *Buffer) {
	if !buf.spend(len(buf.Info)) {
		return
	}
	for i := range buf.Info {
		g := buf.Info[i].Glyph
		if g == deletedGlyph {
			continue
		}
		if v, ok := aatLookup(d, g); ok {
			buf.Info[i].Glyph = v
		}
	}
}
