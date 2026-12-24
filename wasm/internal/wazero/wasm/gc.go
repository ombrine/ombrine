// browser-go addition (not from wazero): the GC proposal's type system
// (Wasm 3.0): composite types, abstract heap types, subtyping and
// iso-recursive type canonicalization.

package wasm

import (
	"fmt"
	"strconv"
	"strings"

	"browser/wasm/internal/wazero/api"
	"browser/wasm/internal/wazero/leb128"
)

// CompositeKind is the kind of a type section entry.
type CompositeKind byte

const (
	// CompositeFunc is a function type (Params, Results).
	CompositeFunc CompositeKind = iota
	// CompositeStruct is a struct type (Fields).
	CompositeStruct
	// CompositeArray is an array type (Elem).
	CompositeArray
)

// Packed storage types of struct fields and array elements.
const (
	PackedI8  byte = 0x78
	PackedI16 byte = 0x77
)

// FieldType is a struct field or an array element type.
type FieldType struct {
	// Type is the value type; for packed fields it is ValueTypeI32 (the
	// type the field reads as).
	Type ValueType
	// Packed is 0, PackedI8 or PackedI16.
	Packed byte
	// Mutable is true for `(mut ...)` fields.
	Mutable bool
}

// Unpacked returns the value type the field is read and written as.
func (f FieldType) Unpacked() ValueType {
	if f.Packed != 0 {
		return ValueTypeI32
	}
	return f.Type
}

// Abstract heap types: the kind byte of a reference ValueType is the heap
// type's binary shorthand byte. They are nullable unless flagNonNullable.
const (
	ValueTypeAnyref        ValueType = 0x6e // (ref null any)
	ValueTypeEqref         ValueType = 0x6d // (ref null eq)
	ValueTypeI31ref        ValueType = 0x6c // (ref null i31)
	ValueTypeStructref     ValueType = 0x6b // (ref null struct)
	ValueTypeArrayref      ValueType = 0x6a // (ref null array)
	ValueTypeNullref       ValueType = 0x71 // (ref null none)
	ValueTypeNullExternref ValueType = 0x72 // (ref null noextern)
	ValueTypeNullFuncref   ValueType = 0x73 // (ref null nofunc)
	ValueTypeNullExnref    ValueType = 0x74 // (ref null noexn)
)

// Limits of the GC proposal (WebAssembly JS API "Limits" and the core spec).
const (
	// MaxSubtypingDepth bounds the chain of declared supertypes.
	MaxSubtypingDepth = 63
	// MaxStructFields bounds the fields of a struct type.
	MaxStructFields = 10000
	// MaxArrayNewFixed bounds the operand count of array.new_fixed.
	MaxArrayNewFixed = 10000
)

// OpcodeGCPrefix prefixes the GC instructions (sub-opcode as LEB128 u32).
const OpcodeGCPrefix Opcode = 0xfb

// OpcodeRefEq compares two eqref values.
const OpcodeRefEq Opcode = 0xd3

// GC instruction sub-opcodes (after OpcodeGCPrefix).
const (
	OpcodeGCStructNew        uint32 = 0x00
	OpcodeGCStructNewDefault uint32 = 0x01
	OpcodeGCStructGet        uint32 = 0x02
	OpcodeGCStructGetS       uint32 = 0x03
	OpcodeGCStructGetU       uint32 = 0x04
	OpcodeGCStructSet        uint32 = 0x05
	OpcodeGCArrayNew         uint32 = 0x06
	OpcodeGCArrayNewDefault  uint32 = 0x07
	OpcodeGCArrayNewFixed    uint32 = 0x08
	OpcodeGCArrayNewData     uint32 = 0x09
	OpcodeGCArrayNewElem     uint32 = 0x0a
	OpcodeGCArrayGet         uint32 = 0x0b
	OpcodeGCArrayGetS        uint32 = 0x0c
	OpcodeGCArrayGetU        uint32 = 0x0d
	OpcodeGCArraySet         uint32 = 0x0e
	OpcodeGCArrayLen         uint32 = 0x0f
	OpcodeGCArrayFill        uint32 = 0x10
	OpcodeGCArrayCopy        uint32 = 0x11
	OpcodeGCArrayInitData    uint32 = 0x12
	OpcodeGCArrayInitElem    uint32 = 0x13
	OpcodeGCRefTest          uint32 = 0x14
	OpcodeGCRefTestNull      uint32 = 0x15
	OpcodeGCRefCast          uint32 = 0x16
	OpcodeGCRefCastNull      uint32 = 0x17
	OpcodeGCBrOnCast         uint32 = 0x18
	OpcodeGCBrOnCastFail     uint32 = 0x19
	OpcodeGCAnyConvertExtern uint32 = 0x1a
	OpcodeGCExternConvertAny uint32 = 0x1b
	OpcodeGCRefI31           uint32 = 0x1c
	OpcodeGCI31GetS          uint32 = 0x1d
	OpcodeGCI31GetU          uint32 = 0x1e
)

// Relaxed SIMD sub-opcodes (after OpcodeVecPrefix, LEB128 u32).
const (
	OpcodeVecI8x16RelaxedSwizzle           uint32 = 0x100
	OpcodeVecI32x4RelaxedTruncF32x4S       uint32 = 0x101
	OpcodeVecI32x4RelaxedTruncF32x4U       uint32 = 0x102
	OpcodeVecI32x4RelaxedTruncF64x2SZero   uint32 = 0x103
	OpcodeVecI32x4RelaxedTruncF64x2UZero   uint32 = 0x104
	OpcodeVecF32x4RelaxedMadd              uint32 = 0x105
	OpcodeVecF32x4RelaxedNmadd             uint32 = 0x106
	OpcodeVecF64x2RelaxedMadd              uint32 = 0x107
	OpcodeVecF64x2RelaxedNmadd             uint32 = 0x108
	OpcodeVecI8x16RelaxedLaneselect        uint32 = 0x109
	OpcodeVecI16x8RelaxedLaneselect        uint32 = 0x10a
	OpcodeVecI32x4RelaxedLaneselect        uint32 = 0x10b
	OpcodeVecI64x2RelaxedLaneselect        uint32 = 0x10c
	OpcodeVecF32x4RelaxedMin               uint32 = 0x10d
	OpcodeVecF32x4RelaxedMax               uint32 = 0x10e
	OpcodeVecF64x2RelaxedMin               uint32 = 0x10f
	OpcodeVecF64x2RelaxedMax               uint32 = 0x110
	OpcodeVecI16x8RelaxedQ15mulrS          uint32 = 0x111
	OpcodeVecI16x8RelaxedDotI8x16I7x16S    uint32 = 0x112
	OpcodeVecI32x4RelaxedDotI8x16I7x16AddS uint32 = 0x113
)

// typedRefs reports whether typed references (non-nullable and concrete
// reference types) are enabled: by typed function references or by GC.
func typedRefs(f api.CoreFeatures) bool {
	return f.IsEnabled(api.CoreFeaturesTypedFunctionReferences | api.CoreFeaturesGC)
}

// isAbstractHeapKind reports whether b is an abstract heap type shorthand.
func isAbstractHeapKind(b byte) bool { return b >= 0x69 && b <= 0x74 }

// IsValueTypeByte reports whether b is a one-byte value type encoding
// (numeric, vector or abstract reference shorthand).
func IsValueTypeByte(b byte) bool {
	return (b >= 0x7b && b <= 0x7f) || isAbstractHeapKind(b)
}

// HeapType returns the heap type part of a reference type: the value with
// the non-nullable flag cleared (compare heap types with Module.HeapSub).
func (v ValueType) HeapType() ValueType { return v &^ flagNonNullable }

// RefType builds a reference type from a heap type (as returned by
// HeapType or DecodeHeapType) and a nullability.
func MakeRefType(heap ValueType, nullable bool) ValueType {
	if nullable {
		return heap &^ flagNonNullable
	}
	return heap | flagNonNullable
}

// IsDefaultable reports whether a local or field of this type has a default
// value (numbers, vectors and nullable references).
func (v ValueType) IsDefaultable() bool { return !v.IsRef() || v.IsNullable() }

// DecodeHeapType decodes a heap type (s33) from b. It returns the heap type
// as a nullable ValueType: an abstract kind byte, or a concrete type index
// (not range checked), and the number of bytes read.
func DecodeHeapType(b []byte) (ValueType, uint64, error) {
	ht, n, err := leb128.LoadInt33AsInt64(b)
	if err != nil {
		return 0, 0, fmt.Errorf("read heap type: %w", err)
	}
	h, err := HeapTypeFromS33(ht)
	return h, n, err
}

// HeapTypeFromS33 maps a decoded s33 heap type to a nullable ValueType.
func HeapTypeFromS33(ht int64) (ValueType, error) {
	if ht < 0 {
		if ht < -0x17 || ht > -0x0c {
			return 0, fmt.Errorf("invalid heap type %d", ht)
		}
		return ValueType(byte(ht & 0x7f)), nil
	}
	return ValueTypeConcreteRef(uint32(ht), true), nil
}

// DecodeValueType decodes a value type from b (one byte, or 0x63/0x64 and a
// heap type) and returns it with the number of bytes read. Concrete type
// indices are not range checked.
func DecodeValueType(b []byte) (ValueType, uint64, error) {
	if len(b) == 0 {
		return 0, 0, fmt.Errorf("read value type: unexpected end")
	}
	switch c := b[0]; {
	case IsValueTypeByte(c):
		return ValueType(c), 1, nil
	case c == RefPrefixNullable || c == RefPrefixNonNullable:
		ht, n, err := DecodeHeapType(b[1:])
		if err != nil {
			return 0, 0, err
		}
		return MakeRefType(ht, c == RefPrefixNullable), n + 1, nil
	default:
		return 0, 0, fmt.Errorf("invalid value type 0x%x", c)
	}
}

// heapTop returns the top abstract heap type of h's hierarchy (any, func,
// extern or exn).
func (m *Module) heapTop(h ValueType) ValueType {
	if h.IsConcreteRef() {
		switch m.compositeKind(h.TypeIndex()) {
		case CompositeFunc:
			return ValueTypeFuncref
		default:
			return ValueTypeAnyref
		}
	}
	switch h.Kind() {
	case 0x70, 0x73:
		return ValueTypeFuncref
	case 0x6f, 0x72:
		return ValueTypeExternref
	case 0x69, 0x74:
		return ValueTypeExnref
	default:
		return ValueTypeAnyref
	}
}

// heapBottom returns the bottom abstract heap type of h's hierarchy.
func (m *Module) heapBottom(h ValueType) ValueType {
	switch m.heapTop(h) {
	case ValueTypeFuncref:
		return ValueTypeNullFuncref
	case ValueTypeExternref:
		return ValueTypeNullExternref
	case ValueTypeExnref:
		return ValueTypeNullExnref
	default:
		return ValueTypeNullref
	}
}

func (m *Module) compositeKind(idx Index) CompositeKind {
	if m != nil && uint64(idx) < uint64(len(m.TypeSection)) {
		return m.TypeSection[idx].Kind
	}
	return CompositeFunc
}

// canon returns the canonical representative of type index idx.
func (m *Module) canon(idx Index) Index {
	if m != nil && uint64(idx) < uint64(len(m.TypeCanon)) {
		return m.TypeCanon[idx]
	}
	return idx
}

// SameType reports whether type indices a and b denote the same
// (iso-recursively equivalent) type.
func (m *Module) SameType(a, b Index) bool { return m.canon(a) == m.canon(b) }

// concreteSub reports whether type index a is a declared (transitive)
// subtype of b, or the same type.
func (m *Module) concreteSub(a, b Index) bool {
	cb := m.canon(b)
	cur := a
	for i := 0; i <= MaxSubtypingDepth+1; i++ {
		if m.canon(cur) == cb {
			return true
		}
		if m == nil || uint64(cur) >= uint64(len(m.TypeSection)) {
			return false
		}
		supers := m.TypeSection[cur].Supers
		if len(supers) == 0 || supers[0] >= cur {
			return false
		}
		cur = supers[0]
	}
	return false
}

// HeapSub reports whether heap type a is a subtype of heap type b (both as
// returned by ValueType.HeapType).
func (m *Module) HeapSub(a, b ValueType) bool {
	a, b = a.HeapType(), b.HeapType()
	if a == b {
		return true
	}
	ac, bc := a.IsConcreteRef(), b.IsConcreteRef()
	switch {
	case ac && bc:
		return m.concreteSub(a.TypeIndex(), b.TypeIndex())
	case ac:
		switch m.compositeKind(a.TypeIndex()) {
		case CompositeFunc:
			return b == ValueTypeFuncref
		case CompositeStruct:
			return b == ValueTypeStructref || b == ValueTypeEqref || b == ValueTypeAnyref
		default:
			return b == ValueTypeArrayref || b == ValueTypeEqref || b == ValueTypeAnyref
		}
	case bc:
		if m.compositeKind(b.TypeIndex()) == CompositeFunc {
			return a == ValueTypeNullFuncref
		}
		return a == ValueTypeNullref
	}
	switch a {
	case ValueTypeNullref:
		return b == ValueTypeAnyref || b == ValueTypeEqref || b == ValueTypeI31ref ||
			b == ValueTypeStructref || b == ValueTypeArrayref
	case ValueTypeI31ref, ValueTypeStructref, ValueTypeArrayref:
		return b == ValueTypeAnyref || b == ValueTypeEqref
	case ValueTypeEqref:
		return b == ValueTypeAnyref
	case ValueTypeNullFuncref:
		return b == ValueTypeFuncref
	case ValueTypeNullExternref:
		return b == ValueTypeExternref
	case ValueTypeNullExnref:
		return b == ValueTypeExnref
	}
	return false
}

// IsSubtype reports whether value type a matches value type b: equal
// numeric/vector types, or reference subtyping (nullability, the abstract
// heap type hierarchy, declared supertypes and iso-recursive type
// equivalence within the module).
func (m *Module) IsSubtype(a, b ValueType) bool {
	if a == b || a == valueTypeUnknown {
		return true
	}
	if a == valueTypeBotRef {
		return b.IsRef()
	}
	if !a.IsRef() || !b.IsRef() || b == valueTypeBotRef {
		return false
	}
	if a.IsNullable() && !b.IsNullable() {
		return false
	}
	return m.HeapSub(a, b)
}

// SameValueType reports whether a and b are equivalent value types.
func (m *Module) SameValueType(a, b ValueType) bool {
	return a == b || (a.IsRef() && b.IsRef() && m.IsSubtype(a, b) && m.IsSubtype(b, a))
}

// RecGroupStart returns the index of the first type of idx's rec group.
func (m *Module) RecGroupStart(idx Index) Index {
	return idx - Index(m.TypeSection[idx].RecGroupPosition)
}

// RecGroupKey returns a string identifying the structure of the rec group
// starting at type index start. Type indices inside the group are written
// relative to the group; indices outside it (always earlier groups) are
// mapped with outer, e.g. to store-wide canonical ids. Two rec groups are
// equivalent (iso-recursive type equality) iff their keys are equal with an
// outer mapping that is itself canonical.
func (m *Module) RecGroupKey(start Index, outer func(Index) uint32) string {
	size := Index(m.TypeSection[start].RecGroupSize)
	if size == 0 {
		size = 1
	}
	var b strings.Builder
	b.WriteString(strconv.Itoa(int(size)))
	idx := func(i Index) {
		if i >= start && i-start < size {
			b.WriteByte('r')
			b.WriteString(strconv.FormatUint(uint64(i-start), 10))
		} else {
			b.WriteByte('g')
			b.WriteString(strconv.FormatUint(uint64(outer(i)), 10))
		}
	}
	vt := func(v ValueType) {
		if v.IsConcreteRef() {
			if v.IsNullable() {
				b.WriteString("n")
			} else {
				b.WriteString("N")
			}
			idx(v.TypeIndex())
			return
		}
		b.WriteByte('v')
		b.WriteString(strconv.FormatUint(uint64(v), 16))
	}
	field := func(f FieldType) {
		if f.Mutable {
			b.WriteByte('m')
		}
		if f.Packed != 0 {
			b.WriteByte('p')
			b.WriteString(strconv.Itoa(int(f.Packed)))
		} else {
			vt(f.Type)
		}
	}
	for i := start; i < start+size && uint64(i) < uint64(len(m.TypeSection)); i++ {
		t := &m.TypeSection[i]
		b.WriteByte('|')
		if t.Final {
			b.WriteByte('F')
		}
		for _, s := range t.Supers {
			b.WriteByte('<')
			idx(s)
		}
		switch t.Kind {
		case CompositeFunc:
			b.WriteString("f(")
			for _, p := range t.Params {
				vt(p)
				b.WriteByte(',')
			}
			b.WriteString(")(")
			for _, r := range t.Results {
				vt(r)
				b.WriteByte(',')
			}
			b.WriteByte(')')
		case CompositeStruct:
			b.WriteString("s(")
			for _, f := range t.Fields {
				field(f)
				b.WriteByte(',')
			}
			b.WriteByte(')')
		case CompositeArray:
			b.WriteString("a(")
			field(t.Elem)
			b.WriteByte(')')
		}
	}
	return b.String()
}

// computeTypeCanon fills m.TypeCanon: each type index is mapped to the
// smallest index of an equivalent type. It must run after the type indices
// are checked (references only to earlier groups or inside the group).
func (m *Module) computeTypeCanon() {
	n := len(m.TypeSection)
	m.TypeCanon = make([]Index, n)
	seen := make(map[string]Index)
	outer := func(i Index) uint32 { return m.TypeCanon[i] }
	for i := 0; i < n; {
		start := Index(i)
		size := m.TypeSection[i].RecGroupSize
		if size < 1 {
			size = 1
		}
		key := m.RecGroupKey(start, outer)
		rep, ok := seen[key]
		if !ok {
			rep = start
			seen[key] = start
		}
		for j := 0; j < size && i+j < n; j++ {
			m.TypeCanon[i+j] = rep + Index(j)
		}
		i += size
	}
}

// checkTypeIndexValue checks a value type used in a type definition: it must
// be allowed by the features and reference only types < limit.
func (m *Module) checkDefValueType(f api.CoreFeatures, v ValueType, limit Index) error {
	if !ValueTypeAllowed(f, v) {
		return fmt.Errorf("invalid value type %s", ValueTypeName(v))
	}
	if v.IsConcreteRef() && v.TypeIndex() >= limit {
		return fmt.Errorf("unknown type %d", v.TypeIndex())
	}
	return nil
}

// validateTypeSection checks the type definitions: value types and type
// references (only earlier rec groups or the own group), supertypes
// (earlier, not final, same kind, structurally matching), and the
// subtyping depth. It computes TypeCanon.
func (m *Module) validateTypeSection(f api.CoreFeatures) error {
	n := len(m.TypeSection)
	for i := 0; i < n; i++ {
		t := &m.TypeSection[i]
		size, pos := t.RecGroupSize, t.RecGroupPosition
		if size < 1 {
			size = 1
		}
		if pos < 0 || pos >= size || i-pos < 0 || i-pos+size > n {
			return fmt.Errorf("type[%d]: bad rec group", i)
		}
		limit := Index(i - pos + size)
		var err error
		switch t.Kind {
		case CompositeFunc:
			for _, v := range t.Params {
				if err = m.checkDefValueType(f, v, limit); err != nil {
					break
				}
			}
			if err == nil {
				for _, v := range t.Results {
					if err = m.checkDefValueType(f, v, limit); err != nil {
						break
					}
				}
			}
		case CompositeStruct:
			for _, fl := range t.Fields {
				if fl.Packed == 0 {
					if err = m.checkDefValueType(f, fl.Type, limit); err != nil {
						break
					}
				}
			}
		case CompositeArray:
			if t.Elem.Packed == 0 {
				err = m.checkDefValueType(f, t.Elem.Type, limit)
			}
		default:
			err = fmt.Errorf("invalid composite type")
		}
		if err != nil {
			return fmt.Errorf("type[%d]: %w", i, err)
		}
		if len(t.Supers) > 1 {
			return fmt.Errorf("type[%d]: multiple supertypes", i)
		}
		for _, s := range t.Supers {
			if s >= Index(i) {
				return fmt.Errorf("type[%d]: unknown type %d (supertype must be defined earlier)", i, s)
			}
		}
	}
	m.computeTypeCanon()

	depth := make([]uint8, n)
	for i := 0; i < n; i++ {
		t := &m.TypeSection[i]
		if len(t.Supers) == 0 {
			continue
		}
		s := t.Supers[0]
		st := &m.TypeSection[s]
		if st.Final {
			return fmt.Errorf("type[%d]: sub type of final type %d", i, s)
		}
		if depth[s] >= MaxSubtypingDepth {
			return fmt.Errorf("type[%d]: subtyping depth exceeds %d", i, MaxSubtypingDepth)
		}
		depth[i] = depth[s] + 1
		if !m.compositeMatches(t, st) {
			return fmt.Errorf("type[%d]: sub type does not match its supertype %d", i, s)
		}
	}
	return nil
}

// compositeMatches reports whether composite type a matches b.
func (m *Module) compositeMatches(a, b *FunctionType) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case CompositeFunc:
		if len(a.Params) != len(b.Params) || len(a.Results) != len(b.Results) {
			return false
		}
		for i := range a.Params {
			if !m.IsSubtype(b.Params[i], a.Params[i]) {
				return false
			}
		}
		for i := range a.Results {
			if !m.IsSubtype(a.Results[i], b.Results[i]) {
				return false
			}
		}
		return true
	case CompositeStruct:
		if len(a.Fields) < len(b.Fields) {
			return false
		}
		for i := range b.Fields {
			if !m.fieldMatches(a.Fields[i], b.Fields[i]) {
				return false
			}
		}
		return true
	default:
		return m.fieldMatches(a.Elem, b.Elem)
	}
}

// fieldMatches reports whether field type a matches b.
func (m *Module) fieldMatches(a, b FieldType) bool {
	if a.Mutable != b.Mutable || a.Packed != b.Packed {
		return false
	}
	if a.Packed != 0 {
		return true
	}
	if a.Mutable {
		return m.SameValueType(a.Type, b.Type)
	}
	return m.IsSubtype(a.Type, b.Type)
}

// storageMatches reports whether storage type a matches b (array.copy).
func (m *Module) storageMatches(a, b FieldType) bool {
	if a.Packed != b.Packed {
		return false
	}
	return a.Packed != 0 || m.IsSubtype(a.Type, b.Type)
}

// funcType returns the function type at index idx, or an error if idx is
// out of range or not a function type.
func (m *Module) funcType(idx Index) (*FunctionType, error) {
	if uint64(idx) >= uint64(len(m.TypeSection)) {
		return nil, fmt.Errorf("unknown type %d", idx)
	}
	t := &m.TypeSection[idx]
	if t.Kind != CompositeFunc {
		return nil, fmt.Errorf("type %d is not a function type", idx)
	}
	return t, nil
}

// compositeType returns the type at index idx if it has kind k.
func (m *Module) compositeType(idx Index, k CompositeKind) (*FunctionType, error) {
	if uint64(idx) >= uint64(len(m.TypeSection)) {
		return nil, fmt.Errorf("unknown type %d", idx)
	}
	t := &m.TypeSection[idx]
	if t.Kind != k {
		switch k {
		case CompositeStruct:
			return nil, fmt.Errorf("type %d is not a struct type", idx)
		case CompositeArray:
			return nil, fmt.Errorf("type %d is not an array type", idx)
		default:
			return nil, fmt.Errorf("type %d is not a function type", idx)
		}
	}
	return t, nil
}

// checkValueType checks a value type used outside the type section: allowed
// by the features and, for a concrete reference, a defined type index.
func (m *Module) checkValueType(f api.CoreFeatures, v ValueType) error {
	return m.checkDefValueType(f, v, Index(len(m.TypeSection)))
}
