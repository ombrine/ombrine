package wasm

import "encoding/binary"

// Execution of the GC instructions. Operand layouts are those of
// translate_gc.go: consecutive slots starting at a unless noted.

// maxArrayLen bounds array lengths (V8's limit on wasm arrays; the byte
// size is also limited by the memory budget).
const maxArrayLen = 1 << 27

// elemSize returns the byte size of an array element (or of a data
// segment element for array.new_data).
func elemSize(f fieldType) int {
	switch {
	case f.packed == packedI8:
		return 1
	case f.packed == packedI16:
		return 2
	case f.t == I32 || f.t == F32:
		return 4
	case f.t == V128:
		return 16
	case f.t.IsRef():
		return gcRefFieldBytes
	}
	return 8
}

// newStruct allocates a struct of type d with default (zero) fields.
func (s *Store) newStruct(d *typeDef) (*Struct, error) {
	c, err := s.gcCharge(gcObjectHeader + 8*int64(d.numLen) + gcRefFieldBytes*int64(d.refLen))
	if err != nil {
		return nil, err
	}
	st := &Struct{store: s, def: d, c: c}
	if c == nil {
		gcOwnCharge(s, st, gcObjectHeader+8*int64(d.numLen)+gcRefFieldBytes*int64(d.refLen))
	}
	if d.numLen > 0 {
		st.num = make([]uint64, d.numLen)
	}
	if d.refLen > 0 {
		st.refs = make([]any, d.refLen)
	}
	return st, nil
}

// newArray allocates an array of type d with n default elements.
func (s *Store) newArray(d *typeDef, n uint64) (*Array, error) {
	if n > maxArrayLen {
		return nil, trap(TrapArrayTooLarge)
	}
	bytes := gcObjectHeader + int64(n)*int64(elemSize(d.elem))
	c, err := s.gcCharge(bytes)
	if err != nil {
		return nil, err
	}
	a := &Array{store: s, def: d, c: c}
	if c == nil {
		gcOwnCharge(s, a, bytes)
	}
	switch f := d.elem; {
	case f.packed == packedI8:
		a.b = make([]byte, n)
	case f.packed == packedI16:
		a.h = make([]uint16, n)
	case f.t == I32 || f.t == F32:
		a.w = make([]uint32, n)
	case f.t == V128:
		a.d = make([]uint64, 2*n)
	case f.t.IsRef():
		a.r = make([]any, n)
	default:
		a.d = make([]uint64, n)
	}
	return a, nil
}

// arraySetNum stores numeric element i (v128: lo, hi).
func (a *Array) setNum(i uint64, lo, hi uint64) {
	switch {
	case a.b != nil:
		a.b[i] = byte(lo)
	case a.h != nil:
		a.h[i] = uint16(lo)
	case a.w != nil:
		a.w[i] = uint32(lo)
	case a.def.elem.t == V128:
		a.d[2*i], a.d[2*i+1] = lo, hi
	default:
		a.d[i] = lo
	}
}

// getNum loads numeric element i; signed packed elements are sign
// extended to i32 when signed is set.
func (a *Array) getNum(i uint64, signed bool) (lo, hi uint64) {
	switch {
	case a.b != nil:
		if signed {
			return uint64(uint32(int32(int8(a.b[i])))), 0
		}
		return uint64(a.b[i]), 0
	case a.h != nil:
		if signed {
			return uint64(uint32(int32(int16(a.h[i])))), 0
		}
		return uint64(a.h[i]), 0
	case a.w != nil:
		return uint64(a.w[i]), 0
	case a.def.elem.t == V128:
		return a.d[2*i], a.d[2*i+1]
	}
	return a.d[i], 0
}

// fillFromBytes sets elements [dst, dst+n) from little-endian data.
func (a *Array) fillFromBytes(dst uint64, data []byte) {
	switch {
	case a.b != nil:
		copy(a.b[dst:], data)
	case a.h != nil:
		for i := range uint64(len(data) / 2) {
			a.h[dst+i] = binary.LittleEndian.Uint16(data[2*i:])
		}
	case a.w != nil:
		for i := range uint64(len(data) / 4) {
			a.w[dst+i] = binary.LittleEndian.Uint32(data[4*i:])
		}
	default:
		for i := range uint64(len(data) / 8) {
			a.d[(a.wide()*dst)+i] = binary.LittleEndian.Uint64(data[8*i:])
		}
	}
}

// wide is the number of uint64 slots per element of a d-backed array.
func (a *Array) wide() uint64 {
	if a.def.elem.t == V128 {
		return 2
	}
	return 1
}

func packField(f *fieldType, v uint64) uint64 {
	switch f.packed {
	case packedI8:
		return v & 0xff
	case packedI16:
		return v & 0xffff
	}
	return v
}

func i31Of(v uint32) I31 { return I31(v & 0x7fffffff) }

// gcOp executes one GC instruction.
func (s *Store) gcOp(fc *fastCtx, inst *Instance, in *instr, r []uint64, rr []any, h []uint64) error {
	a := int(in.a)
	switch in.op {
	case opStructNew, opStructNewDefault:
		d := inst.module.defs[in.b]
		st, err := s.newStruct(d)
		if err != nil {
			return err
		}
		if in.op == opStructNew {
			for i := range d.fields {
				f := &d.fields[i]
				p := d.pos[i]
				switch {
				case f.t.IsRef():
					st.refs[p] = rr[a+i]
				case f.t == V128:
					st.num[p], st.num[p+1] = r[a+i], h[a+i]
				default:
					st.num[p] = packField(f, r[a+i])
				}
			}
			clear(rr[a : a+len(d.fields)])
		}
		rr[a] = st
	case opStructGet, opStructGetS, opStructGetU, opStructGetRef, opStructGetV128:
		st, _ := rr[in.b].(*Struct)
		if st == nil {
			return trap(TrapNullDeref)
		}
		p := st.def.pos[in.c]
		switch in.op {
		case opStructGetRef:
			rr[a] = st.refs[p]
		case opStructGetV128:
			r[a], h[a] = st.num[p], st.num[p+1]
		case opStructGetS:
			v := st.num[p]
			if st.def.fields[in.c].packed == packedI8 {
				r[a] = uint64(uint32(int32(int8(v))))
			} else {
				r[a] = uint64(uint32(int32(int16(v))))
			}
		default:
			r[a] = st.num[p]
		}
	case opStructSet, opStructSetRef, opStructSetV128:
		st, _ := rr[a].(*Struct)
		if st == nil {
			return trap(TrapNullDeref)
		}
		p := st.def.pos[in.c]
		switch in.op {
		case opStructSetRef:
			st.refs[p] = rr[a+1]
		case opStructSetV128:
			st.num[p], st.num[p+1] = r[a+1], h[a+1]
		default:
			st.num[p] = packField(&st.def.fields[in.c], r[a+1])
		}
	case opArrayNew, opArrayNewDefault:
		d := inst.module.defs[in.b]
		var n uint64
		if in.op == opArrayNew {
			n = uint64(uint32(r[a+1]))
		} else {
			n = uint64(uint32(r[a]))
		}
		if err := s.bulkPoll(fc, inst, n>>12); err != nil {
			return err
		}
		arr, err := s.newArray(d, n)
		if err != nil {
			return err
		}
		if in.op == opArrayNew {
			if arr.r != nil {
				v := rr[a]
				for i := range arr.r {
					arr.r[i] = v
				}
			} else {
				var hi uint64
				if h != nil {
					hi = h[a]
				}
				arr.fillNum(0, n, r[a], hi)
			}
		}
		rr[a] = arr
	case opArrayNewFixed:
		d := inst.module.defs[in.b]
		n := uint64(in.c)
		arr, err := s.newArray(d, n)
		if err != nil {
			return err
		}
		for i := range n {
			j := a + int(i)
			if arr.r != nil {
				arr.r[i] = rr[j]
				rr[j] = nil
			} else {
				var hi uint64
				if h != nil {
					hi = h[j]
				}
				arr.setNum(i, r[j], hi)
			}
		}
		rr[a] = arr
	case opArrayNewData, opArrayNewElem:
		d := inst.module.defs[in.b]
		off, n := uint64(uint32(r[a])), uint64(uint32(r[a+1]))
		if err := s.bulkPoll(fc, inst, n>>12); err != nil {
			return err
		}
		if in.op == opArrayNewData {
			data := inst.data[in.c]
			es := uint64(elemSize(d.elem))
			if off+n*es > uint64(len(data)) {
				return trap(TrapDataSegmentOutOfBounds)
			}
			arr, err := s.newArray(d, n)
			if err != nil {
				return err
			}
			arr.fillFromBytes(0, data[off:off+n*es])
			rr[a] = arr
		} else {
			seg := inst.elems[in.c]
			if off+n > uint64(len(seg)) {
				return trap(TrapElemSegmentOutOfBounds)
			}
			arr, err := s.newArray(d, n)
			if err != nil {
				return err
			}
			copy(arr.r, seg[off:off+n])
			rr[a] = arr
		}
	case opArrayGet, opArrayGetS, opArrayGetU, opArrayGetRef, opArrayGetV128:
		arr, _ := rr[a].(*Array)
		if arr == nil {
			return trap(TrapNullDeref)
		}
		i := uint64(uint32(r[a+1]))
		if i >= uint64(arr.Len()) {
			return trap(TrapArrayOutOfBounds)
		}
		if in.op == opArrayGetRef {
			rr[a] = arr.r[i]
			break
		}
		rr[a] = nil
		lo, hi := arr.getNum(i, in.op == opArrayGetS)
		r[a] = lo
		if in.op == opArrayGetV128 {
			h[a] = hi
		}
	case opArraySet, opArraySetRef, opArraySetV128:
		arr, _ := rr[a].(*Array)
		if arr == nil {
			return trap(TrapNullDeref)
		}
		i := uint64(uint32(r[a+1]))
		if i >= uint64(arr.Len()) {
			return trap(TrapArrayOutOfBounds)
		}
		switch in.op {
		case opArraySetRef:
			arr.r[i] = rr[a+2]
		case opArraySetV128:
			arr.setNum(i, r[a+2], h[a+2])
		default:
			arr.setNum(i, r[a+2], 0)
		}
	case opArrayLen:
		arr, _ := rr[in.b].(*Array)
		if arr == nil {
			return trap(TrapNullDeref)
		}
		r[a] = uint64(arr.Len())
	case opArrayFill:
		arr, _ := rr[a].(*Array)
		if arr == nil {
			return trap(TrapNullDeref)
		}
		off, n := uint64(uint32(r[a+1])), uint64(uint32(r[a+3]))
		if err := s.bulkPoll(fc, inst, n>>12); err != nil {
			return err
		}
		if off+n > uint64(arr.Len()) {
			return trap(TrapArrayOutOfBounds)
		}
		if arr.r != nil {
			v := rr[a+2]
			for i := off; i < off+n; i++ {
				arr.r[i] = v
			}
		} else {
			var hi uint64
			if h != nil {
				hi = h[a+2]
			}
			arr.fillNum(off, n, r[a+2], hi)
		}
	case opArrayCopy:
		da, _ := rr[a].(*Array)
		sa, _ := rr[a+2].(*Array)
		if da == nil || sa == nil {
			return trap(TrapNullDeref)
		}
		d, so, n := uint64(uint32(r[a+1])), uint64(uint32(r[a+3])), uint64(uint32(r[a+4]))
		if err := s.bulkPoll(fc, inst, n>>12); err != nil {
			return err
		}
		if d+n > uint64(da.Len()) || so+n > uint64(sa.Len()) {
			return trap(TrapArrayOutOfBounds)
		}
		da.copyFrom(d, sa, so, n)
	case opArrayInitData, opArrayInitElem:
		arr, _ := rr[a].(*Array)
		if arr == nil {
			return trap(TrapNullDeref)
		}
		d, so, n := uint64(uint32(r[a+1])), uint64(uint32(r[a+2])), uint64(uint32(r[a+3]))
		if err := s.bulkPoll(fc, inst, n>>12); err != nil {
			return err
		}
		if d+n > uint64(arr.Len()) {
			return trap(TrapArrayOutOfBounds)
		}
		if in.op == opArrayInitData {
			data := inst.data[in.c]
			es := uint64(elemSize(arr.def.elem))
			if so+n*es > uint64(len(data)) {
				return trap(TrapDataSegmentOutOfBounds)
			}
			arr.fillFromBytes(d, data[so:so+n*es])
		} else {
			seg := inst.elems[in.c]
			if so+n > uint64(len(seg)) {
				return trap(TrapElemSegmentOutOfBounds)
			}
			copy(arr.r[d:d+n], seg[so:so+n])
		}
	case opRefTest:
		t := ValType(fc.brTable[in.c]) | ValType(fc.brTable[in.c+1])<<32
		r[a] = b2u(refMatches(rr[in.b], t, inst.module.heapDef(t)))
	case opRefCast:
		t := ValType(fc.brTable[in.c]) | ValType(fc.brTable[in.c+1])<<32
		if !refMatches(rr[a], t, inst.module.heapDef(t)) {
			return trap(TrapCastFailure)
		}
	case opAnyConvertExtern:
		v := rr[in.b]
		switch x := v.(type) {
		case nil, I31:
		case *Struct:
			if x == nil || x.store != s {
				v = hostAny{v}
			}
		case *Array:
			if x == nil || x.store != s {
				v = hostAny{v}
			}
		default:
			v = hostAny{v}
		}
		rr[a] = v
	case opExternConvertAny:
		v := rr[in.b]
		if hv, ok := v.(hostAny); ok {
			v = hv.v
		}
		rr[a] = v
	case opRefI31:
		rr[a] = i31Of(uint32(r[in.b]))
	case opI31GetS, opI31GetU:
		v, ok := rr[in.b].(I31)
		if !ok {
			return trap(TrapNullDeref)
		}
		if in.op == opI31GetS {
			r[a] = uint64(uint32(int32(uint32(v)<<1) >> 1))
		} else {
			r[a] = uint64(v)
		}
	case opRefEq:
		r[a] = b2u(rr[in.b] == rr[in.c])
	default:
		return &ErrInternal{Panic: "wasm: bad GC opcode"}
	}
	return nil
}

// fillNum sets numeric elements [off, off+n) to the value lo (hi: v128).
func (a *Array) fillNum(off, n uint64, lo, hi uint64) {
	switch {
	case a.b != nil:
		fill(a.b[off:off+n], byte(lo))
	case a.h != nil:
		for i := off; i < off+n; i++ {
			a.h[i] = uint16(lo)
		}
	case a.w != nil:
		for i := off; i < off+n; i++ {
			a.w[i] = uint32(lo)
		}
	case a.def.elem.t == V128:
		for i := off; i < off+n; i++ {
			a.d[2*i], a.d[2*i+1] = lo, hi
		}
	default:
		for i := off; i < off+n; i++ {
			a.d[i] = lo
		}
	}
}

// copyFrom implements array.copy (overlapping ranges allowed).
func (a *Array) copyFrom(d uint64, src *Array, so, n uint64) {
	switch {
	case a.r != nil:
		copy(a.r[d:d+n], src.r[so:so+n])
	case a.b != nil:
		copy(a.b[d:d+n], src.b[so:so+n])
	case a.h != nil:
		copy(a.h[d:d+n], src.h[so:so+n])
	case a.w != nil:
		copy(a.w[d:d+n], src.w[so:so+n])
	default:
		w := a.wide()
		copy(a.d[d*w:(d+n)*w], src.d[so*w:(so+n)*w])
	}
}
