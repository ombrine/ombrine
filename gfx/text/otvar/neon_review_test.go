package otvar

// Regression tests for the independent (Neon) review findings; see the
// "font parsers: independent review (Neon)" section of gfx/TODO.md.
// NEON_WRITE_SEEDS=1 regenerates the matching fuzz corpus files in
// testdata/fuzz.

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// writeSeed writes a "go test fuzz v1" corpus file when NEON_WRITE_SEEDS=1.
func writeSeed(t *testing.T, fuzz, name string, args ...any) {
	t.Helper()
	if os.Getenv("NEON_WRITE_SEEDS") != "1" {
		return
	}
	var sb strings.Builder
	sb.WriteString("go test fuzz v1\n")
	for _, a := range args {
		switch v := a.(type) {
		case []byte:
			sb.WriteString("[]byte(" + strconv.Quote(string(v)) + ")\n")
		case uint16:
			fmt.Fprintf(&sb, "uint16(%d)\n", v)
		default:
			t.Fatalf("writeSeed: unsupported %T", a)
		}
	}
	dir := filepath.Join("testdata", "fuzz", fuzz)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// hostileIVS builds an ItemVariationStore with one region of axisCount
// axes and one ItemVariationData whose rcount region indices all point at
// that region, with a non-zero delta in every column.
func hostileIVS(axisCount, rcount int) []byte {
	regOff := 12
	dataOff := regOff + 4 + axisCount*6
	b := make([]byte, dataOff+6+3*rcount)
	binary.BigEndian.PutUint16(b[0:], 1)
	binary.BigEndian.PutUint32(b[2:], uint32(regOff))
	binary.BigEndian.PutUint16(b[6:], 1)
	binary.BigEndian.PutUint32(b[8:], uint32(dataOff))
	binary.BigEndian.PutUint16(b[regOff:], uint16(axisCount))
	binary.BigEndian.PutUint16(b[regOff+2:], 1)
	for a := 0; a < axisCount; a++ {
		o := regOff + 4 + 6*a
		binary.BigEndian.PutUint16(b[o+2:], 0x4000) // start 0, peak 1, end 1
		binary.BigEndian.PutUint16(b[o+4:], 0x4000)
	}
	binary.BigEndian.PutUint16(b[dataOff:], 1)
	binary.BigEndian.PutUint16(b[dataOff+4:], uint16(rcount))
	row := dataOff + 6 + 2*rcount
	for j := 0; j < rcount; j++ {
		b[row+j] = 1
	}
	return b
}

// hostileVarFont builds fvar/avar v2/HVAR tables around ivs (axisCount axes,
// 100 glyphs, every glyph and axis mapped to item (0, 0)).
func hostileVarFont(axisCount int, ivs []byte) Tables {
	fvar := make([]byte, 16+axisCount*20)
	binary.BigEndian.PutUint16(fvar[0:], 1)
	binary.BigEndian.PutUint16(fvar[4:], 16)
	binary.BigEndian.PutUint16(fvar[8:], uint16(axisCount))
	binary.BigEndian.PutUint16(fvar[10:], 20)
	for a := 0; a < axisCount; a++ {
		o := 16 + a*20
		copy(fvar[o:o+4], fmt.Sprintf("a%03d", a))
		binary.BigEndian.PutUint32(fvar[o+12:], 1<<16)
	}
	idxMap := []byte{0, 0, 0, 1, 0}
	mapStart := 8 + 2*axisCount
	idxOff := mapStart + 8
	ivsOff := idxOff + len(idxMap)
	avar := make([]byte, ivsOff+len(ivs))
	binary.BigEndian.PutUint16(avar[0:], 2)
	binary.BigEndian.PutUint16(avar[6:], uint16(axisCount))
	binary.BigEndian.PutUint32(avar[mapStart:], uint32(idxOff))
	binary.BigEndian.PutUint32(avar[mapStart+4:], uint32(ivsOff))
	copy(avar[idxOff:], idxMap)
	copy(avar[ivsOff:], ivs)
	hvar := make([]byte, 20+len(idxMap)+len(ivs))
	binary.BigEndian.PutUint16(hvar[0:], 1)
	binary.BigEndian.PutUint32(hvar[4:], uint32(20+len(idxMap)))
	binary.BigEndian.PutUint32(hvar[8:], 20)
	copy(hvar[20:], idxMap)
	copy(hvar[20+len(idxMap):], ivs)
	maxp := make([]byte, 6)
	binary.BigEndian.PutUint16(maxp[4:], 100)
	hhea := make([]byte, 36)
	binary.BigEndian.PutUint16(hhea[34:], 1)
	return Tables{Fvar: fvar, Avar: avar, HVAR: hvar, Maxp: maxp, Hhea: hhea, Hmtx: make([]byte, 4+2*99)}
}

// Finding 3: Delta recomputed every region scalar (all axes) for every
// region index, so 65535 indices × 64 axes cost 4M steps per lookup and a
// 192 KiB store froze Normalize/AdvanceWidth for seconds.
func TestNeonIVSDeltaAmplification(t *testing.T) {
	const axes = 64
	tb := hostileVarFont(axes, hostileIVS(axes, 65535))
	f, err := Parse(tb)
	if err != nil {
		t.Fatal(err)
	}
	user := make([]float64, axes)
	for i := range user {
		user[i] = 0.5
	}
	start := time.Now()
	norm := f.Normalize(user)
	for g := uint16(0); g < 100; g++ {
		f.AdvanceWidth(g, norm)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("Normalize + 100 AdvanceWidth took %v", d)
	}

	// Within the caps (1024 indices, 64 axes), repeated lookups at one
	// instance reuse the cached region scalars.
	small := hostileIVS(axes, maxDataRegions)
	s, err := ParseItemVariationStore(small)
	if err != nil {
		t.Fatal(err)
	}
	coords := make([]float64, axes)
	for i := range coords {
		coords[i] = 0.5
	}
	want := s.DeltaScalars(0, 0, s.Scalars(coords))
	if want == 0 {
		t.Fatal("in-cap store has no delta")
	}
	// Repeated lookups (with equal coords in a fresh slice) reuse one
	// cached scalar set instead of re-evaluating 1024 × 64 region axes.
	s.Delta(0, 0, coords)
	cached := s.cache.Load()
	for i := 0; i < 100; i++ {
		if got := s.Delta(0, 0, append([]float64(nil), coords...)); got != want {
			t.Fatalf("Delta = %v, want %v", got, want)
		}
	}
	if s.cache.Load() != cached {
		t.Error("region scalars recomputed for unchanged coords")
	}
	if got := s.DataRegionScalars(nil, 0, coords); len(got) != maxDataRegions || got[0] != s.Scalars(coords)[0] {
		t.Errorf("DataRegionScalars = %d values", len(got))
	}

	mini := hostileIVS(axes, maxDataRegions+76)
	writeSeed(t, "FuzzItemVariationStore", "neon-ivs-rcount", mini, uint16(0), uint16(0))
	ft := hostileVarFont(axes, mini)
	writeSeed(t, "FuzzFvarAvar", "neon-avar2-rcount", ft.Fvar, ft.Avar)
}

// Finding 4: on 32-bit platforms count*entrySize wrapped, so a 10-byte
// format 1 map claimed 2^30 entries and Map(1) indexed past its data.
func TestNeonDeltaSetIndexMapOverflow(t *testing.T) {
	b := make([]byte, 10)
	b[0], b[1] = 1, 0x30 // format 1, entrySize 4
	binary.BigEndian.PutUint32(b[2:], 0x40000001)
	writeSeed(t, "FuzzItemVariationStore", "neon-dsim-wrap", b, uint16(0), uint16(1))
	m, err := ParseDeltaSetIndexMap(b)
	if err == nil {
		m.Map(1)
		t.Fatalf("accepted a map of %d entries in %d bytes", m.count, len(b))
	}
}

// Finding 8: a gvar dataOff of 0xFFFFFFFC is -4 on 32-bit platforms; it
// passed the "do > len(b)" check and glyph data aliased the table header.
func TestNeonGvarNegativeDataOffset(t *testing.T) {
	gvar := make([]byte, 28)
	binary.BigEndian.PutUint16(gvar[0:], 1)
	binary.BigEndian.PutUint16(gvar[4:], 1)
	binary.BigEndian.PutUint16(gvar[12:], 1)
	binary.BigEndian.PutUint16(gvar[14:], 1)
	binary.BigEndian.PutUint32(gvar[16:], 0xFFFFFFFC)
	binary.BigEndian.PutUint32(gvar[20:], 4)
	binary.BigEndian.PutUint32(gvar[24:], 20)
	writeSeed(t, "FuzzGvar", "neon-gvar-negoff", gvar, make([]byte, 12))
	if g, err := parseGvar(gvar, 1); err == nil {
		t.Errorf("accepted dataOff 0xFFFFFFFC (glyph data %q)", g.glyphData(0))
	}
	// Negative per-glyph offsets with a valid dataOff.
	binary.BigEndian.PutUint32(gvar[16:], 28)
	binary.BigEndian.PutUint32(gvar[20:], 0xFFFFFFF0)
	binary.BigEndian.PutUint32(gvar[24:], 0xFFFFFFF8)
	if g, err := parseGvar(gvar, 1); err == nil && g.glyphData(0) != nil {
		t.Errorf("negative glyph offsets returned %q", g.glyphData(0))
	}
}

// Supplementary finding 2: the bounds helpers checked off+N > len(b),
// which wraps for off near MaxInt; TablesFromFont computed 12+4*idx
// unchecked.
func TestNeonBoundsHelperWrap(t *testing.T) {
	b := make([]byte, 8)
	for _, off := range []int{math.MaxInt, math.MaxInt - 1, math.MaxInt - 3} {
		if be16(b, off) != 0 || be32(b, off) != 0 {
			t.Errorf("read at %d", off)
		}
	}
	ttc := make([]byte, 16)
	copy(ttc, "ttcf")
	binary.BigEndian.PutUint32(ttc[8:], 0x7FFFFFFF)
	if _, err := TablesFromFont(ttc, math.MaxInt/4+1); err == nil {
		t.Error("accepted a font index past the offset table")
	}
}
