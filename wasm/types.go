// Package wasm is Ombrine's WebAssembly engine: a binary decoder and
// validator (forked from wazero, see internal/wazero/README.md), a register
// IR translator and a bounds-checked interpreter. It never maps executable
// memory and uses no unsafe code.
//
// Scope (M1): WebAssembly 2.0 without SIMD: multi-value, reference types,
// bulk memory, sign extension, non-trapping float-to-int, mutable globals,
// and threads (shared memories over internal/sharedmem, atomics,
// wait/notify; see shared.go and atomics.go).
//
// A Module is immutable and may be shared between goroutines (Workers). A
// Store holds the runtime state of one agent (a JS realm and its event loop
// goroutine): instances, memories, tables, globals and the call stack. A
// Store and everything created from it must be used from one goroutine at a
// time.
package wasm

import (
	"fmt"
	"strings"
)

// ValType is a WebAssembly value type. The low byte is the binary encoding
// of a number type or of an abstract heap type (a nullable reference);
// bit 8 marks a non-nullable reference and bit 9 a concrete reference
// `(ref null? $t)` whose module-relative type index is in bits 32-63 (the
// layout of the vendored validator's ValueType). Concrete type indices are
// only meaningful together with the module they come from (ImportDesc,
// ExportDesc and the types of module-defined objects).
type ValType uint64

// Value types.
const (
	I32  ValType = 0x7f
	I64  ValType = 0x7e
	F32  ValType = 0x7d
	F64  ValType = 0x7c
	V128 ValType = 0x7b

	// Abstract reference types (nullable), by heap type.
	FuncRef       ValType = 0x70
	ExternRef     ValType = 0x6f
	AnyRef        ValType = 0x6e
	EqRef         ValType = 0x6d
	I31Ref        ValType = 0x6c
	StructRef     ValType = 0x6b
	ArrayRef      ValType = 0x6a
	ExnRef        ValType = 0x69
	NullRef       ValType = 0x71 // (ref null none)
	NullExternRef ValType = 0x72 // (ref null noextern)
	NullFuncRef   ValType = 0x73 // (ref null nofunc)
	NullExnRef    ValType = 0x74 // (ref null noexn)
)

const (
	refNonNull  ValType = 1 << 8
	refConcrete ValType = 1 << 9
)

// RefType returns the reference type with heap type h (an abstract
// reference type constant such as AnyRef) and the given nullability.
func RefType(h ValType, nullable bool) ValType {
	h &^= refNonNull
	if !nullable {
		h |= refNonNull
	}
	return h
}

// ConcreteRef returns `(ref null? $idx)` for a module-relative type index.
func ConcreteRef(idx uint32, nullable bool) ValType {
	t := FuncRef | refConcrete | ValType(idx)<<32
	if !nullable {
		t |= refNonNull
	}
	return t
}

// IsRef reports whether t is a reference type.
func (t ValType) IsRef() bool {
	if t&refConcrete != 0 {
		return true
	}
	switch t.kind() {
	case 0x70, 0x6f, 0x6e, 0x6d, 0x6c, 0x6b, 0x6a, 0x69, 0x71, 0x72, 0x73, 0x74:
		return true
	}
	return false
}

func (t ValType) kind() byte { return byte(t) }

// Nullable reports whether the reference type t admits null.
func (t ValType) Nullable() bool { return t.IsRef() && t&refNonNull == 0 }

// IsConcrete reports whether t is a concrete reference `(ref null? $t)`.
func (t ValType) IsConcrete() bool { return t&refConcrete != 0 }

// TypeIndex returns the module-relative type index of a concrete reference.
func (t ValType) TypeIndex() uint32 { return uint32(t >> 32) }

// Heap returns the abstract heap type of an abstract reference type as the
// nullable reference constant (AnyRef, FuncRef, ...). It returns 0 for
// concrete references and number types.
func (t ValType) Heap() ValType {
	if !t.IsRef() || t.IsConcrete() {
		return 0
	}
	return ValType(t.kind())
}

// AsNullable returns the nullable form of a reference type.
func (t ValType) AsNullable() ValType { return t &^ refNonNull }

func (t ValType) String() string {
	if t.IsConcrete() {
		if t.Nullable() {
			return fmt.Sprintf("(ref null %d)", t.TypeIndex())
		}
		return fmt.Sprintf("(ref %d)", t.TypeIndex())
	}
	var s string
	switch t.AsNullable() {
	case I32:
		return "i32"
	case I64:
		return "i64"
	case F32:
		return "f32"
	case F64:
		return "f64"
	case V128:
		return "v128"
	case FuncRef:
		s = "func"
	case ExternRef:
		s = "extern"
	case AnyRef:
		s = "any"
	case EqRef:
		s = "eq"
	case I31Ref:
		s = "i31"
	case StructRef:
		s = "struct"
	case ArrayRef:
		s = "array"
	case ExnRef:
		s = "exn"
	case NullRef:
		s = "none"
	case NullExternRef:
		s = "noextern"
	case NullFuncRef:
		s = "nofunc"
	case NullExnRef:
		s = "noexn"
	default:
		return fmt.Sprintf("valtype(0x%x)", uint64(t))
	}
	if t.Nullable() {
		switch s {
		case "none":
			return "nullref"
		case "noextern", "nofunc", "noexn":
			return "null" + s[2:] + "ref"
		}
		return s + "ref"
	}
	return "(ref " + s + ")"
}

// ExternKind classifies imports and exports.
type ExternKind byte

// Extern kinds, encoded as in the binary format.
const (
	KindFunc   ExternKind = 0
	KindTable  ExternKind = 1
	KindMemory ExternKind = 2
	KindGlobal ExternKind = 3
	KindTag    ExternKind = 4
)

// String returns the JS API name of the kind ("function", "table", ...).
func (k ExternKind) String() string {
	switch k {
	case KindFunc:
		return "function"
	case KindTable:
		return "table"
	case KindMemory:
		return "memory"
	case KindGlobal:
		return "global"
	case KindTag:
		return "tag"
	}
	return "unknown"
}

// FuncType is a function signature. Concrete reference types in it are
// relative to the module the signature comes from.
type FuncType struct {
	Params, Results []ValType

	def *typeDef // canonical type (set for module types; see funcDef)
}

func (ft *FuncType) String() string {
	var b strings.Builder
	b.WriteString("(")
	for i, p := range ft.Params {
		if i > 0 {
			b.WriteString(" ")
		}
		b.WriteString(p.String())
	}
	b.WriteString(") -> (")
	for i, p := range ft.Results {
		if i > 0 {
			b.WriteString(" ")
		}
		b.WriteString(p.String())
	}
	b.WriteString(")")
	return b.String()
}

// Equal reports whether two signatures are identical.
func (ft *FuncType) Equal(o *FuncType) bool {
	if len(ft.Params) != len(o.Params) || len(ft.Results) != len(o.Results) {
		return false
	}
	for i := range ft.Params {
		if ft.Params[i] != o.Params[i] {
			return false
		}
	}
	for i := range ft.Results {
		if ft.Results[i] != o.Results[i] {
			return false
		}
	}
	return true
}

// Limits are the size limits of a table (elements) or memory (pages).
type Limits struct {
	Min    uint32
	Max    uint32 // valid if HasMax
	HasMax bool

	// Unclamped 64-bit limits for memory64/table64 import-linking checks.
	// Zero means fall back to Min/Max.
	min64, max64 uint64
}

func (l Limits) effectiveMin() uint64 {
	if l.min64 != 0 {
		return l.min64
	}
	return uint64(l.Min)
}

func (l Limits) effectiveMax() uint64 {
	if l.max64 != 0 {
		return l.max64
	}
	return uint64(l.Max)
}

// TableType describes a table.
type TableType struct {
	Elem   ValType // a reference type
	Limits         // limits of 64-bit tables are clamped to 2^32-1
	Is64   bool    // table64: i64 indices

	def *typeDef // canonical heap type of a concrete Elem
}

// MemoryType describes a linear memory (sizes in 64 KiB pages).
type MemoryType struct {
	Limits // in pages; limits of 64-bit memories are clamped to 2^32-1
	Shared bool
	Is64   bool // memory64: i64 addresses
}

// GlobalType describes a global.
type GlobalType struct {
	Type    ValType
	Mutable bool

	def *typeDef // canonical heap type of a concrete Type
}

// TagType describes an exception tag.
type TagType struct {
	Type *FuncType
}

// ImportDesc describes one import of a module. Exactly one of the type
// pointers matching Kind is set.
type ImportDesc struct {
	Module, Name string
	Kind         ExternKind
	Func         *FuncType
	Table        *TableType
	Memory       *MemoryType
	Global       *GlobalType
	Tag          *TagType
}

// ExportDesc describes one export of a module.
type ExportDesc struct {
	Name   string
	Kind   ExternKind
	Index  uint32 // index in the kind's index space (imports first)
	Func   *FuncType
	Table  *TableType
	Memory *MemoryType
	Global *GlobalType
	Tag    *TagType
}

// PageSize is the size of a WebAssembly memory page.
const PageSize = 65536

// MaxPages is the largest page count of a 32-bit memory (4 GiB).
const MaxPages = 65536

// MaxTableSize is the JS API limit on table sizes.
const MaxTableSize = 10000000
