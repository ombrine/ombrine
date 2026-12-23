package jbig2

// MMR-coded regions. The testdata/*.g4 files are raw T.6 streams made by
// ImageMagick ("convert x.pbm group4:x.g4") from the matching
// testdata/*.pbm bitmaps, which TestWriteMMRSources regenerates (with
// JBIG2_MMR_GEN set). ImageMagick codes PBM 1 bits as white runs, so the
// MMR bitmaps are the inverted PBMs.

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// mmrSources returns the bitmaps behind the MMR test vectors.
func mmrSources() map[string]*bitmap {
	r := rand.New(rand.NewSource(77))
	m := map[string]*bitmap{
		"generic": textLikeBM(r, 203, 101),
		"coll":    textLikeBM(r, 121, 12),
		"pat":     randomBM(r, 64, 4, 0.5),
	}
	for j := 0; j < 4; j++ {
		m[fmt.Sprintf("plane%d", j)] = randomBM(r, 20, 15, 0.5)
	}
	return m
}

func TestWriteMMRSources(t *testing.T) {
	dir := os.Getenv("JBIG2_MMR_GEN")
	if dir == "" {
		t.Skip("JBIG2_MMR_GEN not set")
	}
	for name, b := range mmrSources() {
		if err := os.WriteFile(filepath.Join(dir, name+".pbm"), pbm(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func readPBM(t testing.TB, path string) *bitmap {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f := bytes.Fields(data[:bytes.IndexByte(data[3:], '\n')+4])
	w, _ := strconv.Atoi(string(f[1]))
	h, _ := strconv.Atoi(string(f[2]))
	b := newBM(w, h)
	copy(b.data, data[len(data)-len(b.data):])
	return b
}

type mmrVec struct {
	bm   *bitmap
	data []byte
}

func loadMMR(t testing.TB, name string) mmrVec {
	b := readPBM(t, filepath.Join("testdata", name+".pbm"))
	for i := range b.data {
		b.data[i] = ^b.data[i]
	}
	b.clearPadding()
	g4, err := os.ReadFile(filepath.Join("testdata", name+".g4"))
	if err != nil {
		t.Fatal(err)
	}
	return mmrVec{b, g4}
}

// mmrCorpus builds streams using MMR coding everywhere it is allowed.
func mmrCorpus(t testing.TB) []oracleCase {
	var cs []oracleCase
	// Generic region.
	g := loadMMR(t, "generic")
	{
		data := regionInfoBytes(g.bm.w, g.bm.h, 0, 0, opOR)
		data = append(data, 1) // MMR
		data = append(data, g.data...)
		cs = append(cs, oracleCase{"mmr_generic", pageSegs(g.bm.w, g.bm.h, 0,
			segW{num: 1, typ: segImmediateGeneric, page: 1, data: data}), nil, g.bm})
	}
	// Huffman symbol dictionary with an MMR collective bitmap: one height
	// class of 12 rows, widths 10, 11, 20, 30, 50.
	c := loadMMR(t, "coll")
	widths := []int{10, 11, 20, 30, 50}
	{
		var syms []*bitmap
		x := 0
		for _, w := range widths {
			s := newBM(w, 12)
			c.bm.subInto(s, x, 0)
			syms = append(syms, s)
			x += w
		}
		b := put16(nil, 1) // SDHUFF, tables B.4, B.2, B.1, B.1
		b = put32(b, uint32(len(syms)))
		b = put32(b, uint32(len(syms)))
		w := &bitWriter{}
		huffEncode(w, stdTable(4), 12, false)
		prev := 0
		for _, wd := range widths {
			huffEncode(w, stdTable(2), int64(wd-prev), false)
			prev = wd
		}
		huffEncode(w, stdTable(2), 0, true)
		huffEncode(w, stdTable(1), int64(len(c.data)), false)
		w.bytes(c.data)
		huffEncode(w, stdTable(1), 0, false)
		huffEncode(w, stdTable(1), int64(len(syms)), false)
		dict := append(b, w.out...)
		pw, ph := 160, 80
		r := rand.New(rand.NewSource(5))
		var insts []inst
		for i := 0; i < 30; i++ {
			insts = append(insts, inst{id: r.Intn(len(syms)), x: r.Intn(pw), y: r.Intn(ph)})
		}
		want := renderInstances(pw, ph, syms, insts, textOpts{})
		text := textRegionData(pw, ph, 0, 0, opOR, syms, insts, textOpts{huff: true})
		cs = append(cs, oracleCase{"mmr_symbols", pageSegs(pw, ph, 0,
			segW{num: 1, typ: segSymbolDict, page: 1, data: dict},
			segW{num: 2, typ: segImmediateText, page: 1, refs: []uint32{1}, data: text}), nil, want})
	}
	// MMR pattern dictionary (16 patterns of 4x4) and halftone region with
	// 4 MMR gray-scale planes on a 20x15 grid.
	p := loadMMR(t, "pat")
	{
		dict := []byte{1, 4, 4}
		dict = put32(dict, 15)
		dict = append(dict, p.data...)
		var pats []*bitmap
		for i := 0; i < 16; i++ {
			s := newBM(4, 4)
			p.bm.subInto(s, 4*i, 0)
			pats = append(pats, s)
		}
		region := regionInfoBytes(80, 60, 0, 0, opOR)
		region = append(region, 1) // HMMR, OR, default 0
		region = put32(region, 20)
		region = put32(region, 15)
		region = put32(region, 0)
		region = put32(region, 0)
		region = put16(region, 4<<8)
		region = put16(region, 0)
		vals := make([]int, 20*15)
		var prev *bitmap
		for j := 3; j >= 0; j-- {
			pl := loadMMR(t, fmt.Sprintf("plane%d", j))
			region = append(region, pl.data...)
			// Gray decoding: plane j = coded plane j XOR plane j+1.
			cur := newBM(20, 15)
			copy(cur.data, pl.bm.data)
			if prev != nil {
				for i := range cur.data {
					cur.data[i] ^= prev.data[i]
				}
			}
			prev = cur
			for i := range vals {
				vals[i] |= cur.get(i%20, i/20) << uint(j)
			}
		}
		want := newBM(80, 60)
		for i, v := range vals {
			refCompose(want, pats[v], 4*(i%20), 4*(i/20), opOR)
		}
		cs = append(cs, oracleCase{"mmr_halftone", pageSegs(80, 60, 0,
			segW{num: 1, typ: segPatternDict, page: 1, data: dict},
			segW{num: 2, typ: segImmediateHalf, page: 1, refs: []uint32{1}, data: region}), nil, want})
	}
	return cs
}

func TestMMRRegions(t *testing.T) {
	for _, c := range mmrCorpus(t) {
		w, h, bits, err := Decode(c.data, c.globals, Options{})
		if err != nil || !bmEqual(c.want, w, h, bits) {
			t.Errorf("%s: err %v equal %v", c.name, err, bmEqual(c.want, w, h, bits))
		}
	}
}
