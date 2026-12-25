package webm

import (
	"errors"
	"math"
	"time"

	"browser/media"
)

var (
	errBlock = errors.Join(media.ErrInvalid, errors.New("webm: malformed block"))
	errLace  = errors.Join(media.ErrInvalid, errors.New("webm: malformed lacing"))
	errTime  = errors.Join(media.ErrInvalid, errors.New("webm: timestamp out of range"))
)

// groupInfo carries the BlockGroup children that affect a Block.
type groupInfo struct {
	haveDur bool
	dur     uint64 // BlockDuration in ticks
	hasRef  bool   // a ReferenceBlock is present: not a keyframe
	discard int64  // DiscardPadding in ns
}

// parseBlockGroup splits a BlockGroup body into its Block body and info.
// The Block body aliases b.
func parseBlockGroup(b []byte) (block []byte, g groupInfo, err error) {
	it := elemIter{b: b}
	found := false
	for {
		id, d, ok := it.next()
		if !ok {
			break
		}
		switch id {
		case idBlock:
			if !found {
				block, found = d, true
			}
		case idBlockDuration:
			if v, ok := getUint(d); ok {
				g.dur, g.haveDur = v, true
			}
		case idReferenceBlock:
			g.hasRef = true
		case idDiscardPadding:
			if v, ok := getInt(d); ok && v > 0 && v < int64(time.Hour) {
				g.discard = v
			}
		}
	}
	if it.err != nil {
		return nil, g, errors.Join(errBlock, it.err)
	}
	if !found {
		return nil, g, nil
	}
	return block, g, nil
}

// splitLaces splits the frames of a block payload (the bytes after the
// flags byte) for lacing mode 0-3 (none, Xiph, fixed, EBML). Frames alias
// b and are capped so appending to one never overwrites another.
func splitLaces(b []byte, lacing int) ([][]byte, error) {
	if lacing == 0 {
		return [][]byte{b[:len(b):len(b)]}, nil
	}
	if len(b) < 1 {
		return nil, errLace
	}
	count := int(b[0]) + 1
	b = b[1:]
	sizes := make([]int, count)
	switch lacing {
	case 1: // Xiph
		off, total := 0, 0
		for i := 0; i < count-1; i++ {
			s := 0
			for {
				if off >= len(b) {
					return nil, errLace
				}
				v := int(b[off])
				off++
				if s > len(b)-total-v {
					return nil, errLace
				}
				s += v
				if v != 255 {
					break
				}
			}
			sizes[i] = s
			total += s
		}
		b = b[off:]
		if total > len(b) {
			return nil, errLace
		}
		sizes[count-1] = len(b) - total
	case 2: // fixed size
		if len(b)%count != 0 {
			return nil, errLace
		}
		for i := range sizes {
			sizes[i] = len(b) / count
		}
	case 3: // EBML
		if count == 1 {
			sizes[0] = len(b)
			break
		}
		off := 0
		v, n := readSize(b, 8)
		if n <= 0 || v == unknownSize || v > int64(len(b)) {
			return nil, errLace
		}
		off += n
		sizes[0] = int(v)
		total := sizes[0]
		prev := v
		for i := 1; i < count-1; i++ {
			if off >= len(b) {
				return nil, errLace
			}
			l := vintLen(b[off])
			if l == 0 || off+l > len(b) {
				return nil, errLace
			}
			raw := int64(b[off]) & (0xFF >> l)
			for j := 1; j < l; j++ {
				raw = raw<<8 | int64(b[off+j])
			}
			off += l
			bias := int64(1)<<(7*l-1) - 1
			s := prev + raw - bias
			if s < 0 || s > int64(len(b)) {
				return nil, errLace
			}
			sizes[i] = int(s)
			prev = s
			total += int(s)
			if total > len(b) {
				return nil, errLace
			}
		}
		b = b[off:]
		if total > len(b) {
			return nil, errLace
		}
		sizes[count-1] = len(b) - total
	default:
		return nil, errLace
	}
	frames := make([][]byte, count)
	off := 0
	for i, s := range sizes {
		if off+s > len(b) {
			return nil, errLace
		}
		frames[i] = b[off : off+s : off+s]
		off += s
	}
	return frames, nil
}

// scaleTicks converts ticks to ns with the segment and track scales.
func (h *header) scaleTicks(ticks int64, ti *trackInfo) (time.Duration, error) {
	lim := int64(maxNs) / h.tsScale
	if ticks > lim || ticks < -lim {
		return 0, errTime
	}
	ns := ticks * h.tsScale
	if ti.scale != 1 {
		f := float64(ns) * ti.scale
		if math.IsNaN(f) || f > maxNs || f < -maxNs {
			return 0, errTime
		}
		ns = int64(f)
	}
	return time.Duration(ns), nil
}

// parseBlock decodes a SimpleBlock (g == nil) or Block body into samples
// appended to out. b must be owned by the caller exclusively: sample Data
// aliases it (non-overlapping, capped). Blocks of unknown tracks are
// skipped.
func (h *header) parseBlock(b []byte, g *groupInfo, clusterTS int64, out []media.Sample) ([]media.Sample, error) {
	num, n := readSize(b, 8)
	if n <= 0 || num == unknownSize || len(b) < n+3 {
		return out, errBlock
	}
	ti := h.track(uint64(num))
	if ti == nil {
		return out, nil
	}
	rel := int64(int16(uint16(b[n])<<8 | uint16(b[n+1])))
	flags := b[n+2]
	frames, err := splitLaces(b[n+3:], int(flags>>1)&3)
	if err != nil {
		return out, err
	}
	if clusterTS > maxNs || clusterTS < -maxNs {
		return out, errTime
	}
	pts, err := h.scaleTicks(clusterTS+rel, ti)
	if err != nil {
		return out, err
	}
	// Timestamps are the block timestamps, unshifted (as Chromium's WebM
	// parser): CodecDelay stays in Track.CodecDelay and the decoder
	// discards that much output at the start. (ffmpeg subtracts it.)
	key := true
	if ti.t.Kind == media.KindVideo {
		if g == nil {
			key = flags&0x80 != 0
		} else {
			key = !g.hasRef
		}
	}
	var blockDur time.Duration
	switch {
	case g != nil && g.haveDur:
		if g.dur > uint64(maxNs) {
			return out, errTime
		}
		if blockDur, err = h.scaleTicks(int64(g.dur), ti); err != nil {
			return out, err
		}
	case ti.defaultDur > 0:
		blockDur = time.Duration(ti.defaultDur) * time.Duration(len(frames))
	}
	per := blockDur / time.Duration(len(frames))
	// Decoded output of the whole block: header stripping adds at most
	// 256 bytes per frame (256 laced frames: 64 KiB), so only zlib (text
	// tracks) can reach this, one decompressed frame per block being the
	// real use; 256 laced zlib frames were 64 MiB per block.
	budget := len(b) + maxZlibFrame
	for i, f := range frames {
		for _, enc := range ti.encodings {
			if enc.encrypt {
				break
			}
			limit := media.MaxSampleSize
			if enc.zlib {
				limit = maxZlibFrame
			}
			if f, err = decodeOne(enc, f, limit); err != nil {
				return out, err
			}
		}
		if len(f) > media.MaxSampleSize {
			return out, errors.Join(media.ErrTooLarge, errors.New("webm: frame too large"))
		}
		if budget -= len(f); budget < 0 {
			return out, errors.Join(media.ErrTooLarge, errors.New("webm: block decodes too large"))
		}
		dur := per
		if dur == 0 && ti.t.Codec == media.CodecOpus {
			dur = opusDuration(f) // as Chromium, from the TOC
		}
		s := media.Sample{
			Track:    ti.t.ID,
			PTS:      pts + time.Duration(i)*per,
			Duration: dur,
			Key:      key,
			Data:     f,
		}
		s.DTS = s.PTS
		if i == len(frames)-1 && g != nil {
			s.DiscardPadding = time.Duration(g.discard)
		}
		out = append(out, s)
	}
	return out, nil
}

// opusDuration returns the duration of an Opus packet from its TOC byte
// (RFC 6716 section 3.1); 0 for malformed packets.
func opusDuration(p []byte) time.Duration {
	if len(p) == 0 {
		return 0
	}
	cfg := int(p[0] >> 3)
	var frame time.Duration
	switch {
	case cfg < 12: // SILK: 10, 20, 40, 60 ms
		frame = [4]time.Duration{10, 20, 40, 60}[cfg&3] * time.Millisecond
	case cfg < 16: // hybrid: 10, 20 ms
		frame = [2]time.Duration{10, 20}[cfg&1] * time.Millisecond
	default: // CELT: 2.5, 5, 10, 20 ms
		frame = [4]time.Duration{2500, 5000, 10000, 20000}[cfg&3] * time.Microsecond
	}
	n := 1
	switch p[0] & 3 {
	case 1, 2:
		n = 2
	case 3:
		if len(p) < 2 {
			return 0
		}
		n = int(p[1] & 0x3F)
	}
	d := frame * time.Duration(n)
	if n == 0 || d > 120*time.Millisecond {
		return 0
	}
	return d
}
