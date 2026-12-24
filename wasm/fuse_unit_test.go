package wasm

import (
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
	"strings"
	"testing"
)

// TestClassifyShuffle checks every specialised shuffle form against the
// generic shuffle on structured and random lane patterns.
func TestClassifyShuffle(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	var pats [][16]byte
	add := func(l [16]byte) { pats = append(pats, l) }
	for s := 0; s <= 16; s++ {
		var l [16]byte
		for i := range l {
			l[i] = byte(s + i)
		}
		add(l)
	}
	for n := 0; n < 4000; n++ {
		var l [16]byte
		switch n % 5 {
		case 0: // 32-bit lanes
			for i := 0; i < 4; i++ {
				k := byte(rng.Intn(8)) * 4
				for j := byte(0); j < 4; j++ {
					l[4*i+int(j)] = k + j
				}
			}
		case 1: // 64-bit lanes
			for i := 0; i < 2; i++ {
				k := byte(rng.Intn(4)) * 8
				for j := byte(0); j < 8; j++ {
					l[8*i+int(j)] = k + j
				}
			}
		case 2: // byte splat
			v := byte(rng.Intn(32))
			for i := range l {
				l[i] = v
			}
		case 3: // nearly 32-bit lanes (one byte off)
			for i := 0; i < 4; i++ {
				k := byte(rng.Intn(8)) * 4
				for j := byte(0); j < 4; j++ {
					l[4*i+int(j)] = k + j
				}
			}
			l[rng.Intn(16)] = byte(rng.Intn(32))
		default:
			for i := range l {
				l[i] = byte(rng.Intn(32))
			}
		}
		add(l)
	}
	classes := map[uint16]int{}
	for _, l := range pats {
		var w [3]uint32
		for i, v := range l {
			w[i/6] |= uint32(v) << (5 * (i % 6))
		}
		ext := instr{op: opSIMDExt, a: w[0], b: w[1], c: w[2]}
		x0, x1 := rng.Uint64(), rng.Uint64()
		y0, y1 := rng.Uint64(), rng.Uint64()
		wl, wh := shuffle(&ext, x0, x1, y0, y1)
		op, d := classifyShuffle(l[:])
		classes[op]++
		var gl, gh uint64
		switch op {
		case 0:
			continue
		case opMovV128:
			gl, gh = x0, x1
			if d == 1 {
				gl, gh = y0, y1
			}
		case opShuf32:
			gl, gh = shuf32(x0, x1, y0, y1, d)
		case opShuf64:
			gl, gh = shuf64(x0, x1, y0, y1, d)
		case opShufAlign:
			gl, gh = shufAlign(x0, x1, y0, y1, d)
		case opShufSplat8:
			gl, gh = shufSplat8(x0, x1, y0, y1, d)
		default:
			t.Fatalf("%v: bad class %d", l, op)
		}
		if gl != wl || gh != wh {
			t.Fatalf("%v: class %s d=%#x: got %#x %#x, want %#x %#x", l, opName(op), d, gl, gh, wl, wh)
		}
	}
	for _, op := range []uint16{opMovV128, opShuf32, opShuf64, opShufAlign, opShufSplat8, 0} {
		if classes[op] == 0 {
			t.Errorf("class %d never seen", op)
		}
	}
}

func TestDotI16(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	for n := 0; n < 10000; n++ {
		x, y := rng.Uint64(), rng.Uint64()
		if n < 4 {
			x = [4]uint64{0x8000800080008000, 0x7fff7fff7fff7fff, 0x80007fff80007fff, 0}[n]
			y = x
		}
		xs, ys := to16(x, 0), to16(y, 0)
		want := uint64(uint32(int32(int16(xs[0]))*int32(int16(ys[0]))+int32(int16(xs[1]))*int32(int16(ys[1])))) |
			uint64(uint32(int32(int16(xs[2]))*int32(int16(ys[2]))+int32(int16(xs[3]))*int32(int16(ys[3]))))<<32
		if got := dotI16H(x, y); got != want {
			t.Fatalf("dot(%#x, %#x) = %#x, want %#x", x, y, got, want)
		}
	}
}

// TestFuseStat prints the static IR opcode histogram of the modules in
// $WASM_FUSESTAT (comma-separated paths), with and without fusion.
func TestFuseStat(t *testing.T) {
	paths := os.Getenv("WASM_FUSESTAT")
	if paths == "" {
		t.Skip("WASM_FUSESTAT not set")
	}
	for _, path := range strings.Split(paths, ",") {
		bin, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, plain := range []bool{true, false} {
			m, err := CompileFeatures(bin, FeaturesChromium156)
			if err != nil {
				t.Fatal(err)
			}
			m.plainIR = plain
			counts := map[string]int{}
			total := 0
			for i := range m.compiled {
				cf, err := m.compile(uint32(i))
				if err != nil {
					continue
				}
				for _, in := range cf.code {
					counts[opName(in.op)]++
					total++
				}
			}
			type kv struct {
				k string
				v int
			}
			var s []kv
			for k, v := range counts {
				s = append(s, kv{k, v})
			}
			sort.Slice(s, func(i, j int) bool { return s[i].v > s[j].v })
			fmt.Printf("== %s plain=%v total %d\n", path, plain, total)
			for i, e := range s {
				if i >= 40 {
					break
				}
				fmt.Printf("%8d %s\n", e.v, e.k)
			}
		}
	}
}

// TestNearestInline checks fast's call-free f32/f64.nearest against
// math.RoundToEven (with NaNs quieted) on special and random bit patterns.
func TestNearestInline(t *testing.T) {
	bin := fuSeedModule(1,
		fuSeedFunc{params: []byte{genF64}, results: []byte{genF64}, body: (&fuAsm{}).get(0).o(0x9e)},
		fuSeedFunc{params: []byte{genF32}, results: []byte{genF32}, body: (&fuAsm{}).get(0).o(0x90)})
	m, err := Compile(bin)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(Config{})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	f64, f32 := inst.Export("f0").(*Func), inst.Export("f1").(*Func)
	rng := rand.New(rand.NewSource(2))
	var in64 []uint64
	for _, f := range []float64{0, 0.5, 1.5, 2.5, -0.5, -1.5, 0.49999999999999994, 4503599627370495.5, 4503599627370496, 1e300, math.Inf(1), math.Inf(-1), math.SmallestNonzeroFloat64, -3.5} {
		in64 = append(in64, math.Float64bits(f), math.Float64bits(-f))
	}
	in64 = append(in64, 0x7ff0000000000001, 0xfff8000000000123, 0x7ff8000000000000)
	for e := uint64(1000); e < 1080; e++ {
		for i := 0; i < 50; i++ {
			in64 = append(in64, e<<52|rng.Uint64()&(1<<52-1)|uint64(rng.Intn(2))<<63)
		}
	}
	for i := 0; i < 20000; i++ {
		in64 = append(in64, rng.Uint64())
	}
	for _, b := range in64 {
		r, err := f64.Call(Value{Type: F64, Bits: b})
		if err != nil {
			t.Fatal(err)
		}
		if want := math.Float64bits(quiet64(math.RoundToEven(math.Float64frombits(b)))); r[0].Bits != want {
			t.Fatalf("f64.nearest(%#x) = %#x, want %#x", b, r[0].Bits, want)
		}
		b32 := uint32(b)
		if i := b >> 40 & 3; i == 0 {
			b32 = uint32(b>>32)&0x807fffff | uint32(100+b>>34&63)<<23
		}
		r, err = f32.Call(Value{Type: F32, Bits: uint64(b32)})
		if err != nil {
			t.Fatal(err)
		}
		x := math.Float32frombits(b32)
		if want := uint64(math.Float32bits(quiet32(float32(math.RoundToEven(float64(x)))))); r[0].Bits != want {
			t.Fatalf("f32.nearest(%#x) = %#x, want %#x", b32, r[0].Bits, want)
		}
	}
}
