package idb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
)

// KeyType is the type of an IndexedDB key. The order of the constants is
// the order of keys of different types (number < date < string < binary
// < array).
type KeyType uint8

// Key types.
const (
	KeyInvalid KeyType = iota
	KeyNumber
	KeyDate
	KeyString
	KeyBinary
	KeyArray
)

// MaxKeyDepth bounds the nesting of array keys (decoding untrusted bytes
// and converting script values both stop there).
const MaxKeyDepth = 64

// Key is an IndexedDB key: a number, a date (ms since the epoch), a
// string (UTF-16 code units), a binary key or an array of keys.
type Key struct {
	Type KeyType
	Num  float64  // KeyNumber, KeyDate
	Str  []uint16 // KeyString
	Bin  []byte   // KeyBinary
	Arr  []Key    // KeyArray
}

// NumberKey, DateKey, StringKey, BinaryKey and ArrayKey build keys.
func NumberKey(f float64) Key { return Key{Type: KeyNumber, Num: normZero(f)} }
func DateKey(ms float64) Key  { return Key{Type: KeyDate, Num: normZero(ms)} }
func StringKey(s []uint16) Key {
	if s == nil {
		s = []uint16{}
	}
	return Key{Type: KeyString, Str: s}
}
func BinaryKey(b []byte) Key {
	if b == nil {
		b = []byte{}
	}
	return Key{Type: KeyBinary, Bin: b}
}
func ArrayKey(a []Key) Key {
	if a == nil {
		a = []Key{}
	}
	return Key{Type: KeyArray, Arr: a}
}

// StrKey is StringKey for a (WTF-8) Go string.
func StrKey(s string) Key { return StringKey(UTF16FromWTF8(s)) }

func normZero(f float64) float64 {
	if f == 0 {
		return 0 // -0 and +0 are the same key
	}
	return f
}

// Valid reports whether k is a valid key (numbers and dates not NaN,
// array nesting depth <= MaxKeyDepth).
func (k Key) Valid() bool {
	return k.validDepth(0)
}

func (k Key) validDepth(depth int) bool {
	if depth > MaxKeyDepth {
		return false
	}
	switch k.Type {
	case KeyNumber, KeyDate:
		return !math.IsNaN(k.Num)
	case KeyString, KeyBinary:
		return true
	case KeyArray:
		for _, e := range k.Arr {
			if !e.validDepth(depth + 1) {
				return false
			}
		}
		return true
	}
	return false
}

// Compare compares two keys: -1, 0 or 1.
func Compare(a, b Key) int {
	if a.Type != b.Type {
		if a.Type < b.Type {
			return -1 // number < date < string < binary < array
		}
		return 1
	}
	switch a.Type {
	case KeyNumber, KeyDate:
		switch {
		case a.Num < b.Num:
			return -1
		case a.Num > b.Num:
			return 1
		}
		return 0
	case KeyString:
		n := min(len(a.Str), len(b.Str))
		for i := 0; i < n; i++ {
			if a.Str[i] != b.Str[i] {
				if a.Str[i] < b.Str[i] {
					return -1
				}
				return 1
			}
		}
		return cmpInt(len(a.Str), len(b.Str))
	case KeyBinary:
		return bytes.Compare(a.Bin, b.Bin)
	case KeyArray:
		n := min(len(a.Arr), len(b.Arr))
		for i := 0; i < n; i++ {
			if c := Compare(a.Arr[i], b.Arr[i]); c != 0 {
				return c
			}
		}
		return cmpInt(len(a.Arr), len(b.Arr))
	}
	return 0
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Equal reports whether Compare(a, b) == 0.
func Equal(a, b Key) bool { return Compare(a, b) == 0 }

// Encoded key format: order-preserving (bytes.Compare of encodings ==
// Compare of keys) and self-delimiting (no encoding is a prefix of
// another), so encodings can be concatenated (index key + primary key).
//
//	number: 0x10 + 8 bytes (IEEE 754 bits, sign-flipped for ordering)
//	date:   0x20 + 8 bytes
//	string: 0x30 + UTF-16 code units big-endian, escaped, + 0x00 0x01
//	binary: 0x40 + bytes, escaped, + 0x00 0x01
//	array:  0x50 + encoded elements + 0x00
//
// Escaping turns 0x00 into 0x00 0xFF, so the terminator sorts first.
const (
	tagNumber = 0x10
	tagDate   = 0x20
	tagString = 0x30
	tagBinary = 0x40
	tagArray  = 0x50
)

// Encode returns the order-preserving encoding of a valid key.
func (k Key) Encode() []byte { return k.AppendEncode(nil) }

// AppendEncode appends k's encoding to b.
func (k Key) AppendEncode(b []byte) []byte {
	switch k.Type {
	case KeyNumber, KeyDate:
		tag := byte(tagNumber)
		if k.Type == KeyDate {
			tag = tagDate
		}
		b = append(b, tag)
		return binary.BigEndian.AppendUint64(b, orderedBits(k.Num))
	case KeyString:
		b = append(b, tagString)
		for _, u := range k.Str {
			b = appendEscaped(b, byte(u>>8))
			b = appendEscaped(b, byte(u))
		}
		return append(b, 0, 1)
	case KeyBinary:
		b = append(b, tagBinary)
		for _, c := range k.Bin {
			b = appendEscaped(b, c)
		}
		return append(b, 0, 1)
	case KeyArray:
		b = append(b, tagArray)
		for _, e := range k.Arr {
			b = e.AppendEncode(b)
		}
		return append(b, 0)
	}
	return b
}

func appendEscaped(b []byte, c byte) []byte {
	if c == 0 {
		return append(b, 0, 0xFF)
	}
	return append(b, c)
}

func orderedBits(f float64) uint64 {
	f = normZero(f)
	u := math.Float64bits(f)
	if u>>63 == 0 {
		return u | 1<<63
	}
	return ^u
}

func fromOrderedBits(u uint64) float64 {
	if u>>63 == 1 {
		return math.Float64frombits(u &^ (1 << 63))
	}
	return math.Float64frombits(^u)
}

var errBadKey = errors.New("idb: malformed key encoding")

// DecodeKey decodes one key from the front of b and returns it with the
// number of bytes used. Malformed input is an error, never a panic.
func DecodeKey(b []byte) (Key, int, error) {
	return decodeKey(b, 0)
}

func decodeKey(b []byte, depth int) (Key, int, error) {
	if len(b) == 0 || depth > MaxKeyDepth {
		return Key{}, 0, errBadKey
	}
	switch b[0] {
	case tagNumber, tagDate:
		if len(b) < 9 {
			return Key{}, 0, errBadKey
		}
		f := fromOrderedBits(binary.BigEndian.Uint64(b[1:9]))
		if math.IsNaN(f) {
			return Key{}, 0, errBadKey
		}
		if b[0] == tagDate {
			return DateKey(f), 9, nil
		}
		return NumberKey(f), 9, nil
	case tagString, tagBinary:
		raw, n, err := unescape(b[1:])
		if err != nil {
			return Key{}, 0, err
		}
		if b[0] == tagBinary {
			return BinaryKey(raw), n + 1, nil
		}
		if len(raw)%2 != 0 {
			return Key{}, 0, errBadKey
		}
		u := make([]uint16, len(raw)/2)
		for i := range u {
			u[i] = uint16(raw[2*i])<<8 | uint16(raw[2*i+1])
		}
		return StringKey(u), n + 1, nil
	case tagArray:
		i := 1
		arr := []Key{}
		for {
			if i >= len(b) {
				return Key{}, 0, errBadKey
			}
			if b[i] == 0 {
				return ArrayKey(arr), i + 1, nil
			}
			e, n, err := decodeKey(b[i:], depth+1)
			if err != nil {
				return Key{}, 0, err
			}
			arr = append(arr, e)
			i += n
		}
	}
	return Key{}, 0, errBadKey
}

// unescape reads escaped bytes up to the 0x00 0x01 terminator.
func unescape(b []byte) ([]byte, int, error) {
	out := []byte{}
	for i := 0; i < len(b); i++ {
		if b[i] != 0 {
			out = append(out, b[i])
			continue
		}
		if i+1 >= len(b) {
			break
		}
		switch b[i+1] {
		case 1:
			return out, i + 2, nil
		case 0xFF:
			out = append(out, 0)
			i++
		default:
			return nil, 0, errBadKey
		}
	}
	return nil, 0, errBadKey
}

// prefixSuccessor returns the smallest byte string greater than every
// string that starts with p (nil: none, i.e. unbounded).
func prefixSuccessor(p []byte) []byte {
	s := bytes.Clone(p)
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] != 0xFF {
			s[i]++
			return s[:i+1]
		}
	}
	return nil
}

// KeyRange is an IDBKeyRange. A nil bound is unbounded.
type KeyRange struct {
	Lower, Upper         *Key
	LowerOpen, UpperOpen bool
}

// OnlyRange returns the range containing exactly k.
func OnlyRange(k Key) *KeyRange { return &KeyRange{Lower: &k, Upper: &k} }

// Contains reports whether k is in r (a nil range contains every key).
func (r *KeyRange) Contains(k Key) bool {
	if r == nil {
		return true
	}
	if r.Lower != nil {
		c := Compare(*r.Lower, k)
		if c > 0 || (c == 0 && r.LowerOpen) {
			return false
		}
	}
	if r.Upper != nil {
		c := Compare(*r.Upper, k)
		if c < 0 || (c == 0 && r.UpperOpen) {
			return false
		}
	}
	return true
}

// bounds returns the byte range [lo, hi) of the encoded keys (after
// prefix) of entries whose leading key is in r. Entries may carry a
// suffix after the leading key (index entries: the primary key).
func (r *KeyRange) bounds(prefix []byte) (lo, hi []byte) {
	lo = prefix
	hi = prefixSuccessor(prefix)
	if r == nil {
		return
	}
	if r.Lower != nil {
		p := r.Lower.AppendEncode(bytes.Clone(prefix))
		if r.LowerOpen {
			lo = prefixSuccessor(p)
		} else {
			lo = p
		}
	}
	if r.Upper != nil {
		p := r.Upper.AppendEncode(bytes.Clone(prefix))
		if r.UpperOpen {
			hi = p
		} else {
			hi = prefixSuccessor(p)
		}
	}
	return
}
