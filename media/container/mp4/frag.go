package mp4

import (
	"cmp"
	"encoding/binary"
	"math/bits"
	"slices"

	"browser/media"
)

// maxMoofSamples caps the samples of one moof.
const maxMoofSamples = 1 << 20

func cmpOff(a, b fragSample) int { return cmp.Compare(a.off, b.off) }

// fragSample is one sample of a movie fragment (moof).
type fragSample struct {
	tr   int   // index into movie.tracks
	off  int64 // absolute offset of the data (file or byte-stream position)
	dts  int64 // track timescale, before the edit shift
	size uint32
	dur  uint32
	cto  int32
	key  bool
}

const (
	tfhdBaseDataOffset    = 0x1
	tfhdSampleDescIndex   = 0x2
	tfhdDefaultDuration   = 0x8
	tfhdDefaultSize       = 0x10
	tfhdDefaultFlags      = 0x20
	tfhdDurationIsEmpty   = 0x10000
	tfhdDefaultBaseIsMoof = 0x20000
	trunDataOffset        = 0x1
	trunFirstSampleFlags  = 0x4
	trunSampleDuration    = 0x100
	trunSampleSize        = 0x200
	trunSampleFlags       = 0x400
	trunSampleCompOffset  = 0x800
	sampleIsNonSyncSample = 0x10000
)

// parseMoof expands a moof payload (moofOff = position of the moof box
// start, the default base data offset) into samples sorted by data
// offset. strict rejects trafs of unknown tracks (MSE); otherwise they are
// skipped. Track decode-time continuations (no tfdt) are updated.
func parseMoof(b []byte, moofOff int64, mv *movie, strict bool) ([]fragSample, error) {
	var out []fragSample
	prevEnd := moofOff // end of the previous traf's data
	first := true
	it := boxIter{b: b}
	for it.next() {
		if it.typ != fourcc("traf") {
			continue
		}
		var tfhd, tfdt []byte
		tit := boxIter{b: it.data}
		for tit.next() {
			switch tit.typ {
			case fourcc("tfhd"):
				if tfhd == nil {
					tfhd = tit.data
				}
			case fourcc("tfdt"):
				if tfdt == nil {
					tfdt = tit.data
				}
			}
		}
		if tit.err != nil {
			return nil, tit.err
		}
		if tfhd == nil {
			return nil, errInvalid("traf without tfhd")
		}
		r := reader{b: tfhd}
		_, fl := r.fullBox()
		id := r.u32()
		ti := -1
		for i, t := range mv.tracks {
			if uint32(t.t.ID) == id {
				ti = i
				break
			}
		}
		if ti < 0 {
			if strict && !slices.Contains(mv.ignored, id) {
				return nil, errInvalid("traf for unknown track %d", id)
			}
			first = false
			continue
		}
		tr := mv.tracks[ti]
		base := prevEnd
		if first || fl&tfhdDefaultBaseIsMoof != 0 {
			base = moofOff
		}
		if fl&tfhdBaseDataOffset != 0 {
			v := r.u64()
			if v > 1<<62 {
				return nil, errInvalid("base_data_offset out of range")
			}
			base = int64(v)
		}
		if fl&tfhdSampleDescIndex != 0 {
			r.skip(4)
		}
		defDur, defSize, defFlags := tr.trex.dur, tr.trex.size, tr.trex.flags
		if fl&tfhdDefaultDuration != 0 {
			defDur = r.u32()
		}
		if fl&tfhdDefaultSize != 0 {
			defSize = r.u32()
		}
		if fl&tfhdDefaultFlags != 0 {
			defFlags = r.u32()
		}
		if r.err {
			return nil, errInvalid("tfhd truncated")
		}
		first = false
		dts := tr.nextDTS
		if tfdt != nil {
			dr := reader{b: tfdt}
			v, _ := dr.fullBox()
			if v == 1 {
				dts = int64(dr.u64() & (1<<62 - 1))
			} else {
				dts = int64(dr.u32())
			}
			if dr.err {
				return nil, errInvalid("tfdt truncated")
			}
		}
		pos := base
		audio := tr.t.Kind == media.KindAudio
		tit = boxIter{b: it.data}
		for tit.next() {
			if tit.typ != fourcc("trun") || fl&tfhdDurationIsEmpty != 0 {
				continue
			}
			r := reader{b: tit.data}
			_, tf := r.fullBox()
			n := r.u32()
			if tf&trunDataOffset != 0 {
				pos = base + int64(int32(r.u32()))
			}
			firstFlags, hasFirst := uint32(0), tf&trunFirstSampleFlags != 0
			if hasFirst {
				firstFlags = r.u32()
			}
			if r.err {
				return nil, errInvalid("trun truncated")
			}
			esz := 4 * bits.OnesCount32(tf&(trunSampleDuration|trunSampleSize|trunSampleFlags|trunSampleCompOffset))
			if uint64(n)*uint64(esz) > uint64(r.left()) {
				return nil, errInvalid("trun claims %d samples, %d bytes present", n, r.left())
			}
			// Samples with per-entry fields are bounded by the moof size
			// (checked above); samples using only defaults are bounded
			// so a tiny moof cannot request millions of them.
			// Samples of default size 0 consume no mdat bytes either, so
			// nothing else bounds them: a 100-byte moof+mdat yielded 2^17
			// of them, accumulated across a whole MSE append. Bound them
			// by the moof size.
			limit := min(maxMoofSamples, 1<<17+uint64(len(b)))
			if tf&trunSampleSize == 0 && defSize == 0 {
				limit = min(limit, uint64(len(b)))
			}
			if uint64(len(out))+uint64(n) > limit {
				return nil, errTooLarge("moof with more than %d samples", uint64(len(out))+uint64(n))
			}
			if out == nil {
				// (n is bounded above: sized exactly, appending from a
				// small start allocated twice the table)
				out = make([]fragSample, 0, n)
			}
			e := r.rest()
			for i := 0; i < int(n); i++ {
				d, sz, sf := defDur, defSize, defFlags
				var cto int32
				if tf&trunSampleDuration != 0 {
					d = binary.BigEndian.Uint32(e)
					e = e[4:]
				}
				if tf&trunSampleSize != 0 {
					sz = binary.BigEndian.Uint32(e)
					e = e[4:]
				}
				if tf&trunSampleFlags != 0 {
					sf = binary.BigEndian.Uint32(e)
					e = e[4:]
				} else if i == 0 && hasFirst {
					sf = firstFlags
				}
				if tf&trunSampleCompOffset != 0 {
					cto = int32(binary.BigEndian.Uint32(e))
					e = e[4:]
				}
				if sz > media.MaxSampleSize {
					return nil, errTooLarge("sample of %d bytes", sz)
				}
				if pos < 0 || pos > 1<<62 {
					return nil, errInvalid("sample data offset out of range")
				}
				if d >= 1<<31 {
					d = 0
				}
				out = append(out, fragSample{tr: ti, off: pos, dts: dts, size: sz, dur: d, cto: cto,
					key: audio || sf&sampleIsNonSyncSample == 0})
				pos += int64(sz)
				dts += int64(d)
			}
		}
		if tit.err != nil {
			return nil, tit.err
		}
		prevEnd = pos
		tr.nextDTS = dts
	}
	if it.err != nil {
		return nil, it.err
	}
	if !slices.IsSortedFunc(out, cmpOff) {
		slices.SortStableFunc(out, cmpOff)
	}
	return out, nil
}

// sample converts a fragment sample to a media.Sample (edit shift
// applied).
func (mv *movie) sample(fs *fragSample, data []byte) media.Sample {
	tr := mv.tracks[fs.tr]
	return media.Sample{
		Track:    tr.t.ID,
		DTS:      ticksToDur(fs.dts-tr.editOffset, tr.timescale),
		PTS:      ticksToDur(fs.dts+int64(fs.cto)-tr.editOffset, tr.timescale),
		Duration: ticksToDur(int64(fs.dur), tr.timescale),
		Key:      fs.key,
		Data:     data,
	}
}
