package wasm

import (
	"encoding/binary"
	"errors"
	"math"
	"math/big"
	"math/bits"
	"math/rand"
	"testing"
)

// simdExec runs code (SIMD instructions only) on a frame of n v128 slots.
func simdExec(code []instr, pool []uint32, r, h []uint64, mem []byte) error {
	fc := &fastCtx{brTable: pool}
	code = append(code, instr{op: opReturn})
	pc := simdRun(fc, code, 0, r, h, mem)
	if fc.err != nil {
		return fc.err
	}
	if pc != len(code)-1 {
		return errors.New("simdRun stopped early")
	}
	return nil
}

func randV128(rng *rand.Rand) (uint64, uint64) {
	// Mix in lane boundary values: 0, -1, min, max.
	pick := func() uint64 {
		switch rng.Intn(6) {
		case 0:
			return 0
		case 1:
			return ^uint64(0)
		case 2:
			return 0x8080808080808080 >> uint(rng.Intn(8))
		case 3:
			return 0x7f7f7f7f7f7f7f7f << uint(rng.Intn(8))
		}
		return rng.Uint64()
	}
	return pick(), pick()
}

// refBin is a lane-by-lane reference for a binary integer op.
func refBin(w uint, x0, x1, y0, y1 uint64, f func(a, b uint64) uint64) (uint64, uint64) {
	m := uint64(1)<<w - 1
	if w == 64 {
		m = ^uint64(0)
	}
	half := func(x, y uint64) uint64 {
		var z uint64
		for s := uint(0); s < 64; s += w {
			z |= (f(x>>s&m, y>>s&m) & m) << s
		}
		return z
	}
	return half(x0, y0), half(x1, y1)
}

func sext(v uint64, w uint) int64 { return int64(v<<(64-w)) >> (64 - w) }

func TestSIMDIntegerLanes(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	type tc struct {
		op uint16
		w  uint
		f  func(a, b uint64) uint64
	}
	all := func(w uint) uint64 { return uint64(1)<<w - 1 }
	cmp := func(w uint, c func(a, b uint64) bool) func(a, b uint64) uint64 {
		return func(a, b uint64) uint64 {
			if c(a, b) {
				return all(w)
			}
			return 0
		}
	}
	var cases []tc
	for _, w := range []uint{8, 16, 32} {
		w := w
		base := map[uint]uint16{8: opI8x16Add, 16: opI16x8Add, 32: opI32x4Add}[w]
		sub := map[uint]uint16{8: opI8x16Sub, 16: opI16x8Sub, 32: opI32x4Sub}[w]
		eq := map[uint]uint16{8: opI8x16Eq, 16: opI16x8Eq, 32: opI32x4Eq}[w]
		cases = append(cases,
			tc{base, w, func(a, b uint64) uint64 { return a + b }},
			tc{sub, w, func(a, b uint64) uint64 { return a - b }},
			tc{eq, w, cmp(w, func(a, b uint64) bool { return a == b })},
			tc{eq + 1, w, cmp(w, func(a, b uint64) bool { return a != b })},
			tc{eq + 2, w, cmp(w, func(a, b uint64) bool { return sext(a, w) < sext(b, w) })},
			tc{eq + 3, w, cmp(w, func(a, b uint64) bool { return a < b })},
			tc{eq + 9, w, cmp(w, func(a, b uint64) bool { return a >= b })},
		)
	}
	cases = append(cases,
		tc{opI8x16AddSatS, 8, func(a, b uint64) uint64 { return uint64(max(-128, min(127, sext(a, 8)+sext(b, 8)))) }},
		tc{opI8x16SubSatS, 8, func(a, b uint64) uint64 { return uint64(max(-128, min(127, sext(a, 8)-sext(b, 8)))) }},
		tc{opI8x16AddSatU, 8, func(a, b uint64) uint64 { return min(a+b, 255) }},
		tc{opI8x16SubSatU, 8, func(a, b uint64) uint64 { return uint64(max(0, int64(a)-int64(b))) }},
		tc{opI8x16AvgrU, 8, func(a, b uint64) uint64 { return (a + b + 1) / 2 }},
		tc{opI8x16MaxS, 8, func(a, b uint64) uint64 { return uint64(max(sext(a, 8), sext(b, 8))) }},
		tc{opI8x16MinU, 8, func(a, b uint64) uint64 { return min(a, b) }},
		tc{opI16x8AddSatS, 16, func(a, b uint64) uint64 { return uint64(max(-32768, min(32767, sext(a, 16)+sext(b, 16)))) }},
		tc{opI16x8SubSatS, 16, func(a, b uint64) uint64 { return uint64(max(-32768, min(32767, sext(a, 16)-sext(b, 16)))) }},
		tc{opI16x8AddSatU, 16, func(a, b uint64) uint64 { return min(a+b, 65535) }},
		tc{opI16x8SubSatU, 16, func(a, b uint64) uint64 { return uint64(max(0, int64(a)-int64(b))) }},
		tc{opI16x8AvgrU, 16, func(a, b uint64) uint64 { return (a + b + 1) / 2 }},
		tc{opI16x8MaxS, 16, func(a, b uint64) uint64 { return uint64(max(sext(a, 16), sext(b, 16))) }},
		tc{opI16x8MinU, 16, func(a, b uint64) uint64 { return min(a, b) }},
		tc{opI16x8Mul, 16, func(a, b uint64) uint64 { return a * b }},
		tc{opI16x8Q15mulrSatS, 16, func(a, b uint64) uint64 {
			return uint64(max(-32768, min(32767, (sext(a, 16)*sext(b, 16)+0x4000)>>15)))
		}},
		tc{opI16x8RelaxedQ15mulrS, 16, func(a, b uint64) uint64 { return uint64((sext(a, 16)*sext(b, 16) + 0x4000) >> 15) }},
		tc{opI32x4MinS, 32, func(a, b uint64) uint64 { return uint64(min(sext(a, 32), sext(b, 32))) }},
		tc{opI32x4Mul, 32, func(a, b uint64) uint64 { return a * b }},
		tc{opI64x2Mul, 64, func(a, b uint64) uint64 { return a * b }},
		tc{opI64x2LtS, 64, cmp(64, func(a, b uint64) bool { return int64(a) < int64(b) })},
	)
	r, h := make([]uint64, 3), make([]uint64, 3)
	for _, c := range cases {
		for i := 0; i < 2000; i++ {
			r[0], h[0] = randV128(rng)
			r[1], h[1] = randV128(rng)
			if i%7 == 0 {
				r[1], h[1] = r[0], h[0]
			}
			if err := simdExec([]instr{{op: c.op, a: 2, b: 0, c: 1}}, nil, r, h, nil); err != nil {
				t.Fatal(err)
			}
			w0, w1 := refBin(c.w, r[0], h[0], r[1], h[1], c.f)
			if r[2] != w0 || h[2] != w1 {
				t.Fatalf("%s(%#x %#x, %#x %#x) = %#x %#x, want %#x %#x", simdOpNames[c.op-opSIMDBase],
					h[0], r[0], h[1], r[1], h[2], r[2], w1, w0)
			}
		}
	}
}

func TestSIMDUnaryAndTests(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	r, h := make([]uint64, 2), make([]uint64, 2)
	run := func(op uint16, c uint32) {
		if err := simdExec([]instr{{op: op, a: 1, b: 0, c: c}}, nil, r, h, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5000; i++ {
		x0, x1 := randV128(rng)
		var b [16]byte
		binary.LittleEndian.PutUint64(b[:], x0)
		binary.LittleEndian.PutUint64(b[8:], x1)
		r[0], h[0] = x0, x1

		run(opI8x16Popcnt, 0)
		for j := 0; j < 16; j++ {
			src := x0
			if j >= 8 {
				src = x1
			}
			got := (map[bool]uint64{false: r[1], true: h[1]}[j >= 8] >> (8 * (j % 8))) & 0xff
			if want := uint64(bits.OnesCount8(uint8(src >> (8 * (j % 8))))); got != want {
				t.Fatalf("popcnt lane %d of %#x: %d, want %d", j, b, got, want)
			}
		}
		run(opI8x16Bitmask, 0)
		var m uint64
		allTrue := true
		for j, v := range b {
			m |= uint64(v>>7) << j
			allTrue = allTrue && v != 0
		}
		if r[1] != m {
			t.Fatalf("bitmask %#x: %#x, want %#x", b, r[1], m)
		}
		run(opI8x16AllTrue, 0)
		if r[1] != b2u(allTrue) {
			t.Fatalf("all_true %#x: %d", b, r[1])
		}
		run(opI16x8AllTrue, 0)
		allTrue = true
		for j := 0; j < 16; j += 2 {
			allTrue = allTrue && (b[j] != 0 || b[j+1] != 0)
		}
		if r[1] != b2u(allTrue) {
			t.Fatalf("i16x8.all_true %#x: %d", b, r[1])
		}
		run(opI32x4Bitmask, 0)
		if want := uint64(b[3]>>7 | b[7]>>7<<1 | b[11]>>7<<2 | b[15]>>7<<3); r[1] != want {
			t.Fatalf("i32x4.bitmask %#x: %#x, want %#x", b, r[1], want)
		}
		run(opI8x16Neg, 0)
		for j := 0; j < 16; j++ {
			got := byte((map[bool]uint64{false: r[1], true: h[1]}[j >= 8]) >> (8 * (j % 8)))
			if got != -b[j] {
				t.Fatalf("neg %#x lane %d: %#x", b, j, got)
			}
		}
		// Shifts: register and immediate forms against a lane reference.
		n := uint32(rng.Intn(80))
		for k := uint16(0); k < 12; k++ {
			w := uint(8) << (k / 3)
			run(opSIMDShiftImm+k, n)
			i0, i1 := r[1], h[1]
			w0, w1 := refBin(w, x0, x1, 0, 0, func(a, _ uint64) uint64 {
				s := uint(n) % w
				switch k % 3 {
				case 0:
					return a << s
				case 1:
					return uint64(sext(a, w) >> s)
				}
				return a >> s
			})
			if i0 != w0 || i1 != w1 {
				t.Fatalf("shift %d by %d of %#x %#x: %#x %#x, want %#x %#x", k, n, x1, x0, i1, i0, w1, w0)
			}
		}
	}
}

// fma32Ref computes a*b+c exactly and rounds once to float32.
func fma32Ref(a, b, c float32) float32 {
	x := new(big.Float).SetPrec(0).SetFloat64(float64(a))
	x.SetPrec(1200).Mul(x, new(big.Float).SetFloat64(float64(b)))
	x.Add(x, new(big.Float).SetFloat64(float64(c)))
	f, _ := x.Float32()
	if f == 0 && x.Sign() == 0 {
		// exact zero: IEEE sign rules (a*b and c of opposite signs give +0)
		return a*b + c
	}
	return f
}

func TestSIMDFma32(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	r32 := func() float32 {
		switch rng.Intn(4) {
		case 0:
			return math.Float32frombits(rng.Uint32())
		case 1:
			return float32(rng.NormFloat64())
		case 2:
			return 1 + float32(rng.Intn(1<<12))*0x1p-23
		}
		return math.Float32frombits(rng.Uint32() & 0x807fffff) // subnormal
	}
	check := func(a, b, c float32) {
		for _, v := range []float32{a, b, c} {
			if v != v || math.IsInf(float64(v), 0) {
				return
			}
		}
		got, want := fma32(a, b, c), fma32Ref(a, b, c)
		if math.Float32bits(got) != math.Float32bits(want) {
			t.Fatalf("fma32(%g, %g, %g) = %g (%#x), want %g (%#x)", a, b, c, got, math.Float32bits(got), want, math.Float32bits(want))
		}
	}
	check(0x1.000004p+0, 0x1.0002p+0, -0x1.000204p+0)
	check(math.MaxFloat32, 2, -math.MaxFloat32)
	for i := 0; i < 200000; i++ {
		a, b := r32(), r32()
		c := r32()
		if i%3 == 0 { // cancel most of the product
			c = -a * b * (1 + float32(rng.Intn(3)-1)*0x1p-23)
		}
		check(a, b, c)
	}
}

func TestSIMDRelaxed(t *testing.T) {
	r, h := make([]uint64, 4), make([]uint64, 4)
	set32 := func(i int, a, b, c, d uint32) { r[i], h[i] = uint64(a)|uint64(b)<<32, uint64(c)|uint64(d)<<32 }
	f := func(x float32) uint32 { return math.Float32bits(x) }
	run := func(op uint16, b, c uint32) {
		t.Helper()
		if err := simdExec([]instr{{op: op, a: 3, b: b, c: c}}, nil, r, h, nil); err != nil {
			t.Fatal(err)
		}
	}
	nan := uint32(0x7fc00000)
	set32(0, nan, f(3e9), f(-3e9), f(-1.5))
	run(opI32x4RelaxedTruncF32x4S, 0, 0)
	if r[3] != 0x8000000080000000 || h[3] != 0xffffffff80000000 {
		t.Errorf("relaxed_trunc_f32x4_s: %#x %#x", h[3], r[3])
	}
	run(opI32x4RelaxedTruncF32x4U, 0, 0)
	if r[3] != 0xb2d05e0000000000 || h[3] != 0 {
		t.Errorf("relaxed_trunc_f32x4_u: %#x %#x", h[3], r[3])
	}
	r[0], h[0] = math.Float64bits(math.NaN()), math.Float64bits(-7.9)
	run(opI32x4RelaxedTruncF64x2SZero, 0, 0)
	if r[3] != 0xfffffff980000000 || h[3] != 0 {
		t.Errorf("relaxed_trunc_f64x2_s_zero: %#x %#x", h[3], r[3])
	}
	// minps/maxps: the second operand on NaN or equal zeros.
	set32(0, nan, 0, 0x80000000, f(1))
	set32(1, 0, nan|1, 0, f(2))
	run(opF32x4RelaxedMin, 0, 1)
	if r[3] != uint64(nan|1)<<32 || h[3] != uint64(f(1))<<32 {
		t.Errorf("f32x4.relaxed_min: %#x %#x", h[3], r[3])
	}
	run(opF32x4RelaxedMax, 0, 1)
	if r[3] != uint64(nan|1)<<32 || h[3] != uint64(f(2))<<32 {
		t.Errorf("f32x4.relaxed_max: %#x %#x", h[3], r[3])
	}
	// Ternary encoding: slots 2, 0, 1 for (a, b, c) of laneselect.
	r[0], h[0], r[1], h[1], r[2], h[2] = 0x1111, 0x2222, 0xff00, 0x00ff, 0xabcd, 0x1234
	run(opI8x16RelaxedLaneselect, 2|(1&0xfff)<<20, 0|(1>>12)<<20)
	if r[3] != 0xab11 || h[3] != 0x2234 {
		t.Errorf("laneselect: %#x %#x", h[3], r[3])
	}
	// pmaddubsw: a signed, b unsigned, saturating pair sums.
	r[0], h[0] = 0x7f7f8080, 0
	r[1], h[1] = 0xffff8181, 0
	run(opI16x8RelaxedDotI8x16I7x16S, 0, 1)
	if r[3] != 0x7fff8000 || h[3] != 0 {
		t.Errorf("relaxed_dot: %#x %#x", h[3], r[3])
	}
	set32(2, 1, 2, 3, 4)
	run(opI32x4RelaxedDotI8x16I7x16AddS, 0|(2&0xfff)<<20, 1|(2>>12)<<20)
	if r[3] != 2<<32|0 || h[3] != 0x400000003 { // lane 0: 1 + (-32768 + 32767)
		t.Errorf("relaxed_dot_add: %#x %#x", h[3], r[3])
	}
	// fused madd for f64.
	r[0], h[0] = math.Float64bits(0x1.00000004p+0), math.Float64bits(-0x1.00000004p+0)
	r[1], h[1] = math.Float64bits(0x1.000002p+0), math.Float64bits(0x1.000002p+0)
	r[2], h[2] = math.Float64bits(-0x1.00000204p+0), math.Float64bits(-0x1.00000204p+0)
	run(opF64x2RelaxedMadd, 0|(2&0xfff)<<20, 1|(2>>12)<<20)
	if math.Float64frombits(r[3]) != 0x1p-53 {
		t.Errorf("f64x2.relaxed_madd: %g", math.Float64frombits(r[3]))
	}
	run(opF64x2RelaxedNmadd, 0|(2&0xfff)<<20, 1|(2>>12)<<20)
	if math.Float64frombits(h[3]) != 0x1p-53 {
		t.Errorf("f64x2.relaxed_nmadd: %g", math.Float64frombits(h[3]))
	}
}

func TestSIMDMemoryBounds(t *testing.T) {
	mem := make([]byte, 64)
	for i := range mem {
		mem[i] = byte(i)
	}
	r, h := make([]uint64, 3), make([]uint64, 3)
	loads := []struct {
		op   uint16
		size uint64
	}{
		{opV128Load, 16}, {opV128Load8x8S, 8}, {opV128Load16x4U, 8}, {opV128Load32x2S, 8},
		{opV128Load8Splat, 1}, {opV128Load16Splat, 2}, {opV128Load32Splat, 4}, {opV128Load64Splat, 8},
		{opV128Load32Zero, 4}, {opV128Load64Zero, 8}, {opV128Store, 16},
	}
	for _, l := range loads {
		for _, c := range []struct {
			addr, off uint32
		}{{0, 0}, {0, uint32(64 - l.size)}, {uint32(64 - l.size), 0}, {uint32(65 - l.size), 0}, {0, uint32(65 - l.size)},
			{0xffffffff, 0xffffffff}, {0xffffffff, 1}, {1, 0xffffffff}, {0xfffffff0, 0x10}} {
			r[0] = uint64(c.addr)
			err := simdExec([]instr{{op: l.op, a: 1, b: 0, c: c.off}}, nil, r, h, mem)
			oob := uint64(c.addr)+uint64(c.off)+l.size > 64
			var tr *Trap
			if oob != (err != nil) || (err != nil && (!errors.As(err, &tr) || tr.Code != TrapMemoryOutOfBounds)) {
				t.Errorf("%s addr %#x off %#x: err %v, want trap %v", simdOpNames[l.op-opSIMDBase], c.addr, c.off, err, oob)
			}
		}
	}
	// lanes: load (ext prefix holds the offset) and store.
	for lane := uint32(0); lane < 2; lane++ {
		for _, off := range []uint32{56, 57, 0xffffffff} {
			r[0], r[1], h[1] = 0, 0x1111, 0x2222
			err := simdExec([]instr{{op: opSIMDExt, a: off}, {op: opV128Load64Lane, a: 2, b: 0 | lane<<24, c: 1}}, nil, r, h, mem)
			if (off+8 > 64 || off == 0xffffffff) != (err != nil) {
				t.Errorf("load64_lane off %#x: %v", off, err)
			}
			if err == nil {
				want := binary.LittleEndian.Uint64(mem[off:])
				if lane == 0 && (r[2] != want || h[2] != 0x2222) || lane == 1 && (h[2] != want || r[2] != 0x1111) {
					t.Errorf("load64_lane %d: %#x %#x", lane, h[2], r[2])
				}
			}
			soff := off - 49 // 7, 8, 0xffffffce
			err = simdExec([]instr{{op: opV128Store8Lane, a: 1, b: 0 | 15<<24, c: soff}}, nil, r, h, mem)
			if (uint64(soff) >= 64) != (err != nil) {
				t.Errorf("store8_lane off %#x: %v", soff, err)
			}
		}
	}
}

func TestSIMDShuffleConst(t *testing.T) {
	r, h := make([]uint64, 3), make([]uint64, 3)
	r[0], h[0] = 0x0706050403020100, 0x0f0e0d0c0b0a0908
	r[1], h[1] = 0x1716151413121110, 0x1f1e1d1c1b1a1918
	lanes := [16]byte{31, 0, 16, 15, 1, 2, 30, 29, 3, 4, 5, 6, 7, 8, 9, 17}
	var w [3]uint32
	for i, l := range lanes {
		w[i/6] |= uint32(l) << (5 * (i % 6))
	}
	code := []instr{{op: opI8x16Shuffle, a: 0, b: 0, c: 1}, {op: opSIMDExt, a: w[0], b: w[1], c: w[2]}}
	if err := simdExec(code, nil, r, h, nil); err != nil {
		t.Fatal(err)
	}
	var got [16]byte
	binary.LittleEndian.PutUint64(got[:], r[0])
	binary.LittleEndian.PutUint64(got[8:], h[0])
	if got != lanes {
		t.Fatalf("shuffle: %v, want %v", got, lanes)
	}
	pool := []uint32{9, 1, 2, 3, 4, 5}
	if err := simdExec([]instr{{op: opV128Const, a: 2, b: 2}}, pool, r, h, nil); err != nil {
		t.Fatal(err)
	}
	if r[2] != 3<<32|2 || h[2] != 5<<32|4 {
		t.Fatalf("const: %#x %#x", h[2], r[2])
	}
}

func TestSIMDShapeTable(t *testing.T) {
	n := 0
	for sub, s := range simdShape {
		if s == 0 {
			continue
		}
		n++
		if simdOpNames[sub] == "" {
			t.Errorf("sub-opcode %#x has no name", sub)
		}
	}
	if n != 236+20 {
		t.Errorf("%d SIMD instructions, want 256", n)
	}
	for k, sub := range []uint32{0x6b, 0x6c, 0x6d, 0x8b, 0x8c, 0x8d, 0xab, 0xac, 0xad, 0xcb, 0xcc, 0xcd} {
		if simdShape[sub] != shShift || simdShiftIndex(sub) != uint16(k) {
			t.Errorf("shift %#x: index %d, want %d", sub, simdShiftIndex(sub), k)
		}
	}
	in := instr{b: 5 | (0xabcde&0xfff)<<20, c: 7 | (0xabcde>>12)<<20}
	if s1, s2, s3 := simdTernarySlots(&in); s1 != 5 || s2 != 7 || s3 != 0xabcde {
		t.Errorf("ternary slots: %d %d %#x", s1, s2, s3)
	}
}
