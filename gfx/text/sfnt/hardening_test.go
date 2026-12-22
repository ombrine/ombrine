package sfnt

import (
	"errors"
	"runtime"
	"testing"
	"time"
)

// Regression tests for issues found in review: each builds a small hostile
// font and checks that it fails (or succeeds) cheaply and without panic.

func hBase(n int) map[string][]byte {
	return map[string][]byte{"head": headTable(1000, false), "hhea": hheaTable(n), "maxp": maxpTable(n), "hmtx": make([]byte, 4*n)}
}

func int5(v int) []byte { return cat([]byte{29}, be32s(v)) }

// hCFF1 is a CFF font with one charstring.
func hCFF1(cs []byte) []byte {
	hdr := []byte{1, 0, 4, 1}
	name := []byte{0, 1, 1, 1, 2, 'A'}
	csOff := len(hdr) + len(name) + (2 + 1 + 2 + 6) + 2 + 2
	top := cat(int5(csOff), []byte{17})
	topIdx := cat([]byte{0, 1, 1, 1, byte(1 + len(top))}, top)
	csIdx := cat([]byte{0, 1, 4}, be32s(1, 1+len(cs)), cs)
	tabs := hBase(1)
	tabs["CFF "] = cat(hdr, name, topIdx, []byte{0, 0}, []byte{0, 0}, csIdx)
	return buildFont(0x4F54544F, tabs)
}

// hCFF2 is a CFF2 font whose nFD Font DICTs all name the same Private DICT
// priv, with an optional ItemVariationStore body.
func hCFF2(css [][]byte, nFD int, priv, vstore []byte) []byte {
	const topLen = 6 + 7 + 6
	hdr := cat([]byte{2, 0, 5}, be16s(topLen))
	gsubr := be32s(0)
	offs := []int{1}
	var csd []byte
	for _, c := range css {
		csd = append(csd, c...)
		offs = append(offs, 1+len(csd))
	}
	csIdx := cat(be32s(len(css)), []byte{4}, be32s(offs...), csd)
	csOff := len(hdr) + topLen + len(gsubr)
	fdaOff := csOff + len(csIdx)
	fdaLen := 4 + 1 + 4*(nFD+1) + 11*nFD
	privOff := fdaOff + fdaLen
	vsOff := privOff + len(priv)
	fdo := []int{1}
	var fdd []byte
	for i := 0; i < nFD; i++ {
		fdd = append(fdd, cat(int5(len(priv)), int5(privOff), []byte{18})...)
		fdo = append(fdo, 1+len(fdd))
	}
	fda := cat(be32s(nFD), []byte{4}, be32s(fdo...), fdd)
	if vstore == nil {
		vsOff = 0
	}
	top := cat(int5(csOff), []byte{17}, int5(fdaOff), []byte{12, 36}, int5(vsOff), []byte{24})
	t := cat(hdr, top, gsubr, csIdx, fda, priv)
	if vstore != nil {
		t = cat(t, be16s(len(vstore)), vstore)
	}
	tabs := hBase(len(css))
	tabs["CFF2"] = t
	return buildFont(0x4F54544F, tabs)
}

// hIVS is an ItemVariationStore with nData offsets that all alias one
// ItemVariationData of rcount region indices (all 0) over rc regions × ac
// axes.
func hIVS(nData, rcount, ac, rc int) []byte {
	regOff := 8 + 4*nData
	dataOff := regOff + 4 + rc*ac*6
	h := cat(be16s(1), be32s(regOff), be16s(nData))
	for i := 0; i < nData; i++ {
		h = append(h, be32s(dataOff)...)
	}
	h = append(h, be16s(ac, rc)...)
	h = append(h, make([]byte, rc*ac*6)...)
	h = append(h, be16s(0, 0, rcount)...)
	return append(h, make([]byte, 2*rcount)...)
}

func quick(t *testing.T, name string, limit time.Duration, f func()) {
	t.Helper()
	t0 := time.Now()
	f()
	if d := time.Since(t0); d > limit {
		t.Errorf("%s took %v (limit %v)", name, d, limit)
	}
}

func TestHardeningCharstringIndexRoll(t *testing.T) {
	// 32767 squared three times (~1.3e36), then index / roll: the float to
	// int conversion used to wrap and pass the bounds check.
	big := []byte{28, 0x7F, 0xFF, 12, 27, 12, 24, 12, 27, 12, 24, 12, 27, 12, 24}
	for name, cs := range map[string][]byte{
		"index":     cat(big, []byte{12, 29, 14}),
		"roll":      cat([]byte{140}, big, []byte{139, 12, 30, 14}),
		"index neg": cat([]byte{28, 0x80, 0x00}, []byte{12, 27, 12, 24, 12, 27, 12, 24, 12, 18, 12, 29, 14}),
	} {
		f, err := Parse(hCFF1(cs))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		f.LoadGlyph(nil, 0) // must not panic
	}
	f, _ := Parse(hCFF1([]byte{149, 149, 21, 189, 139, 5, 14}))
	if segs, err := f.LoadGlyph(nil, 0); err != nil || len(segs) != 3 {
		t.Errorf("sane charstring: %v %v", segs, err)
	}
}

func TestHardeningDictNaN(t *testing.T) {
	// Private DICT real 0E999 (0*Inf = NaN in a naive atof) fed to blend.
	priv := []byte{0x1E, 0x0B, 0x99, 0x9F, 23, 139, 139, 6}
	for _, k := range []int{1, 2} {
		Parse(hCFF2([][]byte{{139}}, 1, priv, hIVS(1, k, 0, 1))) // must not panic
	}
	for in, want := range map[string]float64{"0E999": 0, "1E999": 1e300, "-1E999": -1e300, "1E-999": 0, "25": 25, "-2.5E-1": -0.25} {
		if v := atof([]byte(in)); v != want {
			t.Errorf("atof(%s) = %v, want %v", in, v, want)
		}
	}
}

func TestHardeningSharedPrivate(t *testing.T) {
	// 1024 Font DICTs naming one 64 KiB Private DICT.
	priv := make([]byte, 1<<16)
	for i := range priv {
		priv[i] = 6
	}
	quick(t, "shared private", 500*time.Millisecond, func() {
		if _, err := Parse(hCFF2([][]byte{{139}}, 1024, priv, nil)); !errors.Is(err, ErrBudget) {
			t.Errorf("err %v", err)
		}
	})
	if _, err := Parse(hCFF2([][]byte{{139}}, 1, append(priv, 6), nil)); err == nil {
		t.Error("oversized Private DICT accepted")
	}
	if _, err := Parse(hCFF2([][]byte{{139}}, 1, priv[:60000], nil)); err != nil {
		t.Errorf("60 KB Private DICT: %v", err)
	}
}

func TestHardeningIVSAliasing(t *testing.T) {
	// 8000 data offsets aliasing one subtable of 16000 region indices.
	font := hCFF2([][]byte{{139}}, 1, []byte{6}, hIVS(8000, 16000, 0, 1))
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	quick(t, "ivs aliasing", 200*time.Millisecond, func() {
		if _, err := Parse(font); err != nil {
			t.Errorf("parse: %v", err)
		}
	})
	runtime.ReadMemStats(&m1)
	if a := m1.TotalAlloc - m0.TotalAlloc; a > 8<<20 {
		t.Errorf("parse allocated %d bytes for a %d-byte font", a, len(font))
	}
}

func TestHardeningVsindex(t *testing.T) {
	// 80 regions × 64 axes, 16000 region indices: vsindex used to recompute
	// every scalar on each of thousands of repeats.
	vs := hIVS(1, 16000, 64, 80)
	var cs []byte
	for i := 0; i < 2500; i++ {
		cs = append(cs, 139, 15)
	}
	f, err := Parse(hCFF2([][]byte{cs}, 1, []byte{6}, vs))
	if err != nil {
		t.Fatal(err)
	}
	quick(t, "vsindex", 100*time.Millisecond, func() {
		if _, err := f.LoadGlyph(nil, 0); err == nil {
			t.Error("repeated vsindex accepted")
		}
	})
	// one vsindex before blend is fine; one after blend is not
	small := hIVS(1, 2, 1, 2)
	ok := []byte{139, 15, 139, 139, 21, 139, 139, 139, 139, 139, 139, 140, 16, 5}
	bad := []byte{139, 139, 139, 140, 16, 21, 139, 15, 139, 139, 5}
	if f, err := Parse(hCFF2([][]byte{ok}, 1, []byte{6}, small)); err != nil {
		t.Fatal(err)
	} else if _, err := f.LoadGlyph(nil, 0); err != nil {
		t.Errorf("vsindex then blend: %v", err)
	}
	if f, err := Parse(hCFF2([][]byte{bad}, 1, []byte{6}, small)); err != nil {
		t.Fatal(err)
	} else if _, err := f.LoadGlyph(nil, 0); err == nil {
		t.Error("vsindex after blend accepted")
	}
}

func TestFuzzSeedsValid(t *testing.T) {
	for i, b := range [][]byte{
		hCFF1([]byte{149, 149, 21, 189, 139, 5, 14}),
		hCFF2([][]byte{{139, 15, 139, 139, 21, 139, 139, 139, 139, 139, 139, 140, 16, 5}}, 1, []byte{139, 140, 141, 140, 23, 6, 0x1E, 0x1A, 0x5F, 7}, hIVS(2, 2, 1, 2)),
	} {
		f, err := Parse(b)
		if err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
		if segs, err := f.LoadGlyphVar(nil, 0, []float64{0.5}); err != nil || len(segs) == 0 {
			t.Errorf("seed %d: %v %d", i, err, len(segs))
		}
	}
}

func TestHardeningNames(t *testing.T) {
	// 5460 family records all decoding to blank strings.
	n := (0xFFFF - 6) / 12
	recs := make([]byte, 0, 12*n)
	for i := 0; i < n; i++ {
		recs = append(recs, be16s(3, 1, 0x409, 1, 1024, 0)...)
	}
	sp := make([]byte, 1024)
	for i := 0; i < len(sp); i += 2 {
		sp[i+1] = ' '
	}
	tab := cat(be16s(0, n, 6+12*n), recs, sp)
	quick(t, "names", 20*time.Millisecond, func() { ParseNames(tab) })
}

func TestHardeningGlyfPointsAlloc(t *testing.T) {
	// A 14-byte glyph claiming 65536 points must fail before allocating.
	g := cat(be16s(1, 0, 0, 0, 0), be16s(65535), be16s(0))
	tabs := hBase(1)
	tabs["glyf"] = g
	tabs["loca"] = be32s(0, len(g))
	tabs["head"] = headTable(1000, true)
	f, err := Parse(buildFont(0x00010000, tabs))
	if err != nil {
		t.Fatal(err)
	}
	var b Buffer
	allocs := testing.AllocsPerRun(10, func() {
		if _, err := f.LoadGlyph(&b, 0); err == nil {
			t.Error("loaded")
		}
	})
	if allocs > 0 {
		t.Errorf("%v allocations per failed load", allocs)
	}
}

func TestHardeningKernSubtableAdvance(t *testing.T) {
	// Two Microsoft format 0 subtables; the first's 16-bit length is too
	// small for its pairs, so the second header follows the pair list.
	sub := func(length int, pairs ...[3]int) []byte {
		b := cat(be16s(0, length, 0x0001), be16s(len(pairs), 0, 0, 0))
		for _, p := range pairs {
			b = append(b, be16s(p[0], p[1], p[2]&0xFFFF)...)
		}
		return b
	}
	s1 := sub(14, [3]int{1, 2, -40}, [3]int{1, 3, 10})
	s2 := sub(20, [3]int{2, 3, 30})
	f := &Font{kern: parseKern(view(cat(be16s(0, 2), s1, s2))), numGlyphs: 10}
	if k := f.Kern(1, 2); k != -40 {
		t.Errorf("kern(1,2) = %d", k)
	}
	if k := f.Kern(2, 3); k != 30 {
		t.Errorf("kern(2,3) = %d (second subtable lost)", k)
	}
}
