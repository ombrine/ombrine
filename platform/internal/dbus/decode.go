package dbus

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"
)

var errShort = errors.New("dbus: message truncated")

// decoder reads D-Bus data from buf (offsets relative to an 8-aligned
// start), in either byte order. Every read is bounds-checked; nesting depth
// and the number of decoded values are bounded.
type decoder struct {
	buf    []byte
	off    int
	order  binary.ByteOrder
	depth  int
	values int
}

func (d *decoder) align(n int) error {
	p := (d.off + n - 1) / n * n
	if p > len(d.buf) {
		return errShort
	}
	d.off = p
	return nil
}

func (d *decoder) take(n int) ([]byte, error) {
	if n < 0 || n > len(d.buf)-d.off {
		return nil, errShort
	}
	b := d.buf[d.off : d.off+n]
	d.off += n
	return b, nil
}

func (d *decoder) u32() (uint32, error) {
	if err := d.align(4); err != nil {
		return 0, err
	}
	b, err := d.take(4)
	if err != nil {
		return 0, err
	}
	return d.order.Uint32(b), nil
}

func (d *decoder) rawString() (string, error) {
	n, err := d.u32()
	if err != nil {
		return "", err
	}
	if n > uint32(len(d.buf)) {
		return "", errShort
	}
	b, err := d.take(int(n) + 1)
	if err != nil {
		return "", err
	}
	if b[n] != 0 {
		return "", errors.New("dbus: string not NUL-terminated")
	}
	s := b[:n]
	if !utf8.Valid(s) {
		return "", errors.New("dbus: string is not valid UTF-8")
	}
	for _, c := range s {
		if c == 0 {
			return "", errors.New("dbus: string contains NUL")
		}
	}
	return string(s), nil
}

func (d *decoder) rawSig() (string, error) {
	b, err := d.take(1)
	if err != nil {
		return "", err
	}
	n := int(b[0])
	s, err := d.take(n + 1)
	if err != nil {
		return "", err
	}
	if s[n] != 0 {
		return "", errors.New("dbus: signature not NUL-terminated")
	}
	sig := string(s[:n])
	if !validSignature(sig) {
		return "", errBadSignature
	}
	return sig, nil
}

// decodeAll decodes the values of sig (zero or more complete types).
func (d *decoder) decodeAll(sig string) ([]any, error) {
	types, err := splitSignature(sig)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(types))
	for _, t := range types {
		v, err := d.decode(t)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (d *decoder) decode(t string) (any, error) {
	d.depth++
	defer func() { d.depth-- }()
	if d.depth > maxTotalDepth {
		return nil, errTooDeep
	}
	d.values++
	if d.values > maxValues {
		return nil, errors.New("dbus: too many values in message")
	}
	switch t[0] {
	case 'y':
		b, err := d.take(1)
		if err != nil {
			return nil, err
		}
		return b[0], nil
	case 'b':
		v, err := d.u32()
		if err != nil {
			return nil, err
		}
		if v > 1 {
			return nil, errors.New("dbus: invalid boolean")
		}
		return v == 1, nil
	case 'n', 'q':
		if err := d.align(2); err != nil {
			return nil, err
		}
		b, err := d.take(2)
		if err != nil {
			return nil, err
		}
		v := d.order.Uint16(b)
		if t[0] == 'n' {
			return int16(v), nil
		}
		return v, nil
	case 'i', 'u', 'h':
		v, err := d.u32()
		if err != nil {
			return nil, err
		}
		switch t[0] {
		case 'i':
			return int32(v), nil
		case 'h':
			return UnixFD(v), nil
		}
		return v, nil
	case 'x', 't', 'd':
		if err := d.align(8); err != nil {
			return nil, err
		}
		b, err := d.take(8)
		if err != nil {
			return nil, err
		}
		v := d.order.Uint64(b)
		switch t[0] {
		case 'x':
			return int64(v), nil
		case 'd':
			return math.Float64frombits(v), nil
		}
		return v, nil
	case 's':
		return d.rawString()
	case 'o':
		s, err := d.rawString()
		if err != nil {
			return nil, err
		}
		if !validObjectPath(s) {
			return nil, errors.New("dbus: invalid object path")
		}
		return ObjectPath(s), nil
	case 'g':
		s, err := d.rawSig()
		return Signature(s), err
	case 'v':
		s, err := d.rawSig()
		if err != nil {
			return nil, err
		}
		if n, err := completeTypeLen(s, 0, 0); err != nil || n != len(s) {
			return nil, errBadSignature
		}
		v, err := d.decode(s)
		if err != nil {
			return nil, err
		}
		return Variant{Sig: Signature(s), Value: v}, nil
	case 'a':
		return d.decodeArray(t)
	case '(':
		if err := d.align(8); err != nil {
			return nil, err
		}
		v, err := d.decodeAll(t[1 : len(t)-1])
		if err != nil {
			return nil, err
		}
		return Struct(v), nil
	}
	return nil, errBadSignature
}

func (d *decoder) decodeArray(t string) (any, error) {
	n, err := d.u32()
	if err != nil {
		return nil, err
	}
	if n > 1<<26 {
		return nil, errors.New("dbus: array too long")
	}
	elem := t[1:]
	if err := d.align(alignOf(elem[0])); err != nil {
		return nil, err
	}
	if int(n) > len(d.buf)-d.off {
		return nil, errShort
	}
	end := d.off + int(n)
	if elem == "y" {
		b, _ := d.take(int(n))
		return append([]byte(nil), b...), nil
	}
	sub := *d
	sub.buf = d.buf[:end]
	if elem[0] == '{' {
		kt, vt := elem[1:2], elem[2:len(elem)-1]
		var out []DictEntry
		for sub.off < end {
			if err := sub.align(8); err != nil {
				return nil, err
			}
			k, err := sub.decode(kt)
			if err != nil {
				return nil, err
			}
			v, err := sub.decode(vt)
			if err != nil {
				return nil, err
			}
			out = append(out, DictEntry{Key: k, Value: v})
		}
		d.off, d.values = sub.off, sub.values
		if out == nil {
			out = []DictEntry{}
		}
		return out, nil
	}
	out := []any{}
	for sub.off < end {
		start := sub.off
		v, err := sub.decode(elem)
		if err != nil {
			return nil, err
		}
		if sub.off == start {
			return nil, errors.New("dbus: zero-size array element")
		}
		out = append(out, v)
	}
	d.off, d.values = sub.off, sub.values
	return out, nil
}

// Unmarshal decodes a little-endian body against sig.
func Unmarshal(sig Signature, body []byte) ([]any, error) {
	return unmarshal(sig, body, binary.LittleEndian)
}

func unmarshal(sig Signature, body []byte, order binary.ByteOrder) (out []any, err error) {
	defer func() {
		// Belt and braces: the decoder is bounds-checked, but a peer must
		// never be able to crash the process.
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("dbus: decode panic: %v", r)
		}
	}()
	d := decoder{buf: body, order: order}
	out, err = d.decodeAll(string(sig))
	if err != nil {
		return nil, err
	}
	if d.off != len(body) {
		return nil, errors.New("dbus: trailing bytes after body")
	}
	return out, nil
}
