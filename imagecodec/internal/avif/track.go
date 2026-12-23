package avif

import (
	"browser/imagecodec/internal/common"
)

// Image sequences ('avis'): the first sample of the color track and of its
// alpha auxiliary track (moov/trak/mdia/minf/stbl). Only sample 0 is
// located, which always starts chunk 1 at the first chunk offset. Tracks
// are chosen as libavif (and so Chromium) chooses them.

const (
	maxTracks    = 256 // av01 tracks looked at
	maxTrackRefs = 256 // track_IDs kept per tref entry type
)

type trackInfo struct {
	id            uint32 // tkhd track_ID (0 if there is no tkhd)
	width, height int
	av1           av1Config
	hasAV1C       bool
	colr          colorInfo
	auxl, prem    []uint32 // tref targets
	auxType       string   // auxi aux_track_type
	hasAuxi       bool
	// First sample position; checked against the data only when it is
	// read, so that DecodeConfig works on a file prefix.
	sampleOff, sampleSize uint64
	// dataEnd is the end of the track's last sample (saturating).
	dataEnd uint64
}

// sample returns the first sample's bytes.
func (f *file) sample(ti *trackInfo) ([]byte, error) {
	if ti.sampleOff > uint64(len(f.data)) || ti.sampleSize > uint64(len(f.data))-ti.sampleOff {
		return nil, common.Errorf(common.ErrTruncated, "avif: first sample beyond end of file")
	}
	return f.data[ti.sampleOff : ti.sampleOff+ti.sampleSize], nil
}

// childBox returns the payload of the first child box of type t, and
// whether it was found. A truncated or malformed child list is an error.
func childBox(b []byte, t string) ([]byte, bool, error) {
	it := boxIter{b: b}
	for {
		bx, ok := it.next()
		if !ok {
			break
		}
		if bx.truncated {
			return nil, false, common.Errorf(common.ErrFormat, "avif: box %q overruns its parent", bx.typ[:])
		}
		if bx.is(t) {
			return bx.payload, true, nil
		}
	}
	if it.err != nil {
		return nil, false, it.err
	}
	if it.truncated {
		return nil, false, common.Errorf(common.ErrFormat, "avif: truncated box list")
	}
	return nil, false, nil
}

// boxPath descends through the named boxes.
func boxPath(b []byte, path ...string) ([]byte, bool, error) {
	for _, t := range path {
		var ok bool
		var err error
		b, ok, err = childBox(b, t)
		if err != nil || !ok {
			return nil, false, err
		}
	}
	return b, true, nil
}

func refers(ids []uint32, id uint32) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// imageTracks returns the color track and its alpha track (nil if none),
// selected like libavif: the color track is the first AV1 track with a
// track_ID and samples that is not an auxiliary ('auxl') of another; the
// alpha track is the first AV1 track that is an 'auxl' of it and whose
// auxi (if any) names an alpha URN. Handler types are not checked.
func (f *file) imageTracks() (color, alpha *trackInfo, err error) {
	ts, err := f.av1Tracks()
	if err != nil {
		return nil, nil, err
	}
	for _, t := range ts {
		if t.id != 0 && len(t.auxl) == 0 {
			color = t
			break
		}
	}
	if color == nil {
		return nil, nil, common.Errorf(common.ErrFormat, "avif: no AV1 image track")
	}
	for _, t := range ts {
		if t.id != 0 && (!t.hasAuxi || isAlphaURN(t.auxType)) && refers(t.auxl, color.id) {
			return color, t, nil
		}
	}
	return color, nil, nil
}

// av1Tracks parses the tracks with an av01 sample entry and samples.
func (f *file) av1Tracks() ([]*trackInfo, error) {
	var ts []*trackInfo
	it := boxIter{b: f.moov}
	for len(ts) < maxTracks {
		bx, ok := it.next()
		if !ok {
			break
		}
		if bx.truncated {
			return nil, common.Errorf(common.ErrFormat, "avif: trak overruns moov")
		}
		if !bx.is("trak") {
			continue
		}
		ti, err := f.parseTrack(bx.payload)
		if err != nil {
			return nil, err
		}
		if ti != nil {
			ts = append(ts, ti)
		}
	}
	if it.err != nil {
		return nil, it.err
	}
	return ts, nil
}

// parseTref reads the auxl and prem track references.
func parseTref(ti *trackInfo, tref []byte) error {
	it := boxIter{b: tref}
	for {
		bx, ok := it.next()
		if !ok {
			break
		}
		if bx.truncated {
			return common.Errorf(common.ErrFormat, "avif: box overruns tref")
		}
		var dst *[]uint32
		switch {
		case bx.is("auxl"):
			dst = &ti.auxl
		case bx.is("prem"):
			dst = &ti.prem
		default:
			continue
		}
		if len(bx.payload) < 4 {
			return common.Errorf(common.ErrFormat, "avif: empty track reference")
		}
		for off := 0; off+4 <= len(bx.payload) && len(*dst) < maxTrackRefs; off += 4 {
			// Zero is not a valid track_ID; libavif skips it.
			if id := be32u(bx.payload[off:]); id != 0 {
				*dst = append(*dst, id)
			}
		}
	}
	return it.err
}

func be32u(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

// parseTrack returns nil, nil for tracks without an av01 sample entry or
// without samples.
func (f *file) parseTrack(trak []byte) (*trackInfo, error) {
	stbl, ok, err := boxPath(trak, "mdia", "minf", "stbl")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil // not a media track (libavif skips it too)
	}
	ti := &trackInfo{}
	if tkhd, ok, err := childBox(trak, "tkhd"); err != nil {
		return nil, err
	} else if ok {
		r := reader{b: tkhd}
		v, _ := r.fullBox()
		if v == 1 {
			r.skip(8 + 8)
		} else {
			r.skip(4 + 4)
		}
		id := r.u32()
		if v == 1 {
			r.skip(4 + 8)
		} else {
			r.skip(4 + 4)
		}
		r.skip(8 + 2 + 2 + 2 + 2 + 36)
		w, h := r.u32(), r.u32()
		if r.ok() {
			ti.id = id
			ti.width, ti.height = int(w>>16), int(h>>16)
		}
	}
	if tref, ok, err := childBox(trak, "tref"); err != nil {
		return nil, err
	} else if ok {
		if err := parseTref(ti, tref); err != nil {
			return nil, err
		}
	}

	// Sample description: the av01 VisualSampleEntry.
	stsd, ok, err := childBox(stbl, "stsd")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil // no sample description: no codec, skipped
	}
	sr := reader{b: stsd}
	sr.fullBox()
	sr.u32() // entry_count
	if !sr.ok() {
		return nil, common.Errorf(common.ErrFormat, "avif: short stsd box")
	}
	entry, ok, err := childBox(sr.b, "av01")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	er := reader{b: entry}
	er.skip(6 + 2 + 2 + 2 + 12)
	ew, eh := int(er.u16()), int(er.u16())
	er.skip(4 + 4 + 4 + 2 + 32 + 2 + 2)
	if !er.ok() {
		return nil, common.Errorf(common.ErrFormat, "avif: short av01 sample entry")
	}
	if ti.width == 0 || ti.height == 0 {
		ti.width, ti.height = ew, eh
	}
	cit := boxIter{b: er.b}
	for {
		bx, ok := cit.next()
		if !ok {
			break
		}
		if bx.truncated {
			return nil, common.Errorf(common.ErrFormat, "avif: box overruns av01 sample entry")
		}
		switch {
		case bx.is("av1C") && !ti.hasAV1C:
			p := parseProperty(bx)
			if p.bad {
				return nil, common.Errorf(common.ErrFormat, "avif: malformed av1C")
			}
			ti.av1, ti.hasAV1C = p.av1, true
		case bx.is("colr") && !ti.colr.nclx:
			if p := parseProperty(bx); !p.bad && p.colr.nclx {
				ti.colr = p.colr
			}
		case bx.is("auxi") && !ti.hasAuxi:
			// Same layout as auxC: FullBox, aux_track_type string.
			r := reader{b: bx.payload}
			r.fullBox()
			ti.auxType, ti.hasAuxi = r.cstring(), true
		}
	}
	if cit.err != nil {
		return nil, cit.err
	}

	// Chunk offsets.
	var co reader
	var wide bool
	var nChunks uint32
	if stco, ok, err := childBox(stbl, "stco"); err != nil {
		return nil, err
	} else if ok {
		co = reader{b: stco}
	} else if co64, ok, err := childBox(stbl, "co64"); err != nil {
		return nil, err
	} else if ok {
		co, wide = reader{b: co64}, true
	} else {
		return nil, common.Errorf(common.ErrFormat, "avif: track without chunk offsets")
	}
	co.fullBox()
	nChunks = co.u32()
	if !co.ok() {
		return nil, common.Errorf(common.ErrFormat, "avif: short chunk offset box")
	}
	if nChunks == 0 {
		return nil, nil // no samples: skipped, as libavif does
	}
	chunkOff := func() uint64 {
		if wide {
			return co.u64()
		}
		return uint64(co.u32())
	}

	// Sample sizes.
	stsz, ok, err := childBox(stbl, "stsz")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, common.Errorf(common.ErrUnsupported, "avif: track without stsz")
	}
	zr := reader{b: stsz}
	zr.fullBox()
	fixed := uint64(zr.u32())
	count := zr.u32()
	if !zr.ok() || count == 0 {
		return nil, common.Errorf(common.ErrFormat, "avif: empty stsz")
	}
	sampleSize := func() uint64 {
		if fixed != 0 {
			return fixed
		}
		return uint64(zr.u32())
	}

	// Sample 0 starts chunk 1.
	off := chunkOff()
	size := sampleSize()
	if !co.ok() || !zr.ok() {
		return nil, common.Errorf(common.ErrFormat, "avif: short sample tables")
	}
	ti.sampleOff, ti.sampleSize = off, size
	ti.dataEnd = satAdd(off, size)

	// The end of all sample data, from the sample-to-chunk table (libavif
	// refuses a complete file whose samples run past its end). Work is
	// bounded by the table sizes present.
	stsc, ok, err := childBox(stbl, "stsc")
	if err != nil || !ok {
		return ti, err
	}
	sc := reader{b: stsc}
	sc.fullBox()
	nEntries := sc.u32()
	type stscEntry struct{ first, perChunk uint32 }
	readEntry := func() (stscEntry, bool) {
		if nEntries == 0 {
			return stscEntry{}, false
		}
		nEntries--
		e := stscEntry{sc.u32(), sc.u32()}
		sc.u32() // sample_description_index
		return e, true
	}
	cur, ok := readEntry()
	next, hasNext := readEntry()
	if !ok || cur.first != 1 || !sc.ok() {
		return nil, common.Errorf(common.ErrFormat, "avif: bad stsc box")
	}
	samples := uint64(count) - 1 // sample 0 is accounted for
	chunkSize := size
	for c := uint32(1); ; {
		// Rest of chunk c (1-based); chunk 1 already holds sample 0.
		k := uint64(cur.perChunk)
		if c == 1 {
			k = max(k, 1) - 1
		}
		k = min(k, samples)
		samples -= k
		if fixed != 0 {
			chunkSize = satAdd(chunkSize, k*fixed)
		} else {
			for ; k > 0 && zr.ok(); k-- {
				chunkSize = satAdd(chunkSize, sampleSize())
			}
			if !zr.ok() {
				return nil, common.Errorf(common.ErrFormat, "avif: short stsz box")
			}
		}
		ti.dataEnd = max(ti.dataEnd, satAdd(off, chunkSize))
		c++
		if samples == 0 || c > nChunks {
			break
		}
		off, chunkSize = chunkOff(), 0
		if !co.ok() {
			return nil, common.Errorf(common.ErrFormat, "avif: short chunk offset box")
		}
		for hasNext && next.first <= c {
			if next.first <= cur.first {
				return nil, common.Errorf(common.ErrFormat, "avif: bad stsc box")
			}
			cur = next
			next, hasNext = readEntry()
			if !sc.ok() {
				return nil, common.Errorf(common.ErrFormat, "avif: short stsc box")
			}
		}
	}
	return ti, nil
}

// satAdd adds without wrapping around.
func satAdd(a, b uint64) uint64 {
	if a+b < a {
		return ^uint64(0)
	}
	return a + b
}
