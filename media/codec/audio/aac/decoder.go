// Package aac decodes MPEG-4 AAC-LC, HE-AAC (SBR) and HE-AAC v2
// (Parametric Stereo) from raw access units (MP4/Matroska, with an
// AudioSpecificConfig) or ADTS frames. The SBR and PS tools (sbr_*.go,
// ps_*.go, written from ISO/IEC 14496-3) plug in through sbrTool
// (ext.go); with the tool cleared (tests), HE-AAC plays as its AAC-LC
// core at the core sampling frequency, as decoders without SBR do.
//
// Output is interleaved float32 PCM in WAVE channel order (Buffer.Layout
// set). Behaviour follows FFmpeg (and so Chromium) where streams are
// ambiguous:
//   - With an SBR tool plugged in, the output rate is twice the core
//     rate, except for single-rate ("downsampled") SBR signalling.
//     Implicitly signalled SBR is detected in the first frame after
//     Configure; SBR data appearing later in such a stream is ignored,
//     so the output format does not change mid-stream. A mono SBR stream
//     that does not rule PS out is then output as stereo.
//   - Channel configuration 7 is decoded as 7.1 (side pair in the second
//     front CPE) rather than the specification's 7.1(wide).
//
// Not supported: AAC Main/SSR/LTP, error resilient object types, SBR with
// 960-sample frames (the core is decoded without SBR), coupling channel
// elements (parsed and ignored).
package aac

import (
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

func init() {
	audio.Register(media.CodecAAC, func() audio.Decoder { return NewDecoder() })
}

// chanState is the inter-frame state of one core channel.
type chanState struct {
	overlap   []float32
	prevShape int
}

// elemState is the state of one channel element of the layout.
type elemState struct {
	ch      [2]chanState
	sbr     sbrTool // nil until SBR runs on the element
	decoded bool    // seen in the current frame
}

// Decoder decodes one AAC stream. The Buffer returned by Decode (and its
// Data) is reused and valid until the next call.
type Decoder struct {
	cfg                     *Config
	fromADTS                bool
	adtsHdr                 ADTSHeader
	lay                     *chanLayout
	frameLen                int
	rateIdx                 int
	swbLong                 []uint16
	swbShort                []uint16
	tnsMaxLong, tnsMaxShort int
	fb                      *filterbank
	elems                   []elemState
	ics                     [2]icsData
	info                    [2]icsInfo
	msUsed                  [8][maxSfb]bool
	randState               uint32

	// newSBR creates SBR tools (newSBRTool, copied by NewDecoder); nil
	// when there is no SBR implementation: the core is output alone.
	newSBR func(sbrParams) sbrTool
	sbrOn  bool // SBR active (signalled or detected; needs newSBR)
	// sbrDown selects downsampled SBR (single-rate signalling): the
	// output stays at the core rate.
	sbrDown bool
	multi   []float32 // accumulates multi-block ADTS frames
	// locked is set once a frame has been decoded: implicit SBR is no
	// longer enabled afterwards.
	locked bool
	// stereoOut renders the mono element of a mono layout as two output
	// channels: through PS when SBR runs, else as a copy of the core.
	stereoOut bool
	// containerCh is the channel count Configure was given (0 if none).
	containerCh int
	extBuf      [maxExtPayload]byte // SBR payload handed to the tool

	core [][]float32 // per output channel, frameLen
	out  [][]float32 // per output channel, output frame length
	pcm  []float32
	buf  audio.Buffer

	codecDelay time.Duration
	skip       int // output frames still to drop at the start
	r          bitReader
	// noGuard disables the recover at the Decode boundary (fuzzing).
	noGuard bool
}

// NewDecoder returns an unconfigured decoder.
func NewDecoder() *Decoder {
	initTables()
	return &Decoder{randState: 0x1f2e3d4c, newSBR: newSBRTool}
}

// Config returns the active stream configuration (nil before Configure
// or the first ADTS frame).
func (d *Decoder) Config() *Config { return d.cfg }

// SetCodecDelay sets the encoder delay to trim from the start of the
// output (after Configure and after every Flush).
func (d *Decoder) SetCodecDelay(t time.Duration) {
	d.codecDelay = t
	d.skip = -1
}

// Configure implements audio.Decoder. cfg is an AudioSpecificConfig; when
// it is empty the stream must be ADTS, or sampleRate/channels describe an
// AAC-LC stream.
func (d *Decoder) Configure(cfg []byte, sampleRate, channels int) error {
	d.cfg = nil
	d.fromADTS = false
	d.containerCh = max(channels, 0)
	if len(cfg) == 0 {
		if sampleRate <= 0 || channels <= 0 {
			return nil // wait for ADTS headers
		}
		c := &Config{ObjectType: AOTLC, SampleRate: sampleRate, FrameLength: 1024, SBR: -1, PS: -1}
		switch {
		case channels <= 6:
			c.ChannelConfig = channels
		case channels == 8:
			c.ChannelConfig = 7
		default:
			return audio.Unsupportedf("aac: %d channels without AudioSpecificConfig", channels)
		}
		if sampleRate > 96000 {
			return audio.Unsupportedf("aac: sampling frequency %d", sampleRate)
		}
		return d.setup(c)
	}
	c, err := ParseConfig(cfg)
	if err != nil {
		return err
	}
	return d.setup(c)
}

func (d *Decoder) setup(c *Config) error {
	var lay *chanLayout
	if c.ChannelConfig != 0 || c.PCE != nil {
		var err error
		if lay, err = c.layout(); err != nil {
			return err
		}
	}
	d.cfg = c
	d.frameLen = c.FrameLength
	d.rateIdx = rateIndex(c.SampleRate)
	if d.frameLen == 960 {
		d.swbLong = swbOffsets960[d.rateIdx][:int(numSwb960[d.rateIdx])+1]
		d.swbShort = swbOffsets120[d.rateIdx][:int(numSwb120[d.rateIdx])+1]
	} else {
		d.swbLong = swbOffsets1024[d.rateIdx][:int(numSwb1024[d.rateIdx])+1]
		d.swbShort = swbOffsets128[d.rateIdx][:int(numSwb128[d.rateIdx])+1]
	}
	d.tnsMaxLong = int(tnsMaxBands1024[d.rateIdx])
	d.tnsMaxShort = int(tnsMaxBands128[d.rateIdx])
	if d.fb == nil || d.fb.frameLen != d.frameLen {
		d.fb = newFilterbank(d.frameLen)
	}
	// Explicitly signalled SBR runs only with a tool; without one the
	// core is output at its own rate.
	d.sbrOn = c.SBR == 1 && d.sbrUsable()
	d.sbrDown = d.sbrOn && c.ExtSampleRate == c.SampleRate
	d.locked = false
	d.skip = -1
	d.lay = nil
	if lay == nil {
		// ADTS channel configuration 0: the layout comes from the first
		// program_config_element in the stream.
		return nil
	}
	d.setLayout(lay)
	return nil
}

func (d *Decoder) setLayout(lay *chanLayout) {
	c := d.cfg
	d.lay = lay
	d.elems = make([]elemState, len(lay.elems))
	for i := range d.elems {
		for c := 0; c < 2; c++ {
			d.elems[i].ch[c].overlap = make([]float32, d.frameLen)
		}
	}
	// With SBR running, mono streams that do not rule PS out are rendered
	// as stereo from the start (as FFmpeg/Chromium do), so PS data
	// appearing later does not change the output format. Without SBR the
	// mono core is duplicated when the container announces stereo (the
	// usual MP4 signalling of HE-AAC v2), unless PS is ruled out.
	mono := lay.channels == 1 && lay.elems[0].typ == idSCE
	if d.sbrOn {
		d.stereoOut = mono && (c.PS == 1 || (c.PS == -1 && c.SBR == 1))
	} else {
		d.stereoOut = mono && c.PS != 0 && d.containerCh == 2
	}
	n := lay.channels
	if n < 2 {
		n = 2 // room for PS output
	}
	d.core = make([][]float32, n)
	d.out = make([][]float32, n)
	for i := range d.core {
		d.core[i] = make([]float32, d.frameLen)
		d.out[i] = make([]float32, 2*d.frameLen)
	}
}

// Flush implements audio.Decoder.
func (d *Decoder) Flush() {
	for i := range d.elems {
		e := &d.elems[i]
		for c := 0; c < 2; c++ {
			for k := range e.ch[c].overlap {
				e.ch[c].overlap[k] = 0
			}
			e.ch[c].prevShape = 0
		}
		if e.sbr != nil {
			e.sbr.Reset()
		}
	}
	d.skip = -1
}

// Close implements audio.Decoder.
func (d *Decoder) Close() {
	d.elems = nil
	d.core = nil
	d.out = nil
	d.pcm = nil
}

// outMul is the ratio of output to core samples.
func (d *Decoder) outMul() int {
	if d.sbrOn && !d.sbrDown {
		return 2
	}
	return 1
}

// OutputFormat returns the current output sampling rate and channel count.
func (d *Decoder) OutputFormat() (rate, channels int) {
	if d.cfg == nil {
		return 0, 0
	}
	rate = d.cfg.SampleRate * d.outMul()
	if d.lay == nil {
		return rate, 0
	}
	channels = d.lay.channels
	if d.stereoOut {
		channels = 2
	}
	return rate, channels
}

// Decode implements audio.Decoder.
func (d *Decoder) Decode(s media.Sample) (b *audio.Buffer, err error) {
	if !d.noGuard {
		defer audio.Guard(&err, func() { b = nil; d.Flush() })
	}
	data := s.Data
	if len(data) > media.MaxSampleSize {
		return nil, audio.Corruptf("aac: sample too large")
	}
	// ADTS frames are accepted whether or not an AudioSpecificConfig was
	// given (as FFmpeg does): a raw_data_block cannot start with the sync
	// pattern since that would be an END element.
	if len(data) >= ADTSHeaderSize && IsADTSSync(data) {
		var h ADTSHeader
		if err := h.Parse(data); err != nil {
			return nil, err
		}
		if h.FrameLength > len(data) {
			return nil, audio.Corruptf("aac: truncated ADTS frame")
		}
		if d.cfg == nil || (d.fromADTS && !h.sameStream(&d.adtsHdr)) ||
			(!d.fromADTS && (h.RateIndex != rateIndex(d.cfg.SampleRate) || h.ObjectType != d.cfg.ObjectType)) {
			c, err := h.Config()
			if err != nil {
				return nil, err
			}
			if err := d.setup(c); err != nil {
				return nil, err
			}
			d.fromADTS = true
			d.adtsHdr = h
		}
		data = data[h.HeaderLength:h.FrameLength]
		if h.RawBlocks > 1 {
			return d.decodeBlocks(s, data, h.RawBlocks, !h.ProtectionAbsent)
		}
	}
	if d.cfg == nil {
		return nil, audio.ErrNotConfigured
	}
	if err := d.decodeRaw(data); err != nil {
		return nil, err
	}
	return d.emit(s, 1), nil
}

// decodeBlocks decodes an ADTS frame holding n raw_data_blocks (each
// followed by a CRC word when crc is set) into one buffer.
func (d *Decoder) decodeBlocks(s media.Sample, data []byte, n int, crc bool) (*audio.Buffer, error) {
	d.multi = d.multi[:0]
	var out audio.Buffer
	frames := 0
	for i := 0; i < n && len(data) > 0; i++ {
		used, err := d.decodeRawLen(data)
		if err != nil {
			return nil, err
		}
		bs := s
		if rate, _ := d.OutputFormat(); rate > 0 {
			bs.PTS += time.Duration(int64(frames) * int64(time.Second) / int64(rate))
		}
		if i < n-1 {
			bs.DiscardPadding = 0 // trimming applies to the last block
		}
		if b := d.emit(bs, 1); b != nil {
			if frames == 0 {
				out = *b
			}
			d.multi = append(d.multi, b.Data...)
			frames += b.Frames()
		}
		if crc {
			used += 2
		}
		data = data[min(used, len(data)):]
	}
	if frames == 0 {
		return nil, nil
	}
	d.pcm, d.multi = d.multi, d.pcm
	out.Data = d.pcm
	d.buf = out
	return &d.buf, nil
}

func (d *Decoder) decodeRaw(data []byte) error {
	_, err := d.decodeRawLen(data)
	return err
}

// decodeRawLen decodes one raw_data_block into d.out and returns the
// number of bytes it occupied.
func (d *Decoder) decodeRawLen(data []byte) (int, error) {
	d.r.reset(data)
	r := &d.r
	for i := range d.elems {
		d.elems[i].decoded = false
	}
	seq := 0   // order matching for channel configurations
	last := -1 // element index for following FIL/SBR data
	elements := 0
	for {
		if r.overrun() {
			return 0, audio.Corruptf("aac: truncated raw_data_block")
		}
		elements++
		if elements > 256 {
			return 0, audio.Corruptf("aac: too many elements")
		}
		id := r.readInt(3)
		if id == idEND {
			break
		}
		switch id {
		case idSCE, idCPE, idLFE:
			tag := r.readInt(4)
			if d.lay == nil {
				return 0, audio.Corruptf("aac: channel element before program_config_element")
			}
			if seq == 0 && !d.lay.byTag && len(d.lay.elems) == 1 && id != idLFE && id != d.lay.elems[0].typ {
				d.retryLayout(id)
			}
			ei := d.findElem(id, tag, &seq)
			if ei < 0 {
				return 0, audio.Corruptf("aac: unexpected element %d tag %d", id, tag)
			}
			if err := d.decodeElement(r, ei, id); err != nil {
				return 0, err
			}
			last = ei
			if id == idLFE {
				last = -1
			}
		case idCCE:
			if err := d.skipCCE(r); err != nil {
				return 0, err
			}
		case idDSE:
			r.read(4)
			align := r.bit()
			cnt := r.readInt(8)
			if cnt == 255 {
				cnt += r.readInt(8)
			}
			if align {
				r.byteAlign(0)
			}
			r.skip(8 * cnt)
		case idPCE:
			pce, err := parsePCE(r, 0)
			if err != nil {
				return 0, err
			}
			if d.lay == nil && d.cfg.ChannelConfig == 0 {
				c := *d.cfg
				c.PCE = pce
				lay, err := c.layout()
				if err != nil {
					return 0, err
				}
				d.cfg = &c
				d.setLayout(lay)
			}
		case idFIL:
			cnt := r.readInt(4)
			if cnt == 15 {
				cnt += r.readInt(8) - 1
			}
			if cnt <= 0 {
				continue
			}
			if r.left() < 8*cnt {
				return 0, audio.Corruptf("aac: truncated fill element")
			}
			end := r.pos + 8*cnt
			// extension_payload(): SBR data goes to the SBR tool of the
			// preceding element (if any); everything else (fill bits,
			// dynamic range control, data elements) is skipped.
			typ := r.peek(4)
			if (typ == extSBR || typ == extSBRCRC) && last >= 0 {
				d.handleSBR(r, last, cnt, typ == extSBRCRC)
			}
			r.pos = end
		}
	}
	if d.lay == nil {
		return 0, audio.Corruptf("aac: no program_config_element for channel configuration 0")
	}
	if r.overrun() {
		return 0, audio.Corruptf("aac: truncated raw_data_block")
	}
	r.byteAlign(0)
	d.render()
	d.locked = true
	return r.pos / 8, nil
}

// findElem maps a decoded element to its layout entry.
// retryLayout handles the mismatches FFmpeg tolerates: a CPE in a mono
// configuration (decoded as stereo) and an SCE first in a stereo one
// (decoded as two SCEs, left and right).
func (d *Decoder) retryLayout(id int) {
	switch {
	case id == idCPE && d.cfg.ChannelConfig == 1:
		c := *d.cfg
		c.ChannelConfig = 2
		c.PS = 0
		lay, err := c.layout()
		if err != nil {
			return
		}
		d.cfg = &c
		d.setLayout(lay)
	case id == idSCE && d.cfg.ChannelConfig == 2:
		d.setLayout(&chanLayout{
			elems:    []layoutElem{{typ: idSCE, out: [2]int{0}}, {typ: idSCE, tag: 1, out: [2]int{1}}},
			channels: 2,
			layout:   audio.LayoutStereo,
		})
	}
}

func (d *Decoder) findElem(id, tag int, seq *int) int {
	typ := id
	if d.lay.byTag {
		for i, e := range d.lay.elems {
			if e.typ == typ && e.tag == tag && !d.elems[i].decoded {
				return i
			}
		}
		return -1
	}
	for *seq < len(d.lay.elems) {
		i := *seq
		*seq++
		if d.lay.elems[i].typ == typ {
			return i
		}
		// Tolerate SCE/LFE confusion of some encoders.
		if (typ == idSCE && d.lay.elems[i].typ == idLFE) || (typ == idLFE && d.lay.elems[i].typ == idSCE) {
			return i
		}
		return -1
	}
	return -1
}

// decodeElement decodes an SCE, CPE or LFE into d.core for its channels.
func (d *Decoder) decodeElement(r *bitReader, ei, id int) error {
	e := &d.elems[ei]
	le := &d.lay.elems[ei]
	if e.decoded {
		return audio.Corruptf("aac: duplicate element")
	}
	if id != idCPE {
		info := &d.info[0]
		cd := &d.ics[0]
		if err := d.readICS(r, cd, info, false); err != nil {
			return err
		}
		applyTNS(cd, info)
		ch := &e.ch[0]
		d.fb.synth(d.core[le.out[0]], ch.overlap, cd.coef[:], info, ch.prevShape)
		ch.prevShape = info.windowShape
		e.decoded = true
		return nil
	}
	common := r.bit()
	msPresent := 0
	info0, info1 := &d.info[0], &d.info[1]
	if common {
		if err := d.readICSInfo(r, info0); err != nil {
			return err
		}
		msPresent = r.readInt(2)
		switch msPresent {
		case 1:
			for g := 0; g < info0.numGroups; g++ {
				for sfb := 0; sfb < info0.maxSfb; sfb++ {
					d.msUsed[g][sfb] = r.bit()
				}
			}
		case 2:
			for g := 0; g < info0.numGroups; g++ {
				for sfb := 0; sfb < info0.maxSfb; sfb++ {
					d.msUsed[g][sfb] = true
				}
			}
		case 3:
			return audio.Corruptf("aac: reserved ms_mask_present")
		}
		*info1 = *info0
	}
	if msPresent == 0 {
		d.msUsed = [8][maxSfb]bool{}
	}
	l, rr := &d.ics[0], &d.ics[1]
	if err := d.readICS(r, l, info0, common); err != nil {
		return err
	}
	if err := d.readICS(r, rr, info1, common); err != nil {
		return err
	}
	if common {
		if msPresent != 0 {
			correlatePNS(l, rr, info0, &d.msUsed)
			applyMS(l, rr, info0, &d.msUsed)
		}
		applyIS(l, rr, info0, &d.msUsed, msPresent)
	}
	applyTNS(l, info0)
	applyTNS(rr, info1)
	for c := 0; c < 2; c++ {
		ch := &e.ch[c]
		info := &d.info[c]
		d.fb.synth(d.core[le.out[c]], ch.overlap, d.ics[c].coef[:], info, ch.prevShape)
		ch.prevShape = info.windowShape
	}
	e.decoded = true
	return nil
}

// skipCCE parses a coupling_channel_element and discards it (coupling is
// not applied; it is very rare in practice).
func (d *Decoder) skipCCE(r *bitReader) error {
	r.read(4) // tag
	indSw := r.bit()
	numCoupled := r.readInt(3)
	gainLists := 0
	for i := 0; i <= numCoupled; i++ {
		gainLists++
		isCPE := r.bit()
		r.read(4)
		if isCPE {
			cl, cr := r.bit(), r.bit()
			if cl && cr {
				gainLists++
			}
		}
	}
	r.read(1) // cc_domain
	r.read(1) // gain_element_sign
	r.read(2) // gain_element_scale
	var info icsInfo
	cd := &d.ics[1]
	if err := d.readICS(r, cd, &info, false); err != nil {
		return err
	}
	for c := 1; c < gainLists; c++ {
		cge := true
		if !indSw {
			cge = r.bit()
		}
		if cge {
			if _, ok := sfVLC.decode(r); !ok {
				return audio.Corruptf("aac: bad cce gain")
			}
			continue
		}
		for g := 0; g < info.numGroups; g++ {
			for sfb := 0; sfb < info.maxSfb; sfb++ {
				if cd.sfbCb[g][sfb] != zeroHCB {
					if _, ok := sfVLC.decode(r); !ok {
						return audio.Corruptf("aac: bad cce gain")
					}
				}
			}
			if r.overrun() {
				return audio.Corruptf("aac: truncated cce")
			}
		}
	}
	return nil
}

// render produces the output channels of the frame in d.out: core samples
// directly (duplicated for stereoOut), or through the SBR (and PS) tools.
func (d *Decoder) render() {
	n := d.frameLen
	for i, le := range d.lay.elems {
		e := &d.elems[i]
		cnt := 1
		if le.typ == idCPE {
			cnt = 2
		}
		if !e.decoded {
			// Missing element: silence, and keep the overlap decaying.
			for c := 0; c < cnt; c++ {
				core := d.core[le.out[c]]
				ov := e.ch[c].overlap
				copy(core, ov)
				for k := range ov {
					ov[k] = 0
				}
			}
		}
		if !d.sbrOn {
			for c := 0; c < cnt; c++ {
				copy(d.out[le.out[c]][:n], d.core[le.out[c]][:n])
			}
			if d.stereoOut {
				copy(d.out[1][:n], d.core[0][:n])
			}
			continue
		}
		// Elements without SBR data (an LFE, or before the first SBR
		// header) still go through the tool, which then only resamples,
		// as in other decoders.
		if e.sbr == nil {
			e.sbr = d.newElemTool(i)
		}
		m := n * d.outMul()
		var core, out [2][]float32
		core[0] = d.core[le.out[0]][:n]
		out[0] = d.out[le.out[0]][:m]
		switch {
		case cnt == 2:
			core[1] = d.core[le.out[1]][:n]
			out[1] = d.out[le.out[1]][:m]
		case d.stereoOut:
			out[1] = d.out[1][:m]
		}
		e.sbr.Synthesize(core, out)
	}
}

// emit interleaves d.out into the output buffer, applying trimming.
func (d *Decoder) emit(s media.Sample, _ int) *audio.Buffer {
	rate, chans := d.OutputFormat()
	frames := d.frameLen * d.outMul()
	start := 0
	if d.skip < 0 {
		d.skip = audio.DurationFrames(d.codecDelay, rate)
	}
	if d.skip > 0 {
		start = d.skip
		if start > frames {
			start = frames
		}
		d.skip -= start
	}
	end := frames
	if s.DiscardPadding > 0 {
		cut := audio.DurationFrames(s.DiscardPadding, rate)
		end -= cut
		if end < start {
			end = start
		}
	}
	if end <= start {
		return nil
	}
	n := end - start
	need := n * chans
	if cap(d.pcm) < need {
		d.pcm = make([]float32, need)
	}
	pcm := d.pcm[:need]
	const scale = 1.0 / 32768
	for c := 0; c < chans; c++ {
		src := d.out[c][start:end]
		for i, v := range src {
			pcm[i*chans+c] = v * scale
		}
	}
	d.buf = audio.Buffer{
		PTS:        s.PTS + time.Duration(int64(start)*int64(time.Second)/int64(rate)),
		SampleRate: rate,
		Channels:   chans,
		Data:       pcm,
	}
	if d.stereoOut {
		d.buf.Layout = audio.LayoutStereo
	} else {
		d.buf.Layout = d.lay.layout
	}
	return &d.buf
}
