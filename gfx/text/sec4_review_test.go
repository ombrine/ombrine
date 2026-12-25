package text

import (
	"encoding/binary"
	"os"
	"runtime"
	"testing"

	"browser/gfx"
)

// FONT-4 [High]: sfntmeta.parseNames must cap name string length and decode attempts.
func TestSec4ParseNamesBounded(t *testing.T) {
	// Build a name table with 5000 UTF-16BE records all aliasing a 60 KiB whitespace string.
	const count = 5000
	const strLen = 60000
	strOff := 6 + 12*count
	buf := make([]byte, strOff+strLen)
	binary.BigEndian.PutUint16(buf[2:], count)
	binary.BigEndian.PutUint16(buf[4:], uint16(strOff))
	for i := 0; i < count; i++ {
		r := 6 + 12*i
		binary.BigEndian.PutUint16(buf[r:], 3)       // platformID: Windows
		binary.BigEndian.PutUint16(buf[r+2:], 1)     // encodingID: Unicode BMP
		binary.BigEndian.PutUint16(buf[r+4:], 0x409) // lang: en-US
		binary.BigEndian.PutUint16(buf[r+6:], 1)     // nameID: Family
		binary.BigEndian.PutUint16(buf[r+8:], strLen)
		binary.BigEndian.PutUint16(buf[r+10:], 0)
	}
	for i := 0; i < strLen; i += 2 {
		buf[strOff+i] = 0
		buf[strOff+i+1] = ' '
	}

	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	var meta fontMeta
	parseNames(buf, &meta)
	runtime.ReadMemStats(&m2)
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("parseNames (5000 aliased 60KiB records) allocated %d MiB", allocMiB)
	if allocMiB > 16 {
		t.Errorf("parseNames allocated %d MiB (> 16 MiB)", allocMiB)
	}
}

type bigMaskFace struct {
	id uint64
}

func (f bigMaskFace) ID() uint64                        { return f.id }
func (f bigMaskFace) Family() string                    { return "big" }
func (f bigMaskFace) Weight() int                       { return 400 }
func (f bigMaskFace) Style() Style                      { return StyleNormal }
func (f bigMaskFace) Stretch() int                      { return 100 }
func (f bigMaskFace) Metrics() Metrics                  { return Metrics{Ascent: 1, Descent: 0.25, UnitsPerEm: 1000} }
func (f bigMaskFace) GlyphIndex(r rune) (GlyphID, bool) { return 1, true }
func (f bigMaskFace) Advance(g GlyphID) float64         { return 1 }
func (f bigMaskFace) Kern(a, b GlyphID) float64         { return 0 }
func (f bigMaskFace) GlyphPath(g GlyphID) *gfx.Path {
	p := gfx.NewPath()
	// 4096x4096 em-unit square -> hits the 1024x1024 mask clamp (1 MiB per mask).
	p.Rect(-1000, -1000, 2000, 2000)
	return p
}

// FONT-5 [High]: process-wide glyphMasks cache must enforce a byte budget.
func TestSec4GlyphMasksByteCap(t *testing.T) {
	f := bigMaskFace{id: faceIDs.Add(1)}
	// Generate 80 distinct 1 MiB masks (~80 MiB without a byte cap).
	for i := 0; i < 80; i++ {
		_ = glyphMask(f, 1, 200+float64(i)*0.25, 0)
	}
	glyphMasks.mu.Lock()
	var total int64
	for _, m := range glyphMasks.m {
		if m != nil {
			total += int64(len(m.Pix))
		}
	}
	glyphMasks.mu.Unlock()
	t.Logf("glyphMasks retained %d MiB after 80 1-MiB masks", total>>20)
	if total > 36<<20 {
		t.Errorf("glyphMasks retained %d MiB (> 36 MiB cap)", total>>20)
	}
}

// FONT-2 [High]: dead loadLigatures must not expand aliased GSUB liga tables into huge allocations.
func TestSec4NoDeadLoadLigaturesAlloc(t *testing.T) {
	// Build a minimal TTF with a GSUB table aliasing 20,000 32-component ligatures (~2 MiB of Ligature structs).
	// Wait: test parseGSUBLigatures / newSFNTFace directly.
	var gsub []byte
	put16 := func(b []byte, off int, v uint16) { binary.BigEndian.PutUint16(b[off:], v) }
	// Header(10) + ScriptList(0) + FeatureList(14) + LookupList(4) + Lookup(8) + Subtable(12) + LigSet(40002) + Lig(66)
	const nLig = 20000
	featOff := 10
	lookupListOff := featOff + 14
	lookupOff := lookupListOff + 4
	subOff := lookupOff + 8
	covOff := subOff + 8
	ligSetOff := covOff + 6
	ligOff := ligSetOff + 2 + 2*nLig
	gsub = make([]byte, ligOff+4+2*31)
	put16(gsub, 0, 1) // major
	put16(gsub, 4, 0)
	put16(gsub, 6, uint16(featOff))
	put16(gsub, 8, uint16(lookupListOff))
	// FeatureList: 1 feature 'liga' at offset 8
	put16(gsub, featOff, 1)
	copy(gsub[featOff+2:featOff+6], "liga")
	put16(gsub, featOff+6, 8)
	// FeatureTable: params=0, lookupCount=1, lookupIdx=0
	put16(gsub, featOff+8+2, 1)
	put16(gsub, featOff+8+4, 0)
	// LookupList: 1 lookup
	put16(gsub, lookupListOff, 1)
	put16(gsub, lookupListOff+2, uint16(lookupOff-lookupListOff))
	// Lookup: type=4 (ligature), flag=0, subCount=1, subOff
	put16(gsub, lookupOff, 4)
	put16(gsub, lookupOff+4, 1)
	put16(gsub, lookupOff+6, uint16(subOff-lookupOff))
	// LigatureSubst format 1: covOff, ligSetCount=1, ligSetOff
	put16(gsub, subOff, 1)
	put16(gsub, subOff+2, uint16(covOff-subOff))
	put16(gsub, subOff+4, 1)
	put16(gsub, subOff+6, uint16(ligSetOff-subOff))
	// Coverage format 1: 1 glyph (gid 1)
	put16(gsub, covOff, 1)
	put16(gsub, covOff+2, 1)
	put16(gsub, covOff+4, 1)
	// LigatureSet: nLig offsets all pointing to ligOff
	put16(gsub, ligSetOff, nLig)
	relLig := uint16(ligOff - ligSetOff)
	for i := 0; i < nLig; i++ {
		put16(gsub, ligSetOff+2+2*i, relLig)
	}
	// Ligature: target=2, compCount=32
	put16(gsub, ligOff, 2)
	put16(gsub, ligOff+2, 32)
	for i := 0; i < 31; i++ {
		put16(gsub, ligOff+4+2*i, uint16(i+1))
	}

	// 1. Verify parseGSUBLigatures itself caps expanded ligature components.
	ligs := parseGSUBLigatures(gsub)
	if len(ligs) > 0 {
		var totalComps int
		for _, ls := range ligs {
			for _, l := range ls {
				totalComps += len(l.Comps)
			}
		}
		t.Logf("parseGSUBLigatures expanded 40KB GSUB into %d ligature components", totalComps)
		if totalComps > 32768 {
			t.Errorf("parseGSUBLigatures expanded into %d components (> 32768 cap)", totalComps)
		}
	}

	// 2. Verify newSFNTFace does not eagerly expand GSUB ligatures on load.
	baseTTF, err := os.ReadFile("sfnt/testdata/dejavusub.ttf")
	if err != nil {
		t.Fatalf("read dejavusub.ttf: %v", err)
	}
	ttf := spliceSFNTTable(t, baseTTF, "GSUB", gsub)
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	if _, err := newSFNTFace(ttf, 0, nil); err != nil {
		t.Fatalf("newSFNTFace with aliased GSUB: %v", err)
	}
	runtime.ReadMemStats(&m2)
	allocKiB := (m2.TotalAlloc - m1.TotalAlloc) >> 10
	t.Logf("newSFNTFace with 40KB aliased GSUB allocated %d KiB", allocKiB)
	if allocKiB > 1024 {
		t.Errorf("newSFNTFace allocated %d KiB (> 1024 KiB); eager GSUB expansion?", allocKiB)
	}
}

func spliceSFNTTable(t *testing.T, src []byte, tag string, table []byte) []byte {
	t.Helper()
	if len(src) < 12 || len(tag) != 4 {
		t.Fatal("invalid sfnt input")
	}
	numTables := int(binary.BigEndian.Uint16(src[4:6]))
	if 12+numTables*16 > len(src) {
		t.Fatal("truncated sfnt directory")
	}
	out := append([]byte(nil), src...)
	for len(out)%4 != 0 {
		out = append(out, 0)
	}
	newOff := uint32(len(out))
	out = append(out, table...)
	for i := 0; i < numTables; i++ {
		rec := 12 + i*16
		if string(out[rec:rec+4]) == tag {
			binary.BigEndian.PutUint32(out[rec+8:rec+12], newOff)
			binary.BigEndian.PutUint32(out[rec+12:rec+16], uint32(len(table)))
			return out
		}
	}
	// Insert new table record in tag order and shift existing offsets by +16.
	ins := numTables
	for i := 0; i < numTables; i++ {
		if string(out[12+i*16:12+i*16+4]) > tag {
			ins = i
			break
		}
	}
	dirEnd := 12 + numTables*16
	res := make([]byte, 0, len(out)+16)
	res = append(res, out[:12+ins*16]...)
	var rec [16]byte
	copy(rec[0:4], tag)
	binary.BigEndian.PutUint32(rec[8:12], newOff+16)
	binary.BigEndian.PutUint32(rec[12:16], uint32(len(table)))
	res = append(res, rec[:]...)
	res = append(res, out[12+ins*16:dirEnd]...)
	res = append(res, out[dirEnd:]...)
	binary.BigEndian.PutUint16(res[4:6], uint16(numTables+1))
	for i := 0; i < numTables+1; i++ {
		if i == ins {
			continue
		}
		o := 12 + i*16 + 8
		binary.BigEndian.PutUint32(res[o:o+4], binary.BigEndian.Uint32(res[o:o+4])+16)
	}
	return res
}
