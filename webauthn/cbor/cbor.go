// Package cbor is a strict, bounded CBOR codec (RFC 8949) for WebAuthn
// and CTAP2: attestation objects, COSE keys and, later, CTAP2 messages
// from security keys.
//
// Only the CTAP2 subset is supported: unsigned and negative integers,
// byte and text strings, arrays, maps, false, true and null. Floats,
// tags, undefined, other simple values and indefinite lengths are
// rejected. The encoder always writes the CTAP2 canonical form (shortest
// integer and length encodings, map keys sorted length-first then
// bytewise, RFC 7049 section 3.9); the decoder requires shortest
// encodings, unique map keys and valid UTF-8, and with
// Limits.Canonical also the canonical key order.
//
// Decoding hostile input never panics and is bounded: nesting depth,
// total item count and input size are limited, and every length is
// checked against the remaining input before anything is allocated.
package cbor

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"unicode/utf8"
)

// Kind is the type of a Value.
type Kind uint8

// Value kinds.
const (
	KindInvalid Kind = iota
	KindUint         // major type 0: Uint holds the value
	KindNint         // major type 1: the value is -1-Uint
	KindBytes        // major type 2
	KindText         // major type 3
	KindArray        // major type 4
	KindMap          // major type 5
	KindBool         // simple values 20 (false) and 21 (true)
	KindNull         // simple value 22
)

func (k Kind) String() string {
	switch k {
	case KindUint:
		return "uint"
	case KindNint:
		return "nint"
	case KindBytes:
		return "bytes"
	case KindText:
		return "text"
	case KindArray:
		return "array"
	case KindMap:
		return "map"
	case KindBool:
		return "bool"
	case KindNull:
		return "null"
	}
	return "invalid"
}

// Value is a decoded CBOR data item.
type Value struct {
	Kind  Kind
	Uint  uint64 // KindUint value, or n for the KindNint value -1-n
	Bytes []byte // KindBytes
	Text  string // KindText
	Array []Value
	Map   []Pair // in encoded order
	Bool  bool
}

// Pair is a map entry.
type Pair struct {
	Key, Val Value
}

// Constructors.

// Uint returns an unsigned integer.
func Uint(n uint64) Value { return Value{Kind: KindUint, Uint: n} }

// Int returns an integer (negative values use major type 1).
func Int(n int64) Value {
	if n >= 0 {
		return Value{Kind: KindUint, Uint: uint64(n)}
	}
	return Value{Kind: KindNint, Uint: uint64(-(n + 1))}
}

// Bytes returns a byte string (b is not copied).
func Bytes(b []byte) Value {
	if b == nil {
		b = []byte{}
	}
	return Value{Kind: KindBytes, Bytes: b}
}

// Text returns a text string.
func Text(s string) Value { return Value{Kind: KindText, Text: s} }

// Array returns an array.
func Array(vs ...Value) Value {
	if vs == nil {
		vs = []Value{}
	}
	return Value{Kind: KindArray, Array: vs}
}

// Map returns a map; Encode sorts the keys canonically.
func Map(ps ...Pair) Value {
	if ps == nil {
		ps = []Pair{}
	}
	return Value{Kind: KindMap, Map: ps}
}

// Bool returns false or true.
func Bool(b bool) Value { return Value{Kind: KindBool, Bool: b} }

// Null returns null.
func Null() Value { return Value{Kind: KindNull} }

// Accessors.

// Int64 returns an integer value that fits int64.
func (v Value) Int64() (int64, bool) {
	switch v.Kind {
	case KindUint:
		if v.Uint > math.MaxInt64 {
			return 0, false
		}
		return int64(v.Uint), true
	case KindNint:
		if v.Uint > math.MaxInt64 {
			return 0, false
		}
		return -1 - int64(v.Uint), true
	}
	return 0, false
}

// Get returns the value of map v under the integer key k.
func (v Value) Get(k int64) (Value, bool) {
	if v.Kind != KindMap {
		return Value{}, false
	}
	for _, p := range v.Map {
		if n, ok := p.Key.Int64(); ok && n == k {
			return p.Val, true
		}
	}
	return Value{}, false
}

// GetText returns the value of map v under the text key k.
func (v Value) GetText(k string) (Value, bool) {
	if v.Kind != KindMap {
		return Value{}, false
	}
	for _, p := range v.Map {
		if p.Key.Kind == KindText && p.Key.Text == k {
			return p.Val, true
		}
	}
	return Value{}, false
}

// Equal reports whether two values are the same data item.
func Equal(a, b Value) bool {
	ea, err1 := Encode(a)
	eb, err2 := Encode(b)
	return err1 == nil && err2 == nil && bytes.Equal(ea, eb)
}

// ---------------------------------------------------------------------------
// Encoding

// Encoding limits (a Value built by the program; bounded anyway).
const maxEncodeDepth = 64

// ErrEncode reports a Value that cannot be encoded.
var ErrEncode = errors.New("cbor: cannot encode value")

// Encode returns the canonical encoding of v.
func Encode(v Value) ([]byte, error) {
	var e encoder
	if err := e.value(v, 0); err != nil {
		return nil, err
	}
	return e.b, nil
}

type encoder struct{ b []byte }

func (e *encoder) head(major byte, n uint64) {
	m := major << 5
	switch {
	case n < 24:
		e.b = append(e.b, m|byte(n))
	case n <= math.MaxUint8:
		e.b = append(e.b, m|24, byte(n))
	case n <= math.MaxUint16:
		e.b = append(e.b, m|25)
		e.b = binary.BigEndian.AppendUint16(e.b, uint16(n))
	case n <= math.MaxUint32:
		e.b = append(e.b, m|26)
		e.b = binary.BigEndian.AppendUint32(e.b, uint32(n))
	default:
		e.b = append(e.b, m|27)
		e.b = binary.BigEndian.AppendUint64(e.b, n)
	}
}

func (e *encoder) value(v Value, depth int) error {
	if depth > maxEncodeDepth {
		return fmt.Errorf("%w: nested too deeply", ErrEncode)
	}
	switch v.Kind {
	case KindUint:
		e.head(0, v.Uint)
	case KindNint:
		e.head(1, v.Uint)
	case KindBytes:
		e.head(2, uint64(len(v.Bytes)))
		e.b = append(e.b, v.Bytes...)
	case KindText:
		if !utf8.ValidString(v.Text) {
			return fmt.Errorf("%w: invalid UTF-8 text", ErrEncode)
		}
		e.head(3, uint64(len(v.Text)))
		e.b = append(e.b, v.Text...)
	case KindArray:
		e.head(4, uint64(len(v.Array)))
		for _, x := range v.Array {
			if err := e.value(x, depth+1); err != nil {
				return err
			}
		}
	case KindMap:
		type kv struct{ k, v []byte }
		items := make([]kv, 0, len(v.Map))
		for _, p := range v.Map {
			var ke, ve encoder
			if err := ke.value(p.Key, depth+1); err != nil {
				return err
			}
			if err := ve.value(p.Val, depth+1); err != nil {
				return err
			}
			items = append(items, kv{ke.b, ve.b})
		}
		sort.Slice(items, func(i, j int) bool { return keyLess(items[i].k, items[j].k) })
		for i := 1; i < len(items); i++ {
			if bytes.Equal(items[i-1].k, items[i].k) {
				return fmt.Errorf("%w: duplicate map key", ErrEncode)
			}
		}
		e.head(5, uint64(len(items)))
		for _, it := range items {
			e.b = append(e.b, it.k...)
			e.b = append(e.b, it.v...)
		}
	case KindBool:
		if v.Bool {
			e.b = append(e.b, 0xf5)
		} else {
			e.b = append(e.b, 0xf4)
		}
	case KindNull:
		e.b = append(e.b, 0xf6)
	default:
		return fmt.Errorf("%w: kind %v", ErrEncode, v.Kind)
	}
	return nil
}

// keyLess is the CTAP2 canonical key order: shorter encodings first,
// then bytewise.
func keyLess(a, b []byte) bool {
	// CTAP2 canonical CBOR (§6): major type first, then length, then
	// bytewise
	if len(a) > 0 && len(b) > 0 && a[0]>>5 != b[0]>>5 {
		return a[0]>>5 < b[0]>>5
	}
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return bytes.Compare(a, b) < 0
}

// ---------------------------------------------------------------------------
// Decoding

// Limits bound a decode. Zero fields take the defaults.
type Limits struct {
	MaxDepth int // nesting of arrays and maps (default 16)
	MaxItems int // data items in total (default 4096)
	MaxBytes int // input size (default 1 MiB)
	// Canonical additionally requires map keys in canonical order.
	Canonical bool
}

// Default limits.
const (
	DefaultMaxDepth = 16
	DefaultMaxItems = 4096
	DefaultMaxBytes = 1 << 20
)

func (l Limits) withDefaults() Limits {
	if l.MaxDepth <= 0 {
		l.MaxDepth = DefaultMaxDepth
	}
	if l.MaxItems <= 0 {
		l.MaxItems = DefaultMaxItems
	}
	if l.MaxBytes <= 0 {
		l.MaxBytes = DefaultMaxBytes
	}
	return l
}

// Decode errors.
var (
	ErrTruncated   = errors.New("cbor: truncated input")
	ErrTrailing    = errors.New("cbor: trailing bytes after the data item")
	ErrUnsupported = errors.New("cbor: unsupported data item")
	ErrNonMinimal  = errors.New("cbor: non-minimal integer or length encoding")
	ErrLimit       = errors.New("cbor: limit exceeded")
	ErrInvalid     = errors.New("cbor: malformed data item")
)

// Decode decodes exactly one data item filling all of b.
func Decode(b []byte, lim Limits) (Value, error) {
	v, rest, err := DecodeFirst(b, lim)
	if err != nil {
		return Value{}, err
	}
	if len(rest) != 0 {
		return Value{}, ErrTrailing
	}
	return v, nil
}

// DecodeFirst decodes the data item at the start of b and returns the
// bytes after it (authenticator data carries a COSE key followed by
// extensions). Returned byte strings are copies.
func DecodeFirst(b []byte, lim Limits) (Value, []byte, error) {
	lim = lim.withDefaults()
	if len(b) > lim.MaxBytes {
		return Value{}, nil, fmt.Errorf("%w: input of %d bytes", ErrLimit, len(b))
	}
	d := decoder{b: b, lim: lim}
	v, err := d.value(0)
	if err != nil {
		return Value{}, nil, err
	}
	return v, b[d.i:], nil
}

type decoder struct {
	b     []byte
	i     int
	items int
	lim   Limits
}

func (d *decoder) left() int { return len(d.b) - d.i }

// preallocMax caps the capacity reserved for an array or map before its
// items are decoded.
const preallocMax = 16

// head reads an initial byte and its argument.
func (d *decoder) head() (major byte, info byte, arg uint64, err error) {
	if d.left() < 1 {
		return 0, 0, 0, ErrTruncated
	}
	ib := d.b[d.i]
	d.i++
	major, info = ib>>5, ib&0x1f
	switch {
	case info < 24:
		return major, info, uint64(info), nil
	case info == 24:
		if d.left() < 1 {
			return 0, 0, 0, ErrTruncated
		}
		arg = uint64(d.b[d.i])
		d.i++
		if arg < 24 && major != 7 {
			return 0, 0, 0, ErrNonMinimal
		}
	case info == 25:
		if d.left() < 2 {
			return 0, 0, 0, ErrTruncated
		}
		arg = uint64(binary.BigEndian.Uint16(d.b[d.i:]))
		d.i += 2
		if arg <= math.MaxUint8 && major != 7 {
			return 0, 0, 0, ErrNonMinimal
		}
	case info == 26:
		if d.left() < 4 {
			return 0, 0, 0, ErrTruncated
		}
		arg = uint64(binary.BigEndian.Uint32(d.b[d.i:]))
		d.i += 4
		if arg <= math.MaxUint16 && major != 7 {
			return 0, 0, 0, ErrNonMinimal
		}
	case info == 27:
		if d.left() < 8 {
			return 0, 0, 0, ErrTruncated
		}
		arg = binary.BigEndian.Uint64(d.b[d.i:])
		d.i += 8
		if arg <= math.MaxUint32 && major != 7 {
			return 0, 0, 0, ErrNonMinimal
		}
	default: // 28-30 reserved, 31 indefinite length / break
		return 0, 0, 0, fmt.Errorf("%w: additional information %d", ErrUnsupported, info)
	}
	return major, info, arg, nil
}

func (d *decoder) value(depth int) (Value, error) {
	d.items++
	if d.items > d.lim.MaxItems {
		return Value{}, fmt.Errorf("%w: more than %d items", ErrLimit, d.lim.MaxItems)
	}
	start := d.i
	major, info, arg, err := d.head()
	if err != nil {
		return Value{}, err
	}
	switch major {
	case 0:
		return Uint(arg), nil
	case 1:
		return Value{Kind: KindNint, Uint: arg}, nil
	case 2, 3:
		if arg > uint64(d.left()) {
			return Value{}, ErrTruncated
		}
		s := d.b[d.i : d.i+int(arg)]
		d.i += int(arg)
		if major == 2 {
			return Bytes(bytes.Clone(s)), nil
		}
		if !utf8.Valid(s) {
			return Value{}, fmt.Errorf("%w: invalid UTF-8 text", ErrInvalid)
		}
		return Text(string(s)), nil
	case 4:
		if depth >= d.lim.MaxDepth {
			return Value{}, fmt.Errorf("%w: nested deeper than %d", ErrLimit, d.lim.MaxDepth)
		}
		// every element is an item and takes at least one byte; the
		// slice grows with what is really decoded (no pre-allocation
		// from a hostile length)
		if arg > uint64(d.lim.MaxItems-d.items) {
			return Value{}, fmt.Errorf("%w: array of %d items", ErrLimit, arg)
		}
		if arg > uint64(d.left()) {
			return Value{}, ErrTruncated
		}
		arr := make([]Value, 0, min(int(arg), preallocMax))
		for k := uint64(0); k < arg; k++ {
			x, err := d.value(depth + 1)
			if err != nil {
				return Value{}, err
			}
			arr = append(arr, x)
		}
		return Value{Kind: KindArray, Array: arr}, nil
	case 5:
		if depth >= d.lim.MaxDepth {
			return Value{}, fmt.Errorf("%w: nested deeper than %d", ErrLimit, d.lim.MaxDepth)
		}
		if arg > uint64(d.lim.MaxItems-d.items)/2 {
			return Value{}, fmt.Errorf("%w: map of %d pairs", ErrLimit, arg)
		}
		if arg > uint64(d.left()/2) {
			return Value{}, ErrTruncated
		}
		m := make([]Pair, 0, min(int(arg), preallocMax))
		seen := make(map[string]struct{}, min(int(arg), preallocMax))
		var prevKey []byte
		for k := uint64(0); k < arg; k++ {
			ks := d.i
			key, err := d.value(depth + 1)
			if err != nil {
				return Value{}, err
			}
			if key.Kind == KindArray || key.Kind == KindMap {
				return Value{}, fmt.Errorf("%w: map key of kind %v", ErrUnsupported, key.Kind)
			}
			kb := d.b[ks:d.i]
			if prevKey != nil {
				if d.lim.Canonical && !keyLess(prevKey, kb) {
					return Value{}, fmt.Errorf("%w: map keys not in canonical order", ErrInvalid)
				}
			}
			// keys are scalars in minimal encoding: equal items have
			// equal encodings
			if _, dup := seen[string(kb)]; dup {
				return Value{}, fmt.Errorf("%w: duplicate map key", ErrInvalid)
			}
			seen[string(kb)] = struct{}{}
			prevKey = kb
			val, err := d.value(depth + 1)
			if err != nil {
				return Value{}, err
			}
			m = append(m, Pair{Key: key, Val: val})
		}
		return Value{Kind: KindMap, Map: m}, nil
	case 6:
		return Value{}, fmt.Errorf("%w: tag", ErrUnsupported)
	default: // 7: simple values and floats
		if info >= 24 {
			d.i = start
			return Value{}, fmt.Errorf("%w: float or extended simple value", ErrUnsupported)
		}
		switch arg {
		case 20:
			return Bool(false), nil
		case 21:
			return Bool(true), nil
		case 22:
			return Null(), nil
		}
		return Value{}, fmt.Errorf("%w: simple value %d", ErrUnsupported, arg)
	}
}
