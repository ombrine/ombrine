package wasm

import "math"

// Value is a WebAssembly value. Numbers are stored in Bits (i32 as its
// zero-extended unsigned bit pattern, f32/f64 as IEEE bits; a v128 keeps
// its low 64 bits in Bits and its high 64 bits in Hi). References are
// stored in Ref: nil is the null reference; a funcref is a *Func; an
// externref is any host value (the JS bindings store their JS values); an
// exnref is an *Exception. References of the any hierarchy (anyref, eqref,
// structref, arrayref, i31ref and concrete struct/array types) are a
// *Struct, an *Array, an I31, or, for anyref, a host value (a converted
// externref: Wasm code sees it as an opaque internalized reference and the
// host gets the same value back).
type Value struct {
	Type ValType
	Bits uint64
	Hi   uint64 // v128 only: bits 64-127
	Ref  any
}

// ValueV128 returns a v128 Value from its low and high 64 bits.
func ValueV128(lo, hi uint64) Value { return Value{Type: V128, Bits: lo, Hi: hi} }

// ValueI32 returns an i32 Value.
func ValueI32(v int32) Value { return Value{Type: I32, Bits: uint64(uint32(v))} }

// ValueI64 returns an i64 Value.
func ValueI64(v int64) Value { return Value{Type: I64, Bits: uint64(v)} }

// ValueF32 returns an f32 Value.
func ValueF32(v float32) Value { return Value{Type: F32, Bits: uint64(math.Float32bits(v))} }

// ValueF64 returns an f64 Value.
func ValueF64(v float64) Value { return Value{Type: F64, Bits: math.Float64bits(v)} }

// ValueFuncRef returns a funcref Value (f may be nil: ref.null func).
func ValueFuncRef(f *Func) Value {
	if f == nil {
		return Value{Type: FuncRef}
	}
	return Value{Type: FuncRef, Ref: f}
}

// ValueExternRef returns an externref Value (v nil: ref.null extern).
func ValueExternRef(v any) Value { return Value{Type: ExternRef, Ref: v} }

// I32 returns the value as int32.
func (v Value) I32() int32 { return int32(uint32(v.Bits)) }

// I64 returns the value as int64.
func (v Value) I64() int64 { return int64(v.Bits) }

// F32 returns the value as float32.
func (v Value) F32() float32 { return math.Float32frombits(uint32(v.Bits)) }

// F64 returns the value as float64.
func (v Value) F64() float64 { return math.Float64frombits(v.Bits) }

// Func returns the function of a funcref Value (nil for null).
func (v Value) Func() *Func {
	f, _ := v.Ref.(*Func)
	return f
}

// IsNull reports whether a reference Value is null.
func (v Value) IsNull() bool { return v.Ref == nil }

// ZeroValue returns the default value of t (0 or null).
func ZeroValue(t ValType) Value { return Value{Type: t} }

// normBits canonicalizes the stored bits of a numeric value of type t.
func normBits(t ValType, b uint64) uint64 {
	if t == I32 || t == F32 {
		return uint64(uint32(b))
	}
	return b
}
