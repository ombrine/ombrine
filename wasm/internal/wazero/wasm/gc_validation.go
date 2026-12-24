// browser-go addition (not from wazero): validation of constant expressions
// (with extended-const and GC instructions) and of the GC (0xfb) and
// relaxed SIMD instructions in function bodies.

package wasm

import (
	"bytes"
	"errors"
	"fmt"

	"browser/wasm/internal/wazero/api"
	"browser/wasm/internal/wazero/leb128"
)

var errConstExprRequired = errors.New("constant expression required")

// checkHeapType checks a heap type (nullable ValueType from DecodeHeapType)
// against the features and the type section.
func (m *Module) checkHeapType(f api.CoreFeatures, ht ValueType) error {
	if ht.IsConcreteRef() {
		if !typedRefs(f) {
			return fmt.Errorf("concrete heap type invalid: typed function references are disabled")
		}
		if uint64(ht.TypeIndex()) >= uint64(len(m.TypeSection)) {
			return fmt.Errorf("unknown type %d", ht.TypeIndex())
		}
		return nil
	}
	if !ValueTypeAllowed(f, ht) {
		return fmt.Errorf("invalid heap type %s", ValueTypeName(ht))
	}
	return nil
}

// constExprType validates a constant expression and returns its type.
// globals are the globals it may read (global.get of a mutable global is
// rejected); ref.func indices are added to refs if refs is not nil.
func (m *Module) constExprType(f api.CoreFeatures, e *ConstantExpression, globals []GlobalType, numFuncs uint32, refs map[Index]struct{}) (ValueType, error) {
	data := e.Data
	var stack []ValueType
	pop := func(want ValueType) error {
		if len(stack) == 0 {
			return fmt.Errorf("type mismatch: %s missing in constant expression", ValueTypeName(want))
		}
		have := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !m.IsSubtype(have, want) {
			return fmt.Errorf("type mismatch: expected %s, but was %s", ValueTypeName(want), ValueTypeName(have))
		}
		return nil
	}
	u32 := func(pc *uint64) (uint32, error) {
		if *pc > uint64(len(data)) {
			return 0, errors.New("unexpected end of constant expression")
		}
		v, n, err := leb128.LoadUint32(data[*pc:])
		if err != nil {
			return 0, err
		}
		*pc += n
		return v, nil
	}
	gc := f.IsEnabled(api.CoreFeaturesGC)
	for pc := uint64(0); pc < uint64(len(data)); {
		op := data[pc]
		pc++
		switch op {
		case OpcodeI32Const:
			_, n, err := leb128.LoadInt32(data[pc:])
			if err != nil {
				return 0, fmt.Errorf("read i32: %w", err)
			}
			pc += n
			stack = append(stack, ValueTypeI32)
		case OpcodeI64Const:
			_, n, err := leb128.LoadInt64(data[pc:])
			if err != nil {
				return 0, fmt.Errorf("read i64: %w", err)
			}
			pc += n
			stack = append(stack, ValueTypeI64)
		case OpcodeF32Const:
			if uint64(len(data))-pc < 4 {
				return 0, errors.New("read f32: unexpected end")
			}
			pc += 4
			stack = append(stack, ValueTypeF32)
		case OpcodeF64Const:
			if uint64(len(data))-pc < 8 {
				return 0, errors.New("read f64: unexpected end")
			}
			pc += 8
			stack = append(stack, ValueTypeF64)
		case OpcodeGlobalGet:
			idx, err := u32(&pc)
			if err != nil {
				return 0, fmt.Errorf("read global index: %w", err)
			}
			if uint64(idx) >= uint64(len(globals)) {
				return 0, fmt.Errorf("unknown global %d in constant expression", idx)
			}
			if globals[idx].Mutable {
				return 0, fmt.Errorf("%w: global.get %d of a mutable global", errConstExprRequired, idx)
			}
			stack = append(stack, globals[idx].ValType)
		case OpcodeRefNull:
			ht, n, err := DecodeHeapType(data[pc:])
			if err != nil {
				return 0, err
			}
			pc += n
			if err := m.checkHeapType(f, ht); err != nil {
				return 0, err
			}
			stack = append(stack, ht)
		case OpcodeRefFunc:
			idx, err := u32(&pc)
			if err != nil {
				return 0, fmt.Errorf("read function index: %w", err)
			}
			if idx >= numFuncs {
				return 0, fmt.Errorf("unknown function %d in constant expression", idx)
			}
			if refs != nil {
				refs[idx] = struct{}{}
			}
			t := ValueTypeFuncref.AsNonNullable()
			if typedRefs(f) {
				if ti, ok := m.typeIndexOfFunction(idx); ok {
					t = ValueTypeConcreteRef(ti, false)
				}
			}
			stack = append(stack, t)
		case OpcodeVecPrefix:
			if !f.IsEnabled(api.CoreFeatureSIMD) {
				return 0, errors.New("vector instructions are disabled")
			}
			sub, err := u32(&pc)
			if err != nil {
				return 0, err
			}
			if sub != uint32(OpcodeVecV128Const) {
				return 0, fmt.Errorf("%w: vector opcode %#x", errConstExprRequired, sub)
			}
			if uint64(len(data))-pc < 16 {
				return 0, errors.New("read v128: unexpected end")
			}
			pc += 16
			stack = append(stack, ValueTypeV128)
		case OpcodeI32Add, OpcodeI32Sub, OpcodeI32Mul, OpcodeI64Add, OpcodeI64Sub, OpcodeI64Mul:
			if !f.IsEnabled(api.CoreFeaturesExtendedConst) {
				return 0, fmt.Errorf("%w: %s", errConstExprRequired, InstructionName(op))
			}
			t := ValueTypeI32
			if op >= OpcodeI64Add {
				t = ValueTypeI64
			}
			if err := pop(t); err != nil {
				return 0, err
			}
			if err := pop(t); err != nil {
				return 0, err
			}
			stack = append(stack, t)
		case OpcodeGCPrefix:
			if !gc {
				return 0, fmt.Errorf("%w: GC instructions are disabled", errConstExprRequired)
			}
			sub, err := u32(&pc)
			if err != nil {
				return 0, err
			}
			switch sub {
			case OpcodeGCStructNew, OpcodeGCStructNewDefault:
				ti, err := u32(&pc)
				if err != nil {
					return 0, err
				}
				st, err := m.compositeType(ti, CompositeStruct)
				if err != nil {
					return 0, err
				}
				if sub == OpcodeGCStructNew {
					for i := len(st.Fields) - 1; i >= 0; i-- {
						if err := pop(st.Fields[i].Unpacked()); err != nil {
							return 0, err
						}
					}
				} else if err := checkDefaultableFields(st); err != nil {
					return 0, err
				}
				stack = append(stack, ValueTypeConcreteRef(ti, false))
			case OpcodeGCArrayNew, OpcodeGCArrayNewDefault, OpcodeGCArrayNewFixed:
				ti, err := u32(&pc)
				if err != nil {
					return 0, err
				}
				at, err := m.compositeType(ti, CompositeArray)
				if err != nil {
					return 0, err
				}
				switch sub {
				case OpcodeGCArrayNew:
					if err := pop(ValueTypeI32); err != nil {
						return 0, err
					}
					if err := pop(at.Elem.Unpacked()); err != nil {
						return 0, err
					}
				case OpcodeGCArrayNewDefault:
					if !at.Elem.Unpacked().IsDefaultable() {
						return 0, fmt.Errorf("array type %d is not defaultable", ti)
					}
					if err := pop(ValueTypeI32); err != nil {
						return 0, err
					}
				default:
					n, err := u32(&pc)
					if err != nil {
						return 0, err
					}
					if n > MaxArrayNewFixed {
						return 0, fmt.Errorf("array.new_fixed: %d operands (limit %d)", n, MaxArrayNewFixed)
					}
					if uint64(n) > uint64(len(stack)) {
						return 0, fmt.Errorf("type mismatch: array.new_fixed needs %d operands", n)
					}
					for i := uint32(0); i < n; i++ {
						if err := pop(at.Elem.Unpacked()); err != nil {
							return 0, err
						}
					}
				}
				stack = append(stack, ValueTypeConcreteRef(ti, false))
			case OpcodeGCRefI31:
				if err := pop(ValueTypeI32); err != nil {
					return 0, err
				}
				stack = append(stack, ValueTypeI31ref.AsNonNullable())
			case OpcodeGCAnyConvertExtern, OpcodeGCExternConvertAny:
				from, to := ValueTypeExternref, ValueTypeAnyref
				if sub == OpcodeGCExternConvertAny {
					from, to = ValueTypeAnyref, ValueTypeExternref
				}
				if len(stack) == 0 {
					return 0, errors.New("type mismatch: operand missing in constant expression")
				}
				nullable := stack[len(stack)-1].IsNullable()
				if err := pop(from); err != nil {
					return 0, err
				}
				stack = append(stack, MakeRefType(to, nullable))
			default:
				return 0, fmt.Errorf("%w: GC opcode %#x", errConstExprRequired, sub)
			}
		case OpcodeEnd:
			if pc != uint64(len(data)) {
				return 0, errors.New("constant expression continues after end")
			}
			if len(stack) != 1 {
				return 0, fmt.Errorf("type mismatch: constant expression leaves %d values", len(stack))
			}
			return stack[0], nil
		default:
			return 0, fmt.Errorf("%w: opcode %#x", errConstExprRequired, op)
		}
	}
	return 0, errors.New("constant expression without end")
}

func checkDefaultableFields(st *FunctionType) error {
	for i, fl := range st.Fields {
		if !fl.Unpacked().IsDefaultable() {
			return fmt.Errorf("field %d is not defaultable", i)
		}
	}
	return nil
}

// labelTypes returns the types a branch to the control frame takes.
func labelTypes(b *controlBlock) []ValueType {
	if b.op == OpcodeLoop {
		return b.blockType.Params
	}
	return b.blockType.Results
}

// gcReader reads immediates of a function body; pc is the index of the last
// byte consumed (as in validateFunction).
type gcReader struct {
	body []byte
	pc   uint64
}

func (r *gcReader) u32() (uint32, error) {
	r.pc++
	if r.pc >= uint64(len(r.body)) {
		return 0, errors.New("unexpected end of function body")
	}
	v, n, err := leb128.LoadUint32(r.body[r.pc:])
	if err != nil {
		return 0, fmt.Errorf("read immediate: %w", err)
	}
	r.pc += n - 1
	return v, nil
}

func (r *gcReader) byte() (byte, error) {
	r.pc++
	if r.pc >= uint64(len(r.body)) {
		return 0, errors.New("unexpected end of function body")
	}
	return r.body[r.pc], nil
}

func (r *gcReader) heapType() (ValueType, error) {
	r.pc++
	if r.pc >= uint64(len(r.body)) {
		return 0, errors.New("unexpected end of function body")
	}
	ht, n, err := DecodeHeapType(r.body[r.pc:])
	if err != nil {
		return 0, err
	}
	r.pc += n - 1
	return ht, nil
}

// validateGCInstruction validates the 0xfb-prefixed instruction whose prefix
// is at body[pc] and returns the index of its last byte.
func (m *Module) validateGCInstruction(sts *stacks, f api.CoreFeatures, body []byte, pc uint64) (uint64, error) {
	if !f.IsEnabled(api.CoreFeaturesGC) {
		return 0, errors.New("GC instructions invalid as feature \"gc\" is disabled")
	}
	r := &gcReader{body: body, pc: pc}
	vs := &sts.vs
	sub, err := r.u32()
	if err != nil {
		return 0, err
	}
	structType := func() (Index, *FunctionType, error) {
		ti, err := r.u32()
		if err != nil {
			return 0, nil, err
		}
		t, err := m.compositeType(ti, CompositeStruct)
		return ti, t, err
	}
	arrayType := func() (Index, *FunctionType, error) {
		ti, err := r.u32()
		if err != nil {
			return 0, nil, err
		}
		t, err := m.compositeType(ti, CompositeArray)
		return ti, t, err
	}
	field := func(st *FunctionType) (FieldType, error) {
		fi, err := r.u32()
		if err != nil {
			return FieldType{}, err
		}
		if uint64(fi) >= uint64(len(st.Fields)) {
			return FieldType{}, fmt.Errorf("unknown field %d", fi)
		}
		return st.Fields[fi], nil
	}
	dataIdx := func() error {
		d, err := r.u32()
		if err != nil {
			return err
		}
		if m.DataCountSection == nil {
			return errors.New("data count section required")
		}
		if uint64(d) >= uint64(len(m.DataSection)) {
			return fmt.Errorf("unknown data segment %d", d)
		}
		return nil
	}
	elemIdx := func(want FieldType) error {
		e, err := r.u32()
		if err != nil {
			return err
		}
		if uint64(e) >= uint64(len(m.ElementSection)) {
			return fmt.Errorf("unknown elem segment %d", e)
		}
		if want.Packed != 0 || !m.IsSubtype(m.ElementSection[e].Type, want.Type) {
			return fmt.Errorf("type mismatch: elem segment %d does not match the array element type", e)
		}
		return nil
	}
	pops := func(ts ...ValueType) error {
		for i := len(ts) - 1; i >= 0; i-- {
			if err := vs.popAndVerifyType(ts[i]); err != nil {
				return err
			}
		}
		return nil
	}
	numericElem := func(t *FunctionType) error {
		if t.Elem.Packed == 0 && t.Elem.Type.IsRef() {
			return errors.New("type mismatch: array element type must be numeric or vector")
		}
		return nil
	}
	mutable := func(fl FieldType) error {
		if !fl.Mutable {
			return errors.New("immutable field or array")
		}
		return nil
	}

	switch sub {
	case OpcodeGCStructNew, OpcodeGCStructNewDefault:
		ti, st, err := structType()
		if err != nil {
			return 0, err
		}
		if sub == OpcodeGCStructNew {
			for i := len(st.Fields) - 1; i >= 0; i-- {
				if err := vs.popAndVerifyType(st.Fields[i].Unpacked()); err != nil {
					return 0, err
				}
			}
		} else if err := checkDefaultableFields(st); err != nil {
			return 0, err
		}
		vs.push(ValueTypeConcreteRef(ti, false))
	case OpcodeGCStructGet, OpcodeGCStructGetS, OpcodeGCStructGetU:
		ti, st, err := structType()
		if err != nil {
			return 0, err
		}
		fl, err := field(st)
		if err != nil {
			return 0, err
		}
		if (fl.Packed != 0) != (sub != OpcodeGCStructGet) {
			return 0, errors.New("type mismatch: struct.get_s/u need a packed field, struct.get an unpacked one")
		}
		if err := pops(ValueTypeConcreteRef(ti, true)); err != nil {
			return 0, err
		}
		vs.push(fl.Unpacked())
	case OpcodeGCStructSet:
		ti, st, err := structType()
		if err != nil {
			return 0, err
		}
		fl, err := field(st)
		if err != nil {
			return 0, err
		}
		if err := mutable(fl); err != nil {
			return 0, err
		}
		if err := pops(ValueTypeConcreteRef(ti, true), fl.Unpacked()); err != nil {
			return 0, err
		}
	case OpcodeGCArrayNew:
		ti, at, err := arrayType()
		if err != nil {
			return 0, err
		}
		if err := pops(at.Elem.Unpacked(), ValueTypeI32); err != nil {
			return 0, err
		}
		vs.push(ValueTypeConcreteRef(ti, false))
	case OpcodeGCArrayNewDefault:
		ti, at, err := arrayType()
		if err != nil {
			return 0, err
		}
		if !at.Elem.Unpacked().IsDefaultable() {
			return 0, fmt.Errorf("array type %d is not defaultable", ti)
		}
		if err := pops(ValueTypeI32); err != nil {
			return 0, err
		}
		vs.push(ValueTypeConcreteRef(ti, false))
	case OpcodeGCArrayNewFixed:
		ti, at, err := arrayType()
		if err != nil {
			return 0, err
		}
		n, err := r.u32()
		if err != nil {
			return 0, err
		}
		if n > MaxArrayNewFixed {
			return 0, fmt.Errorf("array.new_fixed: %d operands (limit %d)", n, MaxArrayNewFixed)
		}
		et := at.Elem.Unpacked()
		for i := uint32(0); i < n; i++ {
			if err := vs.popAndVerifyType(et); err != nil {
				return 0, err
			}
		}
		vs.push(ValueTypeConcreteRef(ti, false))
	case OpcodeGCArrayNewData:
		ti, at, err := arrayType()
		if err != nil {
			return 0, err
		}
		if err := numericElem(at); err != nil {
			return 0, err
		}
		if err := dataIdx(); err != nil {
			return 0, err
		}
		if err := pops(ValueTypeI32, ValueTypeI32); err != nil {
			return 0, err
		}
		vs.push(ValueTypeConcreteRef(ti, false))
	case OpcodeGCArrayNewElem:
		ti, at, err := arrayType()
		if err != nil {
			return 0, err
		}
		if err := elemIdx(at.Elem); err != nil {
			return 0, err
		}
		if err := pops(ValueTypeI32, ValueTypeI32); err != nil {
			return 0, err
		}
		vs.push(ValueTypeConcreteRef(ti, false))
	case OpcodeGCArrayGet, OpcodeGCArrayGetS, OpcodeGCArrayGetU:
		ti, at, err := arrayType()
		if err != nil {
			return 0, err
		}
		if (at.Elem.Packed != 0) != (sub != OpcodeGCArrayGet) {
			return 0, errors.New("type mismatch: array.get_s/u need a packed element, array.get an unpacked one")
		}
		if err := pops(ValueTypeConcreteRef(ti, true), ValueTypeI32); err != nil {
			return 0, err
		}
		vs.push(at.Elem.Unpacked())
	case OpcodeGCArraySet:
		ti, at, err := arrayType()
		if err != nil {
			return 0, err
		}
		if err := mutable(at.Elem); err != nil {
			return 0, err
		}
		if err := pops(ValueTypeConcreteRef(ti, true), ValueTypeI32, at.Elem.Unpacked()); err != nil {
			return 0, err
		}
	case OpcodeGCArrayLen:
		if err := pops(ValueTypeArrayref); err != nil {
			return 0, err
		}
		vs.push(ValueTypeI32)
	case OpcodeGCArrayFill:
		ti, at, err := arrayType()
		if err != nil {
			return 0, err
		}
		if err := mutable(at.Elem); err != nil {
			return 0, err
		}
		if err := pops(ValueTypeConcreteRef(ti, true), ValueTypeI32, at.Elem.Unpacked(), ValueTypeI32); err != nil {
			return 0, err
		}
	case OpcodeGCArrayCopy:
		ti, at, err := arrayType()
		if err != nil {
			return 0, err
		}
		si, sat, err := arrayType()
		if err != nil {
			return 0, err
		}
		if err := mutable(at.Elem); err != nil {
			return 0, err
		}
		if !m.storageMatches(sat.Elem, at.Elem) {
			return 0, errors.New("type mismatch: array.copy source element type does not match the destination")
		}
		if err := pops(ValueTypeConcreteRef(ti, true), ValueTypeI32, ValueTypeConcreteRef(si, true), ValueTypeI32, ValueTypeI32); err != nil {
			return 0, err
		}
	case OpcodeGCArrayInitData, OpcodeGCArrayInitElem:
		ti, at, err := arrayType()
		if err != nil {
			return 0, err
		}
		if err := mutable(at.Elem); err != nil {
			return 0, err
		}
		if sub == OpcodeGCArrayInitData {
			if err := numericElem(at); err != nil {
				return 0, err
			}
			err = dataIdx()
		} else {
			err = elemIdx(at.Elem)
		}
		if err != nil {
			return 0, err
		}
		if err := pops(ValueTypeConcreteRef(ti, true), ValueTypeI32, ValueTypeI32, ValueTypeI32); err != nil {
			return 0, err
		}
	case OpcodeGCRefTest, OpcodeGCRefTestNull, OpcodeGCRefCast, OpcodeGCRefCastNull:
		ht, err := r.heapType()
		if err != nil {
			return 0, err
		}
		if err := m.checkHeapType(f, ht); err != nil {
			return 0, err
		}
		sts.noteType(ht)
		if err := vs.popAndVerifyType(m.heapTop(ht)); err != nil {
			return 0, err
		}
		switch sub {
		case OpcodeGCRefTest, OpcodeGCRefTestNull:
			vs.push(ValueTypeI32)
		default:
			vs.push(MakeRefType(ht, sub == OpcodeGCRefCastNull))
		}
	case OpcodeGCBrOnCast, OpcodeGCBrOnCastFail:
		flags, err := r.byte()
		if err != nil {
			return 0, err
		}
		if flags > 3 {
			return 0, fmt.Errorf("invalid br_on_cast flags %#x", flags)
		}
		l, err := r.u32()
		if err != nil {
			return 0, err
		}
		ht1, err := r.heapType()
		if err != nil {
			return 0, err
		}
		ht2, err := r.heapType()
		if err != nil {
			return 0, err
		}
		if err := m.checkHeapType(f, ht1); err != nil {
			return 0, err
		}
		if err := m.checkHeapType(f, ht2); err != nil {
			return 0, err
		}
		sts.noteType(ht1)
		sts.noteType(ht2)
		null1, null2 := flags&1 != 0, flags&2 != 0
		rt1, rt2 := MakeRefType(ht1, null1), MakeRefType(ht2, null2)
		if !m.IsSubtype(rt2, rt1) {
			return 0, errors.New("type mismatch: br_on_cast target type does not match the source type")
		}
		cs := &sts.cs
		if uint64(l) >= uint64(len(cs.stack)) {
			return 0, fmt.Errorf("unknown label %d", l)
		}
		lt := labelTypes(&cs.stack[len(cs.stack)-1-int(l)])
		if len(lt) == 0 || !lt[len(lt)-1].IsRef() {
			return 0, errors.New("type mismatch: br_on_cast label needs a reference result")
		}
		diff := MakeRefType(ht1, null1 && !null2)
		branch, fall := rt2, diff
		if sub == OpcodeGCBrOnCastFail {
			branch, fall = diff, rt2
		}
		if !m.IsSubtype(branch, lt[len(lt)-1]) {
			return 0, errors.New("type mismatch: br_on_cast label type")
		}
		if err := vs.popAndVerifyType(rt1); err != nil {
			return 0, err
		}
		rest := lt[:len(lt)-1]
		if err := vs.popResults(OpcodeGCPrefix, rest, false); err != nil {
			return 0, err
		}
		for _, t := range rest {
			vs.push(t)
		}
		vs.push(fall)
	case OpcodeGCAnyConvertExtern, OpcodeGCExternConvertAny:
		from, to := ValueTypeExternref, ValueTypeAnyref
		if sub == OpcodeGCExternConvertAny {
			from, to = ValueTypeAnyref, ValueTypeExternref
		}
		t, err := vs.pop()
		if err != nil {
			return 0, err
		}
		if t != valueTypeUnknown && !m.IsSubtype(t, from) {
			return 0, fmt.Errorf("type mismatch: expected %s, but was %s", ValueTypeName(from), ValueTypeName(t))
		}
		vs.push(MakeRefType(to, t != valueTypeUnknown && t.IsNullable()))
	case OpcodeGCRefI31:
		if err := pops(ValueTypeI32); err != nil {
			return 0, err
		}
		vs.push(ValueTypeI31ref.AsNonNullable())
	case OpcodeGCI31GetS, OpcodeGCI31GetU:
		if err := pops(ValueTypeI31ref); err != nil {
			return 0, err
		}
		vs.push(ValueTypeI32)
	default:
		return 0, fmt.Errorf("unknown GC opcode %#x", sub)
	}
	return r.pc, nil
}

// validateRelaxedSIMD validates a relaxed SIMD instruction (sub-opcode
// 0x100..0x113).
func validateRelaxedSIMD(f api.CoreFeatures, vs *valueTypeStack, sub uint32) error {
	if !f.IsEnabled(api.CoreFeaturesRelaxedSIMD) {
		return fmt.Errorf("relaxed SIMD instruction %#x invalid as feature \"relaxed-simd\" is disabled", sub)
	}
	var n int
	switch sub {
	case OpcodeVecI32x4RelaxedTruncF32x4S, OpcodeVecI32x4RelaxedTruncF32x4U,
		OpcodeVecI32x4RelaxedTruncF64x2SZero, OpcodeVecI32x4RelaxedTruncF64x2UZero:
		n = 1
	case OpcodeVecI8x16RelaxedSwizzle, OpcodeVecF32x4RelaxedMin, OpcodeVecF32x4RelaxedMax,
		OpcodeVecF64x2RelaxedMin, OpcodeVecF64x2RelaxedMax, OpcodeVecI16x8RelaxedQ15mulrS,
		OpcodeVecI16x8RelaxedDotI8x16I7x16S:
		n = 2
	case OpcodeVecF32x4RelaxedMadd, OpcodeVecF32x4RelaxedNmadd, OpcodeVecF64x2RelaxedMadd,
		OpcodeVecF64x2RelaxedNmadd, OpcodeVecI8x16RelaxedLaneselect, OpcodeVecI16x8RelaxedLaneselect,
		OpcodeVecI32x4RelaxedLaneselect, OpcodeVecI64x2RelaxedLaneselect,
		OpcodeVecI32x4RelaxedDotI8x16I7x16AddS:
		n = 3
	default:
		return fmt.Errorf("unknown SIMD instruction %#x", sub)
	}
	for i := 0; i < n; i++ {
		if err := vs.popAndVerifyType(ValueTypeV128); err != nil {
			return err
		}
	}
	vs.push(ValueTypeV128)
	return nil
}

func requireTypedRefs(f api.CoreFeatures) error {
	if !typedRefs(f) {
		return errors.New("feature \"typed-function-references\" is disabled")
	}
	return nil
}

// validateLegacyEH validates the legacy exception handling instructions
// (try, catch, catch_all, rethrow, delegate) that Chromium still accepts.
// pc is the index of the opcode; it returns the index of the last byte.
func (m *Module) validateLegacyEH(sts *stacks, f api.CoreFeatures, body []byte, pc uint64, op Opcode, tags []Index, br *bytes.Reader) (uint64, error) {
	vs, cs := &sts.vs, &sts.cs
	r := &gcReader{body: body, pc: pc}
	sts.ehLegacy = true
	switch op {
	case OpcodeLegacyTry:
		br.Reset(body[pc+1:])
		bt, num, err := DecodeBlockType(m.TypeSection, br, f)
		if err != nil {
			return 0, fmt.Errorf("read block: %w", err)
		}
		sts.noteBlockType(bt)
		cs.push(pc, 0, 0, bt, num, OpcodeLegacyTry)
		cs.stack[len(cs.stack)-1].initHeight = len(sts.initStack)
		if err = vs.popParams(op, bt.Params, false); err != nil {
			return 0, err
		}
		for _, p := range bt.Params {
			vs.push(p)
		}
		vs.pushStackLimit(len(bt.Params))
		return pc + num, nil
	case OpcodeLegacyCatch, OpcodeLegacyCatchAll:
		bl := &cs.stack[len(cs.stack)-1]
		if bl.op != OpcodeLegacyTry && bl.op != OpcodeLegacyCatch {
			return 0, errors.New("catch or catch_all outside a try block (or after catch_all)")
		}
		var params []ValueType
		if op == OpcodeLegacyCatch {
			ti, err := r.u32()
			if err != nil {
				return 0, err
			}
			if uint64(ti) >= uint64(len(tags)) {
				return 0, fmt.Errorf("unknown tag %d", ti)
			}
			tt, err := m.funcType(tags[ti])
			if err != nil {
				return 0, err
			}
			params = tt.Params
		}
		if err := vs.requireStackValues(false, "try", bl.blockType.Results, true); err != nil {
			return 0, err
		}
		sts.unwindLocals(bl.initHeight)
		vs.resetAtStackLimit()
		for _, p := range params {
			vs.push(p)
		}
		bl.op = op
		return r.pc, nil
	case OpcodeLegacyDelegate:
		bl := &cs.stack[len(cs.stack)-1]
		if bl.op != OpcodeLegacyTry || len(cs.stack) < 2 {
			return 0, errors.New("delegate outside a try block")
		}
		l, err := r.u32()
		if err != nil {
			return 0, err
		}
		if err := vs.requireStackValues(false, "try", bl.blockType.Results, true); err != nil {
			return 0, err
		}
		results := bl.blockType.Results
		cs.pop()
		sts.unwindLocals(bl.initHeight)
		vs.resetAtStackLimit()
		for _, t := range results {
			vs.push(t)
		}
		vs.popStackLimit()
		if uint64(l) >= uint64(len(cs.stack)) {
			return 0, fmt.Errorf("unknown label %d for delegate", l)
		}
		return r.pc, nil
	default: // rethrow
		l, err := r.u32()
		if err != nil {
			return 0, err
		}
		if uint64(l) >= uint64(len(cs.stack)) {
			return 0, fmt.Errorf("unknown label %d for rethrow", l)
		}
		if t := cs.stack[len(cs.stack)-1-int(l)].op; t != OpcodeLegacyCatch && t != OpcodeLegacyCatchAll {
			return 0, errors.New("rethrow label must be a catch block")
		}
		vs.unreachable()
		return r.pc, nil
	}
}

// usesExnTypes reports whether exn or noexn reference types appear outside
// function bodies (types, imports, tables, globals, elements, locals).
func (m *Module) usesExnTypes() bool {
	for i := range m.TypeSection {
		t := &m.TypeSection[i]
		for _, vt := range t.Params {
			if isExnType(vt) {
				return true
			}
		}
		for _, vt := range t.Results {
			if isExnType(vt) {
				return true
			}
		}
		for _, fl := range t.Fields {
			if isExnType(fl.Type) {
				return true
			}
		}
		if isExnType(t.Elem.Type) {
			return true
		}
	}
	for i := range m.ImportSection {
		imp := &m.ImportSection[i]
		if (imp.Type == ExternTypeTable && isExnType(imp.DescTable.Type)) ||
			(imp.Type == ExternTypeGlobal && isExnType(imp.DescGlobal.ValType)) {
			return true
		}
	}
	for i := range m.TableSection {
		if isExnType(m.TableSection[i].Type) {
			return true
		}
	}
	for i := range m.GlobalSection {
		if isExnType(m.GlobalSection[i].Type.ValType) {
			return true
		}
	}
	for i := range m.ElementSection {
		if isExnType(m.ElementSection[i].Type) {
			return true
		}
	}
	for i := range m.CodeSection {
		for _, vt := range m.CodeSection[i].LocalTypes {
			if isExnType(vt) {
				return true
			}
		}
	}
	return false
}
