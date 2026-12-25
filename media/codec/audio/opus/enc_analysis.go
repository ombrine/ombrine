// Copyright (c) 2011-2015 Xiph.Org Foundation
// Written by Jean-Marc Valin
// Go port co-authored by Claude Opus 5.5 (Anthropic) for Ombrine
//
// Ported from libopus src/analysis.c and src/mlp.c (float build);
// BSD-3-Clause, see doc.go.

package opus

import (
	"math"

	"browser/media/codec/audio/opus/internal/celt"
)

const (
	anNbFrames       = 8
	anNbTBands       = 18
	anBufSize        = 720 // 30 ms at 24 kHz
	anCountMax       = 10000
	anDetectSize     = 100
	anTransPenalty   = 10
	anNbTonalSkip    = 9
	anLeakageOffset  = 2.5
	anLeakageSlope   = 2
	anMaxNeurons     = 32
	anWeightsScale   = 1.0 / 128
	dtxActivityThres = 0.1
)

var anTBands = [anNbTBands + 1]int{4, 8, 12, 16, 20, 24, 28, 32, 40, 48, 56, 64, 80, 96, 112, 136, 160, 192, 240}

var anStdFeatureBias = [9]float32{5.684947, 3.475288, 1.770634, 1.599784, 3.773215, 2.163313, 1.260756, 1.116868, 1.918795}

// float32 constants computed the way C computes them (in double, then
// rounded), kept in variables so Go does not fold them exactly.
var (
	anHalfOverPi = float32(0.5 / math.Pi)
	anPi4        = float32(math.Pi * math.Pi * math.Pi * math.Pi)
)

// tonalityAnalysis is TonalityAnalysisState.
type tonalityAnalysis struct {
	application int
	fs          int

	angle            [240]float32
	dAngle           [240]float32
	d2Angle          [240]float32
	inmem            [anBufSize]float32
	memFill          int
	prevBandTonality [anNbTBands]float32
	prevTonality     float32
	prevBandwidth    int
	e                [anNbFrames][anNbTBands]float32
	logE             [anNbFrames][anNbTBands]float32
	lowE             [anNbTBands]float32
	highE            [anNbTBands]float32
	meanE            [anNbTBands + 1]float32
	mem              [32]float32
	cmean            [8]float32
	std              [9]float32
	eTracker         float32
	lowECount        float32
	eCount           int
	count            int
	analysisOffset   int
	writePos         int
	readPos          int
	readSubframe     int
	hpEnerAccum      float32
	initialized      bool
	rnnState         [anMaxNeurons]float32
	downmixState     [3]float32
	info             [anDetectSize]celt.AnalysisInfo

	// Working memory.
	tmp   [960]float32
	tmp3x [960]float32
	fftIn [960]float32
	fftOu [960]float32
}

func (t *tonalityAnalysis) init(fs int) {
	t.fs = fs
	t.reset()
}

// reset clears everything from TONALITY_ANALYSIS_RESET_START on.
func (t *tonalityAnalysis) reset() {
	app, fs := t.application, t.fs
	*t = tonalityAnalysis{}
	t.application, t.fs = app, fs
}

// resamplerDown2HP is the analysis-only silk_resampler_down2_hp (float).
func resamplerDown2HP(s *[3]float32, out, in []float32, inLen int) float32 {
	len2 := inLen / 2
	var hpEner float32
	for k := 0; k < len2; k++ {
		in32 := in[2*k]
		y := in32 - s[0]
		x := 0.6074371 * y
		out32 := s[0] + x
		s[0] = in32 + x
		out32HP := out32
		in32 = in[2*k+1]
		y = in32 - s[1]
		x = 0.15063 * y
		out32 = out32 + s[1]
		out32 = out32 + x
		s[1] = in32 + x
		y = -in32 - s[2]
		x = 0.15063 * y
		out32HP = out32HP + s[2]
		out32HP = out32HP + x
		s[2] = -in32 + x
		hpEner += out32HP * out32HP
		out[k] = .5 * out32
	}
	return hpEner
}

// downmixFloat is downmix_float with c1 = 0, c2 = -2 (all channels).
func downmixFloat(x []float32, y []float32, subframe, offset, c int) {
	for j := 0; j < subframe; j++ {
		y[j] = x[(j+offset)*c] * 32768
	}
	for ch := 1; ch < c; ch++ {
		for j := 0; j < subframe; j++ {
			y[j] += x[(j+offset)*c+ch] * 32768
		}
	}
}

func (t *tonalityAnalysis) downmixAndResample(x []float32, y []float32, subframe, offset, c int) float32 {
	if subframe == 0 {
		return 0
	}
	switch t.fs {
	case 48000:
		subframe *= 2
		offset *= 2
	case 16000:
		subframe = subframe * 2 / 3
		offset = offset * 2 / 3
	}
	tmp := t.tmp[:subframe]
	downmixFloat(x, tmp, subframe, offset, c)
	scale := float32(1.0 / 32768)
	scale /= float32(c)
	for j := range tmp {
		tmp[j] *= scale
	}
	var ret float32
	switch t.fs {
	case 48000:
		ret = resamplerDown2HP(&t.downmixState, y, tmp, subframe)
	case 24000:
		copy(y, tmp)
	case 16000:
		t3 := t.tmp3x[:3*subframe]
		for j := 0; j < subframe; j++ {
			t3[3*j] = tmp[j]
			t3[3*j+1] = tmp[j]
			t3[3*j+2] = tmp[j]
		}
		resamplerDown2HP(&t.downmixState, y, t3, 3*subframe)
	}
	return ret
}

// getInfo is tonality_get_info.
func (t *tonalityAnalysis) getInfo(out *celt.AnalysisInfo, length int) {
	pos := t.readPos
	currLookahead := t.writePos - t.readPos
	if currLookahead < 0 {
		currLookahead += anDetectSize
	}
	t.readSubframe += length / (t.fs / 400)
	for t.readSubframe >= 8 {
		t.readSubframe -= 8
		t.readPos++
	}
	if t.readPos >= anDetectSize {
		t.readPos -= anDetectSize
	}
	if length > t.fs/50 && pos != t.writePos {
		pos++
		if pos == anDetectSize {
			pos = 0
		}
	}
	if pos == t.writePos {
		pos--
	}
	if pos < 0 {
		pos = anDetectSize - 1
	}
	pos0 := pos
	*out = t.info[pos]
	if !out.Valid {
		return
	}
	tonalityMax := out.Tonality
	tonalityAvg := out.Tonality
	tonalityCount := 1
	bandwidthSpan := 6
	for i := 0; i < 3; i++ {
		pos++
		if pos == anDetectSize {
			pos = 0
		}
		if pos == t.writePos {
			break
		}
		tonalityMax = max32(tonalityMax, t.info[pos].Tonality)
		tonalityAvg += t.info[pos].Tonality
		tonalityCount++
		out.Bandwidth = max(out.Bandwidth, t.info[pos].Bandwidth)
		bandwidthSpan--
	}
	pos = pos0
	for i := 0; i < bandwidthSpan; i++ {
		pos--
		if pos < 0 {
			pos = anDetectSize - 1
		}
		if pos == t.writePos {
			break
		}
		out.Bandwidth = max(out.Bandwidth, t.info[pos].Bandwidth)
	}
	out.Tonality = max32(tonalityAvg/float32(tonalityCount), tonalityMax-.2)

	mpos, vpos := pos0, pos0
	if currLookahead > 15 {
		mpos += 5
		if mpos >= anDetectSize {
			mpos -= anDetectSize
		}
		vpos++
		if vpos >= anDetectSize {
			vpos -= anDetectSize
		}
	}
	probMin := float32(1)
	probMax := float32(0)
	vadProb := t.info[vpos].ActivityProbability
	probCount := max32(.1, vadProb)
	probAvg := max32(.1, vadProb) * t.info[mpos].MusicProb
	for {
		mpos++
		if mpos == anDetectSize {
			mpos = 0
		}
		if mpos == t.writePos {
			break
		}
		vpos++
		if vpos == anDetectSize {
			vpos = 0
		}
		if vpos == t.writePos {
			break
		}
		posVad := t.info[vpos].ActivityProbability
		probMin = min32((probAvg-anTransPenalty*(vadProb-posVad))/probCount, probMin)
		probMax = max32((probAvg+anTransPenalty*(vadProb-posVad))/probCount, probMax)
		probCount += max32(.1, posVad)
		probAvg += max32(.1, posVad) * t.info[mpos].MusicProb
	}
	out.MusicProb = probAvg / probCount
	probMin = min32(probAvg/probCount, probMin)
	probMax = max32(probAvg/probCount, probMax)
	probMin = max32(probMin, 0)
	probMax = min32(probMax, 1)
	if currLookahead < 10 {
		pmin, pmax := probMin, probMax
		pos = pos0
		for i := 0; i < min(t.count-1, 15); i++ {
			pos--
			if pos < 0 {
				pos = anDetectSize - 1
			}
			pmin = min32(pmin, t.info[pos].MusicProb)
			pmax = max32(pmax, t.info[pos].MusicProb)
		}
		pmin = max32(0, pmin-.1*vadProb)
		pmax = min32(1, pmax+.1*vadProb)
		probMin += (1 - .1*float32(currLookahead)) * (pmin - probMin)
		probMax += (1 - .1*float32(currLookahead)) * (pmax - probMax)
	}
	out.MusicProbMin = probMin
	out.MusicProbMax = probMax
}

// min32/max32 are the C MIN32/MAX32 macros (NaN behaviour included).
func min32(a, b float32) float32 {
	if a < b {
		return a
	}
	return b
}

func max32(a, b float32) float32 {
	if a > b {
		return a
	}
	return b
}

func isDigitalSilence(pcm []float32, lsbDepth int) bool {
	var m float32
	for _, v := range pcm {
		if v != v {
			return false
		}
		// celt_maxabs16 in float: MAX(max, x) and MIN(min, x).
		if v > m {
			m = v
		} else if -v > m {
			m = -v
		}
	}
	return m <= 1/float32(int32(1)<<lsbDepth)
}

// analyze is tonality_analysis.
func (t *tonalityAnalysis) analyze(x []float32, length, offset, c, lsbDepth int) {
	const n, n2 = 480, 240
	a, dA, d2A := &t.angle, &t.dAngle, &t.d2Angle
	var tonality, noisiness, tonality2 [240]float32
	var bandTonality [anNbTBands]float32
	var logE [anNbTBands]float32
	var bfcc, midE [8]float32
	var features [25]float32
	var isMasked [anNbTBands + 1]bool
	var bandLog2, leakFrom, leakTo [anNbTBands + 1]float32
	var layerOut [anMaxNeurons]float32
	var frameProbs [2]float32

	if !t.initialized {
		t.memFill = 240
		t.initialized = true
	}
	alpha := 1 / float32(min(10, 1+t.count))
	alphaE := 1 / float32(min(25, 1+t.count))
	alphaE2 := 1 / float32(min(100, 1+t.count))
	if t.count <= 1 {
		alphaE2 = 1
	}
	switch t.fs {
	case 48000:
		length /= 2
		offset /= 2
	case 16000:
		length = 3 * length / 2
		offset = 3 * offset / 2
	}
	t.hpEnerAccum += t.downmixAndResample(x, t.inmem[t.memFill:], min(length, anBufSize-t.memFill), offset, c)
	if math.IsNaN(float64(t.hpEnerAccum)) || math.IsInf(float64(t.hpEnerAccum), 0) ||
		math.IsNaN(float64(t.downmixState[0])) || math.IsInf(float64(t.downmixState[0]), 0) {
		t.reset()
		return
	}
	if t.memFill+length < anBufSize {
		t.memFill += length
		return
	}
	hpEner := t.hpEnerAccum
	info := &t.info[t.writePos]
	t.writePos++
	if t.writePos >= anDetectSize {
		t.writePos -= anDetectSize
	}
	isSilence := isDigitalSilence(t.inmem[:], lsbDepth)

	in := t.fftIn[:]
	for i := 0; i < n2; i++ {
		w := anWindow[i]
		in[2*i] = w * t.inmem[i]
		in[2*i+1] = w * t.inmem[n2+i]
		in[2*(n-i-1)] = w * t.inmem[n-i-1]
		in[2*(n-i-1)+1] = w * t.inmem[n+n2-i-1]
	}
	copy(t.inmem[:240], t.inmem[anBufSize-240:])
	remaining := length - (anBufSize - t.memFill)
	t.hpEnerAccum = t.downmixAndResample(x, t.inmem[240:], remaining, offset+anBufSize-t.memFill, c)
	t.memFill = 240 + remaining
	if isSilence {
		prev := t.writePos - 2
		if prev < 0 {
			prev += anDetectSize
		}
		*info = t.info[prev]
		return
	}
	out := t.fftOu[:]
	celt.FFT480(in, out)
	re := func(i int) float32 { return out[2*i] }
	im := func(i int) float32 { return out[2*i+1] }
	if out[0] != out[0] || math.IsInf(float64(out[0]), 0) || math.IsNaN(float64(t.hpEnerAccum)) || math.IsInf(float64(t.hpEnerAccum), 0) {
		// Reset analyzer state so a single NaN/Inf frame does not permanently
		// poison inmem, downmixState, or hpEnerAccum for subsequent clean audio.
		t.reset()
		info.Valid = false
		return
	}
	for i := 1; i < n2; i++ {
		x1r := re(i) + re(n-i)
		x1i := im(i) - im(n-i)
		x2r := im(i) + im(n-i)
		x2i := re(n-i) - re(i)

		angle := anHalfOverPi * celt.FastAtan2(x1i, x1r)
		dAngle := angle - a[i]
		d2Angle := dAngle - dA[i]

		angle2 := anHalfOverPi * celt.FastAtan2(x2i, x2r)
		dAngle2 := angle2 - angle
		d2Angle2 := dAngle2 - dAngle

		mod1 := d2Angle - float32(math.RoundToEven(float64(d2Angle)))
		noisiness[i] = abs32(mod1)
		mod1 *= mod1
		mod1 *= mod1

		mod2 := d2Angle2 - float32(math.RoundToEven(float64(d2Angle2)))
		noisiness[i] += abs32(mod2)
		mod2 *= mod2
		mod2 *= mod2

		avgMod := .25 * (d2A[i] + mod1 + 2*mod2)
		tonality[i] = 1/(1+640*anPi4*avgMod) - .015
		tonality2[i] = 1/(1+640*anPi4*mod2) - .015

		a[i] = angle2
		dA[i] = dAngle2
		d2A[i] = mod2
	}
	for i := 2; i < n2-1; i++ {
		tt := min32(tonality2[i], max32(tonality2[i-1], tonality2[i+1]))
		tonality[i] = .9 * max32(tonality[i], tt-.1)
	}
	var frameTonality, maxFrameTonality, frameNoisiness, frameStationarity float32
	info.Activity = 0
	if t.count == 0 {
		for b := 0; b < anNbTBands; b++ {
			t.lowE[b] = 1e10
			t.highE[b] = -1e10
		}
	}
	var relativeE, frameLoudness, slope float32
	binE := func(i int) float32 {
		return re(i)*re(i) + re(n-i)*re(n-i) + im(i)*im(i) + im(n-i)*im(n-i)
	}
	{
		x1r := 2 * re(0)
		x2r := 2 * im(0)
		e := x1r*x1r + x2r*x2r
		for i := 1; i < 4; i++ {
			e += binE(i)
		}
		bandLog2[0] = .5 * 1.442695 * float32(math.Log(float64(e+1e-10)))
	}
	for b := 0; b < anNbTBands; b++ {
		var e, tE, nE float32
		for i := anTBands[b]; i < anTBands[b+1]; i++ {
			be := binE(i)
			e += be
			tE += be * max32(0, tonality[i])
			nE += be * 2 * (.5 - noisiness[i])
		}
		if !(e < 1e9) || e != e {
			info.Valid = false
			return
		}
		t.e[t.eCount][b] = e
		frameNoisiness += nE / (1e-15 + e)
		frameLoudness += float32(math.Sqrt(float64(e + 1e-10)))
		logE[b] = float32(math.Log(float64(e + 1e-10)))
		bandLog2[b+1] = .5 * 1.442695 * float32(math.Log(float64(e+1e-10)))
		t.logE[t.eCount][b] = logE[b]
		if t.count == 0 {
			t.highE[b] = logE[b]
			t.lowE[b] = logE[b]
		}
		if float64(t.highE[b]) > float64(t.lowE[b])+7.5 {
			if t.highE[b]-logE[b] > logE[b]-t.lowE[b] {
				t.highE[b] -= .01
			} else {
				t.lowE[b] += .01
			}
		}
		if logE[b] > t.highE[b] {
			t.highE[b] = logE[b]
			t.lowE[b] = max32(t.highE[b]-15, t.lowE[b])
		} else if logE[b] < t.lowE[b] {
			t.lowE[b] = logE[b]
			t.highE[b] = min32(t.lowE[b]+15, t.highE[b])
		}
		relativeE += (logE[b] - t.lowE[b]) / (1e-5 + (t.highE[b] - t.lowE[b]))

		var l1, l2 float32
		for i := 0; i < anNbFrames; i++ {
			l1 += float32(math.Sqrt(float64(t.e[i][b])))
			l2 += t.e[i][b]
		}
		stationarity := min32(0.99, l1/float32(math.Sqrt(1e-15+float64(anNbFrames*l2))))
		stationarity *= stationarity
		stationarity *= stationarity
		frameStationarity += stationarity
		bandTonality[b] = max32(tE/(1e-15+e), stationarity*t.prevBandTonality[b])
		frameTonality += bandTonality[b]
		if b >= anNbTBands-anNbTonalSkip {
			frameTonality -= bandTonality[b-anNbTBands+anNbTonalSkip]
		}
		maxFrameTonality = max32(maxFrameTonality, (1+.03*float32(b-anNbTBands))*frameTonality)
		slope += bandTonality[b] * float32(b-8)
		t.prevBandTonality[b] = bandTonality[b]
	}

	leakFrom[0] = bandLog2[0]
	leakTo[0] = bandLog2[0] - anLeakageOffset
	for b := 1; b < anNbTBands+1; b++ {
		leakSlope := anLeakageSlope * float32(anTBands[b]-anTBands[b-1]) / 4
		leakFrom[b] = min32(leakFrom[b-1]+leakSlope, bandLog2[b])
		leakTo[b] = max32(leakTo[b-1]-leakSlope, bandLog2[b]-anLeakageOffset)
	}
	for b := anNbTBands - 2; b >= 0; b-- {
		leakSlope := anLeakageSlope * float32(anTBands[b+1]-anTBands[b]) / 4
		leakFrom[b] = min32(leakFrom[b+1]+leakSlope, leakFrom[b])
		leakTo[b] = max32(leakTo[b+1]-leakSlope, leakTo[b])
	}
	b := 0
	for ; b < anNbTBands+1; b++ {
		boost := max32(0, leakTo[b]-bandLog2[b]) + max32(0, bandLog2[b]-(leakFrom[b]+anLeakageOffset))
		info.LeakBoost[b] = uint8(min(255, int(math.Floor(.5+float64(64*boost)))))
	}
	for ; b < len(info.LeakBoost); b++ {
		info.LeakBoost[b] = 0
	}

	var specVariability float32
	for i := 0; i < anNbFrames; i++ {
		mindist := float32(1e15)
		for j := 0; j < anNbFrames; j++ {
			var dist float32
			for k := 0; k < anNbTBands; k++ {
				tmp := t.logE[i][k] - t.logE[j][k]
				dist += tmp * tmp
			}
			if j != i {
				mindist = min32(mindist, dist)
			}
		}
		specVariability += mindist
	}
	specVariability = float32(math.Sqrt(float64(specVariability / anNbFrames / anNbTBands)))
	var bandwidthMask, maxE float32
	bandwidth := 0
	noiseFloor := 5.7e-4 / float32(int32(1)<<max(0, lsbDepth-8))
	noiseFloor *= noiseFloor
	var belowMaxPitch, aboveMaxPitch float32
	for b = 0; b < anNbTBands; b++ {
		var e float32
		bs, be := anTBands[b], anTBands[b+1]
		for i := bs; i < be; i++ {
			e += binE(i)
		}
		maxE = max32(maxE, e)
		if bs < 64 {
			belowMaxPitch += e
		} else {
			aboveMaxPitch += e
		}
		t.meanE[b] = max32((1-alphaE2)*t.meanE[b], e)
		em := max32(e, t.meanE[b])
		w := float32(be - bs)
		if e*1e9 > maxE && (em > 3*noiseFloor*w || e > noiseFloor*w) {
			bandwidth = b + 1
		}
		th := float32(.05)
		if t.prevBandwidth >= b+1 {
			th = .01
		}
		isMasked[b] = e < th*bandwidthMask
		bandwidthMask = max32(.05*bandwidthMask, e)
	}
	if t.fs == 48000 {
		e := hpEner * float32(1.0/(60*60))
		noiseRatio := float32(30)
		if t.prevBandwidth == 20 {
			noiseRatio = 10
		}
		aboveMaxPitch += e
		t.meanE[b] = max32((1-alphaE2)*t.meanE[b], e)
		em := max32(e, t.meanE[b])
		if em > 3*noiseRatio*noiseFloor*160 || e > noiseRatio*noiseFloor*160 {
			bandwidth = 20
		}
		th := float32(.05)
		if t.prevBandwidth == 20 {
			th = .01
		}
		isMasked[b] = e < th*bandwidthMask
	}
	if aboveMaxPitch > belowMaxPitch {
		info.MaxPitchRatio = belowMaxPitch / aboveMaxPitch
	} else {
		info.MaxPitchRatio = 1
	}
	if bandwidth == 20 && isMasked[anNbTBands] {
		bandwidth -= 2
	} else if bandwidth > 0 && bandwidth <= anNbTBands && isMasked[bandwidth-1] {
		bandwidth--
	}
	if t.count <= 2 {
		bandwidth = 20
	}
	frameLoudness = 20 * float32(math.Log10(float64(frameLoudness)))
	t.eTracker = max32(t.eTracker-.003, frameLoudness)
	t.lowECount *= 1 - alphaE
	if frameLoudness < t.eTracker-30 {
		t.lowECount += alphaE
	}
	for i := 0; i < 8; i++ {
		var sum float32
		for b := 0; b < 16; b++ {
			sum += anDCTTable[i*16+b] * logE[b]
		}
		bfcc[i] = sum
	}
	for i := 0; i < 8; i++ {
		var sum float32
		for b := 0; b < 16; b++ {
			sum += anDCTTable[i*16+b] * .5 * (t.highE[b] + t.lowE[b])
		}
		midE[i] = sum
	}
	frameStationarity /= anNbTBands
	relativeE /= anNbTBands
	if t.count < 10 {
		relativeE = .5
	}
	frameNoisiness /= anNbTBands
	info.Activity = frameNoisiness + (1-frameNoisiness)*relativeE
	frameTonality = maxFrameTonality / (anNbTBands - anNbTonalSkip)
	frameTonality = max32(frameTonality, t.prevTonality*.8)
	t.prevTonality = frameTonality

	slope /= 8 * 8
	info.TonalitySlope = slope

	t.eCount = (t.eCount + 1) % anNbFrames
	t.count = min(t.count+1, anCountMax)
	info.Tonality = frameTonality

	m := &t.mem
	for i := 0; i < 4; i++ {
		features[i] = -0.12299*(bfcc[i]+m[i+24]) + 0.49195*(m[i]+m[i+16]) + 0.69693*m[i+8] - 1.4349*t.cmean[i]
	}
	for i := 0; i < 4; i++ {
		t.cmean[i] = (1-alpha)*t.cmean[i] + alpha*bfcc[i]
	}
	for i := 0; i < 4; i++ {
		features[4+i] = 0.63246*(bfcc[i]-m[i+24]) + 0.31623*(m[i]-m[i+16])
	}
	for i := 0; i < 3; i++ {
		features[8+i] = 0.53452*(bfcc[i]+m[i+24]) - 0.26726*(m[i]+m[i+16]) - 0.53452*m[i+8]
	}
	if t.count > 5 {
		for i := 0; i < 9; i++ {
			t.std[i] = (1-alpha)*t.std[i] + alpha*features[i]*features[i]
		}
	}
	for i := 0; i < 4; i++ {
		features[i] = bfcc[i] - midE[i]
	}
	for i := 0; i < 8; i++ {
		m[i+24] = m[i+16]
		m[i+16] = m[i+8]
		m[i+8] = m[i]
		m[i] = bfcc[i]
	}
	for i := 0; i < 9; i++ {
		features[11+i] = float32(math.Sqrt(float64(t.std[i]))) - anStdFeatureBias[i]
	}
	features[18] = specVariability - 0.78
	features[20] = info.Tonality - 0.154723
	features[21] = info.Activity - 0.724643
	features[22] = frameStationarity - 0.743717
	features[23] = info.TonalitySlope + 0.069216
	features[24] = t.lowECount - 0.067930

	mlpDense(mlpLayer0Bias[:], mlpLayer0Weights[:], 25, 32, false, layerOut[:], features[:])
	mlpGRU(mlpLayer1Bias[:], mlpLayer1Weights[:], mlpLayer1RecurWeights[:], 32, 24, t.rnnState[:], layerOut[:])
	mlpDense(mlpLayer2Bias[:], mlpLayer2Weights[:], 24, 2, true, frameProbs[:], t.rnnState[:])

	info.ActivityProbability = frameProbs[1]
	info.MusicProb = frameProbs[0]
	info.Bandwidth = bandwidth
	t.prevBandwidth = bandwidth
	info.Noisiness = frameNoisiness
	info.Valid = true
}

func abs32(x float32) float32 {
	if x < 0 {
		return -x
	}
	return x
}

// run is run_analysis for float input (analysis_pcm = pcm, c1 = 0,
// c2 = -2).
func (t *tonalityAnalysis) run(pcm []float32, analysisFrameSize, frameSize, c, fs, lsbDepth int, out *celt.AnalysisInfo) {
	analysisFrameSize -= analysisFrameSize & 1
	if pcm != nil {
		analysisFrameSize = min((anDetectSize-5)*fs/50, analysisFrameSize)
		pcmLen := analysisFrameSize - t.analysisOffset
		offset := t.analysisOffset
		for pcmLen > 0 {
			t.analyze(pcm, min(fs/50, pcmLen), offset, c, lsbDepth)
			offset += fs / 50
			pcmLen -= fs / 50
		}
		t.analysisOffset = analysisFrameSize
		t.analysisOffset -= frameSize
	}
	t.getInfo(out, frameSize)
}

// tansigApprox, sigmoidApprox, mlpDense and mlpGRU are src/mlp.c.
func tansigApprox(x float32) float32 {
	const (
		n0 = 952.52801514
		n1 = 96.39235687
		n2 = 0.60863042
		d0 = 952.72399902
		d1 = 413.36801147
		d2 = 11.88600922
	)
	x2 := x * x
	num := (n2*x2+n1)*x2 + n0
	den := (d2*x2+d1)*x2 + d0
	num = num * x / den
	return max32(-1, min32(1, num))
}

func sigmoidApprox(x float32) float32 {
	return .5 + .5*tansigApprox(.5*x)
}

func gemmAccum(out []float32, weights []int8, rows, cols, colStride int, x []float32) {
	for i := 0; i < rows; i++ {
		for j := 0; j < cols; j++ {
			out[i] += float32(weights[j*colStride+i]) * x[j]
		}
	}
}

func mlpDense(bias, weights []int8, nIn, nOut int, sigmoid bool, output, input []float32) {
	for i := 0; i < nOut; i++ {
		output[i] = float32(bias[i])
	}
	gemmAccum(output, weights, nOut, nIn, nOut, input)
	for i := 0; i < nOut; i++ {
		output[i] *= anWeightsScale
	}
	for i := 0; i < nOut; i++ {
		if sigmoid {
			output[i] = sigmoidApprox(output[i])
		} else {
			output[i] = tansigApprox(output[i])
		}
	}
}

func mlpGRU(bias, inW, recW []int8, nIn, n int, state, input []float32) {
	var tmp, z, r, h [anMaxNeurons]float32
	stride := 3 * n
	for i := 0; i < n; i++ {
		z[i] = float32(bias[i])
	}
	gemmAccum(z[:], inW, n, nIn, stride, input)
	gemmAccum(z[:], recW, n, n, stride, state)
	for i := 0; i < n; i++ {
		z[i] = sigmoidApprox(anWeightsScale * z[i])
	}
	for i := 0; i < n; i++ {
		r[i] = float32(bias[n+i])
	}
	gemmAccum(r[:], inW[n:], n, nIn, stride, input)
	gemmAccum(r[:], recW[n:], n, n, stride, state)
	for i := 0; i < n; i++ {
		r[i] = sigmoidApprox(anWeightsScale * r[i])
	}
	for i := 0; i < n; i++ {
		h[i] = float32(bias[2*n+i])
	}
	for i := 0; i < n; i++ {
		tmp[i] = state[i] * r[i]
	}
	gemmAccum(h[:], inW[2*n:], n, nIn, stride, input)
	gemmAccum(h[:], recW[2*n:], n, n, stride, tmp[:])
	for i := 0; i < n; i++ {
		h[i] = z[i]*state[i] + (1-z[i])*tansigApprox(anWeightsScale*h[i])
	}
	copy(state[:n], h[:n])
}

var anDCTTable = [128]float32{
	0.250000, 0.250000, 0.250000, 0.250000, 0.250000, 0.250000, 0.250000, 0.250000,
	0.250000, 0.250000, 0.250000, 0.250000, 0.250000, 0.250000, 0.250000, 0.250000,
	0.351851, 0.338330, 0.311806, 0.273300, 0.224292, 0.166664, 0.102631, 0.034654,
	-0.034654, -0.102631, -0.166664, -0.224292, -0.273300, -0.311806, -0.338330, -0.351851,
	0.346760, 0.293969, 0.196424, 0.068975, -0.068975, -0.196424, -0.293969, -0.346760,
	-0.346760, -0.293969, -0.196424, -0.068975, 0.068975, 0.196424, 0.293969, 0.346760,
	0.338330, 0.224292, 0.034654, -0.166664, -0.311806, -0.351851, -0.273300, -0.102631,
	0.102631, 0.273300, 0.351851, 0.311806, 0.166664, -0.034654, -0.224292, -0.338330,
	0.326641, 0.135299, -0.135299, -0.326641, -0.326641, -0.135299, 0.135299, 0.326641,
	0.326641, 0.135299, -0.135299, -0.326641, -0.326641, -0.135299, 0.135299, 0.326641,
	0.311806, 0.034654, -0.273300, -0.338330, -0.102631, 0.224292, 0.351851, 0.166664,
	-0.166664, -0.351851, -0.224292, 0.102631, 0.338330, 0.273300, -0.034654, -0.311806,
	0.293969, -0.068975, -0.346760, -0.196424, 0.196424, 0.346760, 0.068975, -0.293969,
	-0.293969, 0.068975, 0.346760, 0.196424, -0.196424, -0.346760, -0.068975, 0.293969,
	0.273300, -0.166664, -0.338330, 0.034654, 0.351851, 0.102631, -0.311806, -0.224292,
	0.224292, 0.311806, -0.102631, -0.351851, -0.034654, 0.338330, 0.166664, -0.273300,
}

var anWindow = [240]float32{
	0.000043, 0.000171, 0.000385, 0.000685, 0.001071, 0.001541, 0.002098, 0.002739,
	0.003466, 0.004278, 0.005174, 0.006156, 0.007222, 0.008373, 0.009607, 0.010926,
	0.012329, 0.013815, 0.015385, 0.017037, 0.018772, 0.020590, 0.022490, 0.024472,
	0.026535, 0.028679, 0.030904, 0.033210, 0.035595, 0.038060, 0.040604, 0.043227,
	0.045928, 0.048707, 0.051564, 0.054497, 0.057506, 0.060591, 0.063752, 0.066987,
	0.070297, 0.073680, 0.077136, 0.080665, 0.084265, 0.087937, 0.091679, 0.095492,
	0.099373, 0.103323, 0.107342, 0.111427, 0.115579, 0.119797, 0.124080, 0.128428,
	0.132839, 0.137313, 0.141849, 0.146447, 0.151105, 0.155823, 0.160600, 0.165435,
	0.170327, 0.175276, 0.180280, 0.185340, 0.190453, 0.195619, 0.200838, 0.206107,
	0.211427, 0.216797, 0.222215, 0.227680, 0.233193, 0.238751, 0.244353, 0.250000,
	0.255689, 0.261421, 0.267193, 0.273005, 0.278856, 0.284744, 0.290670, 0.296632,
	0.302628, 0.308658, 0.314721, 0.320816, 0.326941, 0.333097, 0.339280, 0.345492,
	0.351729, 0.357992, 0.364280, 0.370590, 0.376923, 0.383277, 0.389651, 0.396044,
	0.402455, 0.408882, 0.415325, 0.421783, 0.428254, 0.434737, 0.441231, 0.447736,
	0.454249, 0.460770, 0.467298, 0.473832, 0.480370, 0.486912, 0.493455, 0.500000,
	0.506545, 0.513088, 0.519630, 0.526168, 0.532702, 0.539230, 0.545751, 0.552264,
	0.558769, 0.565263, 0.571746, 0.578217, 0.584675, 0.591118, 0.597545, 0.603956,
	0.610349, 0.616723, 0.623077, 0.629410, 0.635720, 0.642008, 0.648271, 0.654508,
	0.660720, 0.666903, 0.673059, 0.679184, 0.685279, 0.691342, 0.697372, 0.703368,
	0.709330, 0.715256, 0.721144, 0.726995, 0.732807, 0.738579, 0.744311, 0.750000,
	0.755647, 0.761249, 0.766807, 0.772320, 0.777785, 0.783203, 0.788573, 0.793893,
	0.799162, 0.804381, 0.809547, 0.814660, 0.819720, 0.824724, 0.829673, 0.834565,
	0.839400, 0.844177, 0.848895, 0.853553, 0.858151, 0.862687, 0.867161, 0.871572,
	0.875920, 0.880203, 0.884421, 0.888573, 0.892658, 0.896677, 0.900627, 0.904508,
	0.908321, 0.912063, 0.915735, 0.919335, 0.922864, 0.926320, 0.929703, 0.933013,
	0.936248, 0.939409, 0.942494, 0.945503, 0.948436, 0.951293, 0.954072, 0.956773,
	0.959396, 0.961940, 0.964405, 0.966790, 0.969096, 0.971321, 0.973465, 0.975528,
	0.977510, 0.979410, 0.981228, 0.982963, 0.984615, 0.986185, 0.987671, 0.989074,
	0.990393, 0.991627, 0.992778, 0.993844, 0.994826, 0.995722, 0.996534, 0.997261,
	0.997902, 0.998459, 0.998929, 0.999315, 0.999615, 0.999829, 0.999957, 1.000000,
}
