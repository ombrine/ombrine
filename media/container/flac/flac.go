// Package flac demuxes native FLAC files ("fLaC" + metadata blocks +
// frames, optionally behind an ID3v2 tag). Frames are delimited by
// scanning for the next frame header and checking the frame CRC-16, so no
// frame decoding is needed; seeking uses the SEEKTABLE when present and a
// bounded bisection over frame headers otherwise.
//
// The track's Config is the 34-byte STREAMINFO.
package flac

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"slices"
	"time"

	"browser/media"
	"browser/media/codec/audio/flac"
)

func init() {
	media.RegisterContainer(&media.ContainerFormat{
		Name:      "flac",
		MIMETypes: []string{"audio/flac", "audio/x-flac"},
		Sniff:     Sniff,
		Open:      func(src media.Source) (media.Demuxer, error) { return Open(src) },
	})
}

// Sniff reports whether head starts a FLAC file ("fLaC", possibly after
// an ID3v2 tag whose end lies within head).
func Sniff(head []byte) bool {
	if len(head) >= 4 && string(head[:4]) == "fLaC" {
		return true
	}
	if n := id3Size(head); n > 0 && n+4 <= len(head) {
		return string(head[n:n+4]) == "fLaC"
	}
	return false
}

// id3Size returns the total size of an ID3v2 tag at the start of b (0 if
// none).
func id3Size(b []byte) int {
	if len(b) < 10 || string(b[:3]) != "ID3" || b[3] == 0xFF || b[4] == 0xFF ||
		(b[6]|b[7]|b[8]|b[9])&0x80 != 0 {
		return 0
	}
	n := int(b[6])<<21 | int(b[7])<<14 | int(b[8])<<7 | int(b[9])
	n += 10
	if b[5]&0x10 != 0 {
		n += 10 // footer
	}
	return n
}

const (
	maxMetadataBlocks = 1024
	maxSeekPoints     = 1 << 16
	scanWindow        = 64 << 10
	// maxScanPerCall bounds the bytes a single ReadSample/Seek examines
	// while resynchronising over corrupt data.
	maxScanPerCall = 64 << 20
	maxBisectSteps = 64
)

type seekPoint struct {
	sample int64
	offset int64 // relative to the first frame
}

// Demuxer reads one FLAC file. It implements media.Demuxer.
type Demuxer struct {
	w          window
	info       flac.StreamInfo
	track      media.Track
	firstFrame int64
	seek       []seekPoint

	off      int64 // next frame header (or resync start)
	nominal  int   // fixed block size for frame-number streams (0 = unknown yet)
	strategy int8  // blocking strategy of the stream: -1 unknown, 0 fixed, 1 variable
	// Parameters every frame must share (from the first frame header).
	refCh, refBps, refRate int
	eof                    bool

	durCache    time.Duration
	durDone     bool
	rawFirstEnd int64         // >0 when opened as a raw stream (end of verified first frame)
	rawFirstDur time.Duration // duration of the verified first raw frame
}

// Open parses the metadata of a FLAC file. It returns media.ErrNeedMore
// while the metadata has not been received yet.
func Open(src media.Source) (*Demuxer, error) {
	d := &Demuxer{w: window{src: src}}
	var off int64
	for range 16 { // stacked ID3v2 tags
		b, err := d.w.get(off, 10)
		if err != nil {
			return nil, headerErr(err)
		}
		n := id3Size(b)
		if n == 0 {
			break
		}
		off += int64(n)
	}
	b, err := d.w.get(off, 4)
	if err != nil {
		return nil, headerErr(err)
	}
	haveInfo := false
	raw := false
	if string(b) == "fLaC" {
		off += 4
		for i := 0; ; i++ {
			if i >= maxMetadataBlocks {
				return nil, errors.Join(media.ErrTooLarge, errors.New("flac: too many metadata blocks"))
			}
			b, err := d.w.get(off, 4)
			if err != nil {
				return nil, headerErr(err)
			}
			last := b[0]&0x80 != 0
			typ := b[0] & 0x7f
			n := int(b[1])<<16 | int(b[2])<<8 | int(b[3])
			body := off + 4
			switch {
			case typ == flac.BlockStreamInfo && !haveInfo:
				if n < flac.StreamInfoSize {
					return nil, errors.Join(media.ErrInvalid, errors.New("flac: short STREAMINFO"))
				}
				sb, err := d.w.get(body, flac.StreamInfoSize)
				if err != nil {
					return nil, headerErr(err)
				}
				if d.info, err = flac.ParseStreamInfo(sb); err != nil {
					return nil, errors.Join(media.ErrInvalid, err)
				}
				d.track.Config = slices.Clone(sb)
				haveInfo = true
			case typ == flac.BlockSeekTable && d.seek == nil:
				cnt := min(n/18, maxSeekPoints)
				sb, err := d.w.get(body, cnt*18)
				if err != nil {
					return nil, headerErr(err)
				}
				d.seek = parseSeekTable(sb)
			case typ == 127:
				return nil, errors.Join(media.ErrInvalid, errors.New("flac: invalid metadata block type"))
			}
			off = body + int64(n)
			if last {
				break
			}
		}
	} else if b[0] == 0xFF && b[1]&0xFE == 0xF8 {
		raw = true
	} else {
		return nil, errors.Join(media.ErrInvalid, errors.New("flac: missing fLaC marker"))
	}
	d.firstFrame, d.off = off, off
	d.strategy = -1
	var firstHdr flac.FrameHeader
	haveFirstHdr := false
	// The first frame header is the ground truth: STREAMINFO may be
	// missing or wrong (channels, bit depth) in damaged files, and raw
	// streams carry no metadata blocks at all.
	if hb, err := d.w.get(off, flac.MaxHeaderSize); err == nil || err == io.EOF {
		if h, herr := flac.ParseFrameHeader(hb); herr == nil {
			firstHdr, haveFirstHdr = h, true
			if !haveInfo {
				if h.SampleRate == 0 || h.BitsPerSample == 0 {
					return nil, errors.Join(media.ErrInvalid, errors.New("flac: no STREAMINFO"))
				}
				d.info = flac.StreamInfo{SampleRate: h.SampleRate, Channels: h.Channels, BitsPerSample: h.BitsPerSample}
				if !h.VariableBlockSize && h.BlockSize >= 16 && h.BlockSize <= 65535 {
					d.info.MinBlockSize = h.BlockSize
					d.info.MaxBlockSize = h.BlockSize
				}
				d.track.Config = d.info.Bytes()
				haveInfo = true
			}
			d.learnRef(h)
		}
	} else if !haveInfo {
		return nil, err
	}
	if !haveInfo {
		return nil, errors.Join(media.ErrInvalid, errors.New("flac: no STREAMINFO"))
	}
	if d.refCh == 0 {
		d.refCh, d.refBps, d.refRate = d.info.Channels, d.info.BitsPerSample, d.info.SampleRate
	}
	si := d.info
	if si.Channels > media.MaxChannels || si.SampleRate > media.MaxSampleRate || si.BitsPerSample > 32 {
		return nil, errors.Join(media.ErrUnsupported, errors.New("flac: stream parameters out of range"))
	}
	if si.MinBlockSize == si.MaxBlockSize && si.MinBlockSize >= 16 {
		d.nominal = si.MinBlockSize
	}
	if raw {
		if !haveFirstHdr {
			return nil, errors.Join(media.ErrInvalid, errors.New("flac: invalid raw frame header"))
		}
		d.learn(firstHdr)
		// Require a CRC-16-verified first frame before accepting a raw
		// stream without the "fLaC" marker, so arbitrary data that
		// happens to pass the 8-bit header CRC is rejected.
		end, _, err := d.frameEnd(off, firstHdr)
		if err != nil {
			return nil, err
		}
		if end < 0 {
			return nil, errors.Join(media.ErrInvalid, errors.New("flac: corrupt raw first frame"))
		}
		d.rawFirstEnd = end
		d.rawFirstDur = samplesDur(d.firstSample(firstHdr)+int64(firstHdr.BlockSize), firstHdr.SampleRate)
	}
	d.track.ID = 1
	d.track.Kind = media.KindAudio
	d.track.Codec = media.CodecFLAC
	d.track.CodecString = "flac"
	d.track.SampleRate = si.SampleRate
	if d.refRate > 0 {
		d.track.SampleRate = d.refRate
	}
	d.track.Channels = d.refCh
	d.track.BitsPerSample = d.refBps
	d.track.Default = true
	if si.TotalSamples > 0 && si.SampleRate > 0 {
		d.track.Duration = samplesDur(si.TotalSamples, si.SampleRate)
	}
	return d, nil
}

func headerErr(err error) error {
	if err == io.EOF {
		return errors.Join(media.ErrInvalid, errors.New("flac: truncated metadata"))
	}
	return err
}

func parseSeekTable(b []byte) []seekPoint {
	var pts []seekPoint
	for i := 0; i+18 <= len(b); i += 18 {
		s := binary.BigEndian.Uint64(b[i:])
		o := binary.BigEndian.Uint64(b[i+8:])
		if s == ^uint64(0) || s >= 1<<62 || o >= 1<<62 {
			continue // placeholder
		}
		if n := len(pts); n > 0 && (int64(s) <= pts[n-1].sample || int64(o) < pts[n-1].offset) {
			continue // not sorted: ignore
		}
		pts = append(pts, seekPoint{int64(s), int64(o)})
	}
	return pts
}

// Tracks returns the single audio track.
func (d *Demuxer) Tracks() []media.Track { return []media.Track{d.track} }

// Duration returns the STREAMINFO duration, or an estimate from the last
// frame header once the source is complete.
func (d *Demuxer) Duration() time.Duration {
	if d.track.Duration > 0 || d.durDone {
		return max(d.track.Duration, d.durCache)
	}
	n, complete := d.w.src.Size()
	if !complete || d.info.SampleRate <= 0 {
		return 0
	}
	d.durDone = true
	// Find the last frame header near the end of the file.
	back := int64(max(d.info.MaxFrameSize, 1<<16)) * 2
	start := max(d.firstFrame, n-back)
	// Headers found inside frame data are rare but possible: only trust
	// a header that is the exact successor of an earlier one.
	var hs []flac.FrameHeader
	pos := start
	for pos < n && len(hs) < 4096 {
		p, h, err := d.syncAt(pos, n-pos)
		if err != nil {
			break
		}
		hs = append(hs, h)
		pos = p + 1
	}
	for i := len(hs) - 1; i > 0; i-- {
		for j := i - 1; j >= 0 && j >= i-64; j-- {
			if d.successor(hs[j], hs[i]) {
				d.durCache = samplesDur(d.firstSample(hs[i])+int64(hs[i].BlockSize), d.info.SampleRate)
				return d.durCache
			}
		}
	}
	if d.rawFirstEnd > 0 && d.rawFirstEnd == n {
		d.durCache = d.rawFirstDur
	}
	return d.durCache
}

// learnRef takes the stream parameters from the first frame header.
func (d *Demuxer) learnRef(h flac.FrameHeader) {
	d.refCh = h.Channels
	d.refBps = h.BitsPerSample
	if d.refBps == 0 {
		d.refBps = d.info.BitsPerSample
	}
	d.refRate = h.SampleRate
	if d.refRate == 0 {
		d.refRate = d.info.SampleRate
	}
}

// consistent reports whether a parsed header fits this stream (the
// parameters of its first frame).
func (d *Demuxer) consistent(h flac.FrameHeader) bool {
	if h.Channels != d.refCh {
		return false
	}
	if d.strategy >= 0 && h.VariableBlockSize != (d.strategy == 1) {
		return false
	}
	if h.SampleRate != 0 && d.refRate != 0 && h.SampleRate != d.refRate {
		return false
	}
	if h.BitsPerSample != 0 && h.BitsPerSample != d.refBps {
		return false
	}
	return true
}

func (d *Demuxer) firstSample(h flac.FrameHeader) int64 {
	if h.VariableBlockSize {
		return h.Number
	}
	bs := d.nominal
	if bs == 0 {
		bs = h.BlockSize
	}
	return h.Number * int64(bs)
}

// syncAt finds the first consistent frame header at or after pos, looking
// at most limit bytes ahead.
func (d *Demuxer) syncAt(pos, limit int64) (int64, flac.FrameHeader, error) {
	end := pos + limit
	for pos < end {
		n := int(min(int64(scanWindow), end-pos)) + flac.MaxHeaderSize
		b, err := d.w.get(pos, n)
		if err != nil && len(b) < 2 {
			return 0, flac.FrameHeader{}, err
		}
		stop := len(b) - 1
		if err == nil {
			stop = len(b) - flac.MaxHeaderSize
		}
		for i := 0; i < stop; i++ {
			if b[i] != 0xFF || b[i+1]&0xFE != 0xF8 {
				continue
			}
			if h, herr := flac.ParseFrameHeader(b[i:]); herr == nil && d.consistent(h) {
				return pos + int64(i), h, nil
			}
		}
		if err != nil {
			return 0, flac.FrameHeader{}, err
		}
		pos += int64(stop)
	}
	return 0, flac.FrameHeader{}, io.EOF
}

// frameBound is the largest frame accepted for a header.
func (d *Demuxer) frameBound(h flac.FrameHeader) int {
	bps := max(h.BitsPerSample, d.info.BitsPerSample, 8)
	verbatim := h.BlockSize*h.Channels*(bps+1)/8 + h.Channels*8 + flac.MaxHeaderSize + 2
	// STREAMINFO's maximum frame size is not trusted (it can be wrong).
	return min(2*verbatim+1024, media.MaxSampleSize)
}

// ReadSample returns the next frame.
func (d *Demuxer) ReadSample() (media.Sample, error) {
	if d.eof {
		return media.Sample{}, io.EOF
	}
	scanned := int64(0)
	for {
		if scanned > maxScanPerCall {
			return media.Sample{}, errors.Join(media.ErrInvalid, errors.New("flac: no valid frame found"))
		}
		start, h, err := d.syncAt(d.off, maxScanPerCall)
		if err != nil {
			if err == io.EOF {
				d.eof = true
			}
			return media.Sample{}, err
		}
		scanned += start - d.off
		d.off = start
		end, next, err := d.frameEnd(start, h)
		if err != nil {
			return media.Sample{}, err
		}
		if end < 0 { // no CRC-consistent end: corrupt frame, resync
			scanned += int64(d.frameBound(h))
			if next > start {
				d.off = next
			} else {
				d.off = start + 1
			}
			continue
		}
		b, err := d.w.get(start, int(end-start))
		if err != nil {
			return media.Sample{}, err
		}
		d.learn(h)
		rate := d.info.SampleRate
		if rate <= 0 {
			rate = max(h.SampleRate, 1)
		}
		first := d.firstSample(h)
		s := media.Sample{
			Track:    d.track.ID,
			PTS:      samplesDur(first, rate),
			Duration: samplesDur(first+int64(h.BlockSize), rate) - samplesDur(first, rate),
			Key:      true,
			Data:     slices.Clone(b),
		}
		s.DTS = s.PTS
		d.off = end
		return s, nil
	}
}

// frameEnd finds where the frame starting at start ends: the first
// position p where the CRC-16 of [start,p) is zero and a consistent frame
// header (or the end of the file) follows. It returns end = -1 when no
// such position exists within the frame bound, with next = the first
// consistent header seen after start (0 if none) for resynchronisation.
func (d *Demuxer) frameEnd(start int64, h flac.FrameHeader) (end, next int64, err error) {
	bound := d.frameBound(h)
	var crc uint16
	p := start // bytes [start,p) are in crc
	size := min(scanWindow, bound+flac.MaxHeaderSize)
	minEnd := start + int64(h.Size) + 3
	lastZero := int64(-1)
	for {
		b, rerr := d.w.get(start, size)
		if rerr != nil && rerr != io.EOF {
			return 0, 0, rerr
		}
		avail := start + int64(len(b))
		atEOF := rerr == io.EOF
		// Positions we can judge: need MaxHeaderSize bytes of lookahead
		// unless at EOF.
		limit := avail - flac.MaxHeaderSize
		if atEOF {
			limit = avail
		}
		limit = min(limit, start+int64(bound))
		for p < limit {
			if p >= minEnd && crc == 0 {
				i := p - start
				if b[i] == 0xFF && i+1 < int64(len(b)) && b[i+1]&0xFE == 0xF8 {
					if nh, herr := flac.ParseFrameHeader(b[i:]); herr == nil && d.consistent(nh) {
						return p, 0, nil
					}
				}
				lastZero = p
			}
			if next == 0 && p > start && crc != 0 && b[p-start] == 0xFF {
				i := p - start
				if i+1 < int64(len(b)) && b[i+1]&0xFE == 0xF8 {
					if nh, herr := flac.ParseFrameHeader(b[i:]); herr == nil && d.consistent(nh) && d.successor(h, nh) {
						// The expected next frame starts here but the CRC
						// does not match: this frame is corrupt.
						return -1, p, nil
					}
				}
			}
			crc = crc<<8 ^ crc16Table(byte(crc>>8)^b[p-start])
			p++
		}
		if atEOF && p == avail {
			if crc == 0 && p >= minEnd {
				return p, 0, nil
			}
			// Trailing tag after the last frame (a spurious zero CRC
			// inside frame data must not end the frame).
			if lastZero >= 0 && tailTag(b[lastZero-start:]) {
				return lastZero, 0, nil
			}
			return -1, 0, nil
		}
		if p >= start+int64(bound) {
			return -1, next, nil
		}
		if len(b) < size {
			// Short read without EOF cannot happen (get reports
			// ErrNeedMore); guard anyway.
			return 0, 0, media.ErrNeedMore
		}
		size = min(size*2, bound+flac.MaxHeaderSize)
	}
}

// learn records the blocking strategy and nominal block size from the
// first frame read.
func (d *Demuxer) learn(h flac.FrameHeader) {
	if d.strategy < 0 {
		d.strategy = 0
		if h.VariableBlockSize {
			d.strategy = 1
		}
	}
	if d.nominal == 0 && !h.VariableBlockSize {
		d.nominal = h.BlockSize
	}
}

// tailTag reports whether b starts a tag that may follow the last frame.
func tailTag(b []byte) bool {
	for _, m := range []string{"TAG", "ID3", "APETAGEX", "LYRICS"} {
		if len(b) >= len(m) && string(b[:len(m)]) == m {
			return true
		}
	}
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// successor reports whether nh is exactly the frame after h.
func (d *Demuxer) successor(h, nh flac.FrameHeader) bool {
	if h.VariableBlockSize != nh.VariableBlockSize {
		return false
	}
	if h.VariableBlockSize {
		return nh.Number == h.Number+int64(h.BlockSize)
	}
	return nh.Number == h.Number+1
}

// Seek positions the demuxer at the frame containing t.
func (d *Demuxer) Seek(t time.Duration) error {
	rate := d.info.SampleRate
	if rate <= 0 {
		return errors.Join(media.ErrUnsupported, errors.New("flac: seeking without a sample rate"))
	}
	target := samplesAt(t, rate)
	d.eof = false
	if target <= 0 {
		d.off = d.firstFrame
		return nil
	}
	lo, hi := d.firstFrame, int64(-1)
	for _, sp := range d.seek {
		if sp.sample <= target {
			lo = d.firstFrame + sp.offset
		} else {
			hi = d.firstFrame + sp.offset
			break
		}
	}
	if hi < 0 {
		n, complete := d.w.src.Size()
		if complete {
			hi = n
		} else {
			hi = max(n, lo)
		}
	}
	// lo must be a frame at or before target.
	best, bh, err := d.syncAt(lo, maxScanPerCall)
	if err != nil {
		if err == io.EOF {
			d.off = lo
			return nil
		}
		return err
	}
	if d.firstSample(bh) > target {
		best = d.firstFrame
		bh = flac.FrameHeader{}
	}
	lo = best
	// Bisection over byte offsets.
	for step := 0; step < maxBisectSteps && hi-lo > int64(2*scanWindow); step++ {
		mid := lo + (hi-lo)/2
		p, h, err := d.syncAt(mid, hi-mid)
		if err == io.EOF {
			hi = mid
			continue
		}
		if err != nil {
			return err
		}
		if d.firstSample(h) <= target {
			lo, best, bh = p, p, h
		} else {
			hi = mid
		}
	}
	// Linear walk over headers to the frame containing target.
	pos := best
	for range 1 << 16 {
		p, h, err := d.syncAt(pos+1, int64(max(2*scanWindow, d.frameBound(bh))))
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if d.firstSample(h) > target {
			break
		}
		best, bh = p, h
		pos = p
	}
	d.off = best
	return nil
}

// samplesAt converts a time to a sample index, rounding up so that the
// (truncated) PTS of a sample maps back to that sample.
func samplesAt(t time.Duration, rate int) int64 {
	if t <= 0 || rate <= 0 {
		return 0
	}
	sec := int64(t / time.Second)
	rem := int64(t % time.Second)
	if sec > 1<<40 {
		sec = 1 << 40
	}
	return sec*int64(rate) + (rem*int64(rate)+int64(time.Second)-1)/int64(time.Second)
}

func samplesDur(n int64, rate int) time.Duration {
	if rate <= 0 || n < 0 {
		return 0
	}
	sec := n / int64(rate)
	if sec >= math.MaxInt64/int64(time.Second) {
		return math.MaxInt64 // saturate (36-bit sample numbers, 1 Hz rates, RF64 sizes)
	}
	rem := n % int64(rate)
	return time.Duration(sec)*time.Second + time.Duration(rem*int64(time.Second)/int64(rate))
}

var crcTab = func() (t [256]uint16) {
	for i := range 256 {
		w := uint16(i) << 8
		for range 8 {
			if w&0x8000 != 0 {
				w = w<<1 ^ 0x8005
			} else {
				w <<= 1
			}
		}
		t[i] = w
	}
	return
}()

func crc16Table(i byte) uint16 { return crcTab[i] }
