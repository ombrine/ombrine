package wasm

// Translation of the GC instructions (0xfb prefix) and ref.eq.

func (t *translator) rtype(ti uint32) *rawType {
	if uint64(ti) >= uint64(len(t.m.rtypes)) {
		panic(errBadBody)
	}
	return &t.m.rtypes[ti]
}

// unpacked is the operand type of a field: packed fields are i32.
func unpacked(f rawField) ValType {
	if f.packed != 0 {
		return I32
	}
	return f.t
}

// auxType stores a value type in the aux pool and returns its index.
func (t *translator) auxType(vt ValType) uint32 {
	i := uint32(len(t.brTable))
	t.brTable = append(t.brTable, uint32(vt), uint32(vt>>32))
	return i
}

// castType reads a ref.test / ref.cast heap type with its nullability.
func (t *translator) castType(nullable bool) ValType {
	return RefType(t.heapType(), nullable)
}

func (t *translator) prefixFB() {
	sub := t.u32()
	switch sub {
	case 0, 1: // struct.new, struct.new_default
		ti := t.u32()
		if t.dead() {
			return
		}
		rt := t.rtype(ti)
		t.usesRefs = true
		if sub == 0 {
			for _, f := range rt.fields {
				t.noteType(unpacked(f))
			}
			t.bulkResult(len(rt.fields), opStructNew, ti, 0, ConcreteRef(ti, false))
		} else {
			d := t.pushTemp(ConcreteRef(ti, false))
			t.emitDest(opStructNewDefault, d, ti, 0)
		}
	case 2, 3, 4: // struct.get, get_s, get_u
		ti, fi := t.u32(), t.u32()
		if t.dead() {
			return
		}
		rt := t.rtype(ti)
		if uint64(fi) >= uint64(len(rt.fields)) {
			panic(errBadBody)
		}
		f := rt.fields[fi]
		o, oi := t.pop()
		s := t.slotOf(o, oi)
		vt := unpacked(f)
		op := opStructGet
		switch {
		case sub == 3:
			op = opStructGetS
		case sub == 4:
			op = opStructGetU
		case vt.IsRef():
			op = opStructGetRef
		case vt == V128:
			op = opStructGetV128
		}
		t.usesRefs = true
		d := t.pushTemp(vt)
		t.emitDest(op, d, s, fi)
	case 5: // struct.set
		ti, fi := t.u32(), t.u32()
		if t.dead() {
			return
		}
		rt := t.rtype(ti)
		if uint64(fi) >= uint64(len(rt.fields)) {
			panic(errBadBody)
		}
		vt := unpacked(rt.fields[fi])
		op := opStructSet
		if vt.IsRef() {
			op = opStructSetRef
		} else if vt == V128 {
			op = opStructSetV128
		}
		t.usesRefs = true
		t.noteType(vt)
		t.bulk(2, op, 0, fi)
	case 6, 7: // array.new, array.new_default
		ti := t.u32()
		if t.dead() {
			return
		}
		t.usesRefs = true
		t.noteType(unpacked(t.rtype(ti).elem))
		if sub == 6 {
			t.bulkResult(2, opArrayNew, ti, 0, ConcreteRef(ti, false))
		} else {
			t.bulkResult(1, opArrayNewDefault, ti, 0, ConcreteRef(ti, false))
		}
	case 8: // array.new_fixed
		ti, n := t.u32(), t.u32()
		if t.dead() {
			return
		}
		if uint64(n) > uint64(len(t.stack)) {
			panic(errBadBody)
		}
		t.usesRefs = true
		t.noteType(unpacked(t.rtype(ti).elem))
		t.bulkResult(int(n), opArrayNewFixed, ti, n, ConcreteRef(ti, false))
	case 9, 10: // array.new_data, array.new_elem
		ti, seg := t.u32(), t.u32()
		if t.dead() {
			return
		}
		t.usesRefs = true
		op := opArrayNewData
		if sub == 10 {
			op = opArrayNewElem
		}
		t.bulkResult(2, op, ti, seg, ConcreteRef(ti, false))
	case 11, 12, 13: // array.get, get_s, get_u
		ti := t.u32()
		if t.dead() {
			return
		}
		vt := unpacked(t.rtype(ti).elem)
		op := opArrayGet
		switch {
		case sub == 12:
			op = opArrayGetS
		case sub == 13:
			op = opArrayGetU
		case vt.IsRef():
			op = opArrayGetRef
		case vt == V128:
			op = opArrayGetV128
		}
		t.usesRefs = true
		t.noteType(vt)
		t.bulkResult(2, op, ti, 0, vt)
	case 14: // array.set
		ti := t.u32()
		if t.dead() {
			return
		}
		vt := unpacked(t.rtype(ti).elem)
		op := opArraySet
		if vt.IsRef() {
			op = opArraySetRef
		} else if vt == V128 {
			op = opArraySetV128
		}
		t.usesRefs = true
		t.noteType(vt)
		t.bulk(3, op, ti, 0)
	case 15: // array.len
		if t.dead() {
			return
		}
		o, oi := t.pop()
		s := t.slotOf(o, oi)
		t.usesRefs = true
		d := t.pushTemp(I32)
		t.emitDest(opArrayLen, d, s, 0)
	case 16: // array.fill
		ti := t.u32()
		if t.dead() {
			return
		}
		t.usesRefs = true
		t.noteType(unpacked(t.rtype(ti).elem))
		t.bulk(4, opArrayFill, ti, 0)
	case 17: // array.copy
		td, ts := t.u32(), t.u32()
		if t.dead() {
			return
		}
		t.usesRefs = true
		t.bulk(5, opArrayCopy, td, ts)
	case 18, 19: // array.init_data, array.init_elem
		ti, seg := t.u32(), t.u32()
		if t.dead() {
			return
		}
		t.usesRefs = true
		op := opArrayInitData
		if sub == 19 {
			op = opArrayInitElem
		}
		t.bulk(4, op, ti, seg)
	case 20, 21: // ref.test, ref.test null
		vt := t.castType(sub == 21)
		if t.dead() {
			return
		}
		o, oi := t.pop()
		s := t.slotOf(o, oi)
		t.usesRefs = true
		d := t.pushTemp(I32)
		t.emitDest(opRefTest, d, s, t.auxType(vt))
	case 22, 23: // ref.cast, ref.cast null
		vt := t.castType(sub == 23)
		if t.dead() {
			return
		}
		i := len(t.stack) - 1
		o := t.stack[i]
		s := t.slotOf(o, i)
		t.usesRefs = true
		t.emit(opRefCast, s, 0, t.auxType(vt))
		t.stack[i].t = vt
	case 24, 25: // br_on_cast, br_on_cast_fail
		flags := t.byte1()
		d := t.u32()
		t1 := t.castType(flags&1 != 0)
		t2 := t.castType(flags&2 != 0)
		if t.dead() {
			return
		}
		t.brOnCast(d, t1, t2, sub == 25)
	case 26, 27: // any.convert_extern, extern.convert_any
		if t.dead() {
			return
		}
		o, oi := t.pop()
		s := t.slotOf(o, oi)
		t.usesRefs = true
		var vt ValType
		op := opAnyConvertExtern
		if sub == 26 {
			vt = RefType(AnyRef, o.t.Nullable())
		} else {
			op = opExternConvertAny
			vt = RefType(ExternRef, o.t.Nullable())
		}
		d := t.pushTemp(vt)
		t.emitDest(op, d, s, 0)
	case 28: // ref.i31
		if t.dead() {
			return
		}
		o, oi := t.pop()
		s := t.slotOf(o, oi)
		d := t.pushTemp(RefType(I31Ref, false))
		t.emitDest(opRefI31, d, s, 0)
	case 29, 30: // i31.get_s, i31.get_u
		if t.dead() {
			return
		}
		o, oi := t.pop()
		s := t.slotOf(o, oi)
		t.usesRefs = true
		op := opI31GetS
		if sub == 30 {
			op = opI31GetU
		}
		d := t.pushTemp(I32)
		t.emitDest(op, d, s, 0)
	default:
		panic(errBadBody)
	}
}

// brOnCast translates br_on_cast (branch if the reference is a t2) and
// br_on_cast_fail (branch if it is not). The reference stays on the
// stack: it is the label's last value.
func (t *translator) brOnCast(d uint32, t1, t2 ValType, fail bool) {
	c := t.label(d)
	ri := len(t.stack) - 1
	ref := t.stack[ri]
	s := t.slotOf(ref, ri)
	t.usesRefs = true
	aux := t.auxType(t2)
	take, skipOp := opBrOnCast, opBrOnCastFail
	if fail {
		take, skipOp = opBrOnCastFail, opBrOnCast
	}
	if t.inPlace(c) {
		t.addFix(c, t.emit(take, s, aux, 0))
	} else {
		skip := t.emit(skipOp, s, aux, 0)
		t.branch(c)
		t.code[skip].c = uint32(t.bind())
	}
	// Fall-through type: the cast type for br_on_cast_fail, else t1 minus t2.
	if fail {
		t.stack[ri].t = t2
	} else if t2.Nullable() {
		t.stack[ri].t = RefType(t1, false)
	} else {
		t.stack[ri].t = t1
	}
}
