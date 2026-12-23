package jbig2

import (
	"math/rand"
	"testing"
	"time"
)

// fuzzSeeds returns small valid streams covering every segment type.
func fuzzSeeds() [][2][]byte {
	r := rand.New(rand.NewSource(1))
	var seeds [][2][]byte
	add := func(data, globals []byte) { seeds = append(seeds, [2][]byte{data, globals}) }
	src := textLikeBM(r, 30, 20)
	add(pageSegs(30, 20, 0, segW{num: 1, typ: segImmediateGeneric, page: 1,
		data: genericRegionData(src, 0, 0, opOR, 0, true, nominalAT[0])}), nil)
	add(pageSegs(30, 20, 4, segW{num: 1, typ: segImmediateGeneric, page: 1,
		data: genericRegionData(src, 3, 2, opXOR, 3, false, customAT[3])}), nil)
	g := glyphs(r, 6)
	sortGlyphs(g)
	insts := []inst{{id: 0, x: 1, y: 1}, {id: 3, x: 10, y: 4}, {id: 5, x: 20, y: 9, refined: perturb(r, g[5])}}
	for _, huff := range []bool{false, true} {
		dict := symbolDictData(g, 0, allTrue(len(g)), huff, 1, nominalAT[1])
		text := textRegionData(40, 20, 0, 0, opOR, g, insts, textOpts{huff: huff, refine: true, logStrips: 1})
		add(pageSegs(40, 20, 0, segW{num: 2, typ: segImmediateText, page: 1, refs: []uint32{1}, data: text}),
			buildSegments([]segW{{num: 1, typ: segSymbolDict, data: dict}}))
	}
	items := []refaggItem{{ref: 0, bm: perturb(r, g[0])},
		{bm: renderInstances(20, 12, g, []inst{{id: 1}, {id: 2, x: 8}}, textOpts{}), insts: []inst{{id: 1}, {id: 2, x: 8}}}}
	dictB, newSyms := refaggDictData(len(g), g, items, 0)
	add(pageSegs(40, 20, 0,
		segW{num: 1, typ: segSymbolDict, page: 1, data: symbolDictData(g, 0, allTrue(len(g)), false, 0, nominalAT[0])},
		segW{num: 2, typ: segSymbolDict, page: 1, refs: []uint32{1}, data: dictB},
		segW{num: 3, typ: segImmediateText, page: 1, refs: []uint32{2},
			data: textRegionData(40, 20, 0, 0, opOR, newSyms, []inst{{id: 0, x: 2, y: 2}, {id: 1, x: 15, y: 5}}, textOpts{})}), nil)
	dict, region, _, _ := halftoneData(r, 3, 3, 5, 8, 6, 0, 0, 3<<8, 0, 0, true, opOR, 0, 24, 18)
	add(pageSegs(24, 18, 0, segW{num: 1, typ: segPatternDict, page: 1, data: dict},
		segW{num: 2, typ: segImmediateHalf, page: 1, refs: []uint32{1}, data: region}), nil)
	base := textLikeBM(r, 20, 10)
	e := newMQEnc()
	p := refineParams{w: 20, h: 10, template: 0, ref: base, tpgron: true, at: [2]atPixel{{-1, -1}, {-1, -1}}}
	encodeRefine(e, make([]byte, refineContextSize[0]), perturb(r, base), &p)
	rdata := append(regionInfoBytes(20, 10, 0, 0, opREPLACE), 2, 0xff, 0xff, 0xff, 0xff)
	add(pageSegs(20, 10, 0,
		segW{num: 1, typ: segIntermediateGeneric, page: 1, data: genericRegionData(base, 0, 0, opOR, 0, false, nominalAT[0])},
		segW{num: 2, typ: segImmediateRefine, page: 1, refs: []uint32{1}, data: append(rdata, e.finish()...)}), nil)
	segs := []segW{{num: 0, typ: segPageInfo, page: 1, data: pageInfo(30, 0xffffffff, 0, 0x8000|10)},
		{num: 1, typ: segImmediateGeneric, page: 1, unknownLen: true,
			data: append(genericRegionData(textLikeBM(r, 30, 10), 0, 0, opOR, 2, true, nominalAT[2]), put32(nil, 10)...)},
		{num: 2, typ: segEndOfStripe, page: 1, data: put32(nil, 9)}, {num: 3, typ: segEndOfPage, page: 1}}
	add(buildSegments(segs), nil)
	// A user code table referenced by a Huffman text region is not
	// generated here; table segments still get parsed.
	add(buildSegments([]segW{{num: 0, typ: segTables, data: []byte{0x23, 0, 0, 0, 0, 0, 0, 0, 10, 0x12, 0x34, 0x56, 0x78}}}), nil)
	return seeds
}

func FuzzJBIG2(f *testing.F) {
	for _, s := range fuzzSeeds() {
		f.Add(s[0], s[1])
	}
	recoverPanics = false
	f.Fuzz(func(t *testing.T, data, globals []byte) {
		start := time.Now()
		// A hang kills the worker, which makes the fuzzer save the input.
		watchdog := time.AfterFunc(10*time.Second, func() { panic("jbig2: decode hangs") })
		defer watchdog.Stop()
		w, h, bits, _ := Decode(data, globals, Options{MaxPixels: 1 << 20})
		if bits != nil && len(bits) != (w+7)/8*h {
			t.Fatalf("bad output size %d for %dx%d", len(bits), w, h)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("slow input: %v", d)
		}
	})
}

func TestFuzzSeeds(t *testing.T) {
	for i, s := range fuzzSeeds() {
		if _, _, _, err := Decode(s[0], s[1], Options{}); err != nil && i != len(fuzzSeeds())-1 {
			t.Errorf("seed %d: %v", i, err)
		}
	}
}

func BenchmarkGenericPage(b *testing.B) {
	r := rand.New(rand.NewSource(1))
	src := textLikeBM(r, 2550, 3300)
	data := pageSegs(2550, 3300, 0, segW{num: 1, typ: segImmediateGeneric, page: 1,
		data: genericRegionData(src, 0, 0, opOR, 0, true, nominalAT[0])})
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, _, err := Decode(data, nil, Options{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTextPage(b *testing.B) {
	r := rand.New(rand.NewSource(2))
	g := glyphs(r, 80)
	sortGlyphs(g)
	var insts []inst
	for i := 0; i < 5000; i++ {
		insts = append(insts, inst{id: r.Intn(len(g)), x: r.Intn(2550), y: r.Intn(3300)})
	}
	dict := symbolDictData(g, 0, allTrue(len(g)), false, 0, nominalAT[0])
	text := textRegionData(2550, 3300, 0, 0, opOR, g, insts, textOpts{})
	data := pageSegs(2550, 3300, 0,
		segW{num: 1, typ: segSymbolDict, page: 1, data: dict},
		segW{num: 2, typ: segImmediateText, page: 1, refs: []uint32{1}, data: text})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, _, err := Decode(data, nil, Options{}); err != nil {
			b.Fatal(err)
		}
	}
}
