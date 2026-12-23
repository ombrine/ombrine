// Package flac decodes FLAC frames (RFC 9639) into the interleaved float32
// buffers of media/codec/audio: CONSTANT, VERBATIM, FIXED and LPC
// subframes (order up to 32, 64-bit arithmetic throughout so 24/32-bit
// streams and the 33-bit side channel are exact), Rice and Rice2 residuals
// with escape partitions, wasted bits, left/side, side/right and mid/side
// stereo, 4-32 bits per sample, 1-8 channels and variable block sizes.
//
// Each media.Sample holds one frame. The frame header CRC-8 and the frame
// CRC-16 are verified; a mismatch is reported as corrupt input. FLAC's
// channel orders for 1-8 channels already follow the WAVE speaker order,
// so channels are not reordered; Buffer.Layout names them.
package flac

import (
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

func init() {
	audio.Register(media.CodecFLAC, func() audio.Decoder { return NewDecoder() })
}

// MaxBlockSize is the largest block size a frame header can express.
const MaxBlockSize = 65536

// Decoder decodes one FLAC stream. The Data of a returned Buffer stays
// valid until the next Decode call.
type Decoder struct {
	info       StreamInfo
	haveInfo   bool
	rate, chs  int // Configure fallbacks
	configured bool

	br  bitReader
	ch  [media.MaxChannels][]int64
	sv  [media.MaxChannels][]int64
	out []float32
	buf audio.Buffer

	delayNS time.Duration
	delay   int
}

// NewDecoder returns an unconfigured decoder.
func NewDecoder() *Decoder { return &Decoder{} }

// Configure accepts a STREAMINFO in any form ParseConfig understands. An
// empty cfg is allowed when every frame header carries its sample rate
// and sample size.
func (d *Decoder) Configure(cfg []byte, sampleRate, channels int) error {
	d.configured = false
	d.haveInfo = false
	if len(cfg) > 0 {
		si, err := ParseConfig(cfg)
		if err != nil {
			return audio.Unsupportedf("%v", err)
		}
		if si.Channels > media.MaxChannels || si.SampleRate > media.MaxSampleRate || si.BitsPerSample > 32 {
			return audio.Unsupportedf("flac: %d ch, %d Hz, %d bits", si.Channels, si.SampleRate, si.BitsPerSample)
		}
		d.info, d.haveInfo = si, true
	}
	if sampleRate < 0 || sampleRate > media.MaxSampleRate {
		sampleRate = 0
	}
	d.rate, d.chs = sampleRate, channels
	d.configured = true
	d.resetDelay()
	return nil
}

// StreamInfo returns the configured STREAMINFO (zero if none).
func (d *Decoder) StreamInfo() StreamInfo { return d.info }

// SetCodecDelay sets the amount of decoded audio to drop at the start of
// the stream and after each Flush (media.Track.CodecDelay).
func (d *Decoder) SetCodecDelay(t time.Duration) {
	d.delayNS = max(0, t)
	d.resetDelay()
}

func (d *Decoder) resetDelay() {
	d.delay = 0
	r := d.outputRate()
	if r > 0 && d.delayNS > 0 {
		d.delay = int((int64(d.delayNS)*int64(r) + int64(time.Second)/2) / int64(time.Second))
	}
}

func (d *Decoder) outputRate() int {
	if d.haveInfo && d.info.SampleRate > 0 {
		return d.info.SampleRate
	}
	return d.rate
}

// Frame is the integer output of DecodeFrame. Samples[c][i] is sample i of
// channel c at BitsPerSample resolution; the slices alias decoder buffers
// valid until the next decode.
type Frame struct {
	Header        FrameHeader
	SampleRate    int
	BitsPerSample int
	Samples       [][]int64
}

// DecodeFrame decodes one frame to integers (bit-exact output).
func (d *Decoder) DecodeFrame(data []byte) (f Frame, err error) {
	defer audio.Guard(&err, nil)
	return d.decodeFrame(data)
}

func (d *Decoder) decodeFrame(data []byte) (Frame, error) {
	h, err := ParseFrameHeader(data)
	if err != nil {
		return Frame{}, audio.Corruptf("%v", err)
	}
	f := Frame{Header: h, SampleRate: h.SampleRate, BitsPerSample: h.BitsPerSample}
	if f.SampleRate == 0 {
		f.SampleRate = d.outputRate()
	}
	if f.BitsPerSample == 0 && d.haveInfo {
		f.BitsPerSample = d.info.BitsPerSample
	}
	if f.SampleRate <= 0 || f.SampleRate > media.MaxSampleRate {
		return Frame{}, audio.Corruptf("flac: sample rate %d", f.SampleRate)
	}
	if f.BitsPerSample < 4 || f.BitsPerSample > 32 {
		return Frame{}, audio.Corruptf("flac: %d bits per sample", f.BitsPerSample)
	}
	n := h.BlockSize
	if n > MaxBlockSize {
		return Frame{}, audio.Corruptf("flac: block size %d", n)
	}
	br := &d.br
	br.init(data)
	br.pos = h.Size
	for c := range h.Channels {
		if cap(d.ch[c]) < n {
			d.ch[c] = make([]int64, n, max(n, 4096))
		}
		bps := f.BitsPerSample
		switch h.ChannelAssignment {
		case ChannelLeftSide, ChannelMidSide:
			if c == 1 {
				bps++
			}
		case ChannelSideRight:
			if c == 0 {
				bps++
			}
		}
		if err := d.subframe(d.ch[c][:n], bps); err != nil {
			return Frame{}, err
		}
	}
	br.alignByte()
	end := br.consumed() / 8
	if br.overrun() || end+2 > len(data) {
		return Frame{}, audio.Corruptf("flac: truncated frame")
	}
	crc := uint16(data[end])<<8 | uint16(data[end+1])
	if CRC16(data[:end]) != crc {
		return Frame{}, audio.Corruptf("flac: frame CRC mismatch")
	}
	l, r := d.ch[0][:n], d.ch[1%h.Channels][:n]
	switch h.ChannelAssignment {
	case ChannelLeftSide:
		for i := range l {
			r[i] = l[i] - r[i]
		}
	case ChannelSideRight:
		for i := range l {
			l[i] += r[i]
		}
	case ChannelMidSide:
		for i := range l {
			m := l[i]<<1 | r[i]&1
			s := r[i]
			l[i] = (m + s) >> 1
			r[i] = (m - s) >> 1
		}
	}
	for c := range h.Channels {
		d.sv[c] = d.ch[c][:n]
	}
	f.Samples = d.sv[:h.Channels]
	return f, nil
}

func (d *Decoder) subframe(s []int64, bps int) error {
	br := &d.br
	hdr := br.read(8)
	if hdr&0x80 != 0 {
		return audio.Corruptf("flac: subframe padding bit set")
	}
	typ := hdr >> 1 & 0x3F
	wasted := 0
	if hdr&1 != 0 {
		k, ok := br.unary()
		if !ok || int(k)+1 >= bps {
			return audio.Corruptf("flac: bad wasted bits")
		}
		wasted = int(k) + 1
		bps -= wasted
	}
	ubps := uint(bps)
	switch {
	case typ == 0: // CONSTANT
		v := br.signed(ubps)
		for i := range s {
			s[i] = v
		}
	case typ == 1: // VERBATIM
		for i := range s {
			s[i] = br.signed(ubps)
		}
	case typ >= 8 && typ <= 12: // FIXED
		order := int(typ - 8)
		if order > len(s) {
			return audio.Corruptf("flac: fixed order %d > block size", order)
		}
		for i := range order {
			s[i] = br.signed(ubps)
		}
		if err := d.residual(s, order); err != nil {
			return err
		}
		fixedPredict(s, order)
	case typ >= 32: // LPC
		order := int(typ-32) + 1
		if order > len(s) {
			return audio.Corruptf("flac: lpc order %d > block size", order)
		}
		for i := range order {
			s[i] = br.signed(ubps)
		}
		prec := br.read(4)
		if prec == 15 {
			return audio.Corruptf("flac: invalid qlp precision")
		}
		prec++
		shift := br.signed(5)
		if shift < 0 {
			return audio.Corruptf("flac: negative qlp shift")
		}
		var coef [32]int64
		for i := range order {
			coef[i] = br.signed(uint(prec))
		}
		if err := d.residual(s, order); err != nil {
			return err
		}
		lpcPredict(s, coef[:order], uint(shift))
	default:
		return audio.Corruptf("flac: reserved subframe type %d", typ)
	}
	if br.overrun() {
		return audio.Corruptf("flac: truncated subframe")
	}
	if wasted > 0 {
		for i := range s {
			s[i] <<= wasted
		}
	}
	return nil
}

// residual decodes the residual of a predicted subframe into s[order:].
func (d *Decoder) residual(s []int64, order int) error {
	br := &d.br
	method := br.read(2)
	if method > 1 {
		return audio.Corruptf("flac: reserved residual coding method")
	}
	pbits, escape := uint(4), uint32(15)
	if method == 1 {
		pbits, escape = 5, 31
	}
	porder := br.read(4)
	n := len(s)
	parts := 1 << porder
	if n%parts != 0 {
		return audio.Corruptf("flac: block size not divisible by partitions")
	}
	psize := n >> porder
	if psize < order {
		return audio.Corruptf("flac: partition smaller than predictor order")
	}
	pos := order
	for p := range parts {
		cnt := psize
		if p == 0 {
			cnt -= order
		}
		dst := s[pos : pos+cnt]
		pos += cnt
		k := br.read(pbits)
		if k == escape {
			nb := uint(br.read(5))
			for i := range dst {
				dst[i] = br.signed(nb)
			}
		} else if !br.readRice(dst, uint(k)) {
			return audio.Corruptf("flac: truncated residual")
		}
		if br.overrun() {
			return audio.Corruptf("flac: truncated residual")
		}
	}
	return nil
}

func fixedPredict(s []int64, order int) {
	switch order {
	case 1:
		for i := 1; i < len(s); i++ {
			s[i] += s[i-1]
		}
	case 2:
		for i := 2; i < len(s); i++ {
			s[i] += 2*s[i-1] - s[i-2]
		}
	case 3:
		for i := 3; i < len(s); i++ {
			s[i] += 3*s[i-1] - 3*s[i-2] + s[i-3]
		}
	case 4:
		for i := 4; i < len(s); i++ {
			s[i] += 4*s[i-1] - 6*s[i-2] + 4*s[i-3] - s[i-4]
		}
	}
}

func lpcPredict(s []int64, coef []int64, shift uint) {
	order := len(coef)
	switch order {
	case 8:
		c0, c1, c2, c3, c4, c5, c6, c7 := coef[0], coef[1], coef[2], coef[3], coef[4], coef[5], coef[6], coef[7]
		for i := 8; i < len(s); i++ {
			w := s[i-8 : i : i]
			sum := c0*w[7] + c1*w[6] + c2*w[5] + c3*w[4] + c4*w[3] + c5*w[2] + c6*w[1] + c7*w[0]
			s[i] += sum >> shift
		}
		return
	case 12:
		for i := 12; i < len(s); i++ {
			w := s[i-12 : i : i]
			sum := coef[0]*w[11] + coef[1]*w[10] + coef[2]*w[9] + coef[3]*w[8] +
				coef[4]*w[7] + coef[5]*w[6] + coef[6]*w[5] + coef[7]*w[4] +
				coef[8]*w[3] + coef[9]*w[2] + coef[10]*w[1] + coef[11]*w[0]
			s[i] += sum >> shift
		}
		return
	}
	for i := order; i < len(s); i++ {
		w := s[i-order : i]
		var sum int64
		for j, c := range coef {
			sum += c * w[order-1-j]
		}
		s[i] += sum >> shift
	}
}

// Decode decodes one frame.
func (d *Decoder) Decode(smp media.Sample) (b *audio.Buffer, err error) {
	defer audio.Guard(&err, func() { b = nil })
	if !d.configured {
		return nil, audio.ErrNotConfigured
	}
	if len(smp.Data) == 0 {
		return nil, nil
	}
	f, err := d.decodeFrame(smp.Data)
	if err != nil {
		return nil, err
	}
	chs := len(f.Samples)
	n := f.Header.BlockSize
	if cap(d.out) < n*chs {
		d.out = make([]float32, n*chs)
	}
	out := d.out[:n*chs]
	scale := float32(1) / float32(uint64(1)<<(f.BitsPerSample-1))
	if chs == 2 {
		l, r := f.Samples[0], f.Samples[1][:len(f.Samples[0])]
		for i := range l {
			out[2*i] = float32(l[i]) * scale
			out[2*i+1] = float32(r[i]) * scale
		}
	} else {
		for c, sc := range f.Samples {
			for i, v := range sc {
				out[i*chs+c] = float32(v) * scale
			}
		}
	}
	pts := smp.PTS
	frames := n
	if d.delay > 0 {
		skip := min(d.delay, frames)
		d.delay -= skip
		out = out[skip*chs:]
		frames -= skip
		pts += time.Duration(int64(skip) * int64(time.Second) / int64(f.SampleRate))
	}
	if smp.DiscardPadding > 0 && frames > 0 {
		drop := min(frames, int((int64(smp.DiscardPadding)*int64(f.SampleRate)+int64(time.Second)/2)/int64(time.Second)))
		frames -= drop
		out = out[:frames*chs]
	}
	if frames == 0 {
		return nil, nil
	}
	d.buf = audio.Buffer{PTS: pts, SampleRate: f.SampleRate, Channels: chs, Layout: Layout(chs), Data: out}
	return &d.buf, nil
}

// Layout returns the speaker layout of FLAC's channel order for n
// channels (already in WAVE order).
func Layout(n int) audio.Layout {
	switch n {
	case 5:
		return audio.LayoutStereo | audio.FrontCenter | audio.BackLeft | audio.BackRight
	case 6:
		return audio.Layout5_1Back
	}
	return audio.DefaultLayout(n)
}

// Flush resets the start-of-stream trimming.
func (d *Decoder) Flush() { d.resetDelay() }

// Close releases buffers.
func (d *Decoder) Close() {
	for i := range d.ch {
		d.ch[i] = nil
	}
	d.out = nil
	d.buf = audio.Buffer{}
}
