// Package celt is the CELT layer of the Opus decoder (RFC 6716 section
// 4.3), a port of the libopus 1.5.2 float CELT decoder (celt_decoder.c,
// celt.c and the files named in each source file's header), standard
// 48 kHz mode only, without the deep PLC, DRED or custom modes.
//
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2010 Xiph.Org Foundation
// Copyright (c) 2008 Gregory Maxwell
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).
//
// Hostile input: every value read from the bitstream is range-limited by
// construction (as in libopus) and the decoder keeps all of its working
// memory in fixed-size arrays, so Decode allocates nothing.
package celt

import (
	"errors"

	"browser/media/codec/audio/opus/internal/ec"
)

// ErrInvalid reports an undecodable CELT frame or bad arguments.
var ErrInvalid = errors.New("celt: invalid frame")

// state is the part of the decoder cleared by Reset (everything after
// DECODER_RESET_START in libopus).
type state struct {
	rng              uint32
	errFlag          bool
	lastPitchIndex   int
	lossDuration     int
	skipPLC          bool
	pfPeriod         int
	pfPeriodOld      int
	pfGain           float32
	pfGainOld        float32
	pfTapset         int
	pfTapsetOld      int
	prefilterAndFold bool
	preemphMemD      [2]float32
	decodeMem        [2][decodeBufSz + overlap]float32
	lpc              [2][lpcOrder]float32
	oldBandE         [2 * nbEBands]float32
	oldLogE          [2 * nbEBands]float32
	oldLogE2         [2 * nbEBands]float32
	backgroundLogE   [2 * nbEBands]float32
}

// Decoder is a CELT decoder (CELTDecoder) for one stream.
type Decoder struct {
	channels       int
	streamChannels int
	downsample     int
	start, end     int
	disableInv     bool

	s state

	// Working memory (libopus stack arrays).
	ownRD        ec.Decoder
	x            [2 * maxFrame]float32
	freq         [maxFrame]float32
	freq2        [maxFrame]float32
	fft          [480]cpx
	bands        bandsScratch
	alloc        allocScratch
	tfRes        [nbEBands]int
	caps         [nbEBands]int
	offsets      [nbEBands]int
	fineQuant    [nbEBands]int
	pulses       [nbEBands]int
	finePriority [nbEBands]int
	deemph       [maxFrame]float32
	etmp         [overlap]float32
	lpPitch      [decodeBufSz >> 1]float32
	exc          [maxPeriod + lpcOrder]float32
	firTmp       [maxPeriod]float32
	iirBuf       [maxFrame + overlap + lpcOrder]float32
	acBuf        [maxPeriod]float32
	pitch        pitchScratch
}

func resamplingFactor(rate int) int {
	switch rate {
	case 48000:
		return 1
	case 24000:
		return 2
	case 16000:
		return 3
	case 12000:
		return 4
	case 8000:
		return 6
	}
	return 0
}

// New returns a decoder producing fs Hz output (48000, 24000, 16000,
// 12000 or 8000) with 1 or 2 output channels (celt_decoder_init).
// Signalling is off, as the Opus decoder sets it.
func New(fs, channels int) (*Decoder, error) {
	if channels < 1 || channels > 2 {
		return nil, ErrInvalid
	}
	ds := resamplingFactor(fs)
	if ds == 0 {
		return nil, ErrInvalid
	}
	d := &Decoder{
		channels:       channels,
		streamChannels: channels,
		downsample:     ds,
		start:          0,
		end:            effEBands,
		disableInv:     channels == 1,
	}
	d.Reset()
	return d, nil
}

// Reset resets the state (OPUS_RESET_STATE).
func (d *Decoder) Reset() {
	d.s = state{}
	for i := range d.s.oldLogE {
		d.s.oldLogE[i] = -28
		d.s.oldLogE2[i] = -28
	}
	d.s.skipPLC = true
}

// SetStartBand is CELT_SET_START_BAND (0 for CELT-only, 17 for hybrid).
func (d *Decoder) SetStartBand(n int) {
	if n >= 0 && n < nbEBands {
		d.start = n
	}
}

// SetEndBand is CELT_SET_END_BAND.
func (d *Decoder) SetEndBand(n int) {
	if n >= 1 && n <= nbEBands {
		d.end = n
	}
}

// SetStreamChannels is CELT_SET_CHANNELS (1 or 2 coded channels).
func (d *Decoder) SetStreamChannels(n int) {
	if n == 1 || n == 2 {
		d.streamChannels = n
	}
}

// FinalRange is OPUS_GET_FINAL_RANGE.
func (d *Decoder) FinalRange() uint32 { return d.s.rng }

// Pitch is OPUS_GET_PITCH: the current postfilter period.
func (d *Decoder) Pitch() int { return d.s.pfPeriod }

// Window returns a copy of the 120-sample (at 48 kHz) MDCT overlap window
// (mode->window), used by the Opus layer's transition cross-fades.
func Window() []float32 {
	w := make([]float32, overlap)
	copy(w, window120[:])
	return w
}

// Decode decodes one frame (celt_decode_with_ec). data == nil (or one
// byte or less) runs packet loss concealment. rd may be nil (the decoder
// then initialises its own range decoder on data); when given it must
// have been initialised on data (the Opus layer shares it with SILK in
// hybrid mode). frameSize is in output-rate samples per channel and must
// be 2.5, 5, 10 or 20 ms; out receives frameSize interleaved samples per
// output channel, nominal range [-1, 1]; with accum the output is added
// to out. It returns the number of samples per channel decoded. When the
// frame overran its bytes, the output is still written and ErrInvalid is
// returned (libopus OPUS_INTERNAL_ERROR).
func (d *Decoder) Decode(data []byte, rd *ec.Decoder, out []float32, frameSize int, accum bool) (int, error) {
	cc := d.channels
	c := d.streamChannels
	start, end := d.start, d.end
	if start >= end {
		return 0, ErrInvalid
	}
	frameSize *= d.downsample
	lm := 0
	for lm = 0; lm <= maxLM; lm++ {
		if shortMdct<<lm == frameSize {
			break
		}
	}
	if lm > maxLM {
		return 0, ErrInvalid
	}
	m := 1 << lm
	length := len(data)
	if length > 1275 || len(out) < frameSize/d.downsample*cc {
		return 0, ErrInvalid
	}
	n := m * shortMdct
	st := &d.s
	var outSyn [2][]float32
	for ch := 0; ch < cc; ch++ {
		outSyn[ch] = st.decodeMem[ch][decodeBufSz-n:]
	}
	effEnd := min(end, effEBands)

	if data == nil || length <= 1 {
		d.decodeLost(n, lm)
		d.deemphasis(outSyn[:cc], out, n, accum)
		return frameSize / d.downsample, nil
	}

	if st.lossDuration == 0 {
		st.skipPLC = false
	}
	if rd == nil {
		d.ownRD.Init(data)
		rd = &d.ownRD
	}
	oldBandE := st.oldBandE[:]
	if c == 1 {
		for i := 0; i < nbEBands; i++ {
			oldBandE[i] = max(oldBandE[i], oldBandE[nbEBands+i])
		}
	}
	totalBits := int32(length * 8)
	tell := int32(rd.Tell())
	silence := false
	if tell >= totalBits {
		silence = true
	} else if tell == 1 {
		silence = rd.BitLogp(15)
	}
	if silence {
		tell = int32(length * 8)
		rd.AddBits(int(tell) - rd.Tell())
	}
	var postfilterGain float32
	postfilterPitch := 0
	postfilterTapset := 0
	if start == 0 && tell+16 <= totalBits {
		if rd.BitLogp(1) {
			octave := int(rd.Uint(6))
			postfilterPitch = (16 << octave) + int(rd.Bits(uint(4+octave))) - 1
			qg := int(rd.Bits(3))
			if rd.Tell()+2 <= int(totalBits) {
				postfilterTapset = rd.ICDF(tapsetICDF, 2)
			}
			postfilterGain = .09375 * float32(qg+1)
		}
		tell = int32(rd.Tell())
	}
	isTransient := false
	if lm > 0 && tell+3 <= totalBits {
		isTransient = rd.BitLogp(3)
		tell = int32(rd.Tell())
	}
	shortBlocks := isTransient
	intraEner := false
	if tell+3 <= totalBits {
		intraEner = rd.BitLogp(3)
	}
	if !intraEner && st.lossDuration != 0 {
		for ch := 0; ch < 2; ch++ {
			var safety float32
			missing := min(10, st.lossDuration>>lm)
			if lm == 0 {
				safety = 1.5
			} else if lm == 1 {
				safety = .5
			}
			for i := start; i < end; i++ {
				k := ch*nbEBands + i
				if oldBandE[k] < max(st.oldLogE[k], st.oldLogE2[k]) {
					e0 := oldBandE[k]
					e1 := st.oldLogE[k]
					e2 := st.oldLogE2[k]
					slope := max(e1-e0, .5*(e2-e0))
					e0 -= max(0, float32(1+missing)*slope)
					oldBandE[k] = max(-20, e0)
				} else {
					oldBandE[k] = min(min(oldBandE[k], st.oldLogE[k]), st.oldLogE2[k])
				}
				oldBandE[k] -= safety
			}
		}
	}
	unquantCoarseEnergy(start, end, oldBandE, intraEner, rd, c, lm)
	tfDecode(start, end, isTransient, &d.tfRes, lm, rd)
	tell = int32(rd.Tell())
	spreadDecision := spreadNormal
	if tell+4 <= totalBits {
		spreadDecision = rd.ICDF(spreadICDF, 5)
	}
	initCaps(&d.caps, lm, c)
	dynallocLogp := 6
	totalBits <<= bitRes
	tell = int32(rd.TellFrac())
	for i := start; i < end; i++ {
		width := c * int(eBands[i+1]-eBands[i]) << lm
		quanta := min(width<<bitRes, max(6<<bitRes, width))
		loopLogp := dynallocLogp
		boost := 0
		for tell+int32(loopLogp<<bitRes) < totalBits && boost < d.caps[i] {
			flag := rd.BitLogp(uint(loopLogp))
			tell = int32(rd.TellFrac())
			if !flag {
				break
			}
			boost += quanta
			totalBits -= int32(quanta)
			loopLogp = 1
		}
		d.offsets[i] = boost
		if boost > 0 {
			dynallocLogp = max(2, dynallocLogp-1)
		}
	}
	allocTrim := 5
	if tell+(6<<bitRes) <= totalBits {
		allocTrim = rd.ICDF(trimICDF, 7)
	}
	bits := int32(length*8)<<bitRes - int32(rd.TellFrac()) - 1
	antiCollapseRsv := int32(0)
	if isTransient && lm >= 2 && bits >= int32(lm+2)<<bitRes {
		antiCollapseRsv = 1 << bitRes
	}
	bits -= antiCollapseRsv
	intensity := 0
	dualStereo := false
	var balance int32
	codedBands := computeAllocation(start, end, &d.offsets, &d.caps, allocTrim, &intensity, &dualStereo,
		bits, &balance, &d.pulses, &d.fineQuant, &d.finePriority, c, lm, rd, &d.alloc)
	unquantFineEnergy(start, end, oldBandE, &d.fineQuant, rd, c)
	for ch := 0; ch < cc; ch++ {
		dm := st.decodeMem[ch][:]
		copy(dm, dm[n:decodeBufSz+overlap])
	}
	collapseMasks := d.bands.collapseMasks[:c*nbEBands]
	x := d.x[:c*n]
	var y []float32
	if c == 2 {
		y = d.x[n : 2*n]
	}
	quantAllBands(start, end, x, y, collapseMasks, &d.pulses, shortBlocks, spreadDecision,
		dualStereo, intensity, &d.tfRes, int32(length*(8<<bitRes))-antiCollapseRsv, balance,
		rd, lm, codedBands, &st.rng, d.disableInv, &d.bands)
	antiCollapseOn := false
	if antiCollapseRsv > 0 {
		antiCollapseOn = rd.Bits(1) != 0
	}
	unquantEnergyFinalise(start, end, oldBandE, &d.fineQuant, &d.finePriority, length*8-rd.Tell(), rd, c)
	if antiCollapseOn {
		antiCollapse(d.x[:], collapseMasks, lm, c, n, start, end, oldBandE, st.oldLogE[:], st.oldLogE2[:], &d.pulses, st.rng)
	}
	if silence {
		for i := 0; i < c*nbEBands; i++ {
			oldBandE[i] = -28
		}
	}
	if st.prefilterAndFold {
		d.prefilterAndFold(n)
	}
	d.synthesis(outSyn[:cc], oldBandE, start, effEnd, c, cc, isTransient, lm, silence)
	for ch := 0; ch < cc; ch++ {
		st.pfPeriod = max(st.pfPeriod, combMinPer)
		st.pfPeriodOld = max(st.pfPeriodOld, combMinPer)
		base := decodeBufSz - n
		buf := st.decodeMem[ch][:]
		combFilter(buf, base, buf, base, st.pfPeriodOld, st.pfPeriod, shortMdct,
			st.pfGainOld, st.pfGain, st.pfTapsetOld, st.pfTapset, window120[:], overlap)
		if lm != 0 {
			combFilter(buf, base+shortMdct, buf, base+shortMdct, st.pfPeriod, postfilterPitch, n-shortMdct,
				st.pfGain, postfilterGain, st.pfTapset, postfilterTapset, window120[:], overlap)
		}
	}
	st.pfPeriodOld = st.pfPeriod
	st.pfGainOld = st.pfGain
	st.pfTapsetOld = st.pfTapset
	st.pfPeriod = postfilterPitch
	st.pfGain = postfilterGain
	st.pfTapset = postfilterTapset
	if lm != 0 {
		st.pfPeriodOld = st.pfPeriod
		st.pfGainOld = st.pfGain
		st.pfTapsetOld = st.pfTapset
	}
	if c == 1 {
		copy(oldBandE[nbEBands:], oldBandE[:nbEBands])
	}
	if !isTransient {
		st.oldLogE2 = st.oldLogE
		st.oldLogE = st.oldBandE
	} else {
		for i := 0; i < 2*nbEBands; i++ {
			st.oldLogE[i] = min(st.oldLogE[i], oldBandE[i])
		}
	}
	maxBackgroundIncrease := float32(min(160, st.lossDuration+m)) * .001
	for i := 0; i < 2*nbEBands; i++ {
		st.backgroundLogE[i] = min(st.backgroundLogE[i]+maxBackgroundIncrease, oldBandE[i])
	}
	for ch := 0; ch < 2; ch++ {
		for i := 0; i < start; i++ {
			oldBandE[ch*nbEBands+i] = 0
			st.oldLogE[ch*nbEBands+i] = -28
			st.oldLogE2[ch*nbEBands+i] = -28
		}
		for i := end; i < nbEBands; i++ {
			oldBandE[ch*nbEBands+i] = 0
			st.oldLogE[ch*nbEBands+i] = -28
			st.oldLogE2[ch*nbEBands+i] = -28
		}
	}
	st.rng = rd.Rng()
	d.deemphasis(outSyn[:cc], out, n, accum)
	st.lossDuration = 0
	st.prefilterAndFold = false
	if rd.Tell() > 8*length {
		return frameSize / d.downsample, ErrInvalid
	}
	if rd.Err() {
		st.errFlag = true
	}
	return frameSize / d.downsample, nil
}

func tfDecode(start, end int, isTransient bool, tfRes *[nbEBands]int, lm int, rd *ec.Decoder) {
	budget := rd.Storage() * 8
	tell := uint32(rd.Tell())
	logp := uint32(4)
	tr := 0
	if isTransient {
		logp = 2
		tr = 1
	}
	tfSelectRsv := uint32(0)
	if lm > 0 && tell+logp+1 <= budget {
		tfSelectRsv = 1
	}
	budget -= tfSelectRsv
	tfChanged := 0
	curr := 0
	for i := start; i < end; i++ {
		if tell+logp <= budget {
			if rd.BitLogp(uint(logp)) {
				curr ^= 1
			}
			tell = uint32(rd.Tell())
			tfChanged |= curr
		}
		tfRes[i] = curr
		if isTransient {
			logp = 4
		} else {
			logp = 5
		}
	}
	tfSelect := 0
	if tfSelectRsv != 0 && tfSelectTable[lm][4*tr+0+tfChanged] != tfSelectTable[lm][4*tr+2+tfChanged] {
		if rd.BitLogp(1) {
			tfSelect = 1
		}
	}
	for i := start; i < end; i++ {
		tfRes[i] = int(tfSelectTable[lm][4*tr+2*tfSelect+tfRes[i]])
	}
}

var combGains = [3][3]float32{
	{0.3066406250, 0.2170410156, 0.1296386719},
	{0.4638671875, 0.2680664062, 0},
	{0.7998046875, 0.1000976562, 0},
}

// combFilter is comb_filter: y[yi+i] for i < n from x[xi+i] and its
// history (x[xi-T-2...]). x and y may be the same buffer (in place: the
// filter is then recursive, as in libopus).
func combFilter(y []float32, yi int, x []float32, xi int, t0, t1, n int, g0, g1 float32,
	tapset0, tapset1 int, window []float32, ovl int) {
	if g0 == 0 && g1 == 0 {
		if &x[xi] != &y[yi] {
			copy(y[yi:yi+n], x[xi:xi+n])
		}
		return
	}
	t0 = max(t0, combMinPer)
	t1 = max(t1, combMinPer)
	g00 := g0 * combGains[tapset0][0]
	g01 := g0 * combGains[tapset0][1]
	g02 := g0 * combGains[tapset0][2]
	g10 := g1 * combGains[tapset1][0]
	g11 := g1 * combGains[tapset1][1]
	g12 := g1 * combGains[tapset1][2]
	x1 := x[xi-t1+1]
	x2 := x[xi-t1]
	x3 := x[xi-t1-1]
	x4 := x[xi-t1-2]
	if g0 == g1 && t0 == t1 && tapset0 == tapset1 {
		ovl = 0
	}
	i := 0
	for ; i < ovl; i++ {
		x0 := x[xi+i-t1+2]
		f := window[i] * window[i]
		v := x[xi+i] +
			((1-f)*g00)*x[xi+i-t0] +
			((1-f)*g01)*(x[xi+i-t0+1]+x[xi+i-t0-1]) +
			((1-f)*g02)*(x[xi+i-t0+2]+x[xi+i-t0-2]) +
			(f*g10)*x2 +
			(f*g11)*(x1+x3) +
			(f*g12)*(x0+x4)
		y[yi+i] = v
		x4 = x3
		x3 = x2
		x2 = x1
		x1 = x0
	}
	if g1 == 0 {
		if &x[xi] != &y[yi] {
			copy(y[yi+ovl:yi+n], x[xi+ovl:xi+n])
		}
		return
	}
	// comb_filter_const_c
	xb := xi + i
	yb := yi + i
	cn := n - i
	x4 = x[xb-t1-2]
	x3 = x[xb-t1-1]
	x2 = x[xb-t1]
	x1 = x[xb-t1+1]
	for j := 0; j < cn; j++ {
		x0 := x[xb+j-t1+2]
		y[yb+j] = x[xb+j] + g10*x2 + g11*(x1+x3) + g12*(x0+x4)
		x4 = x3
		x3 = x2
		x2 = x1
		x1 = x0
	}
}

// synthesis is celt_synthesis.
func (d *Decoder) synthesis(outSyn [][]float32, oldBandE []float32, start, effEnd, c, cc int,
	isTransient bool, lm int, silence bool) {
	m := 1 << lm
	n := shortMdct << lm
	b := 1
	nb := shortMdct << lm
	shift := maxLM - lm
	if isTransient {
		b = m
		nb = shortMdct
		shift = maxLM
	}
	freq := d.freq[:n]
	x := d.x[:]
	switch {
	case cc == 2 && c == 1:
		denormaliseBands(x, freq, oldBandE, start, effEnd, m, d.downsample, silence)
		freq2 := d.freq2[:n]
		copy(freq2, freq)
		for k := 0; k < b; k++ {
			imdct(freq2[k:], outSyn[0][nb*k:], shift, b, d.fft[:])
		}
		for k := 0; k < b; k++ {
			imdct(freq[k:], outSyn[1][nb*k:], shift, b, d.fft[:])
		}
	case cc == 1 && c == 2:
		freq2 := d.freq2[:n]
		denormaliseBands(x, freq, oldBandE, start, effEnd, m, d.downsample, silence)
		denormaliseBands(x[n:], freq2, oldBandE[nbEBands:], start, effEnd, m, d.downsample, silence)
		for i := 0; i < n; i++ {
			freq[i] = .5*freq[i] + .5*freq2[i]
		}
		for k := 0; k < b; k++ {
			imdct(freq[k:], outSyn[0][nb*k:], shift, b, d.fft[:])
		}
	default:
		for ch := 0; ch < cc; ch++ {
			denormaliseBands(x[ch*n:], freq, oldBandE[ch*nbEBands:], start, effEnd, m, d.downsample, silence)
			for k := 0; k < b; k++ {
				imdct(freq[k:], outSyn[ch][nb*k:], shift, b, d.fft[:])
			}
		}
	}
}

// deemphasis writes n (downsampled) samples per channel to out.
func (d *Decoder) deemphasis(in [][]float32, out []float32, n int, accum bool) {
	cc := len(in)
	ds := d.downsample
	mem := &d.s.preemphMemD
	coef0 := preemphCoef
	const scale = 1 / sigScale
	nd := n / ds
	if ds == 1 && cc == 2 && !accum {
		// deemphasis_stereo_simple: both channels in one loop.
		x0 := in[0][:n]
		x1 := in[1][:n]
		o := out[:2*n]
		m0, m1 := mem[0], mem[1]
		for j := range x0 {
			tmp0 := x0[j] + verySmall + m0
			tmp1 := x1[j] + verySmall + m1
			m0 = coef0 * tmp0
			m1 = coef0 * tmp1
			o[2*j] = tmp0 * scale
			o[2*j+1] = tmp1 * scale
		}
		mem[0], mem[1] = m0, m1
		return
	}
	for c := 0; c < cc; c++ {
		x := in[c][:n]
		m := mem[c]
		if ds > 1 {
			sc := d.deemph[:n]
			for j := 0; j < n; j++ {
				tmp := x[j] + verySmall + m
				m = coef0 * tmp
				sc[j] = tmp
			}
			for j := 0; j < nd; j++ {
				v := sc[j*ds] * scale
				if accum {
					out[j*cc+c] += v
				} else {
					out[j*cc+c] = v
				}
			}
		} else {
			for j := 0; j < n; j++ {
				tmp := x[j] + verySmall + m
				m = coef0 * tmp
				if accum {
					out[j*cc+c] += tmp * scale
				} else {
					out[j*cc+c] = tmp * scale
				}
			}
		}
		mem[c] = m
	}
}

// prefilterAndFold is prefilter_and_fold.
func (d *Decoder) prefilterAndFold(n int) {
	st := &d.s
	for c := 0; c < d.channels; c++ {
		buf := st.decodeMem[c][:]
		combFilter(d.etmp[:], 0, buf, decodeBufSz-n, st.pfPeriodOld, st.pfPeriod, overlap,
			-st.pfGainOld, -st.pfGain, st.pfTapsetOld, st.pfTapset, nil, 0)
		for i := 0; i < overlap/2; i++ {
			buf[decodeBufSz-n+i] = window120[i]*d.etmp[overlap-1-i] + window120[overlap-i-1]*d.etmp[i]
		}
	}
}

func (d *Decoder) plcPitchSearch() int {
	st := &d.s
	var mem [2][]float32
	for c := 0; c < d.channels; c++ {
		mem[c] = st.decodeMem[c][:decodeBufSz]
	}
	pitchDownsample(mem[:d.channels], d.lpPitch[:], decodeBufSz, d.channels, d.acBuf[:])
	p := pitchSearch(d.lpPitch[plcPitchLagMax>>1:], d.lpPitch[:], decodeBufSz-plcPitchLagMax,
		plcPitchLagMax-plcPitchLagMin, &d.pitch)
	return plcPitchLagMax - p
}

// decodeLost is celt_decode_lost (without the deep PLC).
func (d *Decoder) decodeLost(n, lm int) {
	st := &d.s
	c := d.channels
	lossDuration := st.lossDuration
	start := d.start
	noiseBased := lossDuration >= 40 || start != 0 || st.skipPLC
	if noiseBased {
		end := d.end
		effEnd := max(start, min(end, effEBands))
		for ch := 0; ch < c; ch++ {
			dm := st.decodeMem[ch][:]
			copy(dm, dm[n:decodeBufSz+overlap])
		}
		if st.prefilterAndFold {
			d.prefilterAndFold(n)
		}
		decay := float32(1.5)
		if lossDuration != 0 {
			decay = .5
		}
		for ch := 0; ch < c; ch++ {
			for i := start; i < end; i++ {
				k := ch*nbEBands + i
				st.oldBandE[k] = max(st.backgroundLogE[k], st.oldBandE[k]-decay)
			}
		}
		seed := st.rng
		x := d.x[:]
		for ch := 0; ch < c; ch++ {
			for i := start; i < effEnd; i++ {
				boffs := n*ch + int(eBands[i])<<lm
				blen := int(eBands[i+1]-eBands[i]) << lm
				for j := 0; j < blen; j++ {
					seed = lcgRand(seed)
					x[boffs+j] = float32(int32(seed) >> 20)
				}
				renormaliseVector(x[boffs:], blen, 1)
			}
		}
		st.rng = seed
		var outSyn [2][]float32
		for ch := 0; ch < c; ch++ {
			outSyn[ch] = st.decodeMem[ch][decodeBufSz-n:]
		}
		d.synthesis(outSyn[:c], st.oldBandE[:], start, effEnd, c, c, false, lm, false)
		st.prefilterAndFold = false
		st.skipPLC = true
	} else {
		fade := float32(1)
		var pitchIndex int
		if lossDuration == 0 {
			pitchIndex = d.plcPitchSearch()
			st.lastPitchIndex = pitchIndex
		} else {
			pitchIndex = st.lastPitchIndex
			fade = .8
		}
		// lastPitchIndex is always in [100, 720] once set; guard anyway.
		pitchIndex = min(max(pitchIndex, plcPitchLagMin), plcPitchLagMax)
		excLength := min(2*pitchIndex, maxPeriod)
		exc := d.exc[:]
		const eo = lpcOrder // exc[i] in C is exc[eo+i] here
		for ch := 0; ch < c; ch++ {
			buf := st.decodeMem[ch][:]
			lpc := st.lpc[ch][:]
			for i := 0; i < maxPeriod+lpcOrder; i++ {
				exc[i] = buf[decodeBufSz-maxPeriod-lpcOrder+i]
			}
			if lossDuration == 0 {
				var ac [lpcOrder + 1]float32
				celtAutocorr(exc[eo:], ac[:], window120[:], overlap, lpcOrder, maxPeriod, d.acBuf[:])
				ac[0] *= 1.0001
				k2 := float32(0.008) * float32(0.008)
				for i := 1; i <= lpcOrder; i++ {
					ac[i] -= ac[i] * k2 * float32(i) * float32(i)
				}
				celtLPC(lpc, ac[:], lpcOrder)
			}
			fir := d.firTmp[:excLength]
			celtFIR(exc, eo+maxPeriod-excLength, lpc, fir, excLength, lpcOrder)
			copy(exc[eo+maxPeriod-excLength:], fir)
			var decay float32
			{
				e1, e2 := float32(1), float32(1)
				decayLength := excLength >> 1
				for i := 0; i < decayLength; i++ {
					e := exc[eo+maxPeriod-decayLength+i]
					e1 += e * e
					e = exc[eo+maxPeriod-2*decayLength+i]
					e2 += e * e
				}
				e1 = min(e1, e2)
				decay = celtSqrt(e1 / e2)
			}
			copy(buf[:decodeBufSz-n], buf[n:decodeBufSz])
			extrapolationOffset := maxPeriod - pitchIndex
			extrapolationLen := n + overlap
			attenuation := fade * decay
			var s1 float32
			for i, j := 0, 0; i < extrapolationLen; i, j = i+1, j+1 {
				if j >= pitchIndex {
					j -= pitchIndex
					attenuation = attenuation * decay
				}
				buf[decodeBufSz-n+i] = attenuation * exc[eo+extrapolationOffset+j]
				tmp := buf[decodeBufSz-maxPeriod-n+extrapolationOffset+j]
				s1 += tmp * tmp
			}
			var lpcMem [lpcOrder]float32
			for i := 0; i < lpcOrder; i++ {
				lpcMem[i] = buf[decodeBufSz-n-1-i]
			}
			seg := buf[decodeBufSz-n : decodeBufSz-n+extrapolationLen]
			celtIIR(seg, lpc, seg, extrapolationLen, lpcOrder, lpcMem[:], d.iirBuf[:])
			var s2 float32
			for i := 0; i < extrapolationLen; i++ {
				tmp := seg[i]
				s2 += tmp * tmp
			}
			if !(s1 > 0.2*s2) {
				clear(seg)
			} else if s1 < s2 {
				ratio := celtSqrt((s1 + 1) / (s2 + 1))
				for i := 0; i < overlap; i++ {
					tmpG := 1 - window120[i]*(1-ratio)
					seg[i] = tmpG * seg[i]
				}
				for i := overlap; i < extrapolationLen; i++ {
					seg[i] = ratio * seg[i]
				}
			}
		}
		st.prefilterAndFold = true
	}
	st.lossDuration = min(10000, lossDuration+(1<<lm))
}
