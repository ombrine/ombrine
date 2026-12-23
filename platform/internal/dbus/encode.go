package dbus

import (
	"encoding/binary"
	"fmt"
	"math"
	"sort"
)

// encoder appends little-endian D-Bus data to buf. Offsets are relative to
// the start of buf, which must be 8-aligned in the message (the header and
// the body both are).
type encoder struct {
	buf   []byte
	depth int
}

func (e *encoder) pad(n int) {
	for len(e.buf)%n != 0 {
		e.buf = append(e.buf, 0)
	}
}

func (e *encoder) u32(v uint32) {
	e.pad(4)
	e.buf = binary.LittleEndian.AppendUint32(e.buf, v)
}

func (e *encoder) str(s string) error {
	if !validString(s) {
		return fmt.Errorf("dbus: string is not valid UTF-8 or contains NUL")
	}
	if len(s) > DefaultMaxMessageSize {
		return fmt.Errorf("dbus: string too long")
	}
	e.u32(uint32(len(s)))
	e.buf = append(e.buf, s...)
	e.buf = append(e.buf, 0)
	return nil
}

func (e *encoder) sig(s string) error {
	if !validSignature(s) {
		return errBadSignature
	}
	e.buf = append(e.buf, byte(len(s)))
	e.buf = append(e.buf, s...)
	e.buf = append(e.buf, 0)
	return nil
}

// encodeAll encodes values against the signature sig (zero or more
// complete types; len(values) must match).
func (e *encoder) encodeAll(sig string, values []any) error {
	types, err := splitSignature(sig)
	if err != nil {
		return err
	}
	if len(types) != len(values) {
		return fmt.Errorf("dbus: signature %q needs %d values, got %d", sig, len(types), len(values))
	}
	for i, t := range types {
		if err := e.encode(t, values[i]); err != nil {
			return err
		}
	}
	return nil
}

func intVal(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int8:
		return int64(x), true
	case int16:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint8:
		return int64(x), true
	case uint16:
		return int64(x), true
	case uint32:
		return int64(x), true
	case uint:
		if uint64(x) > math.MaxInt64 {
			return 0, false
		}
		return int64(x), true
	case uint64:
		if x > math.MaxInt64 {
			return 0, false
		}
		return int64(x), true
	case UnixFD:
		return int64(x), true
	}
	return 0, false
}

func typeErr(t string, v any) error {
	return fmt.Errorf("dbus: cannot encode %T as %q", v, t)
}

// encode encodes one value of the complete type t.
func (e *encoder) encode(t string, v any) error {
	e.depth++
	defer func() { e.depth-- }()
	if e.depth > maxTotalDepth {
		return errTooDeep
	}
	switch t[0] {
	case 'y':
		n, ok := intVal(v)
		if !ok || n < 0 || n > math.MaxUint8 {
			return typeErr(t, v)
		}
		e.buf = append(e.buf, byte(n))
	case 'b':
		b, ok := v.(bool)
		if !ok {
			return typeErr(t, v)
		}
		x := uint32(0)
		if b {
			x = 1
		}
		e.u32(x)
	case 'n', 'q':
		n, ok := intVal(v)
		if !ok || (t[0] == 'n' && (n < math.MinInt16 || n > math.MaxInt16)) || (t[0] == 'q' && (n < 0 || n > math.MaxUint16)) {
			return typeErr(t, v)
		}
		e.pad(2)
		e.buf = binary.LittleEndian.AppendUint16(e.buf, uint16(n))
	case 'i', 'u', 'h':
		n, ok := intVal(v)
		if !ok || (t[0] == 'i' && (n < math.MinInt32 || n > math.MaxInt32)) || (t[0] != 'i' && (n < 0 || n > math.MaxUint32)) {
			return typeErr(t, v)
		}
		e.u32(uint32(n))
	case 'x':
		n, ok := intVal(v)
		if !ok {
			return typeErr(t, v)
		}
		e.pad(8)
		e.buf = binary.LittleEndian.AppendUint64(e.buf, uint64(n))
	case 't':
		var u uint64
		switch x := v.(type) {
		case uint64:
			u = x
		case uint:
			u = uint64(x)
		default:
			n, ok := intVal(v)
			if !ok || n < 0 {
				return typeErr(t, v)
			}
			u = uint64(n)
		}
		e.pad(8)
		e.buf = binary.LittleEndian.AppendUint64(e.buf, u)
	case 'd':
		var f float64
		switch x := v.(type) {
		case float64:
			f = x
		case float32:
			f = float64(x)
		default:
			return typeErr(t, v)
		}
		e.pad(8)
		e.buf = binary.LittleEndian.AppendUint64(e.buf, math.Float64bits(f))
	case 's':
		s, ok := v.(string)
		if !ok {
			return typeErr(t, v)
		}
		return e.str(s)
	case 'o':
		var s string
		switch x := v.(type) {
		case ObjectPath:
			s = string(x)
		case string:
			s = x
		default:
			return typeErr(t, v)
		}
		if !validObjectPath(s) {
			return fmt.Errorf("dbus: invalid object path %q", s)
		}
		return e.str(s)
	case 'g':
		var s string
		switch x := v.(type) {
		case Signature:
			s = string(x)
		case string:
			s = x
		default:
			return typeErr(t, v)
		}
		return e.sig(s)
	case 'v':
		vv, ok := v.(Variant)
		if !ok {
			sig, err := SignatureOf(v)
			if err != nil {
				return err
			}
			vv = Variant{Sig: sig, Value: v}
		}
		inner := string(vv.Sig)
		if n, err := completeTypeLen(inner, 0, 0); err != nil || n != len(inner) {
			return errBadSignature
		}
		if err := e.sig(inner); err != nil {
			return err
		}
		return e.encode(inner, vv.Value)
	case 'a':
		return e.encodeArray(t, v)
	case '(':
		var fields []any
		switch x := v.(type) {
		case Struct:
			fields = x
		case []any:
			fields = x
		default:
			return typeErr(t, v)
		}
		e.pad(8)
		return e.encodeAll(t[1:len(t)-1], fields)
	default:
		return errBadSignature
	}
	return nil
}

func (e *encoder) encodeArray(t string, v any) error {
	elem := t[1:]
	e.u32(0) // length placeholder
	lenAt := len(e.buf) - 4
	e.pad(alignOf(elem[0]))
	start := len(e.buf)
	var err error
	if elem[0] == '{' {
		err = e.encodeDict(elem, v)
	} else {
		err = e.encodeElems(elem, v)
	}
	if err != nil {
		return err
	}
	n := len(e.buf) - start
	if n > 1<<26 {
		return fmt.Errorf("dbus: array too long")
	}
	binary.LittleEndian.PutUint32(e.buf[lenAt:], uint32(n))
	return nil
}

func (e *encoder) encodeElems(elem string, v any) error {
	each := func(n int, at func(int) any) error {
		for i := 0; i < n; i++ {
			if err := e.encode(elem, at(i)); err != nil {
				return err
			}
		}
		return nil
	}
	switch x := v.(type) {
	case []byte:
		if elem != "y" {
			return typeErr("a"+elem, v)
		}
		e.buf = append(e.buf, x...)
		return nil
	case []any:
		return each(len(x), func(i int) any { return x[i] })
	case []string:
		return each(len(x), func(i int) any { return x[i] })
	case []int32:
		return each(len(x), func(i int) any { return x[i] })
	case []uint32:
		return each(len(x), func(i int) any { return x[i] })
	case []int64:
		return each(len(x), func(i int) any { return x[i] })
	case []uint64:
		return each(len(x), func(i int) any { return x[i] })
	case []int:
		return each(len(x), func(i int) any { return x[i] })
	case []float64:
		return each(len(x), func(i int) any { return x[i] })
	case []bool:
		return each(len(x), func(i int) any { return x[i] })
	case []ObjectPath:
		return each(len(x), func(i int) any { return x[i] })
	case []Variant:
		return each(len(x), func(i int) any { return x[i] })
	case []Struct:
		return each(len(x), func(i int) any { return x[i] })
	case nil:
		return nil
	}
	return typeErr("a"+elem, v)
}

func (e *encoder) encodeDict(elem string, v any) error {
	// elem is "{KV}"
	kt := elem[1:2]
	vt := elem[2 : len(elem)-1]
	entry := func(k, val any) error {
		e.pad(8)
		if err := e.encode(kt, k); err != nil {
			return err
		}
		return e.encode(vt, val)
	}
	sortedKeys := func(n int, key func(int) string) []int {
		idx := make([]int, n)
		for i := range idx {
			idx[i] = i
		}
		sort.Slice(idx, func(a, b int) bool { return key(idx[a]) < key(idx[b]) })
		return idx
	}
	switch x := v.(type) {
	case []DictEntry:
		for _, d := range x {
			if err := entry(d.Key, d.Value); err != nil {
				return err
			}
		}
		return nil
	case map[string]Variant:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		for _, i := range sortedKeys(len(keys), func(i int) string { return keys[i] }) {
			if err := entry(keys[i], x[keys[i]]); err != nil {
				return err
			}
		}
		return nil
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		for _, i := range sortedKeys(len(keys), func(i int) string { return keys[i] }) {
			if err := entry(keys[i], x[keys[i]]); err != nil {
				return err
			}
		}
		return nil
	case map[string]string:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		for _, i := range sortedKeys(len(keys), func(i int) string { return keys[i] }) {
			if err := entry(keys[i], x[keys[i]]); err != nil {
				return err
			}
		}
		return nil
	case map[string]uint32:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		for _, i := range sortedKeys(len(keys), func(i int) string { return keys[i] }) {
			if err := entry(keys[i], x[keys[i]]); err != nil {
				return err
			}
		}
		return nil
	case nil:
		return nil
	}
	return typeErr("a"+elem, v)
}

// Marshal encodes values against sig as a little-endian message body
// (exported for tests and for callers that build raw bodies).
func Marshal(sig Signature, values ...any) ([]byte, error) {
	var e encoder
	if err := e.encodeAll(string(sig), values); err != nil {
		return nil, err
	}
	return e.buf, nil
}
