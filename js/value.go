package js

import (
	"math"
	"math/big"
)

// Kind is the type tag of a Value.
type Kind uint8

const (
	KindUndefined Kind = iota
	KindNull
	KindBool
	KindNumber
	KindString
	KindSymbol
	KindBigInt
	KindObject
	// internal kinds (never visible to scripts)
	kindEmpty    // array hole / uninitialized binding (TDZ)
	kindAccessor // property slot holding an accessor pair
	kindInternal // arbitrary Go value on the operand stack
)

// Value is a JavaScript value.
type Value struct {
	kind Kind
	num  float64
	ref  any // *jsString, *Symbol, *big.Int, *Object, *accessor, or internal
}

var (
	// Undefined is the undefined value.
	Undefined = Value{}
	// Null is the null value.
	Null = Value{kind: KindNull}

	valTrue  = Value{kind: KindBool, num: 1}
	valFalse = Value{kind: KindBool}
	empty    = Value{kind: kindEmpty}
	valNaN   = Value{kind: KindNumber, num: math.NaN()}
	valZero  = Value{kind: KindNumber}
)

// Bool returns a boolean Value.
func Bool(b bool) Value {
	if b {
		return valTrue
	}
	return valFalse
}

// Number returns a number Value.
func Number(f float64) Value { return Value{kind: KindNumber, num: f} }

// Int returns a number Value from an int.
func Int(i int) Value { return Value{kind: KindNumber, num: float64(i)} }

// String returns a string Value from a Go (UTF-8) string.
func String(s string) Value { return Value{kind: KindString, ref: newStringFromGo(s)} }

func strVal(s *jsString) Value { return Value{kind: KindString, ref: s} }

// asciiOrWTF8 makes a string value from canonical WTF-8.
func wstr(s string) Value { return Value{kind: KindString, ref: newFlatString(s)} }

func symVal(s *Symbol) Value { return Value{kind: KindSymbol, ref: s} }

func bigVal(b *big.Int) Value { return Value{kind: KindBigInt, ref: b} }

// Kind returns the value's type tag.
func (v Value) Kind() Kind { return v.kind }

func (v Value) IsUndefined() bool { return v.kind == KindUndefined }
func (v Value) IsNull() bool      { return v.kind == KindNull }
func (v Value) IsNullish() bool   { return v.kind == KindUndefined || v.kind == KindNull }
func (v Value) IsObject() bool    { return v.kind == KindObject }
func (v Value) IsString() bool    { return v.kind == KindString }
func (v Value) IsNumber() bool    { return v.kind == KindNumber }
func (v Value) IsBool() bool      { return v.kind == KindBool }
func (v Value) IsSymbol() bool    { return v.kind == KindSymbol }
func (v Value) IsBigInt() bool    { return v.kind == KindBigInt }

// IsCallable reports whether v is a callable object.
func (v Value) IsCallable() bool {
	return v.kind == KindObject && v.ref.(*Object).isCallable()
}

// Object returns the object, or nil if v is not an object.
func (v Value) Object() *Object {
	if v.kind == KindObject {
		return v.ref.(*Object)
	}
	return nil
}

func (v Value) obj() *Object { return v.ref.(*Object) }

func (v Value) str() *jsString { return v.ref.(*jsString) }

func (v Value) sym() *Symbol { return v.ref.(*Symbol) }

func (v Value) big() *big.Int { return v.ref.(*big.Int) }

// Float returns the number value (0 if not a number).
func (v Value) Float() float64 {
	if v.kind == KindNumber {
		return v.num
	}
	return 0
}

// BoolValue returns the boolean value (false if not a boolean).
func (v Value) BoolValue() bool { return v.kind == KindBool && v.num != 0 }

// StringValue returns the Go string for a string value ("" otherwise).
func (v Value) StringValue() string {
	if v.kind == KindString {
		return v.str().GoString()
	}
	return ""
}

func (v Value) isEmpty() bool { return v.kind == kindEmpty }

// Export returns a best-effort Go representation: nil (undefined/null),
// bool, float64, string, map[string]any (objects), []any (arrays), or the
// *Object for functions. The copy is bounded: objects nested deeper than 64
// levels, and everything after about a million values, are returned as
// their *Object instead of being copied.
func (v Value) Export() any {
	budget := exportBudget
	return exportValue(v, 0, map[*Object]bool{}, &budget)
}

// exportBudget bounds the number of values one Export call copies. Without
// it a small graph with shared children ([b, b] where b = [c, c], ...)
// unfolds into an exponentially large tree.
const exportBudget = 1 << 20

func exportValue(v Value, depth int, seen map[*Object]bool, budget *int) any {
	*budget--
	switch v.kind {
	case KindUndefined, KindNull:
		return nil
	case KindBool:
		return v.num != 0
	case KindNumber:
		return v.num
	case KindString:
		return v.str().GoString()
	case KindSymbol:
		return v.sym().String()
	case KindBigInt:
		return new(big.Int).Set(v.big())
	case KindObject:
		o := v.obj()
		if h := o.Host(); h != nil {
			return h
		}
		if o.isCallable() || seen[o] || depth > 64 || *budget <= 0 {
			return o
		}
		seen[o] = true
		defer delete(seen, o)
		if o.class == classArray {
			n := o.arrayLen()
			if n > 1<<20 {
				n = 1 << 20
			}
			if int(n) > *budget {
				n = uint32(*budget)
			}
			out := make([]any, n)
			for i := uint32(0); i < n; i++ {
				ev, _ := o.getOwnDataNoSide(idxKey(i))
				out[i] = exportValue(ev, depth+1, seen, budget)
			}
			return out
		}
		switch o.class {
		case classNumber, classString, classBoolean:
			return exportValue(o.prim(), depth, seen, budget)
		}
		m := map[string]any{}
		for _, k := range o.ordinaryOwnKeys() {
			if k.sym != nil {
				continue
			}
			ev, ok := o.getOwnDataNoSide(k)
			if ok {
				m[k.GoString()] = exportValue(ev, depth+1, seen, budget)
			}
		}
		return m
	}
	return nil
}

// sameValue implements SameValue.
func sameValue(a, b Value) bool {
	if a.kind != b.kind {
		return false
	}
	if a.kind == KindNumber {
		if math.IsNaN(a.num) && math.IsNaN(b.num) {
			return true
		}
		if a.num == 0 && b.num == 0 {
			return math.Signbit(a.num) == math.Signbit(b.num)
		}
		return a.num == b.num
	}
	return strictEqualsSameKind(a, b)
}

// sameValueZero implements SameValueZero.
func sameValueZero(a, b Value) bool {
	if a.kind == KindNumber && b.kind == KindNumber {
		if math.IsNaN(a.num) && math.IsNaN(b.num) {
			return true
		}
		return a.num == b.num
	}
	return strictEquals(a, b)
}

func strictEquals(a, b Value) bool {
	if a.kind != b.kind {
		return false
	}
	return strictEqualsSameKind(a, b)
}

func strictEqualsSameKind(a, b Value) bool {
	switch a.kind {
	case KindUndefined, KindNull:
		return true
	case KindBool, KindNumber:
		return a.num == b.num
	case KindString:
		return a.str().Equals(b.str())
	case KindBigInt:
		return a.big().Cmp(b.big()) == 0
	default:
		return a.ref == b.ref
	}
}
