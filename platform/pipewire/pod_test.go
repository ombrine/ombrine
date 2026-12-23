package pipewire

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"browser/platform/internal/ptypes"
)

func mustHex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

// Byte layouts from the SPA POD documentation (little-endian).
func TestPODLayouts(t *testing.T) {
	cases := []struct {
		v   any
		hex string
	}{
		{nil, "00000000 01000000"},
		{true, "04000000 02000000 01000000 00000000"},
		{ID(3), "04000000 03000000 03000000 00000000"},
		{int32(-2), "04000000 04000000 feffffff 00000000"},
		{int64(1) << 40, "08000000 05000000 00000000 00010000"},
		{float32(1), "04000000 06000000 0000803f 00000000"},
		{float64(2), "08000000 07000000 00000000 00000040"},
		{"ab", "03000000 08000000 61620000 00000000"},
		{[]byte{1, 2, 3}, "03000000 09000000 01020300 00000000"},
		{Rectangle{320, 240}, "08000000 0a000000 40010000 f0000000"},
		{Fraction{25, 1}, "08000000 0b000000 19000000 01000000"},
		{Bitmap{0xff}, "01000000 0c000000 ff000000 00000000"},
		{Fd(1), "08000000 12000000 01000000 00000000"},
		{Pointer{Type: 0x10001, Value: 7}, "10000000 11000000 01000100 00000000 07000000 00000000"},
		{Struct{int32(1), "x"}, "20000000 0e000000 04000000 04000000 01000000 00000000 02000000 08000000 78000000 00000000"},
		{Array{Values: []any{int32(1), int32(2)}}, "10000000 0d000000 04000000 04000000 01000000 02000000"},
		{ChoiceOf(ChoiceRange, int32(8), int32(1), int32(32)),
			"1c000000 13000000 01000000 00000000 04000000 04000000 08000000 01000000 20000000 00000000"},
		{Object{Type: objectParamMeta, ID: paramMeta, Props: []Prop{{Key: 1, Value: ID(2)}}},
			"20000000 0f000000 05000400 06000000 01000000 00000000 04000000 03000000 02000000 00000000"},
		{Sequence{Unit: 0, Controls: []Control{{Offset: 5, Type: 1, Value: int32(3)}}},
			"20000000 10000000 00000000 00000000 05000000 01000000 04000000 04000000 03000000 00000000"},
	}
	for _, c := range cases {
		b, err := Encode(c.v)
		if err != nil {
			t.Fatalf("%#v: %v", c.v, err)
		}
		if want := mustHex(c.hex); !bytes.Equal(b, want) {
			t.Errorf("%#v:\n got %x\nwant %x", c.v, b, want)
		}
		v, rest, err := Decode(b)
		if err != nil || len(rest) != 0 {
			t.Fatalf("%#v: decode %v rest %d", c.v, err, len(rest))
		}
		if b2, err := Encode(v); err != nil || !bytes.Equal(b2, b) {
			t.Errorf("round trip %#v -> %#v (%v)", c.v, v, err)
		}
		if _, isArr := c.v.(Array); !isArr {
			if _, isCh := c.v.(Choice); !isCh && !reflect.DeepEqual(v, c.v) {
				t.Errorf("round trip %#v -> %#v", c.v, v)
			}
		}
	}
}

func TestPODHostile(t *testing.T) {
	deep := []byte{}
	for i := 0; i < 40; i++ {
		deep = append(mustHex("00000000 0e000000"), deep...)
	}
	// fix sizes: each struct contains the rest
	for i := 0; i < 40; i++ {
		le.PutUint32(deep[i*8:], uint32(len(deep)-i*8-8))
	}
	cases := map[string][]byte{
		"short":           {1, 2, 3},
		"oversize":        mustHex("ff000000 04000000 01000000"),
		"string no nul":   mustHex("02000000 08000000 61620000 00000000"),
		"short int":       mustHex("02000000 04000000 0100 0000 00000000"),
		"deep":            deep,
		"array zero size": mustHex("10000000 0d000000 00000000 04000000 01000000 02000000"),
		"array small elt": mustHex("10000000 0d000000 02000000 04000000 01000000 02000000"),
		"unknown type":    mustHex("00000000 63000000"),
		"short object":    mustHex("04000000 0f000000 00000000"),
		"bad prop":        mustHex("0c000000 0f000000 03000400 03000000 01000000"),
	}
	for name, b := range cases {
		if _, _, err := Decode(b); !errors.Is(err, errPod) {
			t.Errorf("%s: err %v", name, err)
		}
	}
	// Strings stop at the first NUL; a missing final pad is tolerated.
	v, _, err := Decode(mustHex("04000000 08000000 61006200"))
	if err != nil || v != "a" {
		t.Fatalf("string %q %v", v, err)
	}
}

func TestPODElementLimit(t *testing.T) {
	n := maxPodElems + 1
	b := make([]byte, 16+4*n)
	le.PutUint32(b, uint32(8+4*n))
	le.PutUint32(b[4:], TypeArray)
	le.PutUint32(b[8:], 4)
	le.PutUint32(b[12:], TypeInt)
	if _, _, err := Decode(b); err == nil {
		t.Fatal("oversized array accepted")
	}
}

func TestEnumFormatsAndParse(t *testing.T) {
	fs := enumFormats(ptypes.VideoFormat{Width: 1280, Height: 720, FPS: 60, Pix: ptypes.PixNV12})
	if len(fs) != len(defaultFormats) {
		t.Fatalf("%d formats", len(fs))
	}
	first := fs[0].(Object)
	if v, _ := first.Prop(formatVideoFormat); v != ID(spaNV12) {
		t.Fatalf("first format %v", v)
	}
	b, err := Encode(first)
	if err != nil {
		t.Fatal(err)
	}
	v, _, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	o := v.(Object)
	f, ok := parseFormat(&o) // choices: the defaults count
	if !ok || f.width != 1280 || f.height != 720 || f.spa != spaNV12 || fracFPS(f.rate) != 60 {
		t.Fatalf("parse %+v %v", f, ok)
	}
	if pf := f.ptypesFormat(); pf.Pix != ptypes.PixNV12 || pf.FPS != 60 {
		t.Fatalf("ptypes %v", pf)
	}
	// A modifier means DMA-BUF: refused.
	o.Props = append(o.Props, Prop{Key: formatVideoModifier, Value: int64(0)})
	if _, ok := parseFormat(&o); ok {
		t.Fatal("modifier accepted")
	}
	// Variable rate: FPS from the max rate.
	vf := videoFormat{spa: spaBGRx, width: 10, height: 10, rate: Fraction{0, 1}, maxRate: Fraction{60, 1}}
	if vf.ptypesFormat().FPS != 60 {
		t.Fatal("max rate ignored")
	}
	if fracFPS(Fraction{math.MaxUint32, 1}) != ptypes.MaxVideoFPS {
		t.Fatal("fps not clamped")
	}
}

func TestFramer(t *testing.T) {
	var f framer
	p := payload(int32(1), int32(2))
	msg := append(header(0, evCoreDone, len(p), 7, 1), p...)
	f.buf = append(f.buf, msg[:10]...)
	if m, err := f.next(); m != nil || err != nil {
		t.Fatal("partial header parsed")
	}
	f.buf = append(f.buf, msg[10:]...)
	if _, err := f.next(); err == nil {
		t.Fatal("message without its fd accepted")
	}
	f.addFds([]int{100})
	m, err := f.next()
	if err != nil || m == nil || m.Seq != 7 || len(m.Fds) != 1 || m.Fds[0] != 100 {
		t.Fatalf("message %+v %v", m, err)
	}
	if err := f.addFds(make([]int, maxQueuedFds+1)); err == nil {
		t.Fatal("fd queue not bounded")
	}
	var g framer
	g.buf = header(0, 0, maxMessage+1, 0, 0)
	if _, err := g.next(); err == nil {
		t.Fatal("oversize message accepted")
	}
}
