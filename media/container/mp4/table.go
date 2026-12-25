package mp4

import (
	"encoding/binary"

	"browser/media"
)

// sampleInfo is one expanded sample-table entry (or, for PCM, a group of
// consecutive frames of one chunk).
type sampleInfo struct {
	off  int64
	dts  int64 // decode time in track timescale, before the edit shift
	size uint32
	dur  uint32
	cto  int32
	key  bool
}

// countedTable validates a FullBox table "entry_count + entries" and
// returns the entry count and the entries' bytes.
func countedTable(b []byte, entrySize int) (int, []byte, error) {
	r := reader{b: b}
	r.fullBox()
	n := r.u32()
	if r.err {
		return 0, nil, errInvalid("table header truncated")
	}
	rest := r.rest()
	if uint64(n)*uint64(entrySize) > uint64(len(rest)) {
		return 0, nil, errInvalid("table claims %d entries, %d bytes present", n, len(rest))
	}
	return int(n), rest, nil
}

// buildTable expands the track's sample tables in O(samples + chunks).
// budget is the remaining MaxSamples allowance (decremented); fileLimit
// > 0 bounds the sample count by the file size (each sample needs at
// least one byte of the file).
func buildTable(tr *track, budget *int, fileLimit int64) ([]sampleInfo, error) {
	// sizes
	var n int
	var constSize uint32
	var sizes []byte
	var fieldBits int
	switch {
	case tr.stsz != nil:
		r := reader{b: tr.stsz}
		r.fullBox()
		constSize = r.u32()
		cnt := r.u32()
		if r.err {
			return nil, errInvalid("stsz truncated")
		}
		n = int(min(cnt, 1<<31-1))
		if constSize == 0 {
			sizes = r.rest()
			fieldBits = 32
			if uint64(n)*4 > uint64(len(sizes)) {
				return nil, errInvalid("stsz claims %d samples, %d bytes present", n, len(sizes))
			}
		}
	case tr.stz2 != nil:
		r := reader{b: tr.stz2}
		r.fullBox()
		r.skip(3)
		fieldBits = int(r.u8())
		cnt := r.u32()
		if r.err || (fieldBits != 4 && fieldBits != 8 && fieldBits != 16) {
			return nil, errInvalid("stz2")
		}
		n = int(min(cnt, 1<<31-1))
		sizes = r.rest()
		if (uint64(n)*uint64(fieldBits)+7)/8 > uint64(len(sizes)) {
			return nil, errInvalid("stz2 claims %d samples, %d bytes present", n, len(sizes))
		}
	default:
		return nil, nil
	}
	if n == 0 {
		return nil, nil
	}
	sizeAt := func(i int) uint32 {
		switch fieldBits {
		case 32:
			return binary.BigEndian.Uint32(sizes[4*i:])
		case 16:
			return uint32(binary.BigEndian.Uint16(sizes[2*i:]))
		case 8:
			return uint32(sizes[i])
		case 4:
			v := sizes[i/2]
			if i&1 == 0 {
				return uint32(v >> 4)
			}
			return uint32(v & 15)
		}
		return constSize
	}
	if fileLimit > 0 && int64(n) > fileLimit {
		return nil, errTooLarge("track %d: %d samples in a %d-byte file", tr.t.ID, n, fileLimit)
	}

	// chunk offsets
	var nChunks int
	var chunks []byte
	co64 := false
	var err error
	switch {
	case tr.stco != nil:
		nChunks, chunks, err = countedTable(tr.stco, 4)
	case tr.co64 != nil:
		nChunks, chunks, err = countedTable(tr.co64, 8)
		co64 = true
	default:
		return nil, errInvalid("track %d: no chunk offsets", tr.t.ID)
	}
	if err != nil {
		return nil, err
	}
	chunkOff := func(i int) int64 {
		if co64 {
			v := binary.BigEndian.Uint64(chunks[8*i:])
			if v > 1<<62 {
				return -1
			}
			return int64(v)
		}
		return int64(binary.BigEndian.Uint32(chunks[4*i:]))
	}
	if tr.stsc == nil {
		return nil, errInvalid("track %d: no stsc", tr.t.ID)
	}
	nStsc, stsc, err := countedTable(tr.stsc, 12)
	if err != nil {
		return nil, err
	}
	nStts, stts := 0, []byte(nil)
	if tr.stts != nil {
		if nStts, stts, err = countedTable(tr.stts, 8); err != nil {
			return nil, err
		}
	}
	nCtts, ctts := 0, []byte(nil)
	if tr.ctts != nil {
		if nCtts, ctts, err = countedTable(tr.ctts, 8); err != nil {
			nCtts = 0 // tolerate a broken ctts
		}
	}

	pcmGroup := tr.pcmFrameBytes > 0 && fieldBits == 0
	if pcmGroup {
		return buildPCMTable(tr, budget, n, constSize, nChunks, chunkOff, nStsc, stsc, nStts, stts)
	}

	if n > *budget {
		return nil, errTooLarge("sample tables exceed %d samples", MaxSamples)
	}
	// Pre-count the samples actually mapped by stsc so a tiny stsz with a huge
	// declared count and a 1-chunk stsc cannot allocate a 128 MiB backing array.
	mapped := 0
	for i := 0; i < nStsc && mapped < n; i++ {
		first := int64(binary.BigEndian.Uint32(stsc[12*i:]))
		spc := int64(binary.BigEndian.Uint32(stsc[12*i+4:]))
		next := int64(nChunks) + 1
		if i+1 < nStsc {
			next = int64(binary.BigEndian.Uint32(stsc[12*(i+1):]))
		}
		if first < 1 || next < first {
			return nil, errInvalid("track %d: stsc entries out of order", tr.t.ID)
		}
		if next > int64(nChunks)+1 {
			next = int64(nChunks) + 1
		}
		if chunks := next - first; chunks > 0 && spc > 0 {
			rem := int64(n - mapped)
			if chunks > rem/spc {
				mapped = n
			} else {
				mapped += int(chunks * spc)
			}
		}
	}
	if mapped > *budget {
		return nil, errTooLarge("sample tables exceed %d samples", MaxSamples)
	}
	out := make([]sampleInfo, mapped)
	si := 0
	for i := 0; i < nStsc && si < mapped; i++ {
		first := int64(binary.BigEndian.Uint32(stsc[12*i:]))
		spc := int64(binary.BigEndian.Uint32(stsc[12*i+4:]))
		next := int64(nChunks) + 1
		if i+1 < nStsc {
			next = int64(binary.BigEndian.Uint32(stsc[12*(i+1):]))
		}
		if next > int64(nChunks)+1 {
			next = int64(nChunks) + 1
		}
		for ch := first; ch < next && si < mapped; ch++ {
			off := chunkOff(int(ch - 1))
			if off < 0 {
				return nil, errInvalid("chunk offset out of range")
			}
			for k := int64(0); k < spc && si < mapped; k++ {
				sz := sizeAt(si)
				out[si].off = off
				out[si].size = sz
				off += int64(sz)
				si++
			}
		}
	}
	out = out[:si]
	n = si
	*budget -= n

	// decode times
	var dts int64
	si = 0
	var last uint32
	for i := 0; i < nStts && si < n; i++ {
		cnt := binary.BigEndian.Uint32(stts[8*i:])
		d := binary.BigEndian.Uint32(stts[8*i+4:])
		if d >= 1<<31 {
			d = 0 // negative deltas (broken muxers): clamp
		}
		last = d
		for k := uint32(0); k < cnt && si < n; k++ {
			out[si].dts, out[si].dur = dts, d
			dts += int64(d)
			si++
		}
	}
	for ; si < n; si++ {
		out[si].dts, out[si].dur = dts, last
		dts += int64(last)
	}
	// composition offsets (v0 offsets are read as signed too, like
	// FFmpeg and Chromium)
	si = 0
	for i := 0; i < nCtts && si < n; i++ {
		cnt := binary.BigEndian.Uint32(ctts[8*i:])
		o := int32(binary.BigEndian.Uint32(ctts[8*i+4:]))
		for k := uint32(0); k < cnt && si < n; k++ {
			out[si].cto = o
			si++
		}
	}
	// sync samples
	if tr.stss == nil || tr.t.Kind == media.KindAudio {
		for i := range out {
			out[i].key = true
		}
	} else if nSync, ss, err := countedTable(tr.stss, 4); err == nil {
		for i := 0; i < nSync; i++ {
			k := binary.BigEndian.Uint32(ss[4*i:])
			if k >= 1 && int64(k) <= int64(n) {
				out[k-1].key = true
			}
		}
	}
	return out, nil
}

// buildPCMTable groups the constant-size PCM frames of each chunk into
// samples of at most maxPCMFrames frames.
func buildPCMTable(tr *track, budget *int, n int, constSize uint32, nChunks int, chunkOff func(int) int64,
	nStsc int, stsc []byte, nStts int, stts []byte) ([]sampleInfo, error) {
	frameBytes := int64(tr.pcmFrameBytes)
	if int64(constSize) > frameBytes {
		frameBytes = int64(constSize)
	}
	if frameBytes > media.MaxSampleSize {
		return nil, errTooLarge("pcm frame of %d bytes", frameBytes)
	}
	maxG := min(int64(maxPCMFrames), media.MaxSampleSize/frameBytes)
	delta := uint32(1)
	if nStts > 0 {
		if d := binary.BigEndian.Uint32(stts[4:]); d > 0 && d < 1<<16 {
			delta = d
		}
	}
	var out []sampleInfo
	frames := 0 // frames assigned so far
	for i := 0; i < nStsc && frames < n; i++ {
		first := int64(binary.BigEndian.Uint32(stsc[12*i:]))
		spc := int64(binary.BigEndian.Uint32(stsc[12*i+4:]))
		next := int64(nChunks) + 1
		if i+1 < nStsc {
			next = int64(binary.BigEndian.Uint32(stsc[12*(i+1):]))
		}
		if first < 1 || next < first {
			return nil, errInvalid("track %d: stsc entries out of order", tr.t.ID)
		}
		if next > int64(nChunks)+1 {
			next = int64(nChunks) + 1
		}
		for ch := first; ch < next && frames < n; ch++ {
			off := chunkOff(int(ch - 1))
			if off < 0 {
				return nil, errInvalid("chunk offset out of range")
			}
			left := min(spc, int64(n-frames))
			for left > 0 {
				g := min(left, maxG)
				if len(out) >= *budget {
					return nil, errTooLarge("sample tables exceed %d samples", MaxSamples)
				}
				out = append(out, sampleInfo{off: off, size: uint32(g * frameBytes), dts: int64(frames) * int64(delta),
					dur: uint32(g) * delta, key: true})
				off += g * frameBytes
				frames += int(g)
				left -= g
			}
		}
	}
	*budget -= len(out)
	return out, nil
}
