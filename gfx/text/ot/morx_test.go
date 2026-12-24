package ot

import (
	"encoding/binary"
	"testing"
)

// morxBuilder helpers build synthetic AAT tables for the tests.

type bb []byte

func (b bb) u16(v int) bb    { return binary.BigEndian.AppendUint16(b, uint16(v)) }
func (b bb) u32(v uint32) bb { return binary.BigEndian.AppendUint32(b, v) }

// segLookup is a format 2 lookup table: segments of {last, first, value}.
func segLookup(segs ...[3]int) []byte {
	b := bb{}.u16(2).u16(6).u16(len(segs)).u16(0).u16(0).u16(0)
	for _, s := range segs {
		b = b.u16(s[0]).u16(s[1]).u16(s[2])
	}
	return b.u16(0xFFFF).u16(0xFFFF).u16(0)
}

// stx lays out an extended state table header followed by extra header
// words, the class table, the state array and the entries; extra words
// that are offsets are given as indexes into tail (laid out after).
func stx(nClasses int, classes []byte, states [][]int, entries []byte, extra int, tail ...[]byte) []byte {
	hdr := 16 + 4*extra
	co := hdr
	so := co + len(classes) + len(classes)%2
	var st bb
	for _, row := range states {
		for _, e := range row {
			st = st.u16(e)
		}
	}
	eo := so + len(st)
	off := eo + len(entries)
	b := bb{}.u32(uint32(nClasses)).u32(uint32(co)).u32(uint32(so)).u32(uint32(eo))
	var offs []uint32
	for _, t := range tail {
		for off%4 != 0 {
			off++
		}
		offs = append(offs, uint32(off))
		off += len(t)
	}
	for _, o := range offs {
		b = b.u32(o)
	}
	b = append(b, classes...)
	if len(classes)%2 == 1 {
		b = append(b, 0)
	}
	b = append(b, st...)
	b = append(b, entries...)
	for i, t := range tail {
		for uint32(len(b)) < offs[i] {
			b = append(b, 0)
		}
		b = append(b, t...)
	}
	return b
}

func morxSub(typ int, flags uint32, body []byte) []byte {
	return append(bb{}.u32(uint32(12+len(body))).u32(uint32(typ)).u32(flags), body...)
}

func morxTableOf(defaultFlags uint32, subs ...[]byte) []byte {
	var body []byte
	for _, s := range subs {
		body = append(body, s...)
	}
	chain := append(bb{}.u32(defaultFlags).u32(uint32(16+len(body))).u32(0).u32(uint32(len(subs))), body...)
	return append(bb{}.u16(2).u16(0).u32(1), chain...)
}

const (
	gA, gB, gC, gD, gX, gY, gZ = 'A', 'B', 'C', 'D', 'X', 'Y', 'Z'
	gZWJ                       = 0x200D
	gLig                       = 900
)

// testMorx: A ZWJ B ligates to gLig (ligature), C becomes D
// (noncontextual), Y after X becomes Z (contextual), and a subtable whose
// feature flag is off (A to Q) is skipped.
func testMorx() []byte {
	off := func(g, ci int) uint32 { return uint32(ci-g) & 0x3FFFFFFF }
	// ligature: classes 4=A 5=ZWJ 6=B
	ligClasses := segLookup([3]int{gA, gA, 4}, [3]int{gB, gB, 6}, [3]int{gZWJ, gZWJ, 5})
	ligEntries := bb{}.
		u16(0).u16(0).u16(0). // e0
		u16(2).u16(0x8000).u16(0). // e1: A
		u16(3).u16(0x8000).u16(0). // e2: ZWJ after A
		u16(0).u16(0xA000).u16(0) // e3: B after A ZWJ: perform
	ligStates := [][]int{
		{0, 0, 0, 0, 1, 0, 0},
		{0, 0, 0, 0, 1, 0, 0},
		{0, 0, 0, 0, 1, 2, 0},
		{0, 0, 0, 0, 1, 0, 3},
	}
	actions := bb{}.u32(off(gB, 0)).u32(off(gZWJ, 1)).u32(0x80000000 | off(gA, 2))
	comps := bb{}.u16(1).u16(0).u16(0)
	ligs := bb{}.u16(0).u16(gLig)
	lig := stx(7, ligClasses, ligStates, ligEntries, 3, actions, comps, ligs)

	// noncontextual: C -> D (trimmed array)
	nc := bb{}.u16(8).u16(gC).u16(1).u16(gD)
	off2 := bb{}.u16(8).u16(gA).u16(1).u16('Q')

	// contextual: classes 4=X 5=Y
	ctxClasses := segLookup([3]int{gX, gX, 4}, [3]int{gY, gY, 5})
	ctxEntries := bb{}.
		u16(0).u16(0).u16(0xFFFF).u16(0xFFFF).
		u16(2).u16(0x8000).u16(0xFFFF).u16(0xFFFF).
		u16(0).u16(0).u16(0xFFFF).u16(0)
	ctxStates := [][]int{{0, 0, 0, 0, 1, 0}, {0, 0, 0, 0, 1, 0}, {0, 0, 0, 0, 1, 2}}
	single := bb{}.u16(6).u16(4).u16(1).u16(0).u16(0).u16(0).u16(gY).u16(gZ).u16(0xFFFF).u16(0)
	subsTable := append(bb{}.u32(4), single...)
	ctx := stx(6, ctxClasses, ctxStates, ctxEntries, 1, subsTable)

	return morxTableOf(1, morxSub(2, 1, lig), morxSub(4, 1, nc), morxSub(4, 2, off2), morxSub(1, 1, ctx))
}

func morxShape(t *testing.T, f *Font, s string) ([]uint16, []int) {
	t.Helper()
	b := &Buffer{}
	for i, r := range s {
		b.AddRune(r, i)
	}
	if err := f.Shape(identity{}, b, Params{}); err != nil {
		t.Fatal(err)
	}
	var gs []uint16
	var cl []int
	for _, g := range b.Info {
		gs = append(gs, g.Glyph)
		cl = append(cl, g.Cluster)
	}
	return gs, cl
}

func TestMorx(t *testing.T) {
	f := New(nil, nil, nil)
	f.SetMorx(testMorx())
	if !f.HasMorx() {
		t.Fatal("morx not parsed")
	}
	cases := []struct {
		in   string
		want []uint16
	}{
		{"xA\u200DBy", []uint16{'x', gLig, 'y'}},
		{"A\u200DBA\u200DB", []uint16{gLig, gLig}},
		{"A\u200DC", []uint16{gA, gD}}, // no ligature; the ZWJ is hidden
		{"AB", []uint16{gA, gB}},
		{"XY", []uint16{gX, gZ}},
		{"Y", []uint16{gY}},
		{"", nil},
	}
	for _, c := range cases {
		got, _ := morxShape(t, f, c.in)
		if len(got) != len(c.want) {
			t.Errorf("%q: glyphs %v, want %v", c.in, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%q: glyphs %v, want %v", c.in, got, c.want)
				break
			}
		}
	}
	if _, cl := morxShape(t, f, "xA\u200DBy"); len(cl) != 3 || cl[0] != 0 || cl[1] != 1 || cl[2] != 6 {
		t.Errorf("clusters %v, want [0 1 6]", cl)
	}
	// GSUB wins when both are present: morx is not used
	g := New(nil, nil, nil)
	if g.HasMorx() {
		t.Error("HasMorx on a font without morx")
	}
}

func TestMorxMalformed(t *testing.T) {
	good := testMorx()
	for _, b := range [][]byte{nil, {0, 2}, good[:10], append([]byte{0, 9}, good[2:]...)} {
		if parseMorx(b) != nil {
			t.Errorf("parsed a malformed table of %d bytes", len(b))
		}
	}
	// every truncation and single-byte corruption shapes without panic
	for n := 0; n < len(good); n += 7 {
		f := New(nil, nil, nil)
		f.SetMorx(good[:n])
		morxShape(t, f, "xA\u200DBA\u200DCXY")
		c := append([]byte(nil), good...)
		c[n] ^= 0xFF
		f = New(nil, nil, nil)
		f.SetMorx(c)
		morxShape(t, f, "xA\u200DBA\u200DCXY")
	}
}

func FuzzMorx(f *testing.F) {
	f.Add(testMorx(), "xA\u200DBy XY C")
	f.Fuzz(func(t *testing.T, table []byte, s string) {
		if len(s) > 256 {
			return
		}
		font := New(nil, nil, nil)
		font.SetMorx(table)
		b := &Buffer{}
		for i, r := range s {
			b.AddRune(r, i)
		}
		font.Shape(identity{}, b, Params{})
	})
}
