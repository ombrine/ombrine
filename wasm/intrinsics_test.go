package wasm

// Tests of the intrinsics (intrinsics.go): the recognised functions run
// interpreted (Module.plainIR) and as Go must leave identical memory and
// errors for any arguments and memory contents; the sums match the
// recorded variants; a one-byte change of a body disables the match.
//
// The bodies below are OpenSSL 3.3.2's AES_encrypt (crypto/aes/aes_core.c,
// Copyright 2002-2022 The OpenSSL Project Authors; based on the public
// domain rijndael-alg-fst.c) and gcm_ghash_4bit (crypto/modes/gcm128.c,
// Copyright 2010-2024 The OpenSSL Project Authors), Apache License 2.0, as
// compiled by Emscripten in our own libdave build. Discord's production
// module differs only in the table addresses (intrProdVariant rebuilds
// it). No table data is included: the tests fill memory at random.

import (
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"testing"
)

const intrAESBody = "" +
	"200228020c200028000c22032003411078734180fe8378714108762003410878" +
	"737321072002280208200028000822032003411078734180fe83787141087620" +
	"03410878737321082002280204200028000422032003411078734180fe837871" +
	"4108762003410878737321092002280200200028000022002000411078734180" +
	"fe837871410876200041087873732104200222002802f001410175220b210a03" +
	"40200028021c200841ff017141027441d0960a6a280200200941067641fc0771" +
	"41d08e0a6a2802002004410e7641fc077141d0a60a6a280200200741167641fc" +
	"077141d09e0a6a2802007373737321032000280218200941ff017141027441d0" +
	"960a6a280200200441067641fc077141d08e0a6a2802002007410e7641fc0771" +
	"41d0a60a6a280200200841167641fc077141d09e0a6a28020073737373210520" +
	"00280214200441ff017141027441d0960a6a280200200741067641fc077141d0" +
	"8e0a6a2802002008410e7641fc077141d0a60a6a280200200941167641fc0771" +
	"41d09e0a6a2802007373737321062000280210200741ff017141027441d0960a" +
	"6a280200200841067641fc077141d08e0a6a2802002009410e7641fc077141d0" +
	"a60a6a280200200441167641fc077141d09e0a6a280200737373732104200a41" +
	"016b220a0440200028022c200541ff017141027441d0960a6a28020020064106" +
	"7641fc077141d08e0a6a2802002004410e7641fc077141d0a60a6a2802002003" +
	"41167641fc077141d09e0a6a2802007373737321072000280228200641ff0171" +
	"41027441d0960a6a280200200441067641fc077141d08e0a6a2802002003410e" +
	"7641fc077141d0a60a6a280200200541167641fc077141d09e0a6a2802007373" +
	"737321082000280224200441ff017141027441d0960a6a280200200341067641" +
	"fc077141d08e0a6a2802002005410e7641fc077141d0a60a6a28020020064116" +
	"7641fc077141d09e0a6a2802007373737321092000280220200341ff01714102" +
	"7441d0960a6a280200200541067641fc077141d08e0a6a2802002006410e7641" +
	"fc077141d0a60a6a280200200441167641fc077141d09e0a6a28020073737373" +
	"2104200041206a21000c010b0b20012002200b4105746a2200280200200341ff" +
	"017141027441d0a60a6a2d00002006410e7641fc077141d0960a6a2d00024110" +
	"74200441167641fc077141d08e0a6a2d000341187472200541067641fc077141" +
	"d09e0a6a2d000141087472727322022002411078734180fe8378714108762002" +
	"4108787336000020012000280204200441ff017141027441d0a60a6a2d000020" +
	"05410e7641fc077141d0960a6a2d0002411074200641167641fc077141d08e0a" +
	"6a2d000341187472200341067641fc077141d09e0a6a2d000141087472727322" +
	"022002411078734180fe83787141087620024108787336000420012000280208" +
	"200641ff017141027441d0a60a6a2d00002003410e7641fc077141d0960a6a2d" +
	"0002411074200541167641fc077141d08e0a6a2d000341187472200441067641" +
	"fc077141d09e0a6a2d000141087472727322022002411078734180fe83787141" +
	"08762002410878733600082001200028020c200541ff017141027441d0a60a6a" +
	"2d00002004410e7641fc077141d0960a6a2d0002411074200341167641fc0771" +
	"41d08e0a6a2d000341187472200641067641fc077141d09e0a6a2d0001410874" +
	"72727322002000411078734180fe83787141087620004108787336000c0b"

const intrGHASHBody = "" +
	"20002d000f21080340200120022d000f200841ff0171732209410f714104746a" +
	"2208290308210720082903002104410f21080340200120094170716a22092903" +
	"0020044204888522052007a7410f714102744190db116a350200422086852106" +
	"20092903082004423c862007420488848521042008044020012002200841016b" +
	"22086a2d0000200020086a2d0000732209410f714104746a220a290308200542" +
	"3c86200442048884852107200a2903002006420488852004a7410f7141027441" +
	"90db116a3502004220868521040c010b0b200020053c000720002004a722083a" +
	"000f200020044208883c000e200020044210883c000d200020044218883c000c" +
	"200020044220883c000b200020044228883c000a200020044230883c00092000" +
	"20044238883c0008200020054208883c0006200020054210883c000520002005" +
	"4218883c0004200020064220883c0003200020064228883c0002200020064230" +
	"883c0001200020064238883c0000200241106a2102200341106b22030d000b0b"

const (
	intrAESTe   = 165712 // AES tables of our build
	intrGHRem   = 290192 // rem_4bit of our build
	intrAESTeP  = 166592 // Discord production
	intrGHRemP  = 291072
	intrMinPage = 5 // memory that holds both variants' tables
)

func intrMustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// intrLEB is the signed LEB128 encoding of v.
func intrLEB(v int32) []byte { return genS32(nil, v) }

// intrSubst replaces the i32.const operands old[i] by new[i] (same LEB
// length).
func intrSubst(tb testing.TB, body []byte, old, new []int32) []byte {
	out := append([]byte(nil), body...)
	for i := range old {
		a := append([]byte{0x41}, intrLEB(old[i])...)
		b := append([]byte{0x41}, intrLEB(new[i])...)
		if len(a) != len(b) {
			tb.Fatalf("LEB lengths differ for %d -> %d", old[i], new[i])
		}
		n := 0
		for j := 0; j+len(a) <= len(out); j++ {
			if string(out[j:j+len(a)]) == string(a) {
				copy(out[j:], b)
				n++
			}
		}
		if n == 0 {
			tb.Fatalf("constant %d not found", old[i])
		}
	}
	return out
}

// intrVariant is one recognised pair of bodies.
type intrVariant struct {
	name      string
	aes, gh   []byte
	te, rem   uint32
	aesSum    string
	ghashSum  string
	aesName   string
	ghashName string
}

func intrVariants(tb testing.TB) []intrVariant {
	aes, gh := intrMustHex(intrAESBody), intrMustHex(intrGHASHBody)
	tes := []int32{intrAESTe, intrAESTe + 1024, intrAESTe + 2048, intrAESTe + 3072}
	tesP := []int32{intrAESTeP, intrAESTeP + 1024, intrAESTeP + 2048, intrAESTeP + 3072}
	return []intrVariant{
		{"libdave", aes, gh, intrAESTe, intrGHRem, sumAESOurs, sumGHASHOurs,
			"AES_encrypt (libdave build)", "gcm_ghash_4bit (libdave build)"},
		{"production", intrSubst(tb, aes, tes, tesP), intrSubst(tb, gh, []int32{intrGHRem}, []int32{intrGHRemP}),
			intrAESTeP, intrGHRemP, sumAESProd, sumGHASHProd,
			"AES_encrypt (Discord production)", "gcm_ghash_4bit (Discord production)"},
	}
}

// intrModule builds a module with the two bodies (functions 0 and 1),
// exported callers "aes" and "ghash" (intrinsics run only for calls from
// Wasm), "aesloop" (benchmark) and an exported memory of pages pages.
func intrModule(aes, gh []byte, pages uint32) []byte {
	out := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	out = genSection(out, 1, []byte{2, 0x60, 3, 0x7f, 0x7f, 0x7f, 0, 0x60, 4, 0x7f, 0x7f, 0x7f, 0x7f, 0})
	out = genSection(out, 3, []byte{5, 0, 1, 0, 1, 1})
	out = genSection(out, 5, genLimits([]byte{1}, pages, pages+1, true))
	var e []byte
	e = append(genName(append(e, 4), "aes"), 0, 2)
	e = append(genName(e, "ghash"), 0, 3)
	e = append(genName(e, "aesloop"), 0, 4)
	e = append(genName(e, "mem"), 2, 0)
	out = genSection(out, 7, e)
	bodies := [][]byte{
		append([]byte{1, 9, 0x7f}, aes...),
		append([]byte{2, 4, 0x7e, 3, 0x7f}, gh...),
		{0, 0x20, 0, 0x20, 1, 0x20, 2, 0x10, 0, 0x0b},
		{0, 0x20, 0, 0x20, 1, 0x20, 2, 0x20, 3, 0x10, 1, 0x0b},
		// aesloop(in, out, key, n): n calls (n >= 1).
		{0, 0x03, 0x40, 0x20, 0, 0x20, 1, 0x20, 2, 0x10, 0, 0x20, 3, 0x41, 1, 0x6b, 0x22, 3, 0x0d, 0, 0x0b, 0x0b},
	}
	c := []byte{5}
	for _, b := range bodies {
		c = genU32(c, uint32(len(b)))
		c = append(c, b...)
	}
	return genSection(out, 10, c)
}

func TestIntrinsicSums(t *testing.T) {
	for _, v := range intrVariants(t) {
		m, err := CompileFeatures(intrModule(v.aes, v.gh, intrMinPage), fzFeatures)
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range []string{v.aesSum, v.ghashSum} {
			code := &m.raw.CodeSection[i]
			got := intrinsicSum(&m.raw.TypeSection[m.raw.FunctionSection[i]], code.LocalTypes, code.Body)
			if hex.EncodeToString(got[:]) != want {
				t.Errorf("%s function %d: sum %x, want %s", v.name, i, got, want)
			}
		}
		if !intrinsicsOn {
			continue
		}
		for i, want := range []string{v.aesName, v.ghashName} {
			k := matchIntrinsicEntry(m, uint32(i))
			if k == nil || k.name != want {
				t.Errorf("%s function %d: matched %v, want %s", v.name, i, k, want)
			}
		}
		if matchIntrinsicEntry(m, 2) != nil || matchIntrinsicEntry(m, 3) != nil {
			t.Errorf("%s: a caller matched", v.name)
		}
	}
}

// TestIntrinsicsOneByte: any one-byte change of a body, or of the locals,
// disables the match.
func TestIntrinsicsOneByte(t *testing.T) {
	if !intrinsicsOn {
		t.Skip("WASM_NO_INTRINSICS set")
	}
	r := rand.New(rand.NewPCG(1, 2))
	for _, v := range intrVariants(t) {
		for fi, body := range [][]byte{v.aes, v.gh} {
			checked := 0
			for n := 0; n < 400; n++ {
				b := append([]byte(nil), body...)
				i := r.IntN(len(b))
				if n < len(b) && n < 64 {
					i = n // the first bytes: locals use, early constants
				}
				b[i] ^= byte(1 + r.IntN(255))
				bins := [][]byte{intrModule(v.aes, b, intrMinPage), intrModule(b, v.gh, intrMinPage)}
				m, err := CompileFeatures(bins[1-fi], fzFeatures)
				if err != nil {
					continue // no longer valid
				}
				checked++
				if k := matchIntrinsicEntry(m, uint32(fi)); k != nil {
					t.Fatalf("%s function %d with byte %d changed still matches %s", v.name, fi, i, k.name)
				}
			}
			if checked < 20 {
				t.Fatalf("%s function %d: only %d valid mutants", v.name, fi, checked)
			}
		}
		// One more local.
		aes := append([]byte(nil), v.aes...)
		bin := intrModule(aes, v.gh, intrMinPage)
		m, err := CompileFeatures(bin, fzFeatures)
		if err != nil {
			t.Fatal(err)
		}
		if matchIntrinsicEntry(m, 0) == nil {
			t.Fatalf("%s: unmodified AES does not match", v.name)
		}
		bin2 := intrModuleLocals(v.aes, v.gh)
		m2, err := CompileFeatures(bin2, fzFeatures)
		if err != nil {
			t.Fatal(err)
		}
		if matchIntrinsicEntry(m2, 0) != nil || matchIntrinsicEntry(m2, 1) != nil {
			t.Fatalf("%s: match with changed locals", v.name)
		}
	}
}

// intrModuleLocals is intrModule with one extra local in each body.
func intrModuleLocals(aes, gh []byte) []byte {
	out := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	out = genSection(out, 1, []byte{2, 0x60, 3, 0x7f, 0x7f, 0x7f, 0, 0x60, 4, 0x7f, 0x7f, 0x7f, 0x7f, 0})
	out = genSection(out, 3, []byte{4, 0, 1, 0, 1})
	out = genSection(out, 5, genLimits([]byte{1}, intrMinPage, intrMinPage+1, true))
	var e []byte
	e = append(genName(append(e, 3), "aes"), 0, 2)
	e = append(genName(e, "ghash"), 0, 3)
	e = append(genName(e, "mem"), 2, 0)
	out = genSection(out, 7, e)
	bodies := [][]byte{
		append([]byte{1, 10, 0x7f}, aes...),
		append([]byte{2, 4, 0x7e, 4, 0x7f}, gh...),
		{0, 0x20, 0, 0x20, 1, 0x20, 2, 0x10, 0, 0x0b},
		{0, 0x20, 0, 0x20, 1, 0x20, 2, 0x20, 3, 0x10, 1, 0x0b},
	}
	c := []byte{4}
	for _, b := range bodies {
		c = genU32(c, uint32(len(b)))
		c = append(c, b...)
	}
	return genSection(out, 10, c)
}

// ---- differential ----

type intrSide struct {
	inst *Instance
	aes  *Func
	gh   *Func
	mem  *Memory
}

func intrInstantiate(tb testing.TB, bin []byte, plain bool) *intrSide {
	m, err := CompileFeatures(bin, fzFeatures)
	if err != nil {
		tb.Fatal(err)
	}
	m.plainIR = plain
	polls := 0
	s := NewStore(Config{Poll: func() error {
		polls++
		if polls > 1<<20 {
			return errFzBudget
		}
		return nil
	}})
	inst, err := s.Instantiate(m, nil)
	if err != nil {
		tb.Fatal(err)
	}
	return &intrSide{inst, inst.Export("aes").(*Func), inst.Export("ghash").(*Func), inst.Memory()}
}

// intrCall is one call: fill memory from seed, set rounds at key+240 (if
// in range), call.
type intrCall struct {
	ghash  bool
	args   []uint32
	rounds uint32
}

// intrPtr picks an address in a memory of size bytes: anywhere, near the
// end, beyond it, near 2^32, or near another pointer (aliasing).
func intrPtr(r *rand.Rand, size uint32, near []uint32) uint32 {
	switch r.IntN(10) {
	case 0, 1, 2:
		return r.Uint32N(size)
	case 3:
		return size - r.Uint32N(300)
	case 4:
		return size + r.Uint32N(64)
	case 5:
		return 0xffffffff - r.Uint32N(300)
	case 6:
		return r.Uint32()
	case 7:
		if len(near) > 0 {
			return near[r.IntN(len(near))] + r.Uint32N(48) - 24
		}
	case 8:
		return r.Uint32N(4096)
	}
	return r.Uint32N(size-512) &^ 15
}

func intrRandCall(r *rand.Rand, size uint32, ghash bool) intrCall {
	c := intrCall{ghash: ghash}
	var ps []uint32
	for i := 0; i < 3; i++ {
		ps = append(ps, intrPtr(r, size, ps))
	}
	if c.ghash {
		var l uint32
		switch r.IntN(8) {
		case 0, 1, 2, 3:
			l = 16 * (1 + r.Uint32N(64))
		case 4:
			l = 16 * (1 + r.Uint32N(600))
		case 5:
			l = []uint32{0, 8, 17, 15, 0xfffffff0, 0x80000000}[r.IntN(6)]
		case 6:
			l = (size - ps[2]) &^ 15 // to the end of memory
		default:
			l = r.Uint32N(2048)
		}
		ps = append(ps, l)
	}
	c.args = ps
	c.rounds = []uint32{10, 12, 14, 10, 12, 14, 2, 3, 1, 0, 0xffffffff, 0xfffffffe, 0x80000000, 40, 200}[r.IntN(15)]
	if r.IntN(8) == 0 {
		c.rounds = r.Uint32()
	}
	return c
}

// intrDiff runs calls on the intrinsic and the interpreted instance of bin
// (memory filled from seed first) and compares errors and memory.
func intrDiff(tb testing.TB, bin []byte, seed uint64, calls []intrCall) (native int) {
	a, b := intrInstantiate(tb, bin, false), intrInstantiate(tb, bin, true)
	ma, mb := a.mem.Bytes(), b.mem.Bytes()
	fill := rand.New(rand.NewPCG(seed, seed^0x5eed))
	for i := 0; i+8 <= len(ma); i += 8 {
		v := fill.Uint64()
		for k := 0; k < 8; k++ {
			ma[i+k] = byte(v >> (8 * k))
		}
	}
	copy(mb, ma)
	for ci, c := range calls {
		if !c.ghash {
			if k := uint64(c.args[2]) + 240; k+4 <= uint64(len(ma)) {
				for j := 0; j < 4; j++ {
					ma[k+uint64(j)] = byte(c.rounds >> (8 * j))
					mb[k+uint64(j)] = byte(c.rounds >> (8 * j))
				}
			}
		}
		args := make([]Value, len(c.args))
		for i, v := range c.args {
			args[i] = ValueI32(int32(v))
		}
		fa, fb := a.aes, b.aes
		if c.ghash {
			fa, fb = a.gh, b.gh
		}
		before := intrinsicRuns.Load()
		_, errA := fa.Call(args...)
		native += int(intrinsicRuns.Load() - before)
		_, errB := fb.Call(args...)
		ctx := fmt.Sprintf("call %d ghash=%v args %#x rounds %#x", ci, c.ghash, c.args, c.rounds)
		if ka, kb := fuseErrKey(errA), fuseErrKey(errB); ka != kb {
			tb.Fatalf("%s: intrinsic %s, interpreted %s", ctx, ka, kb)
		}
		if fuseCut(errA) {
			return native
		}
		if string(ma) != string(mb) {
			for j := range ma {
				if ma[j] != mb[j] {
					tb.Fatalf("%s: memory differs at %#x: intrinsic %x, interpreted %x", ctx, j, ma[j:min(j+16, len(ma))], mb[j:min(j+16, len(mb))])
				}
			}
		}
	}
	return native
}

func TestIntrinsicsDiff(t *testing.T) {
	defer fzHook(t)()
	n := 100
	if testing.Short() {
		n = 25
	}
	for vi, v := range intrVariants(t) {
		total, native := 0, 0
		for _, pages := range []uint32{intrMinPage, 3, 1} {
			bin := intrModule(v.aes, v.gh, pages)
			size := pages * PageSize
			r := rand.New(rand.NewPCG(uint64(vi), uint64(pages)))
			for k := 0; k < n; k++ {
				var calls []intrCall
				for j := 0; j < 1+r.IntN(4); j++ {
					c := intrRandCall(r, size, r.IntN(2) == 0)
					// Mostly in-range cases, so the Go code runs.
					if r.IntN(3) != 0 {
						c.args[0], c.args[1] = r.Uint32N(size-300), r.Uint32N(size-300)
						if c.ghash {
							c.args[2] = r.Uint32N(size - 300)
							c.args[3] = min(c.args[3], (size-c.args[2])&^15)
						} else {
							c.args[2] = r.Uint32N(size - 300)
							c.rounds = []uint32{10, 12, 14, 2, 3}[r.IntN(5)]
						}
					}
					calls = append(calls, c)
				}
				native += intrDiff(t, bin, uint64(k), calls)
				total += len(calls)
			}
		}
		t.Logf("%s: %d calls, %d run by intrinsics", v.name, total, native)
		if intrinsicsOn && native < total/10 {
			t.Fatalf("%s: only %d of %d calls ran natively", v.name, native, total)
		}
	}
}

func FuzzIntrinsics(f *testing.F) {
	for i := 0; i < 8; i++ {
		f.Add(uint64(i), uint8(i), []byte{byte(i), 1, 2, 3, 4, 5, 6, 7})
	}
	vs := intrVariants(f)
	f.Fuzz(func(t *testing.T, seed uint64, shape uint8, data []byte) {
		defer fzHook(t)()
		v := vs[int(shape)%len(vs)]
		pages := []uint32{intrMinPage, intrMinPage, 3, 6, 1}[int(shape>>1)%5]
		size := pages * PageSize
		r := rand.New(rand.NewPCG(seed, uint64(len(data))))
		var calls []intrCall
		for i := 0; i+1 < len(data) && len(calls) < 6; i += 2 {
			c := intrRandCall(r, size, data[i]&1 != 0)
			if data[i]&2 != 0 {
				c.args[2] = r.Uint32N(size)
			}
			if !c.ghash && data[i]&4 != 0 {
				c.rounds = uint32(data[i+1])
			}
			if c.ghash && data[i]&4 != 0 {
				c.args[3] = uint32(data[i+1]) * 16
			}
			calls = append(calls, c)
		}
		intrDiff(t, intrModule(v.aes, v.gh, pages), seed, calls)
	})
}

// BenchmarkIntrinsics compares AES_encrypt (1024 blocks) and gcm_ghash_4bit
// (16 KiB) run by the intrinsics and interpreted.
func BenchmarkIntrinsics(b *testing.B) {
	v := intrVariants(b)[0]
	bin := intrModule(v.aes, v.gh, intrMinPage)
	for _, plain := range []bool{false, true} {
		sd := intrInstantiate(b, bin, plain)
		m := sd.mem.Bytes()
		for i := range m {
			m[i] = byte(i * 7)
		}
		m[1000+240] = 10 // rounds
		m[1000+241], m[1000+242], m[1000+243] = 0, 0, 0
		name := "native"
		if plain {
			name = "interp"
		}
		loop := sd.inst.Export("aesloop").(*Func)
		b.Run("aes1k/"+name, func(b *testing.B) {
			args := []Value{ValueI32(64), ValueI32(128), ValueI32(1000), ValueI32(1024)}
			for i := 0; i < b.N; i++ {
				if _, err := loop.Call(args...); err != nil {
					b.Fatal(err)
				}
			}
			b.SetBytes(16 * 1024)
		})
		b.Run("ghash16k/"+name, func(b *testing.B) {
			args := []Value{ValueI32(64), ValueI32(2048), ValueI32(4096), ValueI32(16384)}
			for i := 0; i < b.N; i++ {
				if _, err := sd.gh.Call(args...); err != nil {
					b.Fatal(err)
				}
			}
			b.SetBytes(16384)
		})
	}
}
