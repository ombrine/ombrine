package dbus

import (
	"bytes"
	"encoding/binary"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
)

// buildFuzzSignature builds a syntactically valid-looking D-Bus signature
// (occasionally pushing nesting limits) from fuzz bytes.
func buildFuzzSignature(src []byte, maxDepth int) (string, []byte) {
	var b strings.Builder
	basics := "ybnqiuxtdsoghv"
	var emit func(depth, arr, str int)
	emit = func(depth, arr, str int) {
		if len(src) == 0 || b.Len() >= 200 || depth > maxDepth {
			b.WriteByte('y')
			return
		}
		op := src[0]
		src = src[1:]
		switch {
		case op < 160:
			b.WriteByte(basics[int(op)%len(basics)])
		case op < 200 && arr < 32:
			b.WriteByte('a')
			emit(depth+1, arr+1, str)
		case op < 230 && arr < 32 && str < 32:
			b.WriteString("a{")
			// basic key (not 'v')
			k := basics[int(op)%(len(basics)-1)]
			b.WriteByte(k)
			emit(depth+1, arr+1, str+1)
			b.WriteByte('}')
		case str < 32:
			b.WriteByte('(')
			n := 1 + int(op)%3
			for i := 0; i < n && b.Len() < 180; i++ {
				emit(depth+1, arr, str+1)
			}
			b.WriteByte(')')
		default:
			b.WriteByte('u')
		}
	}
	count := 1
	if len(src) > 0 {
		count = int(src[0]) % 4
		src = src[1:]
	}
	for i := 0; i < count && b.Len() < 180; i++ {
		emit(0, 0, 0)
	}
	return b.String(), src
}

// buildFuzzMessage frames a D-Bus message from fuzz bytes so the parser
// gets past the 16-byte header magic/version checks.
func buildFuzzMessage(data []byte) []byte {
	if len(data) < 4 {
		return data
	}
	ctrl := data[0]
	mtype := MsgType(1 + (data[1] % 4))
	flags := data[2]
	nFields := int(data[3] % 8)
	rest := data[4:]

	var order binary.ByteOrder = binary.LittleEndian
	endian := byte('l')
	if ctrl&1 != 0 {
		order = binary.BigEndian
		endian = 'B'
	}

	var fields []byte
	pad8 := func(buf []byte) []byte {
		for len(buf)%8 != 0 {
			buf = append(buf, 0)
		}
		return buf
	}
	appendU32 := func(buf []byte, v uint32) []byte {
		for len(buf)%4 != 0 {
			buf = append(buf, 0)
		}
		var tmp [4]byte
		order.PutUint32(tmp[:], v)
		return append(buf, tmp[:]...)
	}
	appendStr := func(buf []byte, s string) []byte {
		buf = appendU32(buf, uint32(len(s)))
		buf = append(buf, s...)
		return append(buf, 0)
	}

	var bodySig string
	for i := 0; i < nFields && len(rest) >= 2; i++ {
		code := 1 + (rest[0] % 10) // 1..10 (includes 9=UnixFDs and 10=unknown)
		arg := rest[1]
		rest = rest[2:]
		fields = pad8(fields)
		fields = append(fields, code)
		switch code {
		case fieldPath:
			fields = append(fields, 1, 'o', 0)
			p := "/a/b"
			if arg&1 != 0 {
				p = "/"
			} else if arg&2 != 0 {
				p = "/bad//path"
			}
			fields = appendStr(fields, p)
		case fieldInterface:
			fields = append(fields, 1, 's', 0)
			s := "org.example.Iface"
			if arg&1 != 0 {
				s = "badiface"
			}
			fields = appendStr(fields, s)
		case fieldMember:
			fields = append(fields, 1, 's', 0)
			s := "Method"
			if arg&1 != 0 {
				s = "1bad"
			}
			fields = appendStr(fields, s)
		case fieldErrorName:
			fields = append(fields, 1, 's', 0)
			fields = appendStr(fields, "org.example.Err")
		case fieldReplySerial:
			fields = append(fields, 1, 'u', 0)
			fields = appendU32(fields, uint32(arg))
		case fieldDestination:
			fields = append(fields, 1, 's', 0)
			fields = appendStr(fields, ":1.42")
		case fieldSender:
			fields = append(fields, 1, 's', 0)
			fields = appendStr(fields, ":1.99")
		case fieldSignature:
			var sig string
			sig, rest = buildFuzzSignature(rest, 4)
			if len(sig) > 255 {
				sig = sig[:255]
			}
			bodySig = sig
			fields = append(fields, 1, 'g', 0, byte(len(sig)))
			fields = append(fields, sig...)
			fields = append(fields, 0)
		case fieldUnixFDs:
			fields = append(fields, 1, 'u', 0)
			v := uint32(0)
			if arg&1 != 0 {
				v = uint32(arg)
			}
			fields = appendU32(fields, v)
		default:
			fields = append(fields, 1, 'y', 0, arg)
		}
	}
	_ = bodySig
	body := rest
	if len(body) > 4096 {
		body = body[:4096]
	}

	var hdr []byte
	hdr = append(hdr, endian, byte(mtype), flags, 1)
	hdr = appendU32(hdr, uint32(len(body)))
	serial := uint32(1)
	if ctrl&2 != 0 {
		serial = 0
	}
	hdr = appendU32(hdr, serial)
	hdr = appendU32(hdr, uint32(len(fields)))
	hdr = append(hdr, fields...)
	hdr = pad8(hdr)
	return append(hdr, body...)
}

func deepEqualNaN(a, b any) bool {
	if fa, ok := a.(float64); ok {
		fb, ok := b.(float64)
		if !ok {
			return false
		}
		if math.IsNaN(fa) && math.IsNaN(fb) {
			return true
		}
		return fa == fb
	}
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	if !va.IsValid() || !vb.IsValid() {
		return !va.IsValid() && !vb.IsValid()
	}
	if va.Type() != vb.Type() {
		return false
	}
	switch va.Kind() {
	case reflect.Pointer:
		if va.IsNil() || vb.IsNil() {
			return va.IsNil() && vb.IsNil()
		}
		return deepEqualNaN(va.Elem().Interface(), vb.Elem().Interface())
	case reflect.Slice:
		if va.Len() != vb.Len() {
			return false
		}
		for i := 0; i < va.Len(); i++ {
			if !deepEqualNaN(va.Index(i).Interface(), vb.Index(i).Interface()) {
				return false
			}
		}
		return true
	case reflect.Struct:
		for i := 0; i < va.NumField(); i++ {
			if !va.Type().Field(i).IsExported() {
				continue
			}
			if !deepEqualNaN(va.Field(i).Interface(), vb.Field(i).Interface()) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}

// FuzzCodecDeep tests structure-aware message framing, header fields
// (including duplicate UNIX_FDS), signatures, big/little-endian decoding,
// round-trip stability, address parsing, and allocation/time bounds.
func FuzzCodecDeep(f *testing.F) {
	m1 := &Message{
		Type: TypeMethodCall, Path: "/org/example/Obj", Interface: "org.example.I", Member: "M",
		Destination: ":1.2", Sender: ":1.1", Signature: "sa{sv}(iay)v",
		Body: []any{"hello", map[string]Variant{"k": MakeVariant(uint32(7))}, Struct{int32(-1), []byte{1, 2}}, MakeVariant(Variant{Sig: "s", Value: "nested"})},
	}
	b1, _ := EncodeMessage(m1, 1)
	f.Add(byte(0), b1)
	f.Add(byte(1), []byte{0, 1, 0, 3, 1, 0, 2, 0, 3, 0, 8, 0, 1, 10, 'x'})
	// Duplicate UNIX_FDS header field (first nonzero, second zero).
	f.Add(byte(1), []byte{0, 2, 0, 4, 5, 1, 9, 1, 9, 0, 8, 0})
	// Header claiming huge body but truncated immediately.
	f.Add(byte(0), []byte{'l', 2, 0, 1, 0x00, 0x00, 0x30, 0x00, 1, 0, 0, 0, 0, 0, 0, 0})
	f.Add(byte(2), []byte("unix:path=/tmp/a%20b,guid=1;unix:abstract=foo"))

	f.Fuzz(func(t *testing.T, mode byte, data []byte) {
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Slow: 500 * time.Millisecond, Alloc: 32 << 20}, func() {
			switch mode % 4 {
			case 0:
				// Raw ReadMessage on potentially hostile wire bytes.
				msg, err := ReadMessage(bytes.NewReader(data), 1<<18)
				if err != nil {
					if strings.Contains(err.Error(), "panic") {
						t.Fatalf("internal decode panic recovered: %v", err)
					}
					return
				}
				// Round-trip invariant: every decoded message must re-encode and re-decode identically.
				enc, err := EncodeMessage(msg, msg.Serial)
				if err != nil {
					t.Fatalf("re-encode failed for decoded message %+v: %v", msg, err)
				}
				msg2, err := ReadMessage(bytes.NewReader(enc), 1<<18)
				if err != nil {
					t.Fatalf("re-decode failed: %v", err)
				}
				if !deepEqualNaN(msg, msg2) {
					t.Fatalf("round-trip mismatch:\n got %#v\nwant %#v", msg2, msg)
				}
			case 1:
				// Structure-aware framed message.
				raw := buildFuzzMessage(data)
				msg, err := ReadMessage(bytes.NewReader(raw), 1<<18)
				if err != nil {
					if strings.Contains(err.Error(), "panic") {
						t.Fatalf("internal decode panic recovered: %v", err)
					}
					return
				}
				enc, err := EncodeMessage(msg, msg.Serial)
				if err != nil {
					t.Fatalf("re-encode failed for structured message %+v: %v", msg, err)
				}
				msg2, err := ReadMessage(bytes.NewReader(enc), 1<<18)
				if err != nil {
					t.Fatalf("re-decode failed: %v", err)
				}
				if !deepEqualNaN(msg, msg2) {
					t.Fatalf("round-trip mismatch:\n got %#v\nwant %#v", msg2, msg)
				}
			case 2:
				// Structure-aware signature + body (both LE and BE) + address parser.
				sig, body := buildFuzzSignature(data, 10)
				if validSignature(sig) {
					for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
						vals, err := unmarshal(Signature(sig), body, order)
						if err != nil {
							if strings.Contains(err.Error(), "panic") {
								t.Fatalf("internal unmarshal panic: %v", err)
							}
							continue
						}
						enc, err := Marshal(Signature(sig), vals...)
						if err != nil {
							t.Fatalf("Marshal(%q, %#v) failed after Unmarshal: %v", sig, vals, err)
						}
						vals2, err := Unmarshal(Signature(sig), enc)
						if err != nil {
							t.Fatalf("re-Unmarshal(%q) failed: %v", sig, err)
						}
						if !deepEqualNaN(vals, vals2) {
							t.Fatalf("body round-trip mismatch for %q", sig)
						}
					}
				}
				parseAddress(string(data))
			case 3:
				// Signature / name / match-rule validators.
				s := string(data)
				validSignature(s)
				splitSignature(s)
				validObjectPath(s)
				validInterfaceName(s)
				validMemberName(s)
				validBusName(s)
				r := MatchRule{Sender: s, Path: ObjectPath(s), Interface: s, Member: s, Args: map[int]string{0: s}}
				_ = r.validate()
				_ = r.String()
			}
		}, mode, data)
	})
}
