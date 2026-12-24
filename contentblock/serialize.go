package contentblock

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"math/bits"
	"regexp"
	"strings"
	"sync/atomic"
)

// Binary form of an Engine (the cache kept in the profile):
//
//	"CBLKENG" formatVersion(u8) metaLen(u32) meta
//	sections: arrays as count(u32) + little-endian elements, strings as
//	          len(u32) + bytes
//	crc32(IEEE) of everything before (u32)
//
// Decode validates every offset and index, so a corrupt or hostile file
// yields an error, never a panic or an out-of-range access later.

const (
	engineMagic   = "CBLKENG"
	formatVersion = 9 // 9: scriptlet rules
	maxCacheBytes = 256 << 20
)

// ErrBadCache is returned by Decode for data that is not a valid engine.
var ErrBadCache = errors.New("contentblock: invalid engine cache")

type encoder struct{ b []byte }

func (w *encoder) u32(v uint32) { w.b = binary.LittleEndian.AppendUint32(w.b, v) }
func (w *encoder) u64(v uint64) { w.b = binary.LittleEndian.AppendUint64(w.b, v) }
func (w *encoder) str(s string) { w.u32(uint32(len(s))); w.b = append(w.b, s...) }
func (w *encoder) u32s(a []uint32) {
	w.u32(uint32(len(a)))
	for _, v := range a {
		w.u32(v)
	}
}
func (w *encoder) u64s(a []uint64) {
	w.u32(uint32(len(a)))
	for _, v := range a {
		w.u64(v)
	}
}
func (w *encoder) u16s(a []uint16) {
	w.u32(uint32(len(a)))
	for _, v := range a {
		w.b = binary.LittleEndian.AppendUint16(w.b, v)
	}
}

// Encode returns the binary form of e with an opaque meta string (the
// Service stores the fingerprint of the lists it was built from).
func (e *Engine) Encode(meta string) []byte {
	w := &encoder{b: make([]byte, 0, len(e.arena)+len(e.filters)*16+1<<16)}
	w.b = append(w.b, engineMagic...)
	w.b = append(w.b, formatVersion)
	w.str(meta)
	w.str(e.arena)
	w.u32(uint32(len(e.filters)))
	for _, f := range e.filters {
		w.u32(f.patOff)
		w.b = binary.LittleEndian.AppendUint16(w.b, f.patLen)
		w.b = binary.LittleEndian.AppendUint16(w.b, uint16(f.types))
		w.b = binary.LittleEndian.AppendUint16(w.b, f.flags)
		w.b = binary.LittleEndian.AppendUint16(w.b, f.re)
		w.u32(f.dom)
	}
	w.u64s(e.domains)
	for k := range e.idx {
		ix := &e.idx[k]
		w.u64s(ix.hostKeys)
		w.u32s(ix.hostIDs)
		w.u32s(ix.tokKeys)
		w.u32s(ix.tokOff)
		w.u32s(ix.tokIDs)
		w.u32s(ix.noTok)
	}
	w.u32s(e.auxIDs)
	w.u64s(e.auxVals)
	w.u32s(e.listStart)
	w.u32(uint32(len(e.listName)))
	for _, n := range e.listName {
		w.str(n)
	}
	if e.hasEntities {
		w.u32(1)
	} else {
		w.u32(0)
	}
	cs := &e.cos
	w.u32s(cs.selOff)
	w.u16s(cs.selLen)
	w.u32s(cs.keyKeys)
	w.u32s(cs.keyOff)
	w.u32s(cs.keyIDs)
	w.u32s(cs.generic)
	w.u64s(cs.specKeys)
	w.u32s(cs.specVals)
	w.u32s(cs.ruleSel)
	w.u32s(cs.ruleExc)
	w.u64s(cs.excl)
	ss := &e.scr
	if ss.disableAll {
		w.u32(1)
	} else {
		w.u32(0)
	}
	if ss.hasEntities {
		w.u32(1)
	} else {
		w.u32(0)
	}
	w.u32s(ss.callNameOff)
	w.u16s(ss.callNameLen)
	w.u32s(ss.callArgStart)
	w.u32s(ss.argOff)
	w.u16s(ss.argLen)
	w.u64s(ss.specKeys)
	w.u32s(ss.specVals)
	w.u32s(ss.ruleCall)
	w.u32s(ss.ruleExc)
	w.u64s(ss.excl)
	st := e.stats
	for _, v := range []int{st.Network, st.Exceptions, st.HostOnly, st.NoToken, st.Cosmetic, st.GenericKeyed,
		st.GenericOther, st.Specific, st.Ignored, st.GenericAttrKeyed, st.Redirects, st.RemoveParams, st.Scriptlets} {
		w.u32(uint32(v))
	}
	w.u32(crc32.ChecksumIEEE(w.b))
	return w.b
}

type decoder struct {
	b   []byte
	err bool
}

func (r *decoder) take(n int) []byte {
	if r.err || n < 0 || n > len(r.b) {
		r.err = true
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *decoder) u32() uint32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}

func (r *decoder) count(elem int) int {
	n := int(r.u32())
	if r.err || n > len(r.b)/elem {
		r.err = true
		return 0
	}
	return n
}

func (r *decoder) str() string { return string(r.take(r.count(1))) }

func (r *decoder) u32s() []uint32 {
	n := r.count(4)
	b := r.take(n * 4)
	if b == nil {
		return nil
	}
	a := make([]uint32, n)
	for i := range a {
		a[i] = binary.LittleEndian.Uint32(b[i*4:])
	}
	return a
}

func (r *decoder) u16s() []uint16 {
	n := r.count(2)
	b := r.take(n * 2)
	if b == nil {
		return nil
	}
	a := make([]uint16, n)
	for i := range a {
		a[i] = binary.LittleEndian.Uint16(b[i*2:])
	}
	return a
}

func (r *decoder) u64s() []uint64 {
	n := r.count(8)
	b := r.take(n * 8)
	if b == nil {
		return nil
	}
	a := make([]uint64, n)
	for i := range a {
		a[i] = binary.LittleEndian.Uint64(b[i*8:])
	}
	return a
}

// DecodeMeta returns the meta string of an encoded engine without
// decoding the rest.
func DecodeMeta(data []byte) (string, error) {
	if len(data) < len(engineMagic)+1+4 || string(data[:len(engineMagic)]) != engineMagic || data[len(engineMagic)] != formatVersion {
		return "", ErrBadCache
	}
	r := &decoder{b: data[len(engineMagic)+1:]}
	m := r.str()
	if r.err {
		return "", ErrBadCache
	}
	return m, nil
}

// Decode parses the binary form produced by Encode.
func Decode(data []byte) (*Engine, string, error) {
	if len(data) > maxCacheBytes || len(data) < len(engineMagic)+1+8 {
		return nil, "", ErrBadCache
	}
	body, sum := data[:len(data)-4], binary.LittleEndian.Uint32(data[len(data)-4:])
	if crc32.ChecksumIEEE(body) != sum {
		return nil, "", ErrBadCache
	}
	if string(body[:len(engineMagic)]) != engineMagic || body[len(engineMagic)] != formatVersion {
		return nil, "", ErrBadCache
	}
	r := &decoder{b: body[len(engineMagic)+1:]}
	meta := r.str()
	e := &Engine{}
	e.arena = r.str()
	nf := r.count(16)
	fb := r.take(nf * 16)
	nRegex := 0
	if fb != nil {
		e.filters = make([]netFilter, nf)
		for i := range e.filters {
			b := fb[i*16:]
			e.filters[i] = netFilter{patOff: binary.LittleEndian.Uint32(b), patLen: binary.LittleEndian.Uint16(b[4:]),
				types: ReqType(binary.LittleEndian.Uint16(b[6:])), flags: binary.LittleEndian.Uint16(b[8:]),
				re: binary.LittleEndian.Uint16(b[10:]), dom: binary.LittleEndian.Uint32(b[12:])}
			if e.filters[i].flags&fRegex != 0 {
				nRegex = max(nRegex, int(e.filters[i].re)+1)
			}
		}
	}
	e.res = make([]atomic.Pointer[regexp.Regexp], nRegex)
	e.reCost = make([]atomic.Int32, nRegex)
	e.domains = r.u64s()
	for k := range e.idx {
		ix := &e.idx[k]
		ix.hostKeys = r.u64s()
		ix.hostIDs = r.u32s()
		ix.tokKeys = r.u32s()
		ix.tokOff = r.u32s()
		ix.tokIDs = r.u32s()
		ix.noTok = r.u32s()
	}
	e.auxIDs = r.u32s()
	e.auxVals = r.u64s()
	e.listStart = r.u32s()
	nl := r.count(4)
	if nl > 4096 {
		r.err = true
	}
	for i := 0; i < nl && !r.err; i++ {
		e.listName = append(e.listName, r.str())
	}
	e.hasEntities = r.u32() != 0
	e.auxRes = make([]atomic.Pointer[regexp.Regexp], len(e.auxIDs))
	e.auxReCost = make([]atomic.Int32, len(e.auxIDs))
	cs := &e.cos
	cs.selOff = r.u32s()
	cs.selLen = r.u16s()
	cs.keyKeys = r.u32s()
	cs.keyOff = r.u32s()
	cs.keyIDs = r.u32s()
	cs.generic = r.u32s()
	cs.specKeys = r.u64s()
	cs.specVals = r.u32s()
	cs.ruleSel = r.u32s()
	cs.ruleExc = r.u32s()
	cs.excl = r.u64s()
	ss := &e.scr
	ss.disableAll = r.u32() != 0
	ss.hasEntities = r.u32() != 0
	ss.callNameOff = r.u32s()
	ss.callNameLen = r.u16s()
	ss.callArgStart = r.u32s()
	ss.argOff = r.u32s()
	ss.argLen = r.u16s()
	ss.specKeys = r.u64s()
	ss.specVals = r.u32s()
	ss.ruleCall = r.u32s()
	ss.ruleExc = r.u32s()
	ss.excl = r.u64s()
	var st [13]int
	for i := range st {
		st[i] = int(r.u32())
	}
	if r.err || len(r.b) != 0 {
		return nil, "", ErrBadCache
	}
	e.stats = EngineStats{Network: st[0], Exceptions: st[1], HostOnly: st[2], NoToken: st[3], Cosmetic: st[4],
		GenericKeyed: st[5], GenericOther: st[6], Specific: st[7], Ignored: st[8], GenericAttrKeyed: st[9],
		Redirects: st[10], RemoveParams: st[11], Scriptlets: st[12]}
	if !e.valid() {
		return nil, "", ErrBadCache
	}
	e.finishStats()
	return e, meta, nil
}

// valid checks every cross reference of a decoded engine.
func (e *Engine) valid() bool {
	nf := uint32(len(e.filters))
	for i := range e.filters {
		f := &e.filters[i]
		if uint64(f.patOff)+uint64(f.patLen) > uint64(len(e.arena)) {
			return false
		}
		if f.flags&fRegex != 0 && int(f.patLen) > MaxPatternLen {
			return false
		}
		if f.dom != 0 {
			off := uint64(f.dom - 1)
			if off+domHeader > uint64(len(e.domains)) {
				return false
			}
			h := e.domains[off]
			if off+domHeader+(h>>32)+uint64(uint32(h)) > uint64(len(e.domains)) {
				return false
			}
			t := e.domains[off+1]
			if (t>>32)+uint64(uint32(t)&0xFFFF) > uint64(len(e.arena)) || uint32(t)&^(0xFFFF|domEntities) != 0 {
				return false
			}
		}
	}
	// redirect and removeparam values: sorted by filter, in the arena,
	// only on such filters; redirect resources must exist
	if len(e.auxIDs) != len(e.auxVals) {
		return false
	}
	for i, id := range e.auxIDs {
		if id >= nf || i > 0 && e.auxIDs[i-1] >= id {
			return false
		}
		v := e.auxVals[i]
		if (v>>32)+(v>>16)&0xFFFF > uint64(len(e.arena)) {
			return false
		}
	}
	for _, id := range e.auxIDs {
		f := &e.filters[id]
		switch {
		case f.flags&fRedirect != 0 && f.flags&fRemoveParam == 0:
			name, _, _ := e.aux(id)
			if _, ok := lookupResource(name); !ok && (name != "" || f.flags&fException == 0) {
				return false
			}
		case f.flags&fRemoveParam != 0 && f.flags&fRedirect == 0:
		default:
			return false
		}
	}
	for i := range e.filters {
		if f := &e.filters[i]; f.flags&(fRedirect|fRemoveParam) != 0 && e.auxIndex(uint32(i)) < 0 {
			return false
		}
	}
	if len(e.listStart) != len(e.listName) {
		return false
	}
	for i, st := range e.listStart {
		if st >= nf || i > 0 && e.listStart[i-1] >= st || len(e.listName[i]) > 64 {
			return false
		}
	}
	idsOK := func(a []uint32, n uint32) bool {
		for _, v := range a {
			if v >= n {
				return false
			}
		}
		return true
	}
	tableOK := func(keys, off, ids []uint32, n uint32) bool {
		if len(keys) == 0 {
			return len(off) <= 1 && len(ids) == 0
		}
		if bits.OnesCount(uint(len(keys))) != 1 || len(off) != len(keys)+1 || off[0] != 0 || off[len(keys)] != uint32(len(ids)) {
			return false
		}
		empty := false
		for i, k := range keys {
			if off[i+1] < off[i] {
				return false
			}
			if k == 0 {
				empty = true
				if off[i+1] != off[i] {
					return false
				}
			}
		}
		return empty && idsOK(ids, n) // an empty slot ends every probe
	}
	for k := range e.idx {
		ix := &e.idx[k]
		if len(ix.hostKeys) != len(ix.hostIDs) || !idsOK(ix.hostIDs, nf) || !idsOK(ix.noTok, nf) ||
			!tableOK(ix.tokKeys, ix.tokOff, ix.tokIDs, nf) {
			return false
		}
	}
	cs := &e.cos
	ns := uint32(len(cs.selOff))
	if len(cs.selLen) != len(cs.selOff) || len(cs.specKeys) != len(cs.specVals) {
		return false
	}
	nProc := 0
	for i := range cs.selOff {
		if uint64(cs.selOff[i])+uint64(cs.selLen[i]) > uint64(len(e.arena)) {
			return false
		}
		// selectors are spliced into style sheets: re-check what
		// validCosmeticSelector (or for procedural rules, their parser)
		// guaranteed when the cache was written
		if s := e.selector(uint32(i)); isProcedural(s) {
			nProc++
			if nProc > maxProcRulesTotal {
				return false
			}
			if _, ok := ParseProcedural(s[1:]); !ok {
				return false
			}
		} else if s == "" || s[0] == '@' || strings.HasSuffix(s, "\\") ||
			strings.ContainsAny(s, "{};\n\r\f\x00") || strings.Contains(s, "/*") || !balanced(s) {
			return false
		}
	}
	if !tableOK(cs.keyKeys, cs.keyOff, cs.keyIDs, ns) || !idsOK(cs.generic, ns) {
		return false
	}
	if len(cs.ruleSel) != len(cs.ruleExc) || !idsOK(cs.ruleSel, ns) {
		return false
	}
	for _, v := range cs.specVals {
		idx := v & specIndex
		if v&specGenExc != 0 {
			if v&specException != 0 || idx >= ns {
				return false
			}
		} else if idx >= uint32(len(cs.ruleSel)) {
			return false
		}
	}
	for _, off := range cs.ruleExc {
		if off == 0 {
			continue
		}
		if uint64(off) > uint64(len(cs.excl)) || cs.excl[off-1] > uint64(len(cs.excl)) ||
			uint64(off)+cs.excl[off-1] > uint64(len(cs.excl)) {
			return false
		}
	}
	return e.validScriptlets()
}
