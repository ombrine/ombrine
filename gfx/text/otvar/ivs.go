package otvar

import (
	"math"
	"sync/atomic"
)

// NoVariationIndex is the (outer<<16 | inner) value meaning "no deltas".
const NoVariationIndex = 0xFFFFFFFF

const (
	maxRegionAxes = 64
	maxIVSData    = 1 << 14
	// maxRegions caps the region list and maxRegionRecords its
	// regions × axes product (each region scalar costs one step per axis);
	// maxDataRegions caps the region indices of one ItemVariationData
	// (each Delta call costs one step per index). Real fonts use tens of
	// regions; without the caps a ~200 KiB store with 65535 indices × 64
	// axes made every Delta call cost 4M steps.
	maxRegions       = 1 << 13
	maxRegionRecords = 1 << 16
	maxDataRegions   = 1 << 10
)

type regionAxis struct{ start, peak, end float64 }

type ivData struct {
	itemCount int
	wordCount int    // number of "word" (16- or 32-bit) delta columns
	long      bool   // LONG_WORDS: words are 32-bit, the rest 16-bit
	regions   []byte // regionIndexCount big-endian uint16 region indices (a view, not a copy: many data offsets may alias one subtable)
	rows      []byte
	rowSize   int
}

// ItemVariationStore is a parsed OpenType ItemVariationStore (used by
// HVAR, MVAR, GDEF/GPOS device tables, avar v2, ...). It keeps references
// into the table bytes and is safe for concurrent use.
type ItemVariationStore struct {
	axisCount   int
	regionCount int
	regionAxes  []regionAxis // regionCount*axisCount, region-major
	data        []ivData

	// cache holds the region scalars of the most recently used coords
	// (callers look up many items at one instance's coords).
	cache atomic.Pointer[scalarCache]
}

type scalarCache struct{ coords, scalars []float64 }

// region returns the axis records of region r (r < regionCount).
func (s *ItemVariationStore) region(r int) []regionAxis {
	return s.regionAxes[r*s.axisCount : (r+1)*s.axisCount]
}

func (d *ivData) regionIndex(j int) int { return int(be16(d.regions, 2*j)) }

func (d *ivData) regionIndexCount() int { return len(d.regions) / 2 }

// ParseItemVariationStore parses an ItemVariationStore at the start of b.
// Malformed ItemVariationData subtables are dropped (their deltas read as
// zero), region indices out of range contribute nothing, and a malformed
// header or region list is an error. Allocation is proportional to the
// data count and region list size, never to aliased subtable contents.
func ParseItemVariationStore(b []byte) (s *ItemVariationStore, err error) {
	defer func() {
		if r := recover(); r != nil {
			caught(r)
			s, err = nil, errBad
		}
	}()
	if len(b) < 8 || be16(b, 0) != 1 {
		return nil, errBad
	}
	regOff := int(be32(b, 2))
	n := int(be16(b, 6))
	if !has(b, 8, 4*n) {
		return nil, errBad
	}
	s = &ItemVariationStore{}
	if regOff != 0 {
		rl := sub(b, regOff)
		if len(rl) < 4 {
			return nil, errBad
		}
		ac := int(be16(rl, 0))
		rc := int(be16(rl, 2))
		if ac > maxRegionAxes || rc > maxRegions || rc*ac > maxRegionRecords || !has(rl, 4, rc*ac*6) {
			return nil, errBad
		}
		s.axisCount = ac
		s.regionCount = rc
		s.regionAxes = make([]regionAxis, rc*ac) // bounded by the 6 bytes per record checked above
		for i := range s.regionAxes {
			o := 4 + i*6
			s.regionAxes[i] = regionAxis{f2dot14(be16(rl, o)), f2dot14(be16(rl, o+2)), f2dot14(be16(rl, o+4))}
		}
	}
	if n > maxIVSData {
		n = maxIVSData
	}
	s.data = make([]ivData, n)
	for i := 0; i < n; i++ {
		d := sub(b, int(be32(b, 8+4*i)))
		if be32(b, 8+4*i) == 0 || len(d) < 6 {
			continue
		}
		itemCount := int(be16(d, 0))
		wc := be16(d, 2)
		long := wc&0x8000 != 0
		wordCount := int(wc & 0x7FFF)
		rcount := int(be16(d, 4))
		if wordCount > rcount || rcount > maxDataRegions || !has(d, 6, 2*rcount) {
			continue
		}
		// Region indices are range-checked where they are used (an
		// out-of-range index contributes nothing): validating them here
		// would cost data count × index count when offsets alias.
		regs := d[6 : 6+2*rcount]
		rowSize := wordCount*2 + (rcount - wordCount)
		if long {
			rowSize *= 2
		}
		ro := 6 + 2*rcount
		if rowSize > 0 && itemCount > (len(d)-ro)/rowSize || !has(d, ro, itemCount*rowSize) {
			continue
		}
		s.data[i] = ivData{itemCount: itemCount, wordCount: wordCount, long: long, regions: regs,
			rows: d[ro : ro+itemCount*rowSize], rowSize: rowSize}
	}
	return s, nil
}

// AxisCount returns the number of axes of the region list.
func (s *ItemVariationStore) AxisCount() int {
	if s == nil {
		return 0
	}
	return s.axisCount
}

func regionScalar(reg []regionAxis, coords []float64) float64 {
	sc := 1.0
	for i, ra := range reg {
		if ra.peak == 0 || ra.start > ra.peak || ra.peak > ra.end || (ra.start < 0 && ra.end > 0) {
			continue
		}
		v := 0.0
		if i < len(coords) {
			v = coords[i]
		}
		if v == ra.peak {
			continue
		}
		if v <= ra.start || v >= ra.end {
			return 0
		}
		if v < ra.peak {
			sc *= (v - ra.start) / (ra.peak - ra.start)
		} else {
			sc *= (ra.end - v) / (ra.end - ra.peak)
		}
	}
	return sc
}

// Scalars returns the scalar of every region at the normalized coords; pass
// it to DeltaScalars to avoid recomputing them for many lookups.
func (s *ItemVariationStore) Scalars(coords []float64) []float64 {
	if s == nil {
		return nil
	}
	out := make([]float64, s.regionCount)
	for i := range out {
		out[i] = regionScalar(s.region(i), coords)
	}
	return out
}

// cachedScalars returns Scalars(coords), reusing the previous result when
// coords are unchanged. The result is shared: callers must not modify it.
func (s *ItemVariationStore) cachedScalars(coords []float64) []float64 {
	if c := s.cache.Load(); c != nil && sameCoords(c.coords, coords) {
		return c.scalars
	}
	sc := s.Scalars(coords)
	s.cache.Store(&scalarCache{coords: append([]float64(nil), coords...), scalars: sc})
	return sc
}

func sameCoords(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Float64bits(a[i]) != math.Float64bits(b[i]) {
			return false
		}
	}
	return true
}

// Delta returns the interpolated delta of item (outer, inner) at the
// normalized coords. Out-of-range indices and 0xFFFF/0xFFFF yield 0.
// Region scalars are cached per coords, so a lookup costs one step per
// region index of the item's data (at most maxDataRegions).
func (s *ItemVariationStore) Delta(outer, inner uint16, coords []float64) float64 {
	if s == nil {
		return 0
	}
	return s.DeltaScalars(outer, inner, s.cachedScalars(coords))
}

// DeltaScalars is Delta with precomputed region scalars (see Scalars).
func (s *ItemVariationStore) DeltaScalars(outer, inner uint16, scalars []float64) float64 {
	return s.delta(outer, inner, func(r int) float64 {
		if r < len(scalars) {
			return scalars[r]
		}
		return 0
	})
}

func (s *ItemVariationStore) delta(outer, inner uint16, scalar func(int) float64) (v float64) {
	if s == nil || (outer == 0xFFFF && inner == 0xFFFF) || int(outer) >= len(s.data) {
		return 0
	}
	defer func() {
		if r := recover(); r != nil {
			caught(r)
			v = 0
		}
	}()
	d := &s.data[outer]
	if int(inner) >= d.itemCount || d.rowSize == 0 {
		return 0
	}
	row := d.rows[int(inner)*d.rowSize : (int(inner)+1)*d.rowSize]
	o := 0
	for j := range d.regionIndexCount() {
		r := d.regionIndex(j)
		var dv int32
		switch {
		case j < d.wordCount && d.long:
			dv = int32(be32(row, o))
			o += 4
		case j < d.wordCount || d.long:
			dv = int32(int16(be16(row, o)))
			o += 2
		default:
			dv = int32(int8(row[o]))
			o++
		}
		if dv == 0 {
			continue
		}
		if r >= s.regionCount {
			continue
		}
		if sc := scalar(r); sc != 0 {
			v += sc * float64(dv)
		}
	}
	return v
}

// DeltaSetIndexMap maps glyph IDs (or other indices) to (outer, inner)
// ItemVariationStore indices.
type DeltaSetIndexMap struct {
	data      []byte
	count     int
	entrySize int
	innerBits uint
}

// ParseDeltaSetIndexMap parses a DeltaSetIndexMap (formats 0 and 1).
func ParseDeltaSetIndexMap(b []byte) (*DeltaSetIndexMap, error) {
	if len(b) < 4 {
		return nil, errBad
	}
	format := b[0]
	ef := b[1]
	var count, off int
	switch format {
	case 0:
		count, off = int(be16(b, 2)), 4
	case 1:
		if len(b) < 6 {
			return nil, errBad
		}
		count, off = int(be32(b, 2)), 6
	default:
		return nil, errBad
	}
	m := &DeltaSetIndexMap{entrySize: int(ef>>4&3) + 1, innerBits: uint(ef&0xF) + 1}
	// Divide rather than multiply: on 32-bit platforms count*entrySize
	// can wrap to a small value.
	if count < 0 || count > (len(b)-off)/m.entrySize {
		return nil, errBad
	}
	m.count = count
	m.data = b[off : off+count*m.entrySize]
	return m, nil
}

// Map returns the (outer, inner) indices for index i; indices past the end
// use the last entry, as the spec requires. A nil map is the identity
// mapping (outer 0, inner i).
func (m *DeltaSetIndexMap) Map(i uint32) (outer, inner uint16) {
	if m == nil {
		if i > 0xFFFF {
			return 0xFFFF, 0xFFFF
		}
		return 0, uint16(i)
	}
	if m.count == 0 {
		return 0xFFFF, 0xFFFF
	}
	if int64(i) >= int64(m.count) {
		i = uint32(m.count - 1)
	}
	o := int(i) * m.entrySize
	var e uint32
	for k := 0; k < m.entrySize; k++ {
		e = e<<8 | uint32(m.data[o+k])
	}
	return uint16(e >> m.innerBits), uint16(e & (1<<m.innerBits - 1))
}

// DataRegionCount returns the number of regions referenced by
// ItemVariationData outer (the delta count per item, as used by CFF2
// blend), or -1 if outer is out of range.
func (s *ItemVariationStore) DataRegionCount(outer int) int {
	if s == nil || outer < 0 || outer >= len(s.data) {
		return -1
	}
	return s.data[outer].regionIndexCount()
}

// DataRegionScalars appends to dst the scalar at coords of each region
// referenced by ItemVariationData outer, in that data's region order (the
// CFF2 blend weights). It returns dst unchanged if outer is out of range.
func (s *ItemVariationStore) DataRegionScalars(dst []float64, outer int, coords []float64) []float64 {
	if s == nil || outer < 0 || outer >= len(s.data) {
		return dst
	}
	d := &s.data[outer]
	scalars := s.cachedScalars(coords)
	for j := range d.regionIndexCount() {
		sc := 0.0
		if r := d.regionIndex(j); r < len(scalars) {
			sc = scalars[r]
		}
		dst = append(dst, sc)
	}
	return dst
}
