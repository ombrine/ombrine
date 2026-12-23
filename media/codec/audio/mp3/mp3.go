// Package mp3 decodes MPEG-1/2/2.5 audio Layer III (and Layers I and II)
// into the interleaved float32 buffers of media/codec/audio.
//
// The decoding algorithms are a Go translation of minimp3 (CC0 1.0,
// https://github.com/lieff/minimp3), which meets the ISO/IEC 11172-4
// "full accuracy" criterion with float output. The translation adds
// explicit bounds on every table walk driven by the bitstream.
//
// Each media.Sample holds one frame (header included). The bit reservoir
// is carried across frames (at most 511 bytes); a frame whose reservoir
// bytes are missing (the first frame after a seek) decodes to silence of
// the right length. Output channel count is fixed by the first frame (or
// by Configure): later frames with a different count are up/down-mixed.
package mp3

import (
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

func init() {
	audio.Register(media.CodecMP3, func() audio.Decoder { return NewDecoder() })
}

// MaxFrameSamples is the largest number of samples per channel in a frame.
const MaxFrameSamples = 1152

// Decoder decodes one MPEG audio stream. The Data of a returned Buffer
// stays valid until the next Decode call.
type Decoder struct {
	configured bool
	outCh      int // output channels (0 = not fixed yet)

	header      [4]byte
	mdctOverlap [2][9 * 32]float32
	qmfState    [15 * 2 * 32]float32
	reserv      int
	reservBuf   [maxBitReservoir]byte

	// scratch
	mbs      bitstream
	maindata [maxBitReservoir + maxFramePayload]byte
	gr       [4]grInfo
	grbuf    [2 * 576]float32
	scf      [40]float32
	syn      [33 * 64]float32
	istPos   [2][39]uint8
	sci      l12ScaleInfo

	padded [HeaderSize + maxFramePayload]byte
	pcm    [MaxFrameSamples * 2]float32
	out    []float32
	buf    audio.Buffer

	delayNS time.Duration
	delay   int
	lastHz  int
}

// NewDecoder returns a decoder.
func NewDecoder() *Decoder { return &Decoder{} }

// Configure prepares the decoder. cfg is ignored (MP3 has no codec
// configuration); channels (1 or 2) fixes the output channel count,
// otherwise the first frame decides.
func (d *Decoder) Configure(cfg []byte, sampleRate, channels int) error {
	d.reset()
	d.outCh = 0
	if channels == 1 || channels == 2 {
		d.outCh = channels
	}
	d.lastHz = 0
	if sampleRate > 0 && sampleRate <= media.MaxSampleRate {
		d.lastHz = sampleRate
	}
	d.configured = true
	d.resetDelay()
	return nil
}

// SetCodecDelay sets the amount of decoded audio to drop at the start of
// the stream and after each Flush (media.Track.CodecDelay: encoder delay
// plus the 529-sample decoder delay for gapless playback).
func (d *Decoder) SetCodecDelay(t time.Duration) {
	d.delayNS = max(0, t)
	d.resetDelay()
}

func (d *Decoder) resetDelay() {
	d.delay = -1 // computed at the first frame, when the rate is known
	if d.delayNS == 0 {
		d.delay = 0
	}
}

func (d *Decoder) reset() {
	d.header = [4]byte{}
	d.mdctOverlap = [2][9 * 32]float32{}
	d.qmfState = [15 * 2 * 32]float32{}
	d.reserv = 0
}

// Flush resets inter-frame state (bit reservoir, filterbank memories).
func (d *Decoder) Flush() {
	d.reset()
	d.resetDelay()
}

// Close releases buffers.
func (d *Decoder) Close() { d.out = nil; d.buf = audio.Buffer{} }

// FrameInfo describes a decoded frame.
type FrameInfo struct {
	Header
	// OK is false when the frame decoded to silence because bit
	// reservoir bytes were missing.
	OK bool
}

// DecodeFrame decodes one frame (header included) and returns
// interleaved PCM in the frame's own channel count. The slice aliases a
// decoder buffer valid until the next call.
func (d *Decoder) DecodeFrame(frame []byte) (pcm []float32, info FrameInfo, err error) {
	defer audio.Guard(&err, func() { pcm = nil; d.reset() })
	return d.decodeFrame(frame)
}

func (d *Decoder) decodeFrame(frame []byte) ([]float32, FrameInfo, error) {
	h, ok := ParseHeader(frame)
	if !ok {
		return nil, FrameInfo{}, audio.Corruptf("mp3: invalid frame header")
	}
	size := h.FrameSize
	if size == 0 { // free format: the sample is the frame
		size = len(frame)
	}
	if size-HeaderSize > maxFramePayload || size < HeaderSize {
		return nil, FrameInfo{}, audio.Corruptf("mp3: frame of %d bytes", size)
	}
	if size > len(frame) {
		// Truncated (typically the last frame of a file): decode what is
		// there, the rest reads as zero bits.
		n := copy(d.padded[:size], frame)
		clear(d.padded[n:size])
		frame = d.padded[:size]
	}
	hdr := frame[:4]
	// A change of version/layer/rate invalidates the inter-frame state.
	if d.header[0] == 0xff && !Compatible(d.header[:], hdr) {
		d.reset()
	}
	copy(d.header[:], hdr)
	info := FrameInfo{Header: h, OK: true}
	nch := h.Channels
	pcm := d.pcm[:h.Samples*nch]

	var fbs bitstream
	fbs.init(frame[HeaderSize:size], size-HeaderSize)
	if hdrIsCRC(hdr) {
		fbs.getBits(16)
	}
	if h.Layer == 3 {
		d.istPos = [2][39]uint8{}
		mainDataBegin := readSideInfo(&fbs, d.gr[:], hdr)
		if mainDataBegin < 0 || fbs.pos > fbs.limit {
			d.reset()
			return nil, info, audio.Corruptf("mp3: invalid side information")
		}
		have := min(d.reserv, mainDataBegin)
		d.restoreReservoir(&fbs, mainDataBegin)
		// When the reservoir lacks bytes (stream start inside a cut, first
		// frame after a seek), granules whose main data starts in the
		// missing part decode as silence and later granules decode from
		// where their data lies, as FFmpeg does.
		pos := (have - mainDataBegin) * 8
		ngr := 1
		if hdrMPEG1(hdr) {
			ngr = 2
		}
		for igr := 0; igr < ngr; igr++ {
			gr := d.gr[igr*nch : igr*nch+nch]
			clear(d.grbuf[:])
			if pos >= 0 {
				d.mbs.pos = pos
				d.decodeL3Granule(gr, nch, false)
			} else {
				d.decodeL3Granule(gr, nch, true)
				info.OK = false
			}
			for ch := range gr {
				pos += gr[ch].part23Length
			}
			synthGranule(d.qmfState[:], d.grbuf[:], 18, nch, pcm, igr*576*nch, d.syn[:])
		}
		d.saveReservoir()
		return pcm, info, nil
	}
	// Layers I and II.
	sci := &d.sci
	*sci = l12ScaleInfo{}
	l12ReadScaleInfo(hdr, &fbs, sci)
	clear(d.grbuf[:])
	off := 0
	i := 0
	for igr := 0; igr < 3; igr++ {
		i += l12DequantizeGranule(d.grbuf[:], i, &fbs, sci, h.Layer|1)
		if i == 12 {
			i = 0
			l12ApplyScf384(sci, igr, d.grbuf[:])
			synthGranule(d.qmfState[:], d.grbuf[:], 12, nch, pcm, off, d.syn[:])
			clear(d.grbuf[:])
			off += 384 * nch
		}
		if fbs.pos > fbs.limit {
			d.reset()
			return nil, info, audio.Corruptf("mp3: truncated layer %d frame", h.Layer)
		}
	}
	return pcm, info, nil
}

// Decode decodes one frame.
func (d *Decoder) Decode(s media.Sample) (b *audio.Buffer, err error) {
	defer audio.Guard(&err, func() { b = nil; d.reset() })
	if !d.configured {
		return nil, audio.ErrNotConfigured
	}
	if len(s.Data) == 0 {
		return nil, nil
	}
	pcm, info, err := d.decodeFrame(s.Data)
	if err != nil {
		return nil, err
	}
	rate := info.SampleRate
	if d.outCh == 0 {
		d.outCh = info.Channels
	}
	if d.delay < 0 {
		d.delay = int((int64(d.delayNS)*int64(rate) + int64(time.Second)/2) / int64(time.Second))
	}
	frames := info.Samples
	och := d.outCh
	if cap(d.out) < frames*och {
		d.out = make([]float32, MaxFrameSamples*2)
	}
	out := d.out[:frames*och]
	switch {
	case och == info.Channels:
		copy(out, pcm)
	case och == 2: // mono frame in a stereo stream
		for i := 0; i < frames; i++ {
			out[2*i] = pcm[i]
			out[2*i+1] = pcm[i]
		}
	default: // stereo frame in a mono stream
		for i := 0; i < frames; i++ {
			out[i] = 0.5 * (pcm[2*i] + pcm[2*i+1])
		}
	}
	pts := s.PTS
	if d.delay > 0 {
		skip := min(d.delay, frames)
		d.delay -= skip
		out = out[skip*och:]
		frames -= skip
		pts += time.Duration(int64(skip) * int64(time.Second) / int64(rate))
	}
	if s.DiscardPadding > 0 && frames > 0 {
		drop := min(frames, int((int64(s.DiscardPadding)*int64(rate)+int64(time.Second)/2)/int64(time.Second)))
		frames -= drop
		out = out[:frames*och]
	}
	if frames == 0 {
		return nil, nil
	}
	d.lastHz = rate
	d.buf = audio.Buffer{PTS: pts, SampleRate: rate, Channels: och, Layout: audio.DefaultLayout(och), Data: out}
	return &d.buf, nil
}
