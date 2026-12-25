// CELT encoder: a port of libopus celt/celt_encoder.c (float build, no
// custom modes, signalling off as the Opus encoder uses it).
//
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2010 Xiph.Org Foundation
// Copyright (c) 2008 Gregory Maxwell
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package celt

import (
	"math"

	"browser/media/codec/audio/opus/internal/ec"
)

// BitrateMax is OPUS_BITRATE_MAX.
const BitrateMax = -1

// AnalysisInfo is the tonality analysis result the Opus layer passes to
// CELT (AnalysisInfo in celt.h).
type AnalysisInfo struct {
	Valid               bool
	Tonality            float32
	TonalitySlope       float32
	Noisiness           float32
	Activity            float32
	MusicProb           float32
	MusicProbMin        float32
	MusicProbMax        float32
	Bandwidth           int
	ActivityProbability float32
	MaxPitchRatio       float32
	LeakBoost           [leakBands]uint8
}

// SILKInfo is what the Opus layer tells CELT about the SILK frame in
// hybrid mode.
type SILKInfo struct {
	SignalType int
	Offset     int
}

// encState is the part of the encoder cleared by Reset.
type encState struct {
	rng             uint32
	spreadDecision  int
	delayedIntra    float32
	tonalAverage    int
	lastCodedBands  int
	hfAverage       int
	tapsetDecision  int
	prefilterPeriod int
	prefilterGain   float32
	prefilterTapset int
	consecTransient int
	analysis        AnalysisInfo
	silkInfo        SILKInfo
	preemphMemE     [2]float32
	preemphMemD     [2]float32
	vbrReservoir    int32
	vbrDrift        int32
	vbrOffset       int32
	vbrCount        int32
	overlapMax      float32
	stereoSaving    float32
	intensity       int
	specAvg         float32
	inMem           [2 * overlap]float32
	prefilterMem    [2 * combMaxPer]float32
	oldBandE        [2 * nbEBands]float32
	oldLogE         [2 * nbEBands]float32
	oldLogE2        [2 * nbEBands]float32
	energyError     [2 * nbEBands]float32
}

// Encoder is a CELT encoder (CELTEncoder) for one stream. It is used by
// one goroutine at a time.
type Encoder struct {
	channels       int
	streamChannels int
	forceIntra     bool
	clip           bool
	disablePF      bool
	complexity     int
	upsample       int
	start, end     int
	bitrate        int32
	vbr            bool
	constrainedVBR bool
	lossRate       int
	lsbDepth       int
	lfe            bool
	disableInv     bool

	s encState

	// Working memory (libopus stack arrays).
	ownEnc        ec.Encoder
	in            [2 * (maxFrame + overlap)]float32
	freq          [2 * maxFrame]float32
	x             [2 * maxFrame]float32
	bandE         [2 * nbEBands]float32
	bandLogE      [2 * nbEBands]float32
	bandLogE2     [2 * nbEBands]float32
	errv          [2 * nbEBands]float32
	tmp           [maxFrame + overlap]float32
	pre           [2 * (maxFrame + combMaxPer)]float32
	pitchBuf      [(maxFrame + combMaxPer) >> 1]float32
	pitchXX       [(maxFrame + combMaxPer) >> 1]float32
	yyLookup      [combMaxPer/2 + 1]float32
	pitch         encPitchScratch
	fft           [480]cpx
	mdctF         [960]float32
	bands         encBandsScratch
	coarse        coarseScratch
	alloc         allocScratch
	collapseMasks [2 * nbEBands]uint8
	tfRes         [nbEBands]int
	caps          [nbEBands]int
	offsets       [nbEBands]int
	importance    [nbEBands]int
	spreadWeight  [nbEBands]int
	fineQuant     [nbEBands]int
	pulses        [nbEBands]int
	finePriority  [nbEBands]int
	metric        [nbEBands]int
	path0, path1  [nbEBands]int
	tfTmp         [maxBandN]float32
	tfTmp1        [maxBandN]float32
	surroundDyn   [2 * nbEBands]float32
	follower      [2 * nbEBands]float32
	noiseFloor    [2 * nbEBands]float32
	bandLogE3     [nbEBands]float32
	mask          [nbEBands]float32
	sig           [nbEBands]float32
}

// NewEncoder returns a CELT encoder for fs Hz input (48000, 24000, 16000,
// 12000 or 8000) with 1 or 2 channels (celt_encoder_init; signalling off).
func NewEncoder(fs, channels int) (*Encoder, error) {
	if channels < 1 || channels > 2 {
		return nil, ErrInvalid
	}
	up := resamplingFactor(fs)
	if up == 0 {
		return nil, ErrInvalid
	}
	e := &Encoder{
		channels:       channels,
		streamChannels: channels,
		upsample:       up,
		start:          0,
		end:            effEBands,
		constrainedVBR: true,
		clip:           true,
		bitrate:        BitrateMax,
		complexity:     5,
		lsbDepth:       24,
	}
	e.Reset()
	return e, nil
}

// Reset is OPUS_RESET_STATE.
func (e *Encoder) Reset() {
	e.s = encState{}
	for i := 0; i < e.channels*nbEBands; i++ {
		e.s.oldLogE[i] = -28
		e.s.oldLogE2[i] = -28
	}
	e.s.vbrOffset = 0
	e.s.delayedIntra = 1
	e.s.spreadDecision = spreadNormal
	e.s.tonalAverage = 256
	e.s.hfAverage = 0
	e.s.tapsetDecision = 0
}

// SetComplexity is OPUS_SET_COMPLEXITY (0..10).
func (e *Encoder) SetComplexity(v int) { e.complexity = max(0, min(10, v)) }

// SetStartBand is CELT_SET_START_BAND (0 for CELT-only, 17 for hybrid).
func (e *Encoder) SetStartBand(v int) {
	if v >= 0 && v < nbEBands {
		e.start = v
	}
}

// SetEndBand is CELT_SET_END_BAND.
func (e *Encoder) SetEndBand(v int) {
	if v >= 1 && v <= nbEBands {
		e.end = v
	}
}

// SetPrediction is CELT_SET_PREDICTION (0: intra only, 1: no prefilter,
// 2: everything).
func (e *Encoder) SetPrediction(v int) {
	v = max(0, min(2, v))
	e.disablePF = v <= 1
	e.forceIntra = v == 0
}

// SetPacketLossPerc is OPUS_SET_PACKET_LOSS_PERC.
func (e *Encoder) SetPacketLossPerc(v int) { e.lossRate = max(0, min(100, v)) }

// SetVBRConstraint is OPUS_SET_VBR_CONSTRAINT.
func (e *Encoder) SetVBRConstraint(v bool) { e.constrainedVBR = v }

// SetVBR is OPUS_SET_VBR.
func (e *Encoder) SetVBR(v bool) { e.vbr = v }

// SetBitrate is OPUS_SET_BITRATE (bits/s, or BitrateMax).
func (e *Encoder) SetBitrate(v int32) {
	if v <= 500 && v != BitrateMax {
		return
	}
	v = min(v, 260000*int32(e.channels))
	e.bitrate = v
}

// SetStreamChannels is CELT_SET_CHANNELS.
func (e *Encoder) SetStreamChannels(v int) {
	if v >= 1 && v <= 2 {
		e.streamChannels = v
	}
}

// SetLSBDepth is OPUS_SET_LSB_DEPTH (8..24).
func (e *Encoder) SetLSBDepth(v int) {
	if v >= 8 && v <= 24 {
		e.lsbDepth = v
	}
}

// SetPhaseInversionDisabled is OPUS_SET_PHASE_INVERSION_DISABLED.
func (e *Encoder) SetPhaseInversionDisabled(v bool) { e.disableInv = v }

// SetInputClipping is CELT_SET_INPUT_CLIPPING.
func (e *Encoder) SetInputClipping(v bool) { e.clip = v }

// SetAnalysis is CELT_SET_ANALYSIS.
func (e *Encoder) SetAnalysis(a *AnalysisInfo) {
	if a != nil {
		e.s.analysis = *a
	}
}

// SetSILKInfo is CELT_SET_SILK_INFO.
func (e *Encoder) SetSILKInfo(si *SILKInfo) {
	if si != nil {
		e.s.silkInfo = *si
	}
}

// SetLFE is OPUS_SET_LFE.
func (e *Encoder) SetLFE(v bool) { e.lfe = v }

// FinalRange is OPUS_GET_FINAL_RANGE.
func (e *Encoder) FinalRange() uint32 { return e.s.rng }

// LSBDepth returns the configured LSB depth.
func (e *Encoder) LSBDepth() int { return e.lsbDepth }

var invTable = [128]uint8{
	255, 255, 156, 110, 86, 70, 59, 51, 45, 40, 37, 33, 31, 28, 26, 25,
	23, 22, 21, 20, 19, 18, 17, 16, 16, 15, 15, 14, 13, 13, 12, 12,
	12, 12, 11, 11, 11, 10, 10, 10, 9, 9, 9, 9, 9, 9, 8, 8,
	8, 8, 8, 7, 7, 7, 7, 7, 7, 6, 6, 6, 6, 6, 6, 6,
	6, 6, 6, 6, 6, 6, 6, 6, 6, 5, 5, 5, 5, 5, 5, 5,
	5, 5, 5, 5, 5, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4,
	4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 3, 3,
	3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 2,
}

// transientAnalysis is transient_analysis (float).
func transientAnalysis(in []float32, length, c int, tfEstimate *float32, tfChan *int, allowWeak bool, weak *bool, tmp []float32) bool {
	forwardDecay := float32(.0625)
	*weak = false
	if allowWeak {
		forwardDecay = .03125
	}
	len2 := length / 2
	maskMetric := 0
	tmp = tmp[:length]
	for ch := 0; ch < c; ch++ {
		var mem0, mem1 float32
		for i := 0; i < length; i++ {
			x := in[i+ch*length]
			y := mem0 + x
			mem00 := mem0
			mem0 = mem0 - x + .5*mem1
			mem1 = x - mem00
			tmp[i] = y
		}
		clear(tmp[:12])
		var mean float32
		mem0 = 0
		for i := 0; i < len2; i++ {
			x2 := tmp[2*i]*tmp[2*i] + tmp[2*i+1]*tmp[2*i+1]
			mean += x2
			mem0 = x2 + (1-forwardDecay)*mem0
			tmp[i] = forwardDecay * mem0
		}
		mem0 = 0
		var maxE float32
		for i := len2 - 1; i >= 0; i-- {
			mem0 = tmp[i] + .875*mem0
			tmp[i] = .125 * mem0
			maxE = max(maxE, .125*mem0)
		}
		mean = float32(math.Sqrt(float64(mean*maxE) * .5 * float64(len2)))
		norm := float32(len2) / (epsilon + mean)
		unmask := 0
		if tmp[0] != tmp[0] || norm != norm || norm == 0 || math.IsInf(float64(norm), 0) {
			// NaN/Inf input: libopus asserts; treat as no transient.
			continue
		}
		for i := 12; i < len2-5; i += 4 {
			v := math.Floor(float64(64 * norm * (tmp[i] + epsilon)))
			id := 0
			if v >= 127 {
				id = 127
			} else if v > 0 {
				id = int(v)
			}
			unmask += int(invTable[id])
		}
		unmask = 64 * unmask * 4 / (6 * (len2 - 17))
		if unmask > maskMetric {
			*tfChan = ch
			maskMetric = unmask
		}
	}
	isTransient := maskMetric > 200
	if allowWeak && isTransient && maskMetric < 600 {
		isTransient = false
		*weak = true
	}
	tfMax := max(0, float32(math.Sqrt(float64(27*maskMetric)))-42)
	d := float64(float32(0.0069)*min(163, tfMax)) - 0.139
	*tfEstimate = float32(math.Sqrt(math.Max(0, d)))
	return isTransient
}

func patchTransientDecision(newE, oldE []float32, start, end, c int) bool {
	var spreadOld [26]float32
	if c == 1 {
		spreadOld[start] = oldE[start]
		for i := start + 1; i < end; i++ {
			spreadOld[i] = max(spreadOld[i-1]-1, oldE[i])
		}
	} else {
		spreadOld[start] = max(oldE[start], oldE[start+nbEBands])
		for i := start + 1; i < end; i++ {
			spreadOld[i] = max(spreadOld[i-1]-1, max(oldE[i], oldE[i+nbEBands]))
		}
	}
	for i := end - 2; i >= start; i-- {
		spreadOld[i] = max(spreadOld[i], spreadOld[i+1]-1)
	}
	var meanDiff float32
	for ch := 0; ch < c; ch++ {
		for i := max(2, start); i < end-1; i++ {
			x1 := max(0, newE[i+ch*nbEBands])
			x2 := max(0, spreadOld[i])
			meanDiff = meanDiff + max(0, x1-x2)
		}
	}
	meanDiff = meanDiff / float32(c*(end-1-max(2, start)))
	return meanDiff > 1
}

// computeMDCTs is compute_mdcts.
func (e *Encoder) computeMDCTs(shortBlocks int, in, out []float32, c, cc, lm, upsample int) {
	var n, b, shift int
	if shortBlocks != 0 {
		b = shortBlocks
		n = shortMdct
		shift = maxLM
	} else {
		b = 1
		n = shortMdct << uint(lm)
		shift = maxLM - lm
	}
	for ch := 0; ch < cc; ch++ {
		for bi := 0; bi < b; bi++ {
			mdctForward(in[ch*(b*n+overlap)+bi*n:], out[bi+ch*n*b:], shift, b, e.fft[:], e.mdctF[:])
		}
	}
	if cc == 2 && c == 1 {
		for i := 0; i < b*n; i++ {
			out[i] = .5*out[i] + .5*out[b*n+i]
		}
	}
	if upsample != 1 {
		for ch := 0; ch < c; ch++ {
			bound := b * n / upsample
			for i := 0; i < bound; i++ {
				out[ch*b*n+i] *= float32(upsample)
			}
			clear(out[ch*b*n+bound : ch*b*n+b*n])
		}
	}
}

// preemphasis is celt_preemphasis (float, standard mode coefficients).
func preemphasis(pcm []float32, pcmOff int, inp []float32, n, cc, upsample int, mem *float32, clip bool) {
	coef0 := preemphCoef
	m := *mem
	if upsample == 1 && !clip {
		for i := 0; i < n; i++ {
			x := pcm[pcmOff+cc*i] * sigScale
			inp[i] = x - m
			m = coef0 * x
		}
		*mem = m
		return
	}
	nu := n / upsample
	if upsample != 1 {
		clear(inp[:n])
	}
	for i := 0; i < nu; i++ {
		inp[i*upsample] = pcm[pcmOff+cc*i] * sigScale
	}
	if clip {
		for i := 0; i < nu; i++ {
			inp[i*upsample] = max(-65536, min(65536, inp[i*upsample]))
		}
	}
	for i := 0; i < n; i++ {
		x := inp[i]
		inp[i] = x - m
		m = coef0 * x
	}
	*mem = m
}

func l1Metric(tmp []float32, n, lm int, bias float32) float32 {
	var l1 float32
	for i := 0; i < n; i++ {
		l1 += float32(math.Abs(float64(tmp[i])))
	}
	l1 = l1 + float32(lm)*bias*l1
	return l1
}

func (e *Encoder) tfAnalysis(length int, isTransient bool, tfRes *[nbEBands]int, lambda int, x []float32, n0, lm int,
	tfEstimate float32, tfChan int, importance *[nbEBands]int) int {
	bias := .04 * max(-.25, .5-tfEstimate)
	metric := &e.metric
	path0, path1 := &e.path0, &e.path1
	it := b2i(isTransient)
	for i := 0; i < length; i++ {
		n := int(eBands[i+1]-eBands[i]) << uint(lm)
		narrow := eBands[i+1]-eBands[i] == 1
		tmp := e.tfTmp[:n]
		copy(tmp, x[tfChan*n0+int(eBands[i])<<uint(lm):])
		lmArg := 0
		if isTransient {
			lmArg = lm
		}
		l1 := l1Metric(tmp, n, lmArg, bias)
		bestL1 := l1
		bestLevel := 0
		if isTransient && !narrow {
			tmp1 := e.tfTmp1[:n]
			copy(tmp1, tmp)
			haar1(tmp1, n>>uint(lm), 1<<uint(lm))
			l1 = l1Metric(tmp1, n, lm+1, bias)
			if l1 < bestL1 {
				bestL1 = l1
				bestLevel = -1
			}
		}
		kmax := lm
		if !(isTransient || narrow) {
			kmax++
		}
		for k := 0; k < kmax; k++ {
			var b int
			if isTransient {
				b = lm - k - 1
			} else {
				b = k + 1
			}
			haar1(tmp, n>>uint(k), 1<<uint(k))
			l1 = l1Metric(tmp, n, b, bias)
			if l1 < bestL1 {
				bestL1 = l1
				bestLevel = k + 1
			}
		}
		if isTransient {
			metric[i] = 2 * bestLevel
		} else {
			metric[i] = -2 * bestLevel
		}
		if narrow && (metric[i] == 0 || metric[i] == -2*lm) {
			metric[i]--
		}
	}
	tfSel := 0
	var selcost [2]int
	tst := &tfSelectTable[lm]
	for sel := 0; sel < 2; sel++ {
		cost0 := importance[0] * abs(metric[0]-2*int(tst[4*it+2*sel+0]))
		cost1 := importance[0]*abs(metric[0]-2*int(tst[4*it+2*sel+1])) + func() int {
			if isTransient {
				return 0
			}
			return lambda
		}()
		for i := 1; i < length; i++ {
			curr0 := min(cost0, cost1+lambda)
			curr1 := min(cost0+lambda, cost1)
			cost0 = curr0 + importance[i]*abs(metric[i]-2*int(tst[4*it+2*sel+0]))
			cost1 = curr1 + importance[i]*abs(metric[i]-2*int(tst[4*it+2*sel+1]))
		}
		selcost[sel] = min(cost0, cost1)
	}
	if selcost[1] < selcost[0] && isTransient {
		tfSel = 1
	}
	cost0 := importance[0] * abs(metric[0]-2*int(tst[4*it+2*tfSel+0]))
	cost1 := importance[0] * abs(metric[0]-2*int(tst[4*it+2*tfSel+1]))
	if !isTransient {
		cost1 += lambda
	}
	for i := 1; i < length; i++ {
		var curr0, curr1 int
		from0 := cost0
		from1 := cost1 + lambda
		if from0 < from1 {
			curr0 = from0
			path0[i] = 0
		} else {
			curr0 = from1
			path0[i] = 1
		}
		from0 = cost0 + lambda
		from1 = cost1
		if from0 < from1 {
			curr1 = from0
			path1[i] = 0
		} else {
			curr1 = from1
			path1[i] = 1
		}
		cost0 = curr0 + importance[i]*abs(metric[i]-2*int(tst[4*it+2*tfSel+0]))
		cost1 = curr1 + importance[i]*abs(metric[i]-2*int(tst[4*it+2*tfSel+1]))
	}
	if cost0 < cost1 {
		tfRes[length-1] = 0
	} else {
		tfRes[length-1] = 1
	}
	for i := length - 2; i >= 0; i-- {
		if tfRes[i+1] == 1 {
			tfRes[i] = path1[i+1]
		} else {
			tfRes[i] = path0[i+1]
		}
	}
	return tfSel
}

func tfEncode(start, end int, isTransient bool, tfRes *[nbEBands]int, lm, tfSel int, enc *ec.Encoder) {
	budget := enc.Storage() * 8
	tell := uint32(enc.Tell())
	logp := uint32(4)
	if isTransient {
		logp = 2
	}
	tfSelectRsv := lm > 0 && tell+logp+1 <= budget
	if tfSelectRsv {
		budget--
	}
	curr, tfChanged := 0, 0
	for i := start; i < end; i++ {
		if tell+logp <= budget {
			enc.BitLogp(tfRes[i]^curr != 0, uint(logp))
			tell = uint32(enc.Tell())
			curr = tfRes[i]
			tfChanged |= curr
		} else {
			tfRes[i] = curr
		}
		if isTransient {
			logp = 4
		} else {
			logp = 5
		}
	}
	it := b2i(isTransient)
	if tfSelectRsv && tfSelectTable[lm][4*it+0+tfChanged] != tfSelectTable[lm][4*it+2+tfChanged] {
		enc.BitLogp(tfSel != 0, 1)
	} else {
		tfSel = 0
	}
	for i := start; i < end; i++ {
		tfRes[i] = int(tfSelectTable[lm][4*it+2*tfSel+tfRes[i]])
	}
}

func allocTrimAnalysis(x []float32, bandLogE []float32, end, lm, c, n0 int, analysis *AnalysisInfo,
	stereoSaving *float32, tfEstimate float32, intensity int, surroundTrim float32, equivRate int32) int {
	var diff float32
	trim := float32(5)
	if equivRate < 64000 {
		trim = 4
	} else if equivRate < 80000 {
		frac := (equivRate - 64000) >> 10
		trim = 4 + float32(1./16)*float32(frac)
	}
	if c == 2 {
		var sum float32
		for i := 0; i < 8; i++ {
			partial := innerProd(x[int(eBands[i])<<uint(lm):], x[n0+int(eBands[i])<<uint(lm):], int(eBands[i+1]-eBands[i])<<uint(lm))
			sum = sum + partial
		}
		sum = float32(1./8) * sum
		sum = min(1, float32(math.Abs(float64(sum))))
		minXC := sum
		for i := 8; i < intensity; i++ {
			partial := innerProd(x[int(eBands[i])<<uint(lm):], x[n0+int(eBands[i])<<uint(lm):], int(eBands[i+1]-eBands[i])<<uint(lm))
			minXC = min(minXC, float32(math.Abs(float64(partial))))
		}
		minXC = min(1, float32(math.Abs(float64(minXC))))
		logXC := celtLog2(1.001 - sum*sum)
		logXC2 := max(.5*logXC, celtLog2(1.001-minXC*minXC))
		trim += max(-4, .75*logXC)
		*stereoSaving = min(*stereoSaving+.25, -(.5 * logXC2))
	}
	for ch := 0; ch < c; ch++ {
		for i := 0; i < end-1; i++ {
			diff += bandLogE[i+ch*nbEBands] * float32(2+2*i-end)
		}
	}
	diff /= float32(c * (end - 1))
	trim -= max(-2, min(2, (diff+1)/6))
	trim -= surroundTrim
	trim -= 2 * tfEstimate
	if analysis.Valid {
		trim -= max(-2, min(2, 2*(analysis.TonalitySlope+.05)))
	}
	trimIndex := int(math.Floor(float64(.5 + trim)))
	return max(0, min(10, trimIndex))
}

func stereoAnalysis(x []float32, lm, n0 int) bool {
	sumLR, sumMS := epsilon, epsilon
	for i := 0; i < 13; i++ {
		for j := int(eBands[i]) << uint(lm); j < int(eBands[i+1])<<uint(lm); j++ {
			l := x[j]
			r := x[n0+j]
			m := l + r
			s := l - r
			sumLR = sumLR + (float32(math.Abs(float64(l))) + float32(math.Abs(float64(r))))
			sumMS = sumMS + (float32(math.Abs(float64(m))) + float32(math.Abs(float64(s))))
		}
	}
	sumMS = .707107 * sumMS
	thetas := 13
	if lm <= 1 {
		thetas -= 8
	}
	return float32((int(eBands[13])<<uint(lm+1))+thetas)*sumMS > float32(int(eBands[13])<<uint(lm+1))*sumLR
}

func medianOf5(x []float32) float32 {
	var t0, t1, t3, t4 float32
	t2 := x[2]
	if x[0] > x[1] {
		t0, t1 = x[1], x[0]
	} else {
		t0, t1 = x[0], x[1]
	}
	if x[3] > x[4] {
		t3, t4 = x[4], x[3]
	} else {
		t3, t4 = x[3], x[4]
	}
	if t0 > t3 {
		t0, t3 = t3, t0
		t1, t4 = t4, t1
	}
	if t2 > t1 {
		if t1 < t3 {
			return min(t2, t3)
		}
		return min(t4, t1)
	}
	if t2 < t3 {
		return min(t1, t3)
	}
	return min(t2, t4)
}

func medianOf3(x []float32) float32 {
	var t0, t1 float32
	if x[0] > x[1] {
		t0, t1 = x[1], x[0]
	} else {
		t0, t1 = x[0], x[1]
	}
	t2 := x[2]
	if t1 < t2 {
		return t1
	} else if t0 < t2 {
		return t2
	}
	return t0
}

// dynallocNoiseCoef is QCONST16(.0062,DB_SHIFT) (a double literal in C).
const dynallocNoiseCoef = .0062

func (e *Encoder) dynallocAnalysis(bandLogE, bandLogE2, oldBandE []float32, start, end, c int, offsets *[nbEBands]int,
	lsbDepth int, isTransient, vbr, constrainedVBR bool, lm, effectiveBytes int, totBoostOut *int32, lfe bool,
	surroundDynalloc []float32, analysis *AnalysisInfo, importance, spreadWeight *[nbEBands]int) float32 {
	totBoost := int32(0)
	follower := e.follower[:c*nbEBands]
	noiseFloor := e.noiseFloor[:]
	bandLogE3 := e.bandLogE3[:]
	*offsets = [nbEBands]int{}
	maxDepth := float32(-31.9)
	for i := 0; i < end; i++ {
		// MULT16_16(QCONST16(.0062,DB_SHIFT),(i+5)*(i+5)) casts both operands to float.
		noiseFloor[i] = float32(.0625)*float32(logN400[i]) + .5 + float32(9-lsbDepth) - eMeans[i] +
			float32(dynallocNoiseCoef)*float32((i+5)*(i+5))
	}
	for ch := 0; ch < c; ch++ {
		for i := 0; i < end; i++ {
			maxDepth = max(maxDepth, bandLogE[ch*nbEBands+i]-noiseFloor[i])
		}
	}
	{
		mask := e.mask[:]
		sig := e.sig[:]
		for i := 0; i < end; i++ {
			mask[i] = bandLogE[i] - noiseFloor[i]
		}
		if c == 2 {
			for i := 0; i < end; i++ {
				mask[i] = max(mask[i], bandLogE[nbEBands+i]-noiseFloor[i])
			}
		}
		copy(sig[:end], mask[:end])
		for i := 1; i < end; i++ {
			mask[i] = max(mask[i], mask[i-1]-2)
		}
		for i := end - 2; i >= 0; i-- {
			mask[i] = max(mask[i], mask[i+1]-3)
		}
		for i := 0; i < end; i++ {
			smr := sig[i] - max(max(0, maxDepth-12), mask[i])
			shift := min(5, max(0, -int(math.Floor(float64(.5+smr)))))
			spreadWeight[i] = 32 >> uint(shift)
		}
	}
	if effectiveBytes >= 30+5*lm && !lfe {
		last := 0
		for ch := 0; ch < c; ch++ {
			copy(bandLogE3[:end], bandLogE2[ch*nbEBands:ch*nbEBands+end])
			if lm == 0 {
				for i := 0; i < min(8, end); i++ {
					bandLogE3[i] = max(bandLogE2[ch*nbEBands+i], oldBandE[ch*nbEBands+i])
				}
			}
			f := follower[ch*nbEBands:]
			f[0] = bandLogE3[0]
			for i := 1; i < end; i++ {
				if bandLogE3[i] > bandLogE3[i-1]+.5 {
					last = i
				}
				f[i] = min(f[i-1]+1.5, bandLogE3[i])
			}
			for i := last - 1; i >= 0; i-- {
				f[i] = min(f[i], min(f[i+1]+2, bandLogE3[i]))
			}
			const offset = float32(1)
			for i := 2; i < end-2; i++ {
				f[i] = max(f[i], medianOf5(bandLogE3[i-2:])-offset)
			}
			tmp := medianOf3(bandLogE3[0:]) - offset
			f[0] = max(f[0], tmp)
			f[1] = max(f[1], tmp)
			tmp = medianOf3(bandLogE3[end-3:]) - offset
			f[end-2] = max(f[end-2], tmp)
			f[end-1] = max(f[end-1], tmp)
			for i := 0; i < end; i++ {
				f[i] = max(f[i], noiseFloor[i])
			}
		}
		if c == 2 {
			for i := start; i < end; i++ {
				follower[nbEBands+i] = max(follower[nbEBands+i], follower[i]-4)
				follower[i] = max(follower[i], follower[nbEBands+i]-4)
				follower[i] = .5 * (max(0, bandLogE[i]-follower[i]) + max(0, bandLogE[nbEBands+i]-follower[nbEBands+i]))
			}
		} else {
			for i := start; i < end; i++ {
				follower[i] = max(0, bandLogE[i]-follower[i])
			}
		}
		for i := start; i < end; i++ {
			follower[i] = max(follower[i], surroundDynalloc[i])
		}
		for i := start; i < end; i++ {
			importance[i] = int(math.Floor(float64(.5 + 13*celtExp2Approx(min(follower[i], 4)))))
		}
		if (!vbr || constrainedVBR) && !isTransient {
			for i := start; i < end; i++ {
				follower[i] = .5 * follower[i]
			}
		}
		for i := start; i < end; i++ {
			if i < 8 {
				follower[i] *= 2
			}
			if i >= 12 {
				follower[i] = .5 * follower[i]
			}
		}
		if analysis.Valid {
			for i := start; i < min(leakBands, end); i++ {
				follower[i] = follower[i] + float32(1./64)*float32(analysis.LeakBoost[i])
			}
		}
		for i := start; i < end; i++ {
			follower[i] = min(follower[i], 4)
			width := c * int(eBands[i+1]-eBands[i]) << uint(lm)
			var boost, boostBits int
			if width < 6 {
				boost = int(follower[i])
				boostBits = boost * width << bitRes
			} else if width > 48 {
				boost = int(follower[i] * 8)
				boostBits = (boost * width << bitRes) / 8
			} else {
				boost = int(follower[i] * float32(width) / 6)
				boostBits = boost * 6 << bitRes
			}
			if (!vbr || (constrainedVBR && !isTransient)) && (totBoost+int32(boostBits))>>bitRes>>3 > int32(2*effectiveBytes/3) {
				capv := int32((2 * effectiveBytes / 3) << bitRes << 3)
				offsets[i] = int(capv - totBoost)
				totBoost = capv
				break
			} else {
				offsets[i] = boost
				totBoost += int32(boostBits)
			}
		}
	} else {
		for i := start; i < end; i++ {
			importance[i] = 13
		}
	}
	*totBoostOut = totBoost
	return maxDepth
}

func (e *Encoder) runPrefilter(in []float32, cc, n, prefilterTapset int, pitch *int, gain *float32, qgain *int,
	enabled bool, nbAvailableBytes int, analysis *AnalysisInfo) bool {
	pre := [2][]float32{e.pre[:n+combMaxPer], e.pre[n+combMaxPer : 2*(n+combMaxPer)]}
	for ch := 0; ch < cc; ch++ {
		copy(pre[ch][:combMaxPer], e.s.prefilterMem[ch*combMaxPer:(ch+1)*combMaxPer])
		copy(pre[ch][combMaxPer:combMaxPer+n], in[ch*(n+overlap)+overlap:ch*(n+overlap)+overlap+n])
	}
	var gain1 float32
	var pitchIndex int
	if enabled {
		pitchBuf := e.pitchBuf[:(combMaxPer+n)>>1]
		pitchDownsample(pre[:cc], pitchBuf, combMaxPer+n, cc, e.pitchXX[:])
		pitchIndex = encPitchSearch(pitchBuf[combMaxPer>>1:], pitchBuf, n, combMaxPer-3*combMinPer, &e.pitch)
		pitchIndex = combMaxPer - pitchIndex
		gain1 = removeDoubling(pitchBuf, combMaxPer, combMinPer, n, &pitchIndex, e.s.prefilterPeriod, e.s.prefilterGain, e.yyLookup[:])
		if pitchIndex > combMaxPer-2 {
			pitchIndex = combMaxPer - 2
		}
		gain1 = .7 * gain1
		if e.lossRate > 2 {
			gain1 = .5 * gain1
		}
		if e.lossRate > 4 {
			gain1 = .5 * gain1
		}
		if e.lossRate > 8 {
			gain1 = 0
		}
	} else {
		gain1 = 0
		pitchIndex = combMinPer
	}
	if analysis.Valid {
		gain1 = gain1 * analysis.MaxPitchRatio
	}
	pfThreshold := float32(.2)
	if abs(pitchIndex-e.s.prefilterPeriod)*10 > pitchIndex {
		pfThreshold += .2
	}
	if nbAvailableBytes < 25 {
		pfThreshold += .1
	}
	if nbAvailableBytes < 35 {
		pfThreshold += .1
	}
	if e.s.prefilterGain > .4 {
		pfThreshold -= .1
	}
	if e.s.prefilterGain > .55 {
		pfThreshold -= .1
	}
	pfThreshold = max(pfThreshold, .2)
	var pfOn bool
	var qg int
	if gain1 < pfThreshold {
		gain1 = 0
		pfOn = false
		qg = 0
	} else {
		if float32(math.Abs(float64(gain1-e.s.prefilterGain))) < .1 {
			gain1 = e.s.prefilterGain
		}
		qg = int(math.Floor(float64(.5+gain1*32/3))) - 1
		qg = max(0, min(7, qg))
		gain1 = 0.09375 * float32(qg+1)
		pfOn = true
	}
	for ch := 0; ch < cc; ch++ {
		offset := shortMdct - overlap
		e.s.prefilterPeriod = max(e.s.prefilterPeriod, combMinPer)
		base := ch * (n + overlap)
		copy(in[base:base+overlap], e.s.inMem[ch*overlap:(ch+1)*overlap])
		if offset != 0 {
			combFilter(in, base+overlap, pre[ch], combMaxPer, e.s.prefilterPeriod, e.s.prefilterPeriod, offset,
				-e.s.prefilterGain, -e.s.prefilterGain, e.s.prefilterTapset, e.s.prefilterTapset, nil, 0)
		}
		combFilter(in, base+overlap+offset, pre[ch], combMaxPer+offset, e.s.prefilterPeriod, pitchIndex, n-offset,
			-e.s.prefilterGain, -gain1, e.s.prefilterTapset, prefilterTapset, window120[:], overlap)
		copy(e.s.inMem[ch*overlap:(ch+1)*overlap], in[base+n:base+n+overlap])
		pm := e.s.prefilterMem[ch*combMaxPer : (ch+1)*combMaxPer]
		if n > combMaxPer {
			copy(pm, pre[ch][n:n+combMaxPer])
		} else {
			copy(pm[:combMaxPer-n], pm[n:])
			copy(pm[combMaxPer-n:], pre[ch][combMaxPer:combMaxPer+n])
		}
	}
	*gain = gain1
	*pitch = pitchIndex
	*qgain = qg
	return pfOn
}

func computeVBR(analysis *AnalysisInfo, baseTarget int32, lm int, bitrate int32, lastCodedBands, c, intensity int,
	constrainedVBR bool, stereoSaving float32, totBoost int32, tfEstimate float32, pitchChange bool,
	maxDepth float32, lfe bool, temporalVBR float32) int32 {
	codedBands := nbEBands
	if lastCodedBands != 0 {
		codedBands = lastCodedBands
	}
	codedBins := int(eBands[codedBands]) << uint(lm)
	if c == 2 {
		codedBins += int(eBands[min(intensity, codedBands)]) << uint(lm)
	}
	target := baseTarget
	if analysis.Valid && analysis.Activity < .4 {
		target -= int32(float32(codedBins<<bitRes) * (.4 - analysis.Activity))
	}
	if c == 2 {
		codedStereoBands := min(intensity, codedBands)
		codedStereoDOF := (int(eBands[codedStereoBands]) << uint(lm)) - codedStereoBands
		maxFrac := (float32(0.8) * float32(codedStereoDOF)) / float32(codedBins)
		stereoSaving = min(stereoSaving, 1)
		target -= int32(min(maxFrac*float32(target), (stereoSaving-.1)*float32(codedStereoDOF<<bitRes)))
	}
	target += totBoost - (19 << uint(lm))
	const tfCalibration = float32(0.044)
	target += int32((tfEstimate - tfCalibration) * float32(target))
	if analysis.Valid && !lfe {
		tonal := max(0, analysis.Tonality-.15) - 0.12
		tonalTarget := target + int32(float32(codedBins<<bitRes)*1.2*tonal)
		if pitchChange {
			tonalTarget += int32(float32(codedBins<<bitRes) * .8)
		}
		target = tonalTarget
	}
	{
		bins := int(eBands[nbEBands-2]) << uint(lm)
		floorDepth := int32(float32(c*bins<<bitRes) * maxDepth)
		floorDepth = max(floorDepth, target>>2)
		target = min(target, floorDepth)
	}
	if constrainedVBR {
		target = baseTarget + int32(float32(0.67)*float32(target-baseTarget))
	}
	if tfEstimate < .2 {
		amount := float32(.0000031) * float32(max(0, min(32000, 96000-bitrate)))
		tvbrFactor := temporalVBR * amount
		target += int32(tvbrFactor * float32(target))
	}
	target = min(2*baseTarget, target)
	return target
}

var (
	intensityThresholds = [21]float32{1, 2, 3, 4, 5, 6, 7, 8, 16, 24, 36, 44, 50, 56, 62, 67, 72, 79, 88, 106, 134}
	intensityHysteresis = [21]float32{1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 2, 2, 2, 3, 3, 4, 5, 6, 8, 8}
)

// Encode is celt_encode_with_ec: it encodes frameSize samples per channel
// of interleaved pcm (nominal range [-1, 1]). With enc == nil the frame
// gets its own range coder over compressed[:nbCompressedBytes]; otherwise
// it continues enc (hybrid and redundancy frames) and compressed is
// ignored. It returns the number of bytes of the frame.
func (e *Encoder) Encode(pcm []float32, frameSize int, compressed []byte, nbCompressedBytes int, enc *ec.Encoder) (int, error) {
	start := e.start
	end := e.end
	hybrid := start != 0
	var tfEstimate float32
	if nbCompressedBytes < 2 || pcm == nil {
		return 0, ErrInvalid
	}
	frameSize *= e.upsample
	lm := 0
	for ; lm <= maxLM; lm++ {
		if shortMdct<<uint(lm) == frameSize {
			break
		}
	}
	if lm > maxLM {
		return 0, ErrInvalid
	}
	cc := e.channels
	c := e.streamChannels
	if len(pcm) < cc*frameSize/e.upsample {
		return 0, ErrInvalid
	}
	m := 1 << uint(lm)
	n := m * shortMdct
	oldBandE := e.s.oldBandE[:]
	oldLogE := e.s.oldLogE[:]
	oldLogE2 := e.s.oldLogE2[:]
	energyError := e.s.energyError[:]

	var tell0Frac, tell int32
	var nbFilledBytes int
	if enc == nil {
		tell0Frac, tell = 1, 1
		nbFilledBytes = 0
	} else {
		tell0Frac = int32(enc.TellFrac())
		tell = int32(enc.Tell())
		nbFilledBytes = int(tell+4) >> 3
	}
	nbCompressedBytes = min(nbCompressedBytes, 1275)
	if enc == nil && len(compressed) < nbCompressedBytes {
		return 0, ErrInvalid
	}
	nbAvailableBytes := nbCompressedBytes - nbFilledBytes

	var vbrRate int32
	var effectiveBytes int
	if e.vbr && e.bitrate != BitrateMax {
		den := int32(48000 >> bitRes)
		vbrRate = (e.bitrate*int32(frameSize) + (den >> 1)) / den
		effectiveBytes = int(vbrRate >> (3 + bitRes))
	} else {
		vbrRate = 0
		tmp := e.bitrate * int32(frameSize)
		if tell > 1 {
			tmp += tell * 48000
		}
		if e.bitrate != BitrateMax {
			nbCompressedBytes = max(2, min(nbCompressedBytes, int((tmp+4*48000)/(8*48000))))
			if enc != nil {
				enc.Shrink(uint32(nbCompressedBytes))
			}
		}
		effectiveBytes = nbCompressedBytes - nbFilledBytes
	}
	equivRate := (int32(nbCompressedBytes)*8*50)<<uint(3-lm) - int32(40*c+20)*int32((400>>uint(lm))-50)
	if e.bitrate != BitrateMax {
		equivRate = min(equivRate, e.bitrate-int32(40*c+20)*int32((400>>uint(lm))-50))
	}
	if enc == nil {
		e.ownEnc.Init(compressed[:nbCompressedBytes])
		enc = &e.ownEnc
	}
	if vbrRate > 0 && e.constrainedVBR {
		vbrBound := vbrRate
		lo := int32(0)
		if tell == 1 {
			lo = 2
		}
		maxAllowed := min(max(lo, (vbrRate+vbrBound-e.s.vbrReservoir)>>(bitRes+3)), int32(nbAvailableBytes))
		if maxAllowed < int32(nbAvailableBytes) {
			nbCompressedBytes = nbFilledBytes + int(maxAllowed)
			nbAvailableBytes = int(maxAllowed)
			enc.Shrink(uint32(nbCompressedBytes))
		}
	}
	totalBits := int32(nbCompressedBytes * 8)
	effEnd := min(end, effEBands)

	in := e.in[:cc*(n+overlap)]
	sampleMax := max(e.s.overlapMax, celtMaxabs16(pcm[:cc*(n-overlap)/e.upsample]))
	e.s.overlapMax = celtMaxabs16(pcm[cc*(n-overlap)/e.upsample : cc*n/e.upsample])
	sampleMax = max(sampleMax, e.s.overlapMax)
	silence := sampleMax <= float32(1)/float32(int32(1)<<uint(e.lsbDepth))
	if tell == 1 {
		enc.BitLogp(silence, 15)
	} else {
		silence = false
	}
	if silence {
		if vbrRate > 0 {
			nbCompressedBytes = min(nbCompressedBytes, nbFilledBytes+2)
			effectiveBytes = nbCompressedBytes
			totalBits = int32(nbCompressedBytes * 8)
			nbAvailableBytes = 2
			enc.Shrink(uint32(nbCompressedBytes))
		}
		tell = int32(nbCompressedBytes * 8)
		enc.AddBits(int(tell) - enc.Tell())
	}
	for ch := 0; ch < cc; ch++ {
		needClip := e.clip && (sampleMax > 2 || sampleMax != sampleMax)
		preemphasis(pcm, ch, in[ch*(n+overlap)+overlap:], n, cc, e.upsample, &e.s.preemphMemE[ch], needClip)
	}

	pitchIndex := combMinPer
	var gain1 float32
	prefilterTapset := 0
	pitchChange := false
	var pfOn bool
	{
		enabled := ((e.lfe && nbAvailableBytes > 3) || nbAvailableBytes > 12*c) && !hybrid && !silence && !e.disablePF &&
			e.complexity >= 5
		prefilterTapset = e.s.tapsetDecision
		var qg int
		pfOn = e.runPrefilter(in, cc, n, prefilterTapset, &pitchIndex, &gain1, &qg, enabled, nbAvailableBytes, &e.s.analysis)
		if (gain1 > .4 || e.s.prefilterGain > .4) && (!e.s.analysis.Valid || float64(e.s.analysis.Tonality) > .3) &&
			(float64(pitchIndex) > 1.26*float64(e.s.prefilterPeriod) || float64(pitchIndex) < .79*float64(e.s.prefilterPeriod)) {
			pitchChange = true
		}
		if !pfOn {
			if !hybrid && tell+16 <= totalBits {
				enc.BitLogp(false, 1)
			}
		} else {
			enc.BitLogp(true, 1)
			pitchIndex++
			octave := ilog(uint32(pitchIndex)) - 5
			enc.Uint(uint32(octave), 6)
			enc.Bits(uint32(pitchIndex-(16<<uint(octave))), uint(4+octave))
			pitchIndex--
			enc.Bits(uint32(qg), 3)
			enc.ICDF(prefilterTapset, tapsetICDF, 2)
		}
	}

	isTransient := false
	shortBlocks := 0
	tfChan := 0
	weakTransient := false
	if e.complexity >= 1 && !e.lfe {
		allowWeak := hybrid && effectiveBytes < 15 && e.s.silkInfo.SignalType != 2
		isTransient = transientAnalysis(in, n+overlap, cc, &tfEstimate, &tfChan, allowWeak, &weakTransient, e.tmp[:])
	}
	transientGotDisabled := false
	if lm > 0 && enc.Tell()+3 <= int(totalBits) {
		if isTransient {
			shortBlocks = m
		}
	} else {
		isTransient = false
		transientGotDisabled = true
	}

	freq := e.freq[:cc*n]
	bandE := e.bandE[:]
	bandLogE := e.bandLogE[:]
	bandLogE2 := e.bandLogE2[:]
	secondMdct := shortBlocks != 0 && e.complexity >= 8
	if secondMdct {
		e.computeMDCTs(0, in, freq, c, cc, lm, e.upsample)
		computeBandEnergies(freq, bandE, effEnd, c, lm)
		amp2Log2(effEnd, end, bandE, bandLogE2, c)
		for ch := 0; ch < c; ch++ {
			for i := 0; i < end; i++ {
				bandLogE2[nbEBands*ch+i] += .5 * float32(lm)
			}
		}
	}
	e.computeMDCTs(shortBlocks, in, freq, c, cc, lm, e.upsample)
	if freq[0] != freq[0] || (c == 2 && freq[n] != freq[n]) {
		return 0, ErrInvalid
	}
	if cc == 2 && c == 1 {
		tfChan = 0
	}
	computeBandEnergies(freq, bandE, effEnd, c, lm)
	if e.lfe {
		for i := 2; i < end; i++ {
			bandE[i] = min(bandE[i], 1e-4*bandE[0])
			bandE[i] = max(bandE[i], epsilon)
		}
	}
	amp2Log2(effEnd, end, bandE, bandLogE, c)

	surroundDynalloc := e.surroundDyn[:c*nbEBands]
	clear(surroundDynalloc[:end])
	var surroundTrim float32
	var temporalVBR float32
	if !e.lfe {
		follow := float32(-10)
		var frameAvg float32
		var offset float32
		if shortBlocks != 0 {
			offset = .5 * float32(lm)
		}
		for i := start; i < end; i++ {
			follow = max(follow-1, bandLogE[i]-offset)
			if c == 2 {
				follow = max(follow, bandLogE[i+nbEBands]-offset)
			}
			frameAvg += follow
		}
		frameAvg /= float32(end - start)
		temporalVBR = frameAvg - e.s.specAvg
		temporalVBR = min(3, max(-1.5, temporalVBR))
		e.s.specAvg += .02 * temporalVBR
	}
	if !secondMdct {
		copy(bandLogE2[:c*nbEBands], bandLogE[:c*nbEBands])
	}
	if lm > 0 && enc.Tell()+3 <= int(totalBits) && !isTransient && e.complexity >= 5 && !e.lfe && !hybrid {
		if patchTransientDecision(bandLogE, oldBandE, start, end, c) {
			isTransient = true
			shortBlocks = m
			e.computeMDCTs(shortBlocks, in, freq, c, cc, lm, e.upsample)
			computeBandEnergies(freq, bandE, effEnd, c, lm)
			amp2Log2(effEnd, end, bandE, bandLogE, c)
			for ch := 0; ch < c; ch++ {
				for i := 0; i < end; i++ {
					bandLogE2[nbEBands*ch+i] += .5 * float32(lm)
				}
			}
			tfEstimate = .2
		}
	}
	if lm > 0 && enc.Tell()+3 <= int(totalBits) {
		enc.BitLogp(isTransient, 3)
	}

	x := e.x[:c*n]
	normaliseBands(freq, x, bandE, effEnd, c, m)
	enableTFAnalysis := effectiveBytes >= 15*c && !hybrid && e.complexity >= 2 && !e.lfe

	offsets := &e.offsets
	importance := &e.importance
	spreadWeight := &e.spreadWeight
	var totBoost int32
	maxDepth := e.dynallocAnalysis(bandLogE, bandLogE2, oldBandE, start, end, c, offsets, e.lsbDepth, isTransient,
		e.vbr, e.constrainedVBR, lm, effectiveBytes, &totBoost, e.lfe, surroundDynalloc, &e.s.analysis, importance, spreadWeight)

	tfRes := &e.tfRes
	var tfSel int
	switch {
	case enableTFAnalysis:
		lambda := max(80, 20480/effectiveBytes+2)
		tfSel = e.tfAnalysis(effEnd, isTransient, tfRes, lambda, x, n, lm, tfEstimate, tfChan, importance)
		for i := effEnd; i < end; i++ {
			tfRes[i] = tfRes[effEnd-1]
		}
	case hybrid && weakTransient:
		for i := 0; i < end; i++ {
			tfRes[i] = 1
		}
		tfSel = 0
	case hybrid && effectiveBytes < 15 && e.s.silkInfo.SignalType != 2:
		for i := 0; i < end; i++ {
			tfRes[i] = 0
		}
		tfSel = b2i(isTransient)
	default:
		for i := 0; i < end; i++ {
			tfRes[i] = b2i(isTransient)
		}
		tfSel = 0
	}

	errv := e.errv[:]
	for ch := 0; ch < c; ch++ {
		for i := start; i < end; i++ {
			k := i + ch*nbEBands
			if float32(math.Abs(float64(bandLogE[k]-oldBandE[k]))) < 2 {
				bandLogE[k] -= energyError[k] * 0.25
			}
		}
	}
	quantCoarseEnergy(start, end, effEnd, bandLogE, oldBandE, uint32(totalBits), errv, enc, c, lm, nbAvailableBytes,
		e.forceIntra, &e.s.delayedIntra, e.complexity >= 4, e.lossRate, e.lfe, &e.coarse)

	tfEncode(start, end, isTransient, tfRes, lm, tfSel, enc)

	if enc.Tell()+4 <= int(totalBits) {
		switch {
		case e.lfe:
			e.s.tapsetDecision = 0
			e.s.spreadDecision = spreadNormal
		case hybrid:
			if e.complexity == 0 {
				e.s.spreadDecision = spreadNone
			} else if isTransient {
				e.s.spreadDecision = spreadNormal
			} else {
				e.s.spreadDecision = spreadAggressive
			}
		case shortBlocks != 0 || e.complexity < 3 || nbAvailableBytes < 10*c:
			if e.complexity == 0 {
				e.s.spreadDecision = spreadNone
			} else {
				e.s.spreadDecision = spreadNormal
			}
		default:
			e.s.spreadDecision = spreadingDecision(x, &e.s.tonalAverage, e.s.spreadDecision, &e.s.hfAverage,
				&e.s.tapsetDecision, pfOn && shortBlocks == 0, effEnd, c, m, spreadWeight)
		}
		enc.ICDF(e.s.spreadDecision, spreadICDF, 5)
	}

	if e.lfe {
		offsets[0] = min(8, effectiveBytes/3)
	}
	caps := &e.caps
	initCaps(caps, lm, c)

	dynallocLogp := 6
	totalBits <<= bitRes
	totalBoost := int32(0)
	tell = int32(enc.TellFrac())
	for i := start; i < end; i++ {
		width := c * int(eBands[i+1]-eBands[i]) << uint(lm)
		quanta := min(width<<bitRes, max(6<<bitRes, width))
		dynallocLoopLogp := dynallocLogp
		boost := 0
		j := 0
		for ; tell+int32(dynallocLoopLogp<<bitRes) < totalBits-totalBoost && boost < caps[i]; j++ {
			flag := j < offsets[i]
			enc.BitLogp(flag, uint(dynallocLoopLogp))
			tell = int32(enc.TellFrac())
			if !flag {
				break
			}
			boost += quanta
			totalBoost += int32(quanta)
			dynallocLoopLogp = 1
		}
		if j != 0 {
			dynallocLogp = max(2, dynallocLogp-1)
		}
		offsets[i] = boost
	}

	dualStereo := false
	if c == 2 {
		if lm != 0 {
			dualStereo = stereoAnalysis(x, lm, n)
		}
		e.s.intensity = hysteresisDecision(float32(equivRate/1000), intensityThresholds[:], intensityHysteresis[:], 21, e.s.intensity)
		e.s.intensity = min(end, max(start, e.s.intensity))
	}

	allocTrim := 5
	if tell+(6<<bitRes) <= totalBits-totalBoost {
		if start > 0 || e.lfe {
			e.s.stereoSaving = 0
			allocTrim = 5
		} else {
			allocTrim = allocTrimAnalysis(x, bandLogE, end, lm, c, n, &e.s.analysis, &e.s.stereoSaving, tfEstimate,
				e.s.intensity, surroundTrim, equivRate)
		}
		enc.ICDF(allocTrim, trimICDF, 7)
		tell = int32(enc.TellFrac())
	}

	if vbrRate > 0 {
		lmDiff := maxLM - lm
		nbCompressedBytes = min(nbCompressedBytes, 1275>>uint(3-lm))
		var baseTarget int32
		if !hybrid {
			baseTarget = vbrRate - int32((40*c+20)<<bitRes)
		} else {
			baseTarget = max(0, vbrRate-int32((9*c+4)<<bitRes))
		}
		if e.constrainedVBR {
			baseTarget += e.s.vbrOffset >> uint(lmDiff)
		}
		var target int32
		if !hybrid {
			target = computeVBR(&e.s.analysis, baseTarget, lm, equivRate, e.s.lastCodedBands, c, e.s.intensity,
				e.constrainedVBR, e.s.stereoSaving, totBoost, tfEstimate, pitchChange, maxDepth, e.lfe, temporalVBR)
		} else {
			target = baseTarget
			if e.s.silkInfo.Offset < 100 {
				target += 12 << bitRes >> uint(3-lm)
			}
			if e.s.silkInfo.Offset > 100 {
				target -= 18 << bitRes >> uint(3-lm)
			}
			target += int32((tfEstimate - .25) * (50 << bitRes))
			if tfEstimate > .7 {
				target = max(target, 50<<bitRes)
			}
		}
		target = target + tell
		minAllowed := ((tell + totalBoost + (1 << (bitRes + 3)) - 1) >> (bitRes + 3)) + 2
		if hybrid {
			minAllowed = max(minAllowed, (tell0Frac+(37<<bitRes)+totalBoost+(1<<(bitRes+3))-1)>>(bitRes+3))
		}
		nbAvail := (target + (1 << (bitRes + 2))) >> (bitRes + 3)
		nbAvail = max(minAllowed, nbAvail)
		nbAvail = min(int32(nbCompressedBytes), nbAvail)
		nbAvailableBytes = int(nbAvail)
		delta := target - vbrRate
		target = int32(nbAvailableBytes) << (bitRes + 3)
		if silence {
			nbAvailableBytes = 2
			target = 2 * 8 << bitRes
			delta = 0
		}
		var alpha float32
		if e.s.vbrCount < 970 {
			e.s.vbrCount++
			alpha = 1 / float32(e.s.vbrCount+20)
		} else {
			alpha = .001
		}
		if e.constrainedVBR {
			e.s.vbrReservoir += target - vbrRate
		}
		if e.constrainedVBR {
			e.s.vbrDrift += int32(alpha * float32((delta*(1<<uint(lmDiff)))-e.s.vbrOffset-e.s.vbrDrift))
			e.s.vbrOffset = -e.s.vbrDrift
		}
		if e.constrainedVBR && e.s.vbrReservoir < 0 {
			adjust := int((-e.s.vbrReservoir) / (8 << bitRes))
			if !silence {
				nbAvailableBytes += adjust
			}
			e.s.vbrReservoir = 0
		}
		nbCompressedBytes = min(nbCompressedBytes, nbAvailableBytes)
		enc.Shrink(uint32(nbCompressedBytes))
	}

	fineQuant := &e.fineQuant
	pulses := &e.pulses
	finePriority := &e.finePriority
	bits := (int32(nbCompressedBytes*8) << bitRes) - int32(enc.TellFrac()) - 1
	antiCollapseRsv := int32(0)
	if isTransient && lm >= 2 && bits >= int32((lm+2)<<bitRes) {
		antiCollapseRsv = 1 << bitRes
	}
	bits -= antiCollapseRsv
	signalBandwidth := end - 1
	if e.s.analysis.Valid {
		var minBandwidth int
		switch {
		case equivRate < 32000*int32(c):
			minBandwidth = 13
		case equivRate < 48000*int32(c):
			minBandwidth = 16
		case equivRate < 60000*int32(c):
			minBandwidth = 18
		case equivRate < 80000*int32(c):
			minBandwidth = 19
		default:
			minBandwidth = 20
		}
		signalBandwidth = max(e.s.analysis.Bandwidth, minBandwidth)
	}
	if e.lfe {
		signalBandwidth = 1
	}
	var balance int32
	codedBands := encComputeAllocation(start, end, offsets, caps, allocTrim, &e.s.intensity, &dualStereo, bits, &balance,
		pulses, fineQuant, finePriority, c, lm, enc, e.s.lastCodedBands, signalBandwidth, &e.alloc)
	if e.s.lastCodedBands != 0 {
		e.s.lastCodedBands = min(e.s.lastCodedBands+1, max(e.s.lastCodedBands-1, codedBands))
	} else {
		e.s.lastCodedBands = codedBands
	}
	quantFineEnergy(start, end, oldBandE, errv, fineQuant, enc, c)

	collapseMasks := e.collapseMasks[:c*nbEBands]
	var y []float32
	if c == 2 {
		y = x[n:]
	}
	encQuantAllBands(start, end, x, y, collapseMasks, bandE, pulses, shortBlocks != 0, e.s.spreadDecision, dualStereo,
		e.s.intensity, tfRes, int32(nbCompressedBytes*(8<<bitRes))-antiCollapseRsv, balance, enc, lm, codedBands,
		&e.s.rng, e.complexity, e.disableInv, &e.bands)
	if antiCollapseRsv > 0 {
		antiCollapseOn := e.s.consecTransient < 2
		var v uint32
		if antiCollapseOn {
			v = 1
		}
		enc.Bits(v, 1)
	}
	quantEnergyFinalise(start, end, oldBandE, errv, fineQuant, finePriority, nbCompressedBytes*8-enc.Tell(), enc, c)
	clear(energyError[:nbEBands*cc])
	for ch := 0; ch < c; ch++ {
		for i := start; i < end; i++ {
			energyError[i+ch*nbEBands] = max(-0.5, min(0.5, errv[i+ch*nbEBands]))
		}
	}
	if silence {
		for i := 0; i < c*nbEBands; i++ {
			oldBandE[i] = -28
		}
	}
	e.s.prefilterPeriod = pitchIndex
	e.s.prefilterGain = gain1
	e.s.prefilterTapset = prefilterTapset
	if cc == 2 && c == 1 {
		copy(oldBandE[nbEBands:2*nbEBands], oldBandE[:nbEBands])
	}
	if !isTransient {
		copy(oldLogE2[:cc*nbEBands], oldLogE[:cc*nbEBands])
		copy(oldLogE[:cc*nbEBands], oldBandE[:cc*nbEBands])
	} else {
		for i := 0; i < cc*nbEBands; i++ {
			oldLogE[i] = min(oldLogE[i], oldBandE[i])
		}
	}
	for ch := 0; ch < cc; ch++ {
		for i := 0; i < start; i++ {
			oldBandE[ch*nbEBands+i] = 0
			oldLogE[ch*nbEBands+i] = -28
			oldLogE2[ch*nbEBands+i] = -28
		}
		for i := end; i < nbEBands; i++ {
			oldBandE[ch*nbEBands+i] = 0
			oldLogE[ch*nbEBands+i] = -28
			oldLogE2[ch*nbEBands+i] = -28
		}
	}
	if isTransient || transientGotDisabled {
		e.s.consecTransient++
	} else {
		e.s.consecTransient = 0
	}
	e.s.rng = enc.Rng()
	enc.Done()
	if enc.Err() {
		return 0, ErrInvalid
	}
	return nbCompressedBytes, nil
}

// WindowRef returns the 120-sample MDCT overlap window of the static mode
// (read-only; used by the Opus layer's gain and stereo fades).
func WindowRef() []float32 { return window120[:] }

// Overlap is the static mode's MDCT overlap at 48 kHz.
const Overlap = overlap

// Exp2Approx is celt_exp2 with FLOAT_APPROX (the Opus layer's hybrid
// high-band gain uses it).
func Exp2Approx(x float32) float32 { return celtExp2Approx(x) }
