// Package mp3 demuxes MPEG audio elementary streams (.mp3, and .mp2/.mp1
// which share the format): ID3v2 tags are skipped (stacked tags and
// footers included), ID3v1/APEv2 tails are ignored, frames are found by
// sync search that requires a chain of consistent headers, and garbage is
// resynchronised over with a bounded scan.
//
// Xing/Info and VBRI headers give the frame count, the duration and a
// seek table; the LAME/Lavf extension gives the encoder delay and padding,
// exposed for gapless playback as Track.CodecDelay (delay + 529 decoder
// samples, as Chromium/FFmpeg do; sample PTS are shifted so the first
// audible sample is at 0) and as Sample.DiscardPadding on the final frame.
// Without a seek table, seeking estimates the position from the bitrate,
// or walks frame headers from positions recorded while reading.
//
// Each Sample is one frame, header included (the media/codec/audio/mp3
// decoder's input).
package mp3

import (
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"time"

	"browser/media"
	mp3dec "browser/media/codec/audio/mp3"
)

func init() {
	media.RegisterContainer(&media.ContainerFormat{
		Name:      "mp3",
		MIMETypes: []string{"audio/mpeg", "audio/mp3", "audio/x-mpeg", "audio/mpeg3", "audio/x-mp3", "audio/mpa", "audio/mpg"},
		Sniff:     Sniff,
		Open:      func(src media.Source) (media.Demuxer, error) { return Open(src) },
		// MSE "MPEG audio byte stream format"
		NewSegmentParser: func() media.SegmentParser { return NewSegmentParser() },
	})
}

// decoderDelay is the MDCT + filterbank delay of a Layer III decoder in
// samples (LAME's convention, used by FFmpeg/Chromium for gapless trim).
const decoderDelay = 529

const (
	maxID3Tags       = 16
	maxSyncScan      = 1 << 20  // bytes searched for the first frame
	maxScanPerCall   = 16 << 20 // bytes searched per ReadSample/Seek resync
	chainFrames      = 3        // consistent headers following a new sync
	maxIndexEntries  = 1 << 15
	maxWalkFrames    = 4096
	sniffChainFrames = 2
)

// Sniff reports whether head starts with an ID3v2 tag or a chain of
// consistent MPEG audio frame headers. After ID3 tags, a first frame sync
// with layer bits 00 (reserved in MPEG audio) is ADTS AAC, not MP3: radio
// captures often carry ID3 tags.
func Sniff(head []byte) bool {
	if len(head) >= 10 && id3Size(head) > 0 {
		p := 0
		for range maxID3Tags {
			n := id3Size(head[p:])
			if n <= 0 {
				break
			}
			p += n
			if p >= len(head) {
				return true // the tag fills the sniffed bytes: assume MP3
			}
		}
		for i := p; i+1 < len(head) && i < p+4096; i++ {
			if head[i] == 0xFF && head[i+1]&0xE0 == 0xE0 {
				return head[i+1]&0x06 != 0 // layer 00: ADTS
			}
		}
		return true
	}
	for i := 0; i+4 <= len(head) && i < 4096; i++ {
		if head[i] != 0xFF {
			continue
		}
		if chainIn(head, i, sniffChainFrames) {
			return true
		}
	}
	return false
}

// chainIn reports whether head[i:] holds a header followed by n
// compatible headers (the chain may end at the end of head after one
// frame).
func chainIn(head []byte, i, n int) bool {
	h, ok := mp3dec.ParseHeader(head[i:])
	if !ok || h.FrameSize == 0 {
		return false
	}
	p := i
	for k := 0; k < n; k++ {
		hk, _ := mp3dec.ParseHeader(head[p:])
		p += hk.FrameSize
		if p+4 > len(head) {
			return k > 0
		}
		if !mp3dec.Compatible(head[i:], head[p:]) {
			return false
		}
		if nh, ok := mp3dec.ParseHeader(head[p:]); !ok || nh.FrameSize == 0 {
			return false
		}
	}
	return true
}

func id3Size(b []byte) int {
	if len(b) < 10 || string(b[:3]) != "ID3" || b[3] == 0xFF || b[4] == 0xFF ||
		(b[6]|b[7]|b[8]|b[9])&0x80 != 0 {
		return 0
	}
	// The size excludes the 10-byte header; it is the size after
	// unsynchronisation, so the unsynchronisation flag needs no handling
	// when skipping.
	n := int(b[6])<<21 | int(b[7])<<14 | int(b[8])<<7 | int(b[9]) + 10
	if b[5]&0x10 != 0 {
		n += 10 // footer
	}
	return n
}

type indexEntry struct {
	frame int64
	off   int64
}

// Demuxer reads one MPEG audio stream. It implements media.Demuxer.
type Demuxer struct {
	w       window
	syncBuf []byte // sync's copy of the scanned window
	track   media.Track
	hdr0    [4]byte
	h0      mp3dec.Header
	spf     int
	rate    int
	first   int64 // first audio frame (after any Xing/Info/VBRI frame)
	// freeSize is the frame length without padding of a free-format
	// stream (bitrate index 0), measured between the first two frames.
	freeSize int
	opening  bool // Open is searching for the first frame

	frames      int64 // from Xing/VBRI; 0 = unknown
	tocBytes    int64 // byte span the TOC refers to
	xingTOC     []byte
	vbriTOC     []int64 // cumulative byte offsets per entry
	vbriPer     int     // frames per VBRI TOC entry
	startSkip   int     // samples trimmed at the start (0 without a LAME tag)
	endPad      int     // encoder padding samples (LAME tag)
	haveGapless bool

	off   int64
	frame int64
	exact bool // frame is an exact index (sequential read from a known point)
	eof   bool

	index  []indexEntry
	stride int64
}

// Open locates the first frame and parses the VBR headers. It returns
// media.ErrNeedMore while not enough of the source has arrived.
func Open(src media.Source) (*Demuxer, error) {
	d := &Demuxer{w: window{src: src}, stride: 16, exact: true}
	var off int64
	for range maxID3Tags {
		b, err := d.w.get(off, 10)
		if err != nil && err != io.EOF {
			return nil, err
		}
		n := id3Size(b)
		if n == 0 {
			break
		}
		off += int64(n)
	}
	d.opening = true
	p, err := d.sync(off, maxSyncScan, false)
	d.opening = false
	if err != nil {
		if err == io.EOF {
			return nil, errors.Join(media.ErrInvalid, errors.New("mp3: no frame sync"))
		}
		return nil, err
	}
	hb, err := d.w.get(p, 4)
	if err != nil {
		return nil, err
	}
	copy(d.hdr0[:], hb)
	d.h0, _ = mp3dec.ParseHeader(hb)
	d.spf = d.h0.Samples
	d.rate = d.h0.SampleRate
	d.first = p
	if d.h0.Layer == 3 {
		if err := d.parseVBR(p); err != nil {
			return nil, err
		}
	}
	d.off = d.first
	d.track = media.Track{
		ID:          1,
		Kind:        media.KindAudio,
		Codec:       media.CodecMP3,
		CodecString: "mp3",
		SampleRate:  d.rate,
		Channels:    d.h0.Channels,
		Default:     true,
	}
	if d.h0.Layer != 3 {
		d.track.CodecString = "mp4a.6B" // MPEG-1 audio (Layer I/II/III share the OTI)
	}
	if d.startSkip > 0 {
		d.track.CodecDelay = samplesDur(int64(d.startSkip), d.rate)
	}
	d.track.Duration = d.Duration()
	return d, nil
}

// parseVBR inspects the first frame for a Xing/Info (with LAME tag) or
// VBRI header; when found, that frame carries no audio and is skipped.
func (d *Demuxer) parseVBR(p int64) error {
	size := d.frameLen(d.h0)
	b, err := d.w.get(p, size)
	if err != nil && err != io.EOF {
		return err
	}
	b = slices.Clone(b)
	be := binary.BigEndian
	xo := 4 + mp3dec.SideInfoSize(d.h0)
	if xo+8 <= len(b) && (string(b[xo:xo+4]) == "Xing" || string(b[xo:xo+4]) == "Info") {
		flags := be.Uint32(b[xo+4:])
		q := xo + 8
		if flags&1 != 0 && q+4 <= len(b) {
			d.frames = int64(be.Uint32(b[q:]))
			q += 4
		}
		if flags&2 != 0 && q+4 <= len(b) {
			d.tocBytes = int64(be.Uint32(b[q:]))
			q += 4
		}
		if flags&4 != 0 && q+100 <= len(b) {
			d.xingTOC = slices.Clone(b[q : q+100])
			for i := 1; i < 100; i++ {
				if d.xingTOC[i] < d.xingTOC[i-1] {
					d.xingTOC = nil // not monotonic: unusable
					break
				}
			}
			q += 100
		}
		if flags&8 != 0 {
			q += 4
		}
		// LAME/Lavf extension: 9-byte version string, then delay/padding
		// at +21.
		if q+24 <= len(b) {
			v := string(b[q : q+4])
			if v == "LAME" || v == "Lavf" || v == "Lavc" {
				dp := int(b[q+21])<<16 | int(b[q+22])<<8 | int(b[q+23])
				d.startSkip = dp>>12 + decoderDelay
				d.endPad = dp & 0xFFF
				d.haveGapless = true
			}
		}
		d.first = p + int64(size)
		if d.frames > 1<<32 {
			d.frames = 0
		}
		return nil
	}
	vo := 4 + 32
	if vo+26 <= len(b) && string(b[vo:vo+4]) == "VBRI" {
		d.tocBytes = int64(be.Uint32(b[vo+10:]))
		d.frames = int64(be.Uint32(b[vo+14:]))
		entries := int(be.Uint16(b[vo+18:]))
		scale := int64(be.Uint16(b[vo+20:]))
		esize := int(be.Uint16(b[vo+22:]))
		d.vbriPer = int(be.Uint16(b[vo+24:]))
		q := vo + 26
		if esize >= 1 && esize <= 4 && d.vbriPer > 0 && entries > 0 {
			// The TOC may extend past the frame; read it separately.
			tb, err := d.w.get(p+int64(q), entries*esize)
			if err == nil {
				toc := make([]int64, entries+1)
				var cum int64
				for i := 0; i < entries; i++ {
					var v int64
					for k := 0; k < esize; k++ {
						v = v<<8 | int64(tb[i*esize+k])
					}
					// (65535 entries of 2^32-1 times a 16-bit scale
					// overflow int64: an offset past 2^52 bytes is a
					// broken TOC, dropped for the bitrate estimate)
					if cum += v * scale; cum > 1<<52 {
						toc = nil
						break
					}
					toc[i+1] = cum
				}
				d.vbriTOC = toc
			} else if err != io.EOF {
				return err
			}
		}
		d.first = p + int64(size)
	}
	return nil
}

// sync finds the first frame at or after pos whose header is followed by
// chainFrames compatible headers (fewer at the end of the stream). With
// compat, the header must also be compatible with the stream's first
// header.
func (d *Demuxer) sync(pos, limit int64, compat bool) (int64, error) {
	end := pos + limit
	for pos < end {
		b, err := d.w.get(pos, 64<<10)
		if err != nil && len(b) < 4 {
			return 0, err
		}
		// chainAt may reload the window, which overwrites b in place:
		// scan a private copy.
		d.syncBuf = append(d.syncBuf[:0], b...)
		b = d.syncBuf
		n := len(b) - 3
		for i := 0; i < n; i++ {
			if b[i] != 0xFF || b[i+1]&0xE0 != 0xE0 {
				continue
			}
			if compat && !mp3dec.Compatible(d.hdr0[:], b[i:]) {
				continue
			}
			ok, cerr := d.chainAt(pos + int64(i))
			if cerr != nil {
				return 0, cerr
			}
			if ok {
				return pos + int64(i), nil
			}
		}
		if err != nil {
			return 0, err
		}
		pos += int64(n)
	}
	return 0, io.EOF
}

// chainAt checks that a valid header at p is followed by compatible
// headers. Reaching the end of a complete source after at least the
// first frame is accepted.
func (d *Demuxer) chainAt(p int64) (bool, error) {
	var first [4]byte
	q := p
	for k := 0; k <= chainFrames; k++ {
		b, err := d.w.get(q, 4)
		if err != nil {
			if err == io.EOF {
				// A lone frame must end exactly at the end of the data.
				size, _ := d.w.src.Size()
				return len(b) == 0 && (k >= 2 || k == 1 && q == size), nil
			}
			return false, err
		}
		h, ok := mp3dec.ParseHeader(b)
		if ok && h.FrameSize == 0 && k == 0 && d.opening {
			d.freeSize = 0
			d.detectFree(q, b)
		}
		fs := d.frameLen(h)
		if !ok || fs == 0 {
			// Two consistent frames followed by a tail tag or padding
			// still count as a chain (short files).
			return k >= 2 && tailMarker(b), nil
		}
		if k == 0 {
			copy(first[:], b)
		} else if !mp3dec.Compatible(first[:], b) {
			return false, nil
		}
		q += int64(fs)
	}
	return true, nil
}

func tailMarker(b []byte) bool {
	switch string(b[:3]) {
	case "TAG", "APE", "ID3", "LYR":
		return true
	}
	return b[0]|b[1]|b[2]|b[3] == 0
}

// frameLen returns the length of the frame with header h (0 if unknown).
func (d *Demuxer) frameLen(h mp3dec.Header) int {
	if h.FrameSize > 0 {
		return h.FrameSize
	}
	if d.freeSize == 0 || h.SampleRate == 0 {
		return 0
	}
	n := d.freeSize
	if h.Padding {
		if h.Layer == 1 {
			n += 4
		} else {
			n++
		}
	}
	return n
}

// maxFreeFrame bounds a free-format frame (640 kbit/s at 8 kHz Layer III
// LSF is far beyond what the decoder accepts anyway).
const maxFreeFrame = 4096

// detectFree measures the free-format frame length at p (header hb) as
// the distance to the next compatible free-format header that is itself
// followed by one, as minimp3 does.
func (d *Demuxer) detectFree(p int64, hb []byte) {
	h0, _ := mp3dec.ParseHeader(hb)
	b, err := d.w.get(p, 2*maxFreeFrame+8)
	if err != nil && len(b) < 16 {
		return
	}
	b = slices.Clone(b)
	pad0 := 0
	if h0.Padding {
		pad0 = 1
		if h0.Layer == 1 {
			pad0 = 4
		}
	}
	minLen := mp3dec.HeaderSize + 16
	if h0.CRC {
		minLen += 2
	}
	if h0.Layer == 3 {
		minLen = mp3dec.HeaderSize + mp3dec.SideInfoSize(h0) + 1
		if h0.CRC {
			minLen += 2
		}
	}
	for k := minLen; k < maxFreeFrame && k+4 <= len(b); k++ {
		if !mp3dec.Compatible(b, b[k:]) {
			continue
		}
		hk, _ := mp3dec.ParseHeader(b[k:])
		fb := k - pad0
		nk := fb
		if hk.Padding {
			nk++
			if hk.Layer == 1 {
				nk += 3
			}
		}
		if k+nk+4 > len(b) || !mp3dec.Compatible(b, b[k+nk:]) {
			continue
		}
		d.freeSize = fb
		return
	}
}

// Tracks returns the single audio track.
func (d *Demuxer) Tracks() []media.Track { return []media.Track{d.track} }

// Duration returns the duration from the Xing/VBRI frame count, or the
// CBR estimate once the source is complete.
func (d *Demuxer) Duration() time.Duration {
	if d.frames > 0 {
		n := d.frames * int64(d.spf)
		if d.haveGapless {
			n -= int64(d.startSkip-decoderDelay) + int64(d.endPad)
		}
		return samplesDur(max(n, 0), d.rate)
	}
	end := d.dataEnd()
	if end <= d.first || d.h0.Bitrate == 0 {
		return 0
	}
	return time.Duration(float64(end-d.first) * 8 / float64(d.h0.Bitrate) * float64(time.Second))
}

// dataEnd returns the end of the audio data (before ID3v1/APEv2 tails)
// for a complete source, -1 otherwise.
func (d *Demuxer) dataEnd() int64 {
	n, complete := d.w.src.Size()
	if !complete {
		return -1
	}
	end := n
	if end-128 >= d.first {
		if b, err := d.w.get(end-128, 3); err == nil && string(b) == "TAG" {
			end -= 128
		}
	}
	if end-32 >= d.first {
		if b, err := d.w.get(end-32, 32); err == nil && string(b[:8]) == "APETAGEX" {
			size := int64(binary.LittleEndian.Uint32(b[12:]))
			if binary.LittleEndian.Uint32(b[20:])&(1<<31) != 0 {
				size += 32
			}
			if size <= end-d.first {
				end -= size
			}
		}
	}
	return end
}

// ReadSample returns the next frame.
func (d *Demuxer) ReadSample() (media.Sample, error) {
	if d.eof {
		return media.Sample{}, io.EOF
	}
	scanned := int64(0)
	for {
		b, err := d.w.get(d.off, 10)
		if len(b) < 4 {
			if err == io.EOF || err == nil {
				d.eof = true
				return media.Sample{}, io.EOF
			}
			return media.Sample{}, err
		}
		if h, ok := mp3dec.ParseHeader(b); ok && d.frameLen(h) > 0 && mp3dec.Compatible(d.hdr0[:], b) {
			fl := d.frameLen(h)
			fb, err := d.w.get(d.off, fl)
			if err != nil {
				if err != io.EOF {
					return media.Sample{}, err
				}
				// Truncated final frame: pass what there is (the
				// decoder zero-fills) when it holds more than the
				// header and side information.
				d.eof = true
				if len(fb) < 4+mp3dec.SideInfoSize(h)+8 {
					return media.Sample{}, io.EOF
				}
				s := d.emit(fb, h)
				return s, nil
			}
			return d.emit(fb, h), nil
		}
		if err == nil || err == io.EOF {
			if n := id3Size(b); n > 0 { // concatenated files
				d.off += int64(n)
				d.exact = false
				continue
			}
			if string(b[:3]) == "TAG" || (len(b) >= 8 && string(b[:8]) == "APETAGEX") {
				if end := d.dataEnd(); end >= 0 && d.off >= end {
					d.eof = true
					return media.Sample{}, io.EOF
				}
			}
		}
		// Garbage: resynchronise.
		if scanned > maxScanPerCall {
			return media.Sample{}, errors.Join(media.ErrInvalid, errors.New("mp3: lost sync"))
		}
		p, err := d.sync(d.off+1, maxScanPerCall, true)
		if err != nil {
			if err == io.EOF {
				d.eof = true
			}
			return media.Sample{}, err
		}
		scanned += p - d.off
		d.off = p
		d.exact = false
	}
}

func (d *Demuxer) emit(fb []byte, h mp3dec.Header) media.Sample {
	idx := d.frame
	spf := int64(h.Samples)
	if d.exact && idx%d.stride == 0 {
		d.record(idx, d.off)
	}
	startSample := idx*spf - int64(d.startSkip)
	s := media.Sample{
		Track:    d.track.ID,
		PTS:      samplesDur(startSample, d.rate),
		Duration: samplesDur(startSample+spf, d.rate) - samplesDur(startSample, d.rate),
		Key:      true,
		Data:     slices.Clone(fb),
	}
	s.DTS = s.PTS
	if d.haveGapless && d.frames > 0 {
		validEnd := d.frames*int64(d.spf) - int64(d.endPad) + decoderDelay
		if fe := (idx + 1) * spf; fe > validEnd {
			drop := min(spf, fe-validEnd)
			s.DiscardPadding = samplesDur(drop, d.rate)
		}
	}
	d.off += int64(len(fb))
	d.frame++
	return s
}

// record adds a seek index entry (frame indices are exact here).
func (d *Demuxer) record(frame, off int64) {
	if n := len(d.index); n > 0 && d.index[n-1].frame >= frame {
		return
	}
	if len(d.index) >= maxIndexEntries {
		k := 0
		for i, e := range d.index {
			if i%2 == 0 {
				d.index[k] = e
				k++
			}
		}
		d.index = d.index[:k]
		d.stride *= 2
		if frame%d.stride != 0 {
			return
		}
	}
	d.index = append(d.index, indexEntry{frame, off})
}

// Seek positions the demuxer at the frame containing t.
func (d *Demuxer) Seek(t time.Duration) error {
	d.eof = false
	if d.rate <= 0 || d.spf <= 0 {
		return errors.Join(media.ErrUnsupported, errors.New("mp3: cannot seek"))
	}
	ts := samplesAt(t, d.rate) + int64(d.startSkip)
	target := ts / int64(d.spf)
	if target <= 0 {
		d.off, d.frame, d.exact = d.first, 0, true
		return nil
	}
	if d.frames > 0 && target >= d.frames {
		target = d.frames - 1
	}
	// Exact: walk headers from the nearest recorded position.
	start := indexEntry{0, d.first}
	if i, _ := slices.BinarySearchFunc(d.index, target, func(e indexEntry, f int64) int {
		if e.frame <= f {
			return -1
		}
		return 1
	}); i > 0 {
		start = d.index[i-1]
	}
	if target-start.frame <= maxWalkFrames {
		if off, ok := d.walk(start, target); ok {
			d.off, d.frame, d.exact = off, target, true
			return nil
		}
	}
	// Estimate.
	off, frame := d.estimate(target)
	p, err := d.sync(off, maxScanPerCall, true)
	if err == io.EOF && off > d.first {
		// The estimate overshot the last frame: back off a little.
		est := off
		off = max(d.first, off-16<<10)
		p, err = d.sync(off, maxScanPerCall, true)
		if err == nil && d.frames > 0 {
			if span := d.dataEnd() - d.first; span > 0 {
				frame = max(0, frame-(est-p)*d.frames/span)
			}
		}
	}
	if err != nil {
		if err == io.EOF {
			d.off, d.frame, d.exact, d.eof = off, frame, false, true
			return nil
		}
		return err
	}
	if d.tocBytes == 0 && d.xingTOC == nil && d.vbriTOC == nil && d.h0.Bitrate > 0 {
		// CBR: derive the index from the synced position.
		avg := float64(d.spf) * float64(d.h0.Bitrate) / 8 / float64(d.rate)
		frame = int64(float64(p-d.first)/avg + 0.5)
	}
	d.off, d.frame, d.exact = p, frame, false
	return nil
}

// walk follows frame headers from e to the target frame. It fails if a
// header is missing or the bytes have not arrived.
func (d *Demuxer) walk(e indexEntry, target int64) (int64, bool) {
	off := e.off
	for f := e.frame; f < target; f++ {
		b, err := d.w.get(off, 4)
		if err != nil {
			return 0, false
		}
		h, ok := mp3dec.ParseHeader(b)
		if !ok || d.frameLen(h) == 0 || !mp3dec.Compatible(d.hdr0[:], b) {
			return 0, false
		}
		off += int64(d.frameLen(h))
	}
	if b, err := d.w.get(off, 4); err != nil || !mp3dec.Compatible(d.hdr0[:], b) {
		return 0, false
	}
	return off, true
}

// estimate returns a byte offset near frame target and the frame index
// assumed there.
func (d *Demuxer) estimate(target int64) (int64, int64) {
	span := d.tocBytes
	if span <= 0 {
		if end := d.dataEnd(); end > d.first {
			span = end - d.first
		}
	}
	switch {
	case d.xingTOC != nil && d.frames > 0 && span > 0:
		pct := float64(target) / float64(d.frames) * 100
		i := min(int(pct), 99)
		a := float64(d.xingTOC[i])
		b := 256.0
		if i < 99 {
			b = float64(d.xingTOC[i+1])
		}
		frac := (a + (b-a)*(pct-float64(i))) / 256
		return d.first + int64(frac*float64(span)), target
	case d.vbriTOC != nil && d.vbriPer > 0:
		i := min(target/int64(d.vbriPer), int64(len(d.vbriTOC)-1))
		return d.first + d.vbriTOC[i], i * int64(d.vbriPer)
	case d.h0.Bitrate > 0:
		avg := float64(d.spf) * float64(d.h0.Bitrate) / 8 / float64(d.rate)
		return d.first + int64(float64(target)*avg), target
	}
	return d.first, 0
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
	if rate <= 0 {
		return 0
	}
	neg := n < 0
	if neg {
		n = -n
	}
	sec := n / int64(rate)
	rem := n % int64(rate)
	t := time.Duration(sec)*time.Second + time.Duration(rem*int64(time.Second)/int64(rate))
	if neg {
		return -t
	}
	return t
}
