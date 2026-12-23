package pipewire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// SPA POD (Plain Old Data) codec: the self-describing binary format of
// every PipeWire protocol message and parameter. A POD is a header
// (uint32 body size, uint32 type) followed by the body, padded to 8
// bytes inside containers. Layouts follow spa/include/spa/pod/pod.h
// (MIT). All decoding is bounded: nesting depth (maxPodDepth), element
// counts (maxPodElems) and sizes (the input).

// POD types (enum spa_type, basic types).
const (
	TypeNone      = 1
	TypeBool      = 2
	TypeID        = 3
	TypeInt       = 4
	TypeLong      = 5
	TypeFloat     = 6
	TypeDouble    = 7
	TypeString    = 8
	TypeBytes     = 9
	TypeRectangle = 10
	TypeFraction  = 11
	TypeBitmap    = 12
	TypeArray     = 13
	TypeStruct    = 14
	TypeObject    = 15
	TypeSequence  = 16
	TypePointer   = 17
	TypeFd        = 18
	TypeChoice    = 19
	TypePod       = 20
)

// Choice kinds (enum spa_choice_type).
const (
	ChoiceNone  = 0
	ChoiceRange = 1
	ChoiceStep  = 2
	ChoiceEnum  = 3
	ChoiceFlags = 4
)

const (
	maxPodDepth = 16
	maxPodElems = 1 << 16 // elements of one Array/Choice, entries of one Struct/Object/Sequence
)

var errPod = errors.New("pipewire: malformed POD")

func podErr(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errPod}, a...)...)
}

// Decoded POD values. Each POD type maps to one Go type so that a value
// tree re-encodes to the same bytes (Encode):
//
//	None nil, Bool bool, Id ID, Int int32, Long int64, Float float32,
//	Double float64, String string, Bytes []byte, Rectangle Rectangle,
//	Fraction Fraction, Bitmap Bitmap, Array Array, Struct Struct,
//	Object Object, Sequence Sequence, Pointer Pointer, Fd Fd,
//	Choice Choice.
type (
	ID        uint32
	Fd        int64
	Bitmap    []byte
	Struct    []any
	Rectangle struct{ Width, Height uint32 }
	Fraction  struct{ Num, Denom uint32 }
	Pointer   struct {
		Type  uint32
		Value uint64
	}
	// Array holds elements of one fixed-size child type. Values are
	// decoded for the fixed-size scalar types; for other child types Raw
	// holds the packed element bodies.
	Array struct {
		ChildType uint32
		ChildSize uint32
		Values    []any
		Raw       []byte
	}
	// Choice is a set of alternatives (Range: default, min, max; Step:
	// default, min, max, step; Enum: default, alternatives...; Flags).
	Choice struct {
		Kind  uint32
		Flags uint32
		Array
	}
	Prop struct {
		Key, Flags uint32
		Value      any
	}
	Object struct {
		Type, ID uint32
		Props    []Prop
	}
	Control struct {
		Offset, Type uint32
		Value        any
	}
	Sequence struct {
		Unit     uint32
		Controls []Control
	}
)

// Prop returns the value of key in o (nil, false when absent).
func (o *Object) Prop(key uint32) (any, bool) {
	for _, p := range o.Props {
		if p.Key == key {
			return p.Value, true
		}
	}
	return nil, false
}

func pad8(n int) int { return (n + 7) &^ 7 }

var le = binary.LittleEndian

// podHeader reads a POD header at b[0:8]; it returns the body and the
// bytes after the (padded) POD. A missing final padding is tolerated.
func podHeader(b []byte) (typ uint32, body, rest []byte, err error) {
	if len(b) < 8 {
		return 0, nil, nil, podErr("short header (%d bytes)", len(b))
	}
	size := le.Uint32(b)
	typ = le.Uint32(b[4:])
	if uint64(size) > uint64(len(b)-8) {
		return 0, nil, nil, podErr("body of %d bytes exceeds %d", size, len(b)-8)
	}
	end := 8 + int(size)
	body = b[8:end]
	if p := pad8(end); p <= len(b) {
		rest = b[p:]
	} else {
		rest = b[len(b):]
	}
	return typ, body, rest, nil
}

// Decode decodes one POD from b and returns its value and the bytes
// after it.
func Decode(b []byte) (v any, rest []byte, err error) {
	typ, body, rest, err := podHeader(b)
	if err != nil {
		return nil, nil, err
	}
	v, err = decodeBody(typ, body, 0)
	return v, rest, err
}

// scalarSize is the body size of a fixed-size scalar type (0: not one).
func scalarSize(typ uint32) int {
	switch typ {
	case TypeBool, TypeID, TypeInt, TypeFloat:
		return 4
	case TypeLong, TypeDouble, TypeRectangle, TypeFraction, TypeFd:
		return 8
	case TypePointer:
		return 16
	}
	return 0
}

func decodeBody(typ uint32, body []byte, depth int) (any, error) {
	if depth > maxPodDepth {
		return nil, podErr("nesting deeper than %d", maxPodDepth)
	}
	if n := scalarSize(typ); n > 0 {
		if len(body) < n {
			return nil, podErr("type %d body of %d bytes", typ, len(body))
		}
		return decodeScalar(typ, body), nil
	}
	switch typ {
	case TypeNone:
		return nil, nil
	case TypeString:
		if len(body) == 0 || body[len(body)-1] != 0 {
			return nil, podErr("string without terminator")
		}
		s := body[:len(body)-1]
		for i, c := range s {
			if c == 0 {
				s = s[:i]
				break
			}
		}
		return string(s), nil
	case TypeBytes:
		return append([]byte(nil), body...), nil
	case TypeBitmap:
		return Bitmap(append([]byte(nil), body...)), nil
	case TypeArray:
		if len(body) < 8 {
			return nil, podErr("short array")
		}
		return decodeElems(le.Uint32(body[4:]), le.Uint32(body), body[8:])
	case TypeChoice:
		if len(body) < 16 {
			return nil, podErr("short choice")
		}
		a, err := decodeElems(le.Uint32(body[12:]), le.Uint32(body[8:]), body[16:])
		if err != nil {
			return nil, err
		}
		return Choice{Kind: le.Uint32(body), Flags: le.Uint32(body[4:]), Array: a}, nil
	case TypeStruct:
		var out Struct
		for b := body; len(b) > 0; {
			if len(out) >= maxPodElems {
				return nil, podErr("too many struct fields")
			}
			t, cb, rest, err := podHeader(b)
			if err != nil {
				return nil, err
			}
			v, err := decodeBody(t, cb, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			b = rest
		}
		return out, nil
	case TypeObject:
		if len(body) < 8 {
			return nil, podErr("short object")
		}
		o := Object{Type: le.Uint32(body), ID: le.Uint32(body[4:])}
		for b := body[8:]; len(b) > 0; {
			if len(o.Props) >= maxPodElems {
				return nil, podErr("too many object properties")
			}
			if len(b) < 8 {
				return nil, podErr("short property")
			}
			key, flags := le.Uint32(b), le.Uint32(b[4:])
			t, cb, rest, err := podHeader(b[8:])
			if err != nil {
				return nil, err
			}
			v, err := decodeBody(t, cb, depth+1)
			if err != nil {
				return nil, err
			}
			o.Props = append(o.Props, Prop{Key: key, Flags: flags, Value: v})
			b = rest
		}
		return o, nil
	case TypeSequence:
		if len(body) < 8 {
			return nil, podErr("short sequence")
		}
		s := Sequence{Unit: le.Uint32(body)}
		for b := body[8:]; len(b) > 0; {
			if len(s.Controls) >= maxPodElems {
				return nil, podErr("too many controls")
			}
			if len(b) < 8 {
				return nil, podErr("short control")
			}
			off, ct := le.Uint32(b), le.Uint32(b[4:])
			t, cb, rest, err := podHeader(b[8:])
			if err != nil {
				return nil, err
			}
			v, err := decodeBody(t, cb, depth+1)
			if err != nil {
				return nil, err
			}
			s.Controls = append(s.Controls, Control{Offset: off, Type: ct, Value: v})
			b = rest
		}
		return s, nil
	}
	return nil, podErr("unknown type %d", typ)
}

func decodeScalar(typ uint32, b []byte) any {
	switch typ {
	case TypeBool:
		return le.Uint32(b) != 0
	case TypeID:
		return ID(le.Uint32(b))
	case TypeInt:
		return int32(le.Uint32(b))
	case TypeFloat:
		return math.Float32frombits(le.Uint32(b))
	case TypeLong:
		return int64(le.Uint64(b))
	case TypeDouble:
		return math.Float64frombits(le.Uint64(b))
	case TypeRectangle:
		return Rectangle{le.Uint32(b), le.Uint32(b[4:])}
	case TypeFraction:
		return Fraction{le.Uint32(b), le.Uint32(b[4:])}
	case TypeFd:
		return Fd(int64(le.Uint64(b)))
	case TypePointer:
		return Pointer{Type: le.Uint32(b), Value: le.Uint64(b[8:])}
	}
	return nil
}

// decodeElems decodes the packed elements of an Array or Choice.
func decodeElems(childType, childSize uint32, b []byte) (Array, error) {
	a := Array{ChildType: childType, ChildSize: childSize}
	if childSize == 0 {
		if len(b) > 0 && childType != TypeNone {
			return a, podErr("zero-size elements")
		}
		return a, nil
	}
	n := len(b) / int(childSize)
	if n > maxPodElems {
		return a, podErr("%d elements", n)
	}
	ss := scalarSize(childType)
	if ss == 0 {
		a.Raw = append([]byte(nil), b[:n*int(childSize)]...)
		return a, nil
	}
	if int(childSize) < ss {
		return a, podErr("element of type %d has %d bytes", childType, childSize)
	}
	a.Values = make([]any, 0, n)
	for i := 0; i < n; i++ {
		a.Values = append(a.Values, decodeScalar(childType, b[i*int(childSize):]))
	}
	return a, nil
}

// Encoder builds PODs. Values are those Decode produces; Encode returns
// an error for a Go type that has no POD equivalent.
type Encoder struct{ buf []byte }

// Bytes returns the encoded PODs.
func (e *Encoder) Bytes() []byte { return e.buf }

// Encode appends v as one padded POD.
func (e *Encoder) Encode(v any) error { return e.encode(v, 0) }

// Encode encodes one value as a POD.
func Encode(v any) ([]byte, error) {
	var e Encoder
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return e.buf, nil
}

func (e *Encoder) header(size int, typ uint32) {
	e.buf = le.AppendUint32(e.buf, uint32(size))
	e.buf = le.AppendUint32(e.buf, typ)
}

func (e *Encoder) pad() {
	for len(e.buf)%8 != 0 {
		e.buf = append(e.buf, 0)
	}
}

// begin starts a container POD; end patches its size and pads.
func (e *Encoder) begin(typ uint32) int {
	at := len(e.buf)
	e.header(0, typ)
	return at
}

func (e *Encoder) end(at int) {
	le.PutUint32(e.buf[at:], uint32(len(e.buf)-at-8))
	e.pad()
}

func podType(v any) (uint32, bool) {
	switch v.(type) {
	case nil:
		return TypeNone, true
	case bool:
		return TypeBool, true
	case ID:
		return TypeID, true
	case int32:
		return TypeInt, true
	case int64:
		return TypeLong, true
	case float32:
		return TypeFloat, true
	case float64:
		return TypeDouble, true
	case Rectangle:
		return TypeRectangle, true
	case Fraction:
		return TypeFraction, true
	case Fd:
		return TypeFd, true
	case Pointer:
		return TypePointer, true
	}
	return 0, false
}

func appendScalar(b []byte, v any) []byte {
	switch x := v.(type) {
	case bool:
		u := uint32(0)
		if x {
			u = 1
		}
		return le.AppendUint32(b, u)
	case ID:
		return le.AppendUint32(b, uint32(x))
	case int32:
		return le.AppendUint32(b, uint32(x))
	case float32:
		return le.AppendUint32(b, math.Float32bits(x))
	case int64:
		return le.AppendUint64(b, uint64(x))
	case float64:
		return le.AppendUint64(b, math.Float64bits(x))
	case Rectangle:
		return le.AppendUint32(le.AppendUint32(b, x.Width), x.Height)
	case Fraction:
		return le.AppendUint32(le.AppendUint32(b, x.Num), x.Denom)
	case Fd:
		return le.AppendUint64(b, uint64(x))
	case Pointer:
		return le.AppendUint64(le.AppendUint32(le.AppendUint32(b, x.Type), 0), x.Value)
	}
	return b
}

func (e *Encoder) encode(v any, depth int) error {
	if depth > maxPodDepth {
		return errors.New("pipewire: POD nesting too deep")
	}
	if t, ok := podType(v); ok {
		e.header(scalarSize(t), t)
		e.buf = appendScalar(e.buf, v)
		e.pad()
		return nil
	}
	switch x := v.(type) {
	case string:
		e.header(len(x)+1, TypeString)
		e.buf = append(append(e.buf, x...), 0)
		e.pad()
	case []byte:
		e.header(len(x), TypeBytes)
		e.buf = append(e.buf, x...)
		e.pad()
	case Bitmap:
		e.header(len(x), TypeBitmap)
		e.buf = append(e.buf, x...)
		e.pad()
	case Array:
		at := e.begin(TypeArray)
		if err := e.elems(x); err != nil {
			return err
		}
		e.end(at)
	case Choice:
		at := e.begin(TypeChoice)
		e.buf = le.AppendUint32(e.buf, x.Kind)
		e.buf = le.AppendUint32(e.buf, x.Flags)
		if err := e.elems(x.Array); err != nil {
			return err
		}
		e.end(at)
	case Struct:
		at := e.begin(TypeStruct)
		for _, f := range x {
			if err := e.encode(f, depth+1); err != nil {
				return err
			}
		}
		e.end(at)
	case Object:
		at := e.begin(TypeObject)
		e.buf = le.AppendUint32(e.buf, x.Type)
		e.buf = le.AppendUint32(e.buf, x.ID)
		for _, p := range x.Props {
			e.buf = le.AppendUint32(e.buf, p.Key)
			e.buf = le.AppendUint32(e.buf, p.Flags)
			if err := e.encode(p.Value, depth+1); err != nil {
				return err
			}
		}
		e.end(at)
	case Sequence:
		at := e.begin(TypeSequence)
		e.buf = le.AppendUint32(e.buf, x.Unit)
		e.buf = le.AppendUint32(e.buf, 0)
		for _, c := range x.Controls {
			e.buf = le.AppendUint32(e.buf, c.Offset)
			e.buf = le.AppendUint32(e.buf, c.Type)
			if err := e.encode(c.Value, depth+1); err != nil {
				return err
			}
		}
		e.end(at)
	default:
		return fmt.Errorf("pipewire: cannot encode %T as a POD", v)
	}
	return nil
}

// elems writes the child header and packed elements of an Array/Choice.
// ChildType/ChildSize are derived from Values when Raw is empty.
func (e *Encoder) elems(a Array) error {
	if len(a.Values) > 0 {
		t, ok := podType(a.Values[0])
		if !ok || t == TypeNone {
			return fmt.Errorf("pipewire: cannot encode %T array elements", a.Values[0])
		}
		size := scalarSize(t)
		e.header(size, t)
		for _, v := range a.Values {
			if vt, _ := podType(v); vt != t {
				return errors.New("pipewire: mixed array element types")
			}
			e.buf = appendScalar(e.buf, v)
		}
		return nil
	}
	e.header(int(a.ChildSize), a.ChildType)
	e.buf = append(e.buf, a.Raw...)
	return nil
}

// Convenience constructors for parameter objects.

// ChoiceOf builds a choice of kind over vals (all of one scalar type).
func ChoiceOf(kind uint32, vals ...any) Choice {
	return Choice{Kind: kind, Array: Array{Values: vals}}
}

// Scalar accessors tolerant of a Choice (whose first value is the
// default/current one), as spa_pod_get_* with spa_pod_get_values.

func firstValue(v any) any {
	if c, ok := v.(Choice); ok {
		if len(c.Values) > 0 {
			return c.Values[0]
		}
		return nil
	}
	return v
}

func asID(v any) (uint32, bool) {
	x, ok := firstValue(v).(ID)
	return uint32(x), ok
}

func asInt(v any) (int32, bool) {
	x, ok := firstValue(v).(int32)
	return x, ok
}

func asRect(v any) (Rectangle, bool) {
	x, ok := firstValue(v).(Rectangle)
	return x, ok
}

func asFraction(v any) (Fraction, bool) {
	x, ok := firstValue(v).(Fraction)
	return x, ok
}
