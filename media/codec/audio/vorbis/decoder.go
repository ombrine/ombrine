// Package vorbis is a pure-Go Vorbis I audio decoder (Xiph.Org Vorbis I
// specification): identification/setup headers, Huffman/VQ codebooks
// (lookup types 1 and 2), floor 0 and floor 1, residue 0/1/2, mappings
// with channel coupling, short/long windows, an FFT-based IMDCT and
// overlap-add. Output is float32 interleaved PCM in WAVE channel order.
//
// The headers and packets are hostile input: every allocation derived
// from the setup header is capped (see codebook.go), loops are bounded by
// the block size and the packet length, and Decode never panics (audio.
// Guard is a last-resort recover only).
package vorbis

import (
	"math"

	"browser/media"
	"browser/media/codec/audio"
)

func init() {
	audio.Register(media.CodecVorbis, func() audio.Decoder { return NewDecoder() })
}

// noGuard disables the recover at the Decode boundary (fuzz tests set it
// so that a panic is reported instead of hidden).
var noGuard bool

// outOrder maps Vorbis channel order (spec 4.3.9) to WAVE order: output
// position of each Vorbis channel, per channel count.
var outOrder = [9][]int{
	nil,
	{0},
	{0, 1},
	{0, 2, 1},                // L C R -> FL FR FC
	{0, 1, 2, 3},             // FL FR RL RR
	{0, 2, 1, 3, 4},          // FL C FR RL RR -> FL FR FC SL SR
	{0, 2, 1, 4, 5, 3},       // FL C FR RL RR LFE -> FL FR FC LFE SL SR
	{0, 2, 1, 5, 6, 4, 3},    // FL C FR SL SR RC LFE -> FL FR FC LFE BC SL SR
	{0, 2, 1, 6, 7, 4, 5, 3}, // FL C FR SL SR RL RR LFE -> FL FR FC LFE BL BR SL SR
}

// Decoder decodes one Vorbis stream. The Data of a returned Buffer stays
// valid until the next call to Decode, Configure, Flush or Close.
type Decoder struct {
	hs   *headerSet
	info Info

	mdct  [2]*imdct
	win   [2][]float32 // rising half of the window of each block size
	spec  [][]float32  // per channel spectrum, blocksize[1]/2 (+ guard)
	prev  [][]float32  // per channel windowed right half of the previous block
	block []float32    // IMDCT output scratch
	prevN int          // block size of the previous packet; 0 = none yet

	fs    []floorState
	noRes []bool
	vecs  [][]float32
	skip  []bool
	rs    residueScratch
	br    bitReader

	out    []float32
	buf    audio.Buffer
	order  []int
	layout audio.Layout

	pendID []byte // in-band identification header awaiting its setup header
}

// NewDecoder returns an unconfigured decoder.
func NewDecoder() *Decoder { return &Decoder{} }

// Info returns the stream format (zero before configuration).
func (d *Decoder) Info() Info { return d.info }

// Configure takes the three header packets in one of the forms
// SplitHeaders accepts. An empty cfg leaves the decoder waiting for
// in-band header packets (identification, comment, setup) in Decode.
func (d *Decoder) Configure(cfg []byte, sampleRate, channels int) (err error) {
	if !noGuard {
		defer audio.Guard(&err, func() { d.hs = nil })
	}
	d.hs = nil
	d.pendID = nil
	if len(cfg) == 0 {
		return nil
	}
	id, _, setupPkt, err := SplitHeaders(cfg)
	if err != nil {
		return err
	}
	hs, err := parseHeaders(id, setupPkt)
	if err != nil {
		return err
	}
	d.install(hs)
	return nil
}

func (d *Decoder) install(hs *headerSet) {
	d.hs = hs
	d.info = hs.info
	ch := hs.info.Channels
	bs := hs.info.Blocksize
	for k := 0; k < 2; k++ {
		if d.mdct[k] == nil || d.mdct[k].n != bs[k] {
			d.mdct[k] = newIMDCT(bs[k])
			d.win[k] = vorbisWindow(bs[k])
		}
	}
	half := bs[1] / 2
	d.spec = make([][]float32, ch)
	d.prev = make([][]float32, ch)
	for i := range d.spec {
		d.spec[i] = make([]float32, half)
		d.prev[i] = make([]float32, half)
	}
	d.block = make([]float32, bs[1])
	d.fs = make([]floorState, ch)
	d.noRes = make([]bool, ch)
	d.vecs = make([][]float32, ch)
	d.skip = make([]bool, ch)
	d.out = make([]float32, 0, ch*half)
	d.order = outOrder[ch]
	d.layout = audio.DefaultLayout(ch)
	d.prevN = 0
}

func vorbisWindow(n int) []float32 {
	w := make([]float32, n/2)
	for i := range w {
		s := math.Sin((float64(i) + 0.5) / float64(n) * math.Pi)
		w[i] = float32(math.Sin(math.Pi / 2 * s * s))
	}
	return w
}

// Flush drops the overlap state; the next packet primes the decoder and
// produces no output.
func (d *Decoder) Flush() {
	d.prevN = 0
}

// Close releases the buffers.
func (d *Decoder) Close() {
	*d = Decoder{}
}

// Decode decodes one packet. Header packets (identification, comment,
// setup) reconfigure the decoder in-band (chained Ogg streams) and return
// nil. The first audio packet after configuration or Flush returns nil.
// s.DiscardPadding trims the end of the output.
func (d *Decoder) Decode(s media.Sample) (b *audio.Buffer, err error) {
	if !noGuard {
		defer audio.Guard(&err, func() { b = nil; d.Flush() })
	}
	p := s.Data
	if len(p) == 0 {
		return nil, nil
	}
	if p[0]&1 != 0 {
		return nil, d.headerPacket(p)
	}
	if d.hs == nil {
		return nil, audio.ErrNotConfigured
	}
	frames, err := d.decodePacket(p)
	if err != nil || frames == 0 {
		return nil, err
	}
	if s.DiscardPadding > 0 {
		drop := (int64(s.DiscardPadding)*int64(d.info.SampleRate) + 500000000) / 1000000000
		if drop >= int64(frames) {
			return nil, nil
		}
		frames -= int(drop)
	}
	ch := d.info.Channels
	d.buf = audio.Buffer{
		PTS:        s.PTS,
		SampleRate: d.info.SampleRate,
		Channels:   ch,
		Layout:     d.layout,
		Data:       d.out[:frames*ch],
	}
	return &d.buf, nil
}

func (d *Decoder) headerPacket(p []byte) error {
	switch {
	case checkHeaderPrefix(p, 1):
		if _, err := ParseIdentification(p); err != nil {
			d.pendID = nil
			return err
		}
		d.pendID = append(d.pendID[:0], p...)
	case checkHeaderPrefix(p, 3):
	case checkHeaderPrefix(p, 5):
		if d.pendID == nil {
			return audio.Corruptf("vorbis: setup header without identification header")
		}
		hs, err := parseHeaders(d.pendID, p)
		d.pendID = nil
		if err != nil {
			return err
		}
		d.install(hs)
	default:
		return audio.Corruptf("vorbis: unknown packet type")
	}
	return nil
}

// DecodePacket decodes one audio packet and returns the number of frames
// written to Output (0 for the first packet). Lower-level API for tests.
func (d *Decoder) DecodePacket(p []byte) (int, error) {
	if d.hs == nil {
		return 0, audio.ErrNotConfigured
	}
	return d.decodePacket(p)
}

// Output returns the interleaved PCM of the last DecodePacket.
func (d *Decoder) Output() []float32 { return d.out }

// decodePacket runs the audio packet decode (spec 4.3) and leaves the
// interleaved output in d.out.
func (d *Decoder) decodePacket(p []byte) (int, error) {
	s := d.hs.setup
	br := &d.br
	br.init(p)
	if br.read(1) != 0 {
		return 0, audio.Corruptf("vorbis: not an audio packet")
	}
	modeNum := int(br.read(s.modeBits))
	if br.eop || modeNum >= len(s.modes) {
		return 0, audio.Corruptf("vorbis: bad mode")
	}
	md := &s.modes[modeNum]
	bf := 0
	if md.blockflag {
		bf = 1
	}
	bs := d.info.Blocksize
	n := bs[bf]
	half := n / 2
	leftN, rightN := n, n
	if md.blockflag {
		if !br.readBool() {
			leftN = bs[0]
		}
		if !br.readBool() {
			rightN = bs[0]
		}
		if br.eop {
			return 0, audio.Corruptf("vorbis: truncated packet")
		}
	}
	mp := &s.mappings[md.mapping]
	ch := d.info.Channels

	// Floors.
	for c := 0; c < ch; c++ {
		f := &s.floors[mp.subFloor[mp.mux[c]]]
		st := &d.fs[c]
		if f.typ == 1 {
			st.used = s.decodeFloor1(br, f.f1, st)
		} else {
			st.used = s.decodeFloor0(br, f.f0, st)
		}
		d.noRes[c] = !st.used
	}
	// Nonzero vector propagation through coupling.
	for i := range mp.couplingMag {
		m, a := mp.couplingMag[i], mp.couplingAng[i]
		if !d.noRes[m] || !d.noRes[a] {
			d.noRes[m], d.noRes[a] = false, false
		}
	}
	// Residues.
	for sm := 0; sm < mp.submaps; sm++ {
		k := 0
		for c := 0; c < ch; c++ {
			if mp.mux[c] != sm {
				continue
			}
			v := d.spec[c][:half]
			clear(v)
			d.vecs[k] = v
			d.skip[k] = d.noRes[c]
			k++
		}
		if k == 0 {
			continue
		}
		s.decodeResidue(br, &s.residues[mp.subResidue[sm]], d.vecs[:k], d.skip[:k], half, &d.rs)
	}
	// Inverse coupling.
	for i := len(mp.couplingMag) - 1; i >= 0; i-- {
		pm := d.spec[mp.couplingMag[i]][:half]
		pa := d.spec[mp.couplingAng[i]][:half]
		for j := range pm {
			m, a := pm[j], pa[j]
			if m > 0 {
				if a > 0 {
					pa[j] = m - a
				} else {
					pa[j] = m
					pm[j] = m + a
				}
			} else {
				if a > 0 {
					pa[j] = m + a
				} else {
					pa[j] = m
					pm[j] = m - a
				}
			}
		}
	}

	pn := d.prevN
	frames := 0
	if pn != 0 {
		frames = pn/4 + n/4
	}
	if cap(d.out) < frames*ch {
		d.out = make([]float32, frames*ch)
	}
	d.out = d.out[:frames*ch]
	block := d.block[:n]
	for c := 0; c < ch; c++ {
		st := &d.fs[c]
		if st.used {
			v := d.spec[c][:half]
			f := &s.floors[mp.subFloor[mp.mux[c]]]
			if f.typ == 1 {
				applyFloor1(f.f1, st, v)
			} else {
				applyFloor0(f.f0, st, bf, v)
			}
			d.mdct[bf].inverse(v, block)
			d.window(block, leftN, rightN)
		} else {
			clear(block)
		}
		if pn != 0 {
			d.overlap(c, block, pn, n, frames)
		}
		copy(d.prev[c][:half], block[half:])
	}
	d.prevN = n
	return frames, nil
}

func (d *Decoder) winFor(size int) []float32 {
	if size == d.info.Blocksize[0] {
		return d.win[0]
	}
	return d.win[1]
}

// window applies the Vorbis window of a block of size n with the given
// left and right overlap sizes (spec 4.3.1).
func (d *Decoder) window(block []float32, leftN, rightN int) {
	n := len(block)
	ls := n/4 - leftN/4
	clear(block[:ls])
	wl := d.winFor(leftN)
	seg := block[ls : ls+leftN/2]
	for i := range seg {
		seg[i] *= wl[i]
	}
	rs := 3*n/4 - rightN/4
	wr := d.winFor(rightN)
	seg = block[rs : rs+rightN/2]
	last := rightN/2 - 1
	for i := range seg {
		seg[i] *= wr[last-i]
	}
	clear(block[rs+rightN/2:])
}

// overlap adds the previous block's right half and the current block's
// left half into channel c of the interleaved output.
func (d *Decoder) overlap(c int, block []float32, pn, cn, frames int) {
	ch := d.info.Channels
	oc := d.order[c]
	prev := d.prev[c][:pn/2]
	out := d.out
	curOff := cn/4 - pn/4
	// k < kc: only the previous block (current window still zero);
	// kc <= k < kp: both; kp <= k: only the current block.
	kc := max(0, -curOff)
	kp := min(len(prev), frames)
	k := 0
	for ; k < kc && k < frames; k++ {
		out[k*ch+oc] = prev[k]
	}
	for ; k < kp; k++ {
		out[k*ch+oc] = prev[k] + block[k+curOff]
	}
	for ; k < frames; k++ {
		out[k*ch+oc] = block[k+curOff]
	}
}
