// Copyright (c) 2010-2011 Xiph.Org Foundation, Skype Limited
// Written by Jean-Marc Valin and Koen Vos
// Go port co-authored by Claude Opus 5.5 (Anthropic) for Ombrine
//
// Ported from libopus src/opus_encoder.c (float build, without DRED and
// surround energy masking); BSD-3-Clause, see doc.go.

package opus

import (
	"math"

	"browser/media/codec/audio/opus/internal/celt"
	"browser/media/codec/audio/opus/internal/ec"
	"browser/media/codec/audio/opus/internal/silk"
)

// Encoder applications (OPUS_APPLICATION_*).
const (
	ApplicationVoIP               = 2048
	ApplicationAudio              = 2049
	ApplicationRestrictedLowDelay = 2051
)

// Encoder control values.
const (
	Auto        = -1000 // OPUS_AUTO
	BitrateMax  = -1    // OPUS_BITRATE_MAX
	SignalVoice = 3001  // OPUS_SIGNAL_VOICE
	SignalMusic = 3002  // OPUS_SIGNAL_MUSIC
)

const (
	maxEncoderBuffer   = 480
	pseudoSNRThreshold = 316.23
	vadNoDecision      = -1
	nbSpeechBeforeDTX  = 10
	maxConsecutiveDTX  = 20
	hpMinCutoffHz      = 60
	maxEncFrame        = 5760        // 120 ms at 48 kHz
	maxSILKFrame       = 2880        // 60 ms at 48 kHz
	maxDelayComp       = 48000 / 250 // 4 ms
	maxPacketBytes     = 6*1276 + 12 // 120 ms as 6 x 20 ms frames
)

var (
	monoVoiceBandwidthThresholds   = [8]int{9000, 700, 9000, 700, 13500, 1000, 14000, 2000}
	monoMusicBandwidthThresholds   = [8]int{9000, 700, 9000, 700, 11000, 1000, 12000, 2000}
	stereoVoiceBandwidthThresholds = [8]int{9000, 700, 9000, 700, 13500, 1000, 14000, 2000}
	stereoMusicBandwidthThresholds = [8]int{9000, 700, 9000, 700, 11000, 1000, 12000, 2000}
	modeThresholds                 = [2][2]int{{64000, 10000}, {44000, 10000}}
	fecThresholds                  = [10]int{12000, 1000, 14000, 1000, 16000, 1000, 20000, 1000, 22000, 1000}
)

const (
	stereoVoiceThreshold = 19000
	stereoMusicThreshold = 17000
)

type stereoWidthState struct {
	xx, xy, yy    float32
	smoothedWidth float32
	maxFollower   float32
}

// StreamEncoder is an Opus encoder for one stream (OpusEncoder), the
// counterpart of StreamDecoder. It takes float32 PCM in [-1, 1] and is
// used by one goroutine at a time; steady-state encoding does not
// allocate.
type StreamEncoder struct {
	celtEnc  *celt.Encoder
	silkEnc  silk.Encoder
	silkMode silk.EncControl

	application       int
	channels          int
	delayCompensation int
	forceChannels     int
	signalType        int
	userBandwidth     int
	maxBandwidth      int
	userForcedMode    int
	voiceRatio        int
	fs                int
	useVBR            bool
	vbrConstraint     bool
	bitrateBps        int
	userBitrateBps    int
	lsbDepth          int
	encoderBuffer     int
	useDTX            bool
	fecConfig         int
	analysis          tonalityAnalysis

	// Fields below are cleared by Reset (OPUS_ENCODER_RESET_START).
	streamChannels       int
	hybridStereoWidthQ14 int
	variableHPSmth2Q15   int32
	prevHBGain           float32
	hpMem                [4]float32
	mode                 int
	prevMode             int
	prevChannels         int
	prevFramesize        int
	bandwidth            int
	autoBandwidth        int
	silkBWSwitch         bool
	first                bool
	widthMem             stereoWidthState
	delayBuffer          [maxEncoderBuffer * 2]float32
	detectedBandwidth    int
	nbNoActivityMsQ1     int
	peakSignalEnergy     float32
	nonfinalFrame        bool
	rangeFinal           uint32

	// Working memory.
	enc        ec.Encoder
	pcmBuf     [2 * (maxSILKFrame + maxDelayComp)]float32
	pcmSILK    [2 * maxSILKFrame]int16
	tmpPrefill [2 * 120]float32
	tmpData    [maxPacketBytes]byte
	padScratch [maxPacketBytes]byte
	frames     [maxFrames][]byte
	dummy      [2]byte
}

// NewStreamEncoder returns an encoder for fs Hz input (8000, 12000,
// 16000, 24000 or 48000) with 1 or 2 channels (opus_encoder_create).
func NewStreamEncoder(fs, channels, application int) (*StreamEncoder, error) {
	if (fs != 48000 && fs != 24000 && fs != 16000 && fs != 12000 && fs != 8000) ||
		(channels != 1 && channels != 2) ||
		(application != ApplicationVoIP && application != ApplicationAudio &&
			application != ApplicationRestrictedLowDelay) {
		return nil, ErrBadArg
	}
	st := &StreamEncoder{}
	st.streamChannels = channels
	st.channels = channels
	st.fs = fs
	if err := st.silkEnc.Init(&st.silkMode); err != nil {
		return nil, ErrInternal
	}
	m := &st.silkMode
	m.NChannelsAPI = channels
	m.NChannelsInternal = channels
	m.APISampleRate = fs
	m.MaxInternalSampleRate = 16000
	m.MinInternalSampleRate = 8000
	m.DesiredInternalSampleRate = 16000
	m.PayloadSizeMs = 20
	m.BitRate = 25000
	m.PacketLossPercentage = 0
	m.Complexity = 9
	m.UseInBandFEC = false
	m.UseDTX = false
	m.UseCBR = false
	m.ReducedDependency = false

	ce, err := celt.NewEncoder(fs, channels)
	if err != nil {
		return nil, ErrInternal
	}
	st.celtEnc = ce
	ce.SetComplexity(m.Complexity)

	st.useVBR = true
	st.vbrConstraint = true
	st.userBitrateBps = Auto
	st.bitrateBps = 3000 + fs*channels
	st.application = application
	st.signalType = Auto
	st.userBandwidth = Auto
	st.maxBandwidth = BandwidthFull
	st.forceChannels = Auto
	st.userForcedMode = Auto
	st.voiceRatio = -1
	st.encoderBuffer = fs / 100
	st.lsbDepth = 24
	st.delayCompensation = fs / 250
	st.hybridStereoWidthQ14 = 1 << 14
	st.prevHBGain = 1
	st.variableHPSmth2Q15 = silkLin2log(hpMinCutoffHz) << 8
	st.first = true
	st.mode = modeHybrid
	st.bandwidth = BandwidthFull
	st.analysis.init(fs)
	st.analysis.application = application
	return st, nil
}

// Reset is OPUS_RESET_STATE.
func (st *StreamEncoder) Reset() {
	st.analysis.reset()
	st.streamChannels = 0
	st.hybridStereoWidthQ14 = 0
	st.variableHPSmth2Q15 = 0
	st.prevHBGain = 0
	st.hpMem = [4]float32{}
	st.mode, st.prevMode, st.prevChannels, st.prevFramesize = 0, 0, 0, 0
	st.bandwidth, st.autoBandwidth = 0, 0
	st.silkBWSwitch = false
	st.widthMem = stereoWidthState{}
	st.delayBuffer = [maxEncoderBuffer * 2]float32{}
	st.detectedBandwidth = 0
	st.nbNoActivityMsQ1 = 0
	st.peakSignalEnergy = 0
	st.nonfinalFrame = false
	st.rangeFinal = 0
	st.celtEnc.Reset()
	var dummy silk.EncControl
	st.silkEnc.Init(&dummy)
	st.streamChannels = st.channels
	st.hybridStereoWidthQ14 = 1 << 14
	st.prevHBGain = 1
	st.first = true
	st.mode = modeHybrid
	st.bandwidth = BandwidthFull
	st.variableHPSmth2Q15 = silkLin2log(hpMinCutoffHz) << 8
}

// SetBitrate is OPUS_SET_BITRATE: bits/s, Auto or BitrateMax.
func (st *StreamEncoder) SetBitrate(v int) error {
	if v != Auto && v != BitrateMax {
		if v <= 0 {
			return ErrBadArg
		}
		v = max(500, min(v, 300000*st.channels))
	}
	st.userBitrateBps = v
	return nil
}

// Bitrate is OPUS_GET_BITRATE.
func (st *StreamEncoder) Bitrate() int {
	return st.userBitrateToBitrate(st.prevFramesize, 1276)
}

// SetForceChannels is OPUS_SET_FORCE_CHANNELS (1, 2 or Auto).
func (st *StreamEncoder) SetForceChannels(v int) error {
	if (v < 1 || v > st.channels) && v != Auto {
		return ErrBadArg
	}
	st.forceChannels = v
	return nil
}

func bandwidthMaxRate(bw int) int {
	switch bw {
	case BandwidthNarrow:
		return 8000
	case BandwidthMedium:
		return 12000
	}
	return 16000
}

// SetMaxBandwidth is OPUS_SET_MAX_BANDWIDTH.
func (st *StreamEncoder) SetMaxBandwidth(v int) error {
	if v < BandwidthNarrow || v > BandwidthFull {
		return ErrBadArg
	}
	st.maxBandwidth = v
	st.silkMode.MaxInternalSampleRate = bandwidthMaxRate(v)
	return nil
}

// SetBandwidth is OPUS_SET_BANDWIDTH (a Bandwidth* value or Auto).
func (st *StreamEncoder) SetBandwidth(v int) error {
	if (v < BandwidthNarrow || v > BandwidthFull) && v != Auto {
		return ErrBadArg
	}
	st.userBandwidth = v
	st.silkMode.MaxInternalSampleRate = bandwidthMaxRate(v)
	return nil
}

// Bandwidth is OPUS_GET_BANDWIDTH.
func (st *StreamEncoder) Bandwidth() int { return st.bandwidth }

// SetDTX is OPUS_SET_DTX.
func (st *StreamEncoder) SetDTX(v bool) { st.useDTX = v }

// SetComplexity is OPUS_SET_COMPLEXITY (0..10).
func (st *StreamEncoder) SetComplexity(v int) error {
	if v < 0 || v > 10 {
		return ErrBadArg
	}
	st.silkMode.Complexity = v
	st.celtEnc.SetComplexity(v)
	return nil
}

// SetInbandFEC is OPUS_SET_INBAND_FEC (0 off, 1 on, 2 on unless music).
func (st *StreamEncoder) SetInbandFEC(v int) error {
	if v < 0 || v > 2 {
		return ErrBadArg
	}
	st.fecConfig = v
	st.silkMode.UseInBandFEC = v != 0
	return nil
}

// SetPacketLossPerc is OPUS_SET_PACKET_LOSS_PERC (0..100).
func (st *StreamEncoder) SetPacketLossPerc(v int) error {
	if v < 0 || v > 100 {
		return ErrBadArg
	}
	st.silkMode.PacketLossPercentage = v
	st.celtEnc.SetPacketLossPerc(v)
	return nil
}

// SetVBR is OPUS_SET_VBR.
func (st *StreamEncoder) SetVBR(v bool) {
	st.useVBR = v
	st.silkMode.UseCBR = !v
}

// SetVBRConstraint is OPUS_SET_VBR_CONSTRAINT.
func (st *StreamEncoder) SetVBRConstraint(v bool) { st.vbrConstraint = v }

// SetSignal is OPUS_SET_SIGNAL (SignalVoice, SignalMusic or Auto).
func (st *StreamEncoder) SetSignal(v int) error {
	if v != Auto && v != SignalVoice && v != SignalMusic {
		return ErrBadArg
	}
	st.signalType = v
	return nil
}

// SetLSBDepth is OPUS_SET_LSB_DEPTH (8..24).
func (st *StreamEncoder) SetLSBDepth(v int) error {
	if v < 8 || v > 24 {
		return ErrBadArg
	}
	st.lsbDepth = v
	return nil
}

// SetPredictionDisabled is OPUS_SET_PREDICTION_DISABLED.
func (st *StreamEncoder) SetPredictionDisabled(v bool) { st.silkMode.ReducedDependency = v }

// SetPhaseInversionDisabled is OPUS_SET_PHASE_INVERSION_DISABLED.
func (st *StreamEncoder) SetPhaseInversionDisabled(v bool) { st.celtEnc.SetPhaseInversionDisabled(v) }

// SetForceMode is OPUS_SET_FORCE_MODE (modeSILK, modeHybrid, modeCELT or
// Auto); for testing.
func (st *StreamEncoder) SetForceMode(v int) error {
	if (v < modeSILK || v > modeCELT) && v != Auto {
		return ErrBadArg
	}
	st.userForcedMode = v
	return nil
}

// Lookahead is OPUS_GET_LOOKAHEAD in samples at the input rate.
func (st *StreamEncoder) Lookahead() int {
	v := st.fs / 400
	if st.application != ApplicationRestrictedLowDelay {
		v += st.delayCompensation
	}
	return v
}

// SampleRate is OPUS_GET_SAMPLE_RATE.
func (st *StreamEncoder) SampleRate() int { return st.fs }

// Channels returns the input channel count.
func (st *StreamEncoder) Channels() int { return st.channels }

// FinalRange is OPUS_GET_FINAL_RANGE for the last packet.
func (st *StreamEncoder) FinalRange() uint32 { return st.rangeFinal }

// InDTX is OPUS_GET_IN_DTX.
func (st *StreamEncoder) InDTX() bool {
	if st.silkMode.UseDTX && (st.prevMode == modeSILK || st.prevMode == modeHybrid) {
		return st.silkEnc.InDTX()
	}
	if st.useDTX {
		return st.nbNoActivityMsQ1 >= nbSpeechBeforeDTX*20*2
	}
	return false
}

func genTOC(mode, framerate, bandwidth, channels int) byte {
	period := 0
	for framerate < 400 {
		framerate <<= 1
		period++
	}
	var toc int
	switch mode {
	case modeSILK:
		toc = (bandwidth - BandwidthNarrow) << 5
		toc |= (period - 2) << 3
	case modeCELT:
		tmp := max(0, bandwidth-BandwidthMedium)
		toc = 0x80
		toc |= tmp << 5
		toc |= period << 3
	default:
		toc = 0x60
		toc |= (bandwidth - BandwidthSuperWide) << 4
		toc |= (period - 2) << 3
	}
	if channels == 2 {
		toc |= 4
	}
	return byte(toc)
}

// silkBiquadFloat is silk_biquad_float (direct form II transposed).
func silkBiquadFloat(in []float32, bQ28 *[3]int32, aQ28 *[2]int32, s []float32, out []float32, length, stride int) {
	const sc = float32(1.0 / (1 << 28))
	a0 := float32(aQ28[0]) * sc
	a1 := float32(aQ28[1]) * sc
	b0 := float32(bQ28[0]) * sc
	b1 := float32(bQ28[1]) * sc
	b2 := float32(bQ28[2]) * sc
	for k := 0; k < length; k++ {
		inval := in[k*stride]
		vout := s[0] + b0*inval
		s[0] = s[1] - vout*a0 + b1*inval
		s[1] = -vout*a1 + b2*inval + 1e-30
		out[k*stride] = vout
	}
}

// hpFcQ19Coef is SILK_FIX_CONST(1.5*3.14159/1000, 19), evaluated in
// double precision as the C macro is.
var hpFcQ19Coef = func() int32 {
	c := 1.5 * 3.14159 / 1000
	return int32(c*(1<<19) + 0.5)
}()

func hpCutoff(in []float32, cutoffHz int32, out []float32, hpMem []float32, length, channels, fs int) {
	var bQ28 [3]int32
	var aQ28 [2]int32
	fcQ19 := smulbb(hpFcQ19Coef, cutoffHz) / int32(fs/1000)
	rQ28 := int32(1<<28) - 471*fcQ19
	bQ28[0] = rQ28
	bQ28[1] = (-rQ28) << 1
	bQ28[2] = rQ28
	rQ22 := rQ28 >> 6
	aQ28[0] = smulww(rQ22, smulww(fcQ19, fcQ19)-(2<<22))
	aQ28[1] = smulww(rQ22, rQ22)
	silkBiquadFloat(in, &bQ28, &aQ28, hpMem[0:2], out, length, channels)
	if channels == 2 {
		silkBiquadFloat(in[1:], &bQ28, &aQ28, hpMem[2:4], out[1:], length, channels)
	}
}

func dcReject(in []float32, cutoffHz int, out []float32, hpMem []float32, length, channels, fs int) {
	coef := 6.3 * float32(cutoffHz) / float32(fs)
	coef2 := 1 - coef
	if channels == 2 {
		m0, m2 := hpMem[0], hpMem[2]
		for i := 0; i < length; i++ {
			x0 := in[2*i]
			x1 := in[2*i+1]
			out0 := x0 - m0
			out1 := x1 - m2
			m0 = coef*x0 + 1e-30 + coef2*m0
			m2 = coef*x1 + 1e-30 + coef2*m2
			out[2*i] = out0
			out[2*i+1] = out1
		}
		hpMem[0], hpMem[2] = m0, m2
	} else {
		m0 := hpMem[0]
		for i := 0; i < length; i++ {
			x := in[i]
			y := x - m0
			m0 = coef*x + 1e-30 + coef2*m0
			out[i] = y
		}
		hpMem[0] = m0
	}
}

func stereoFade(in, out []float32, g1, g2 float32, overlap48, frameSize, channels int, window []float32, fs int) {
	inc := 48000 / fs
	ov := overlap48 / inc
	g1 = 1 - g1
	g2 = 1 - g2
	i := 0
	for ; i < ov; i++ {
		w := window[i*inc] * window[i*inc]
		g := w*g2 + (1-w)*g1
		diff := .5 * (in[i*channels] - in[i*channels+1])
		diff = g * diff
		out[i*channels] -= diff
		out[i*channels+1] += diff
	}
	for ; i < frameSize; i++ {
		diff := .5 * (in[i*channels] - in[i*channels+1])
		diff = g2 * diff
		out[i*channels] -= diff
		out[i*channels+1] += diff
	}
}

func gainFade(in, out []float32, g1, g2 float32, overlap48, frameSize, channels int, window []float32, fs int) {
	inc := 48000 / fs
	ov := overlap48 / inc
	if channels == 1 {
		for i := 0; i < ov; i++ {
			w := window[i*inc] * window[i*inc]
			g := w*g2 + (1-w)*g1
			out[i] = g * in[i]
		}
	} else {
		for i := 0; i < ov; i++ {
			w := window[i*inc] * window[i*inc]
			g := w*g2 + (1-w)*g1
			out[i*2] = g * in[i*2]
			out[i*2+1] = g * in[i*2+1]
		}
	}
	for c := 0; c < channels; c++ {
		for i := ov; i < frameSize; i++ {
			out[i*channels+c] = g2 * in[i*channels+c]
		}
	}
}

func (st *StreamEncoder) userBitrateToBitrate(frameSize, maxDataBytes int) int {
	if frameSize == 0 {
		frameSize = st.fs / 400
	}
	switch st.userBitrateBps {
	case Auto:
		return 60*st.fs/frameSize + st.fs*st.channels
	case BitrateMax:
		return maxDataBytes * 8 * st.fs / frameSize
	}
	return st.userBitrateBps
}

// frameSizeSelect is frame_size_select with OPUS_FRAMESIZE_ARG.
func frameSizeSelect(frameSize, fs int) int {
	if frameSize < fs/400 {
		return -1
	}
	n := frameSize
	if 400*n != fs && 200*n != fs && 100*n != fs && 50*n != fs && 25*n != fs &&
		50*n != 3*fs && 50*n != 4*fs && 50*n != 5*fs && 50*n != 6*fs {
		return -1
	}
	return n
}

func computeStereoWidth(pcm []float32, frameSize, fs int, mem *stereoWidthState) float32 {
	frameRate := fs / frameSize
	shortAlpha := 1 - 25/float32(max(50, frameRate))
	var xx, xy, yy float32
	for i := 0; i < frameSize-3; i += 4 {
		var pxx, pxy, pyy float32
		for k := 0; k < 4; k++ {
			x := pcm[2*i+2*k]
			y := pcm[2*i+2*k+1]
			if k == 0 {
				pxx = x * x
				pxy = x * y
				pyy = y * y
			} else {
				pxx += x * x
				pxy += x * y
				pyy += y * y
			}
		}
		xx += pxx
		xy += pxy
		yy += pyy
	}
	if !(xx < 1e9) || xx != xx || !(yy < 1e9) || yy != yy {
		xx, xy, yy = 0, 0, 0
	}
	mem.xx += shortAlpha * (xx - mem.xx)
	mem.xy += shortAlpha * (xy - mem.xy)
	mem.yy += shortAlpha * (yy - mem.yy)
	mem.xx = max32(0, mem.xx)
	mem.xy = max32(0, mem.xy)
	mem.yy = max32(0, mem.yy)
	if max32(mem.xx, mem.yy) > 8e-4 {
		sqrtXX := float32(math.Sqrt(float64(mem.xx)))
		sqrtYY := float32(math.Sqrt(float64(mem.yy)))
		qrrtXX := float32(math.Sqrt(float64(sqrtXX)))
		qrrtYY := float32(math.Sqrt(float64(sqrtYY)))
		mem.xy = min32(mem.xy, sqrtXX*sqrtYY)
		corr := mem.xy / (1e-15 + sqrtXX*sqrtYY)
		ldiff := abs32(qrrtXX-qrrtYY) / (1e-15 + qrrtXX + qrrtYY)
		width := float32(math.Sqrt(float64(1-corr*corr))) * ldiff
		mem.smoothedWidth += (width - mem.smoothedWidth) / float32(frameRate)
		mem.maxFollower = max32(mem.maxFollower-.02/float32(frameRate), mem.smoothedWidth)
	}
	return min32(1, 20*mem.maxFollower)
}

func decideFEC(useInBandFEC bool, lossPerc int, lastFEC bool, mode int, bandwidth *int, rate int) bool {
	if !useInBandFEC || lossPerc == 0 || mode == modeCELT {
		return false
	}
	orig := *bandwidth
	for {
		thres := fecThresholds[2*(*bandwidth-BandwidthNarrow)]
		hyst := fecThresholds[2*(*bandwidth-BandwidthNarrow)+1]
		if lastFEC {
			thres -= hyst
		} else {
			thres += hyst
		}
		thres = int(smulwb(int32(thres*(125-min(lossPerc, 25))), 655))
		if rate > thres {
			return true
		} else if lossPerc <= 5 {
			return false
		} else if *bandwidth > BandwidthNarrow {
			*bandwidth--
		} else {
			break
		}
	}
	*bandwidth = orig
	return false
}

var silkRateTable = [7][5]int{
	{0, 0, 0, 0, 0},
	{12000, 10000, 10000, 11000, 11000},
	{16000, 13500, 13500, 15000, 15000},
	{20000, 16000, 16000, 18000, 18000},
	{24000, 18000, 18000, 21000, 21000},
	{32000, 22000, 22000, 28000, 28000},
	{64000, 38000, 38000, 50000, 50000},
}

func computeSILKRateForHybrid(rate, bandwidth int, frame20ms, vbr, fec bool, channels int) int {
	rate /= channels
	entry := 1 + b2i(frame20ms) + 2*b2i(fec)
	n := len(silkRateTable)
	i := 1
	for ; i < n; i++ {
		if silkRateTable[i][0] > rate {
			break
		}
	}
	var silkRate int
	if i == n {
		silkRate = silkRateTable[i-1][entry]
		silkRate += (rate - silkRateTable[i-1][0]) / 2
	} else {
		lo, hi := silkRateTable[i-1][entry], silkRateTable[i][entry]
		x0, x1 := silkRateTable[i-1][0], silkRateTable[i][0]
		silkRate = (lo*(x1-rate) + hi*(rate-x0)) / (x1 - x0)
	}
	if !vbr {
		silkRate += 100
	}
	if bandwidth == BandwidthSuperWide {
		silkRate += 300
	}
	silkRate *= channels
	if channels == 2 && rate >= 12000 {
		silkRate -= 1000
	}
	return silkRate
}

func computeEquivRate(bitrate, channels, frameRate int, vbr bool, mode, complexity, loss int) int {
	equiv := bitrate
	if frameRate > 50 {
		equiv -= (40*channels + 20) * (frameRate - 50)
	}
	if !vbr {
		equiv -= equiv / 12
	}
	equiv = equiv * (90 + complexity) / 100
	switch mode {
	case modeSILK, modeHybrid:
		if complexity < 2 {
			equiv = equiv * 4 / 5
		}
		equiv -= equiv * loss / (6*loss + 10)
	case modeCELT:
		if complexity < 5 {
			equiv = equiv * 9 / 10
		}
	default:
		equiv -= equiv * loss / (12*loss + 20)
	}
	return equiv
}

func computeFrameEnergy(pcm []float32, frameSize, channels int) float32 {
	n := frameSize * channels
	var s float32
	for _, v := range pcm[:n] {
		s += v * v
	}
	return s / float32(n)
}

func decideDTXMode(activity int, nbNoActivityMsQ1 *int, frameSizeMsQ1 int) bool {
	if activity == 0 {
		*nbNoActivityMsQ1 += frameSizeMsQ1
		if *nbNoActivityMsQ1 > nbSpeechBeforeDTX*20*2 {
			if *nbNoActivityMsQ1 <= (nbSpeechBeforeDTX+maxConsecutiveDTX)*20*2 {
				return true
			}
			*nbNoActivityMsQ1 = nbSpeechBeforeDTX * 20 * 2
		}
	} else {
		*nbNoActivityMsQ1 = 0
	}
	return false
}

func computeRedundancyBytes(maxDataBytes, bitrateBps, frameRate, channels int) int {
	baseBits := 40*channels + 20
	redundancyRate := bitrateBps + baseBits*(200-frameRate)
	redundancyRate = 3 * redundancyRate / 2
	redundancyBytes := redundancyRate / 1600
	availableBits := maxDataBytes*8 - 2*baseBits
	cap := (availableBits*240/(240+48000/frameRate) + baseBits) / 8
	redundancyBytes = min(redundancyBytes, cap)
	if redundancyBytes > 4+8*channels {
		return min(257, redundancyBytes)
	}
	return 0
}

// floatToInt16 is FLOAT2INT16.
func floatToInt16(x float32) int16 {
	x *= 32768
	if !(x > -32768) {
		x = -32768
	}
	if !(x < 32767) {
		x = 32767
	}
	return int16(math.RoundToEven(float64(x)))
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Encode encodes one frame of interleaved float32 PCM (frameSize samples
// per channel: 2.5, 5, 10, 20, 40, 60, 80, 100 or 120 ms) into data and
// returns the packet length (opus_encode_float). A 1-byte packet is a DTX
// frame that need not be sent.
func (st *StreamEncoder) Encode(pcm []float32, frameSize int, data []byte) (int, error) {
	if frameSizeSelect(frameSize, st.fs) <= 0 || len(pcm) < frameSize*st.channels {
		return 0, ErrBadArg
	}
	return st.encodeNative(pcm, frameSize, data, len(data), 24, frameSize)
}

func (st *StreamEncoder) encodeNative(pcm []float32, frameSize int, data []byte, outDataBytes, lsbDepth, analysisFrameSize int) (int, error) {
	outDataBytes = min(outDataBytes, maxPacketBytes)
	maxDataBytes := min(1276, outDataBytes)
	st.rangeFinal = 0
	if frameSize <= 0 || maxDataBytes <= 0 {
		return 0, ErrBadArg
	}
	if maxDataBytes == 1 && st.fs == frameSize*10 {
		return 0, ErrBufferTooSmall
	}
	ch := st.channels
	lsbDepth = min(lsbDepth, st.lsbDepth)

	var analysisInfo celt.AnalysisInfo
	readPosBak, readSubframeBak := -1, -1
	isSilence := false
	if st.silkMode.Complexity >= 7 && st.fs >= 16000 {
		isSilence = isDigitalSilence(pcm[:frameSize*ch], lsbDepth)
		readPosBak = st.analysis.readPos
		readSubframeBak = st.analysis.readSubframe
		st.analysis.run(pcm, analysisFrameSize, frameSize, ch, st.fs, lsbDepth, &analysisInfo)
		if !isSilence && analysisInfo.ActivityProbability > dtxActivityThres {
			if fe := computeFrameEnergy(pcm, frameSize, ch); !math.IsNaN(float64(fe)) && !math.IsInf(float64(fe), 0) {
				st.peakSignalEnergy = max32(0.999*st.peakSignalEnergy, fe)
			}
		}
	} else if st.analysis.initialized {
		st.analysis.reset()
	}

	if !isSilence {
		st.voiceRatio = -1
	}
	st.detectedBandwidth = 0
	if analysisInfo.Valid {
		if st.signalType == Auto {
			var prob float32
			switch st.prevMode {
			case 0:
				prob = analysisInfo.MusicProb
			case modeCELT:
				prob = analysisInfo.MusicProbMax
			default:
				prob = analysisInfo.MusicProbMin
			}
			st.voiceRatio = int(math.Floor(.5 + float64(100*(1-prob))))
		}
		switch ab := analysisInfo.Bandwidth; {
		case ab <= 12:
			st.detectedBandwidth = BandwidthNarrow
		case ab <= 14:
			st.detectedBandwidth = BandwidthMedium
		case ab <= 16:
			st.detectedBandwidth = BandwidthWide
		case ab <= 18:
			st.detectedBandwidth = BandwidthSuperWide
		default:
			st.detectedBandwidth = BandwidthFull
		}
	}

	var stereoWidth float32
	if ch == 2 && st.forceChannels != 1 {
		stereoWidth = computeStereoWidth(pcm, frameSize, st.fs, &st.widthMem)
	}
	st.bitrateBps = st.userBitrateToBitrate(frameSize, maxDataBytes)
	frameRate := st.fs / frameSize
	cbrBytes := -1
	if !st.useVBR {
		frameRate12 := 12 * st.fs / frameSize
		cbrBytes = min((12*st.bitrateBps/8+frameRate12/2)/frameRate12, maxDataBytes)
		st.bitrateBps = cbrBytes * frameRate12 * 8 / 12
		maxDataBytes = max(1, cbrBytes)
	}
	if maxDataBytes < 3 || st.bitrateBps < 3*frameRate*8 ||
		(frameRate < 50 && (maxDataBytes*frameRate < 300 || st.bitrateBps < 2400)) {
		return st.encodePLCFrame(data, frameRate, maxDataBytes, outDataBytes)
	}
	maxRate := frameRate * maxDataBytes * 8

	equivRate := computeEquivRate(st.bitrateBps, ch, st.fs/frameSize, st.useVBR, 0,
		st.silkMode.Complexity, st.silkMode.PacketLossPercentage)

	var voiceEst int
	switch {
	case st.signalType == SignalVoice:
		voiceEst = 127
	case st.signalType == SignalMusic:
		voiceEst = 0
	case st.voiceRatio >= 0:
		voiceEst = st.voiceRatio * 327 >> 8
		if st.application == ApplicationAudio {
			voiceEst = min(voiceEst, 115)
		}
	case st.application == ApplicationVoIP:
		voiceEst = 115
	default:
		voiceEst = 48
	}

	if st.forceChannels != Auto && ch == 2 {
		st.streamChannels = st.forceChannels
	} else if ch == 2 {
		th := stereoMusicThreshold + ((voiceEst * voiceEst * (stereoVoiceThreshold - stereoMusicThreshold)) >> 14)
		if st.streamChannels == 2 {
			th -= 1000
		} else {
			th += 1000
		}
		if equivRate > th {
			st.streamChannels = 2
		} else {
			st.streamChannels = 1
		}
	} else {
		st.streamChannels = ch
	}
	equivRate = computeEquivRate(st.bitrateBps, st.streamChannels, st.fs/frameSize, st.useVBR, 0,
		st.silkMode.Complexity, st.silkMode.PacketLossPercentage)

	st.silkMode.UseDTX = st.useDTX && !(analysisInfo.Valid || isSilence)

	if st.application == ApplicationRestrictedLowDelay {
		st.mode = modeCELT
	} else if st.userForcedMode == Auto {
		modeVoice := int(int32((1-stereoWidth)*float32(modeThresholds[0][0]) + stereoWidth*float32(modeThresholds[1][0])))
		modeMusic := int(int32((1-stereoWidth)*float32(modeThresholds[1][1]) + stereoWidth*float32(modeThresholds[1][1])))
		th := modeMusic + ((voiceEst * voiceEst * (modeVoice - modeMusic)) >> 14)
		if st.application == ApplicationVoIP {
			th += 8000
		}
		if st.prevMode == modeCELT {
			th -= 4000
		} else if st.prevMode > 0 {
			th += 4000
		}
		if equivRate >= th {
			st.mode = modeCELT
		} else {
			st.mode = modeSILK
		}
		if st.silkMode.UseInBandFEC && st.silkMode.PacketLossPercentage > (128-voiceEst)>>4 &&
			(st.fecConfig != 2 || voiceEst > 25) {
			st.mode = modeSILK
		}
		if st.silkMode.UseDTX && voiceEst > 100 {
			st.mode = modeSILK
		}
		lim := 6000
		if frameRate > 50 {
			lim = 9000
		}
		if maxDataBytes < lim*frameSize/(st.fs*8) {
			st.mode = modeCELT
		}
	} else {
		st.mode = st.userForcedMode
	}
	if st.mode != modeCELT && frameSize < st.fs/100 {
		st.mode = modeCELT
	}

	redundancy, celtToSilk, toCelt := false, false, false
	if st.prevMode > 0 &&
		((st.mode != modeCELT && st.prevMode == modeCELT) ||
			(st.mode == modeCELT && st.prevMode != modeCELT)) {
		redundancy = true
		celtToSilk = st.mode != modeCELT
		if !celtToSilk {
			if frameSize >= st.fs/100 {
				st.mode = st.prevMode
				toCelt = true
			} else {
				redundancy = false
			}
		}
	}

	if st.streamChannels == 1 && st.prevChannels == 2 && !st.silkMode.ToMono &&
		st.mode != modeCELT && st.prevMode != modeCELT {
		st.silkMode.ToMono = true
		st.streamChannels = 2
	} else {
		st.silkMode.ToMono = false
	}

	equivRate = computeEquivRate(st.bitrateBps, st.streamChannels, st.fs/frameSize, st.useVBR, st.mode,
		st.silkMode.Complexity, st.silkMode.PacketLossPercentage)

	prefill := 0
	if st.mode != modeCELT && st.prevMode == modeCELT {
		var dummy silk.EncControl
		st.silkEnc.Init(&dummy)
		prefill = 1
	}

	if st.mode == modeCELT || st.first || st.silkMode.AllowBandwidthSwitch {
		voiceT, musicT := &monoVoiceBandwidthThresholds, &monoMusicBandwidthThresholds
		if ch == 2 && st.forceChannels != 1 {
			voiceT, musicT = &stereoVoiceBandwidthThresholds, &stereoMusicBandwidthThresholds
		}
		var bwT [8]int
		for i := range bwT {
			bwT[i] = musicT[i] + ((voiceEst * voiceEst * (voiceT[i] - musicT[i])) >> 14)
		}
		bandwidth := BandwidthFull
		for {
			th := bwT[2*(bandwidth-BandwidthMedium)]
			hyst := bwT[2*(bandwidth-BandwidthMedium)+1]
			if !st.first {
				if st.autoBandwidth >= bandwidth {
					th -= hyst
				} else {
					th += hyst
				}
			}
			if equivRate >= th {
				break
			}
			bandwidth--
			if bandwidth <= BandwidthNarrow {
				break
			}
		}
		if bandwidth == BandwidthMedium {
			bandwidth = BandwidthWide
		}
		st.bandwidth = bandwidth
		st.autoBandwidth = bandwidth
		if !st.first && st.mode != modeCELT && !st.silkMode.InWBModeWithoutVariableLP && st.bandwidth > BandwidthWide {
			st.bandwidth = BandwidthWide
		}
	}
	if st.bandwidth > st.maxBandwidth {
		st.bandwidth = st.maxBandwidth
	}
	if st.userBandwidth != Auto {
		st.bandwidth = st.userBandwidth
	}
	if st.mode != modeCELT && maxRate < 15000 {
		st.bandwidth = min(st.bandwidth, BandwidthWide)
	}
	if st.fs <= 24000 && st.bandwidth > BandwidthSuperWide {
		st.bandwidth = BandwidthSuperWide
	}
	if st.fs <= 16000 && st.bandwidth > BandwidthWide {
		st.bandwidth = BandwidthWide
	}
	if st.fs <= 12000 && st.bandwidth > BandwidthMedium {
		st.bandwidth = BandwidthMedium
	}
	if st.fs <= 8000 && st.bandwidth > BandwidthNarrow {
		st.bandwidth = BandwidthNarrow
	}
	if st.detectedBandwidth != 0 && st.userBandwidth == Auto {
		var minBW int
		sc := st.streamChannels
		switch {
		case equivRate <= 18000*sc && st.mode == modeCELT:
			minBW = BandwidthNarrow
		case equivRate <= 24000*sc && st.mode == modeCELT:
			minBW = BandwidthMedium
		case equivRate <= 30000*sc:
			minBW = BandwidthWide
		case equivRate <= 44000*sc:
			minBW = BandwidthSuperWide
		default:
			minBW = BandwidthFull
		}
		st.detectedBandwidth = max(st.detectedBandwidth, minBW)
		st.bandwidth = min(st.bandwidth, st.detectedBandwidth)
	}
	st.silkMode.LBRRCoded = decideFEC(st.silkMode.UseInBandFEC, st.silkMode.PacketLossPercentage,
		st.silkMode.LBRRCoded, st.mode, &st.bandwidth, equivRate)
	st.celtEnc.SetLSBDepth(lsbDepth)
	if st.mode == modeCELT && st.bandwidth == BandwidthMedium {
		st.bandwidth = BandwidthWide
	}
	currBandwidth := st.bandwidth
	if st.mode == modeSILK && currBandwidth > BandwidthWide {
		st.mode = modeHybrid
	}
	if st.mode == modeHybrid && currBandwidth <= BandwidthWide {
		st.mode = modeSILK
	}

	if (frameSize > st.fs/50 && st.mode != modeSILK) || frameSize > 3*st.fs/50 {
		var encFrameSize int
		if st.mode == modeSILK {
			switch frameSize {
			case 2 * st.fs / 25:
				encFrameSize = st.fs / 25
			case 3 * st.fs / 25:
				encFrameSize = 3 * st.fs / 50
			default:
				encFrameSize = st.fs / 50
			}
		} else {
			encFrameSize = st.fs / 50
		}
		nbFrames := frameSize / encFrameSize
		if readPosBak != -1 {
			st.analysis.readPos = readPosBak
			st.analysis.readSubframe = readSubframeBak
		}
		maxHeaderBytes := 2 + (nbFrames-1)*2
		if nbFrames == 2 {
			maxHeaderBytes = 3
		}
		var repacketizeLen int
		if st.useVBR || st.userBitrateBps == BitrateMax {
			repacketizeLen = outDataBytes
		} else {
			repacketizeLen = min(cbrBytes, outDataBytes)
		}
		maxLenSum := nbFrames + repacketizeLen - maxHeaderBytes
		if maxLenSum <= 0 || maxLenSum > len(st.tmpData) {
			return 0, ErrBufferTooSmall
		}
		bakToMono := st.silkMode.ToMono
		if bakToMono {
			st.forceChannels = 1
		} else {
			st.prevChannels = st.streamChannels
		}
		totSize := 0
		dtxCount := 0
		var toc byte
		for i := 0; i < nbFrames; i++ {
			firstFrame := i == 0 || i == dtxCount
			st.silkMode.ToMono = false
			st.nonfinalFrame = i < nbFrames-1
			frameToCelt := toCelt && i == nbFrames-1
			frameRedundancy := redundancy && (frameToCelt || (!toCelt && i == 0))
			currMax := min(3*st.bitrateBps/(3*8*st.fs/encFrameSize), maxLenSum/nbFrames)
			currMax = min(maxLenSum-totSize, currMax)
			if readPosBak != -1 {
				isSilence = isDigitalSilence(pcm[:frameSize*ch], lsbDepth)
				st.analysis.getInfo(&analysisInfo, encFrameSize)
			}
			curr := st.tmpData[totSize:]
			tmpLen, err := st.encodeFrame(pcm[i*ch*encFrameSize:], encFrameSize, curr, currMax, firstFrame,
				&analysisInfo, isSilence, frameRedundancy, celtToSilk, prefill, equivRate, frameToCelt)
			if err != nil || tmpLen <= 0 {
				return 0, ErrInternal
			}
			if tmpLen == 1 {
				dtxCount++
			}
			// opus_repacketizer_cat
			var p packet
			if parsePacket(curr[:tmpLen], false, &p) != nil || p.count != 1 {
				return 0, ErrInternal
			}
			if i == 0 {
				toc = curr[0]
			} else if toc&0xfc != curr[0]&0xfc {
				return 0, ErrInternal
			}
			st.frames[i] = p.frames[0]
			totSize += tmpLen
		}
		ret, err := repacketize(toc, st.frames[:nbFrames], data, repacketizeLen, !st.useVBR && dtxCount != nbFrames)
		st.silkMode.ToMono = bakToMono
		if err != nil {
			return 0, ErrInternal
		}
		return ret, nil
	}
	return st.encodeFrame(pcm, frameSize, data, maxDataBytes, true, &analysisInfo, isSilence,
		redundancy, celtToSilk, prefill, equivRate, toCelt)
}

// encodePLCFrame emits the TOC-only "PLC" packets libopus produces when
// the budget is too small to code anything useful.
func (st *StreamEncoder) encodePLCFrame(data []byte, frameRate, maxDataBytes, outDataBytes int) (int, error) {
	tocmode := st.mode
	bw := st.bandwidth
	if bw == 0 {
		bw = BandwidthNarrow
	}
	packetCode := 0
	numMultiframes := 0
	if tocmode == 0 {
		tocmode = modeSILK
	}
	if frameRate > 100 {
		tocmode = modeCELT
	}
	if frameRate == 25 && tocmode != modeSILK {
		frameRate = 50
		packetCode = 1
	}
	if frameRate <= 16 {
		if outDataBytes == 1 || (tocmode == modeSILK && frameRate != 10) {
			tocmode = modeSILK
			packetCode = b2i(frameRate <= 12)
			if frameRate == 12 {
				frameRate = 25
			} else {
				frameRate = 16
			}
		} else {
			numMultiframes = 50 / frameRate
			frameRate = 50
			packetCode = 3
		}
	}
	if tocmode == modeSILK && bw > BandwidthWide {
		bw = BandwidthWide
	} else if tocmode == modeCELT && bw == BandwidthMedium {
		bw = BandwidthNarrow
	} else if tocmode == modeHybrid && bw <= BandwidthSuperWide {
		bw = BandwidthSuperWide
	}
	ret := 1
	if packetCode > 1 {
		ret = 2
	}
	if len(data) < ret {
		return 0, ErrBufferTooSmall
	}
	data[0] = genTOC(tocmode, frameRate, bw, st.streamChannels) | byte(packetCode)
	maxDataBytes = max(maxDataBytes, ret)
	if packetCode == 3 {
		data[1] = byte(numMultiframes)
	}
	if !st.useVBR {
		if packetPad(data, ret, maxDataBytes, st.padScratch[:]) != nil {
			return 0, ErrInternal
		}
		ret = maxDataBytes
	}
	return ret, nil
}

func (st *StreamEncoder) encodeFrame(pcm []float32, frameSize int, data []byte, maxDataBytes int,
	firstFrame bool, ai *celt.AnalysisInfo, isSilence bool, redundancy, celtToSilk bool, prefill int,
	equivRate int, toCelt bool) (int, error) {
	_ = firstFrame
	ce := st.celtEnc
	ch := st.channels
	st.rangeFinal = 0
	if maxDataBytes < 1 || len(data) < maxDataBytes {
		return 0, ErrBufferTooSmall
	}
	currBandwidth := st.bandwidth
	delayComp := st.delayCompensation
	if st.application == ApplicationRestrictedLowDelay {
		delayComp = 0
	}
	totalBuffer := delayComp
	frameRate := st.fs / frameSize
	activity := vadNoDecision
	if isSilence {
		activity = 0
	} else if ai.Valid {
		activity = b2i(ai.ActivityProbability >= dtxActivityThres)
		if activity == 0 {
			noiseEnergy := computeFrameEnergy(pcm, frameSize, ch)
			activity = b2i(st.peakSignalEnergy < pseudoSNRThreshold*noiseEnergy)
		}
	}
	if st.silkBWSwitch {
		redundancy = true
		celtToSilk = true
		st.silkBWSwitch = false
		prefill = 2
	}
	if st.mode == modeCELT {
		redundancy = false
	}
	redundancyBytes := 0
	if redundancy {
		redundancyBytes = computeRedundancyBytes(maxDataBytes, st.bitrateBps, frameRate, st.streamChannels)
		if redundancyBytes == 0 {
			redundancy = false
		}
	}
	bytesTarget := min(maxDataBytes-redundancyBytes, st.bitrateBps*frameSize/(st.fs*8)) - 1

	payload := data[1:maxDataBytes]
	enc := &st.enc
	enc.Init(payload)

	pcmBuf := st.pcmBuf[:(totalBuffer+frameSize)*ch]
	copy(pcmBuf, st.delayBuffer[(st.encoderBuffer-totalBuffer)*ch:(st.encoderBuffer)*ch])

	var hpFreqSmth1 int32
	if st.mode == modeCELT {
		hpFreqSmth1 = silkLin2log(hpMinCutoffHz) << 8
	} else {
		hpFreqSmth1 = st.silkEnc.VariableHPSmth1Q15()
	}
	st.variableHPSmth2Q15 = smlawb(st.variableHPSmth2Q15, hpFreqSmth1-st.variableHPSmth2Q15, 983)
	cutoffHz := silkLog2lin(st.variableHPSmth2Q15 >> 8)
	if st.application == ApplicationVoIP {
		hpCutoff(pcm, cutoffHz, pcmBuf[totalBuffer*ch:], st.hpMem[:], frameSize, ch, st.fs)
	} else {
		dcReject(pcm, 3, pcmBuf[totalBuffer*ch:], st.hpMem[:], frameSize, ch, st.fs)
	}
	{
		var sum float32
		for _, v := range pcmBuf[totalBuffer*ch:] {
			sum += v * v
		}
		if !(sum < 1e9) || sum != sum {
			clear(pcmBuf[totalBuffer*ch:])
			st.hpMem = [4]float32{}
		}
	}

	hbGain := float32(1)
	ret := 0
	if st.mode != modeCELT {
		m := &st.silkMode
		totalBitRate := 8 * bytesTarget * frameRate
		if st.mode == modeHybrid {
			m.BitRate = computeSILKRateForHybrid(totalBitRate, currBandwidth, st.fs == 50*frameSize,
				st.useVBR, m.LBRRCoded, st.streamChannels)
			celtRate := totalBitRate - m.BitRate
			hbGain = 1 - celt.Exp2Approx(float32(-celtRate)*(1.0/1024))
		} else {
			m.BitRate = totalBitRate
		}
		m.PayloadSizeMs = 1000 * frameSize / st.fs
		m.NChannelsAPI = ch
		m.NChannelsInternal = st.streamChannels
		switch currBandwidth {
		case BandwidthNarrow:
			m.DesiredInternalSampleRate = 8000
		case BandwidthMedium:
			m.DesiredInternalSampleRate = 12000
		default:
			m.DesiredInternalSampleRate = 16000
		}
		if st.mode == modeHybrid {
			m.MinInternalSampleRate = 16000
		} else {
			m.MinInternalSampleRate = 8000
		}
		m.MaxInternalSampleRate = 16000
		if st.mode == modeSILK {
			effMaxRate := frameRate * maxDataBytes * 8
			if frameRate > 50 {
				effMaxRate = effMaxRate * 2 / 3
			}
			if effMaxRate < 8000 {
				m.MaxInternalSampleRate = 12000
				m.DesiredInternalSampleRate = min(12000, m.DesiredInternalSampleRate)
			}
			if effMaxRate < 7000 {
				m.MaxInternalSampleRate = 8000
				m.DesiredInternalSampleRate = min(8000, m.DesiredInternalSampleRate)
			}
		}
		m.UseCBR = !st.useVBR
		m.MaxBits = (maxDataBytes - 1) * 8
		if redundancy && redundancyBytes >= 2 {
			m.MaxBits -= redundancyBytes*8 + 1
			if st.mode == modeHybrid {
				m.MaxBits -= 20
			}
		}
		if m.UseCBR {
			if st.mode == modeHybrid {
				otherBits := int(int16(max(0, m.MaxBits-m.BitRate*frameSize/st.fs)))
				m.MaxBits = max(0, m.MaxBits-otherBits*3/4)
				m.UseCBR = false
			}
		} else if st.mode == modeHybrid {
			maxBitRate := computeSILKRateForHybrid(m.MaxBits*st.fs/frameSize, currBandwidth,
				st.fs == 50*frameSize, st.useVBR, m.LBRRCoded, st.streamChannels)
			m.MaxBits = maxBitRate * frameSize / st.fs
		}
		if prefill != 0 {
			zero := 0
			off := ch * (st.encoderBuffer - st.delayCompensation - st.fs/400)
			gainFade(st.delayBuffer[off:], st.delayBuffer[off:], 0, 1, celt.Overlap, st.fs/400, ch, celt.WindowRef(), st.fs)
			clear(st.delayBuffer[:off])
			n := st.encoderBuffer * ch
			for i := 0; i < n; i++ {
				st.pcmSILK[i] = floatToInt16(st.delayBuffer[i])
			}
			st.silkEnc.Encode(m, st.pcmSILK[:n], st.encoderBuffer, nil, &zero, prefill, activity)
			m.OpusCanSwitch = false
		}
		n := frameSize * ch
		for i := 0; i < n; i++ {
			st.pcmSILK[i] = floatToInt16(pcmBuf[totalBuffer*ch+i])
		}
		nBytes := 0
		if err := st.silkEnc.Encode(m, st.pcmSILK[:n], frameSize, enc, &nBytes, 0, activity); err != nil {
			return 0, ErrInternal
		}
		if st.mode == modeSILK {
			switch m.InternalSampleRate {
			case 8000:
				currBandwidth = BandwidthNarrow
			case 12000:
				currBandwidth = BandwidthMedium
			case 16000:
				currBandwidth = BandwidthWide
			}
		}
		m.OpusCanSwitch = m.SwitchReady && !st.nonfinalFrame
		if nBytes == 0 {
			st.rangeFinal = 0
			data[0] = genTOC(st.mode, st.fs/frameSize, currBandwidth, st.streamChannels)
			return 1, nil
		}
		if m.OpusCanSwitch {
			redundancyBytes = computeRedundancyBytes(maxDataBytes, st.bitrateBps, frameRate, st.streamChannels)
			redundancy = redundancyBytes != 0
			celtToSilk = false
			st.silkBWSwitch = true
		}
	}

	endband := 21
	switch currBandwidth {
	case BandwidthNarrow:
		endband = 13
	case BandwidthMedium, BandwidthWide:
		endband = 17
	case BandwidthSuperWide:
		endband = 19
	}
	ce.SetEndBand(endband)
	ce.SetStreamChannels(st.streamChannels)
	ce.SetBitrate(celt.BitrateMax)
	if st.mode != modeSILK {
		pred := 2
		if st.silkMode.ReducedDependency {
			pred = 0
		}
		ce.SetPrediction(pred)
	}

	n4 := st.fs / 400
	tmpPrefill := st.tmpPrefill[:ch*n4]
	if st.mode != modeSILK && st.mode != st.prevMode && st.prevMode > 0 {
		off := (st.encoderBuffer - totalBuffer - n4) * ch
		copy(tmpPrefill, st.delayBuffer[off:off+ch*n4])
	}
	if ch*(st.encoderBuffer-(frameSize+totalBuffer)) > 0 {
		k := ch * (st.encoderBuffer - frameSize - totalBuffer)
		copy(st.delayBuffer[:k], st.delayBuffer[ch*frameSize:ch*frameSize+k])
		copy(st.delayBuffer[k:], pcmBuf[:(frameSize+totalBuffer)*ch])
	} else {
		off := (frameSize + totalBuffer - st.encoderBuffer) * ch
		copy(st.delayBuffer[:st.encoderBuffer*ch], pcmBuf[off:off+st.encoderBuffer*ch])
	}
	if st.prevHBGain < 1 || hbGain < 1 {
		gainFade(pcmBuf, pcmBuf, st.prevHBGain, hbGain, celt.Overlap, frameSize, ch, celt.WindowRef(), st.fs)
	}
	st.prevHBGain = hbGain
	if st.mode != modeHybrid || st.streamChannels == 1 {
		switch {
		case equivRate > 32000:
			st.silkMode.StereoWidthQ14 = 16384
		case equivRate < 16000:
			st.silkMode.StereoWidthQ14 = 0
		default:
			st.silkMode.StereoWidthQ14 = 16384 - 2048*(32000-equivRate)/(equivRate-14000)
		}
	}
	if ch == 2 {
		if st.hybridStereoWidthQ14 < 1<<14 || st.silkMode.StereoWidthQ14 < 1<<14 {
			g1 := float32(st.hybridStereoWidthQ14)
			g2 := float32(st.silkMode.StereoWidthQ14)
			g1 *= 1.0 / 16384
			g2 *= 1.0 / 16384
			stereoFade(pcmBuf, pcmBuf, g1, g2, celt.Overlap, frameSize, ch, celt.WindowRef(), st.fs)
			st.hybridStereoWidthQ14 = st.silkMode.StereoWidthQ14
		}
	}

	hybrid := st.mode == modeHybrid
	if st.mode != modeCELT && enc.Tell()+17+20*b2i(hybrid) <= 8*(maxDataBytes-1) {
		if hybrid {
			enc.BitLogp(redundancy, 12)
		}
		if redundancy {
			enc.BitLogp(celtToSilk, 1)
			var maxRedundancy int
			if hybrid {
				maxRedundancy = (maxDataBytes - 1) - ((enc.Tell() + 8 + 3 + 7) >> 3)
			} else {
				maxRedundancy = (maxDataBytes - 1) - ((enc.Tell() + 7) >> 3)
			}
			redundancyBytes = min(maxRedundancy, redundancyBytes)
			redundancyBytes = min(257, max(2, redundancyBytes))
			if hybrid {
				enc.Uint(uint32(redundancyBytes-2), 256)
			}
		}
	} else {
		redundancy = false
	}
	if !redundancy {
		st.silkBWSwitch = false
		redundancyBytes = 0
	}
	startBand := 0
	if st.mode != modeCELT {
		startBand = 17
	}
	var nbComprBytes int
	if st.mode == modeSILK {
		ret = (enc.Tell() + 7) >> 3
		enc.Done()
		nbComprBytes = ret
	} else {
		nbComprBytes = (maxDataBytes - 1) - redundancyBytes
		enc.Shrink(uint32(nbComprBytes))
	}
	if redundancy || st.mode != modeSILK {
		ce.SetAnalysis(ai)
	}
	if hybrid {
		ce.SetSILKInfo(&celt.SILKInfo{SignalType: st.silkMode.SignalType, Offset: st.silkMode.Offset})
	}
	var redundantRng uint32
	if redundancy && celtToSilk {
		ce.SetStartBand(0)
		ce.SetVBR(false)
		ce.SetBitrate(celt.BitrateMax)
		if nbComprBytes+redundancyBytes > len(payload) {
			return 0, ErrInternal
		}
		if _, err := ce.Encode(pcmBuf, st.fs/200, payload[nbComprBytes:], redundancyBytes, nil); err != nil {
			return 0, ErrInternal
		}
		redundantRng = ce.FinalRange()
		ce.Reset()
	}
	ce.SetStartBand(startBand)
	if st.mode != modeSILK {
		ce.SetVBR(st.useVBR)
		if hybrid {
			if st.useVBR {
				ce.SetBitrate(int32(st.bitrateBps - st.silkMode.BitRate))
				ce.SetVBRConstraint(false)
			}
		} else if st.useVBR {
			ce.SetVBR(true)
			ce.SetVBRConstraint(st.vbrConstraint)
			ce.SetBitrate(int32(st.bitrateBps))
		}
		if st.mode != st.prevMode && st.prevMode > 0 {
			ce.Reset()
			ce.Encode(tmpPrefill, n4, st.dummy[:], 2, nil)
			ce.SetPrediction(0)
		}
		if enc.Tell() <= 8*nbComprBytes {
			r, err := ce.Encode(pcmBuf, frameSize, payload, nbComprBytes, enc)
			if err != nil {
				return 0, ErrInternal
			}
			ret = r
			if redundancy && celtToSilk && hybrid && nbComprBytes != ret {
				copy(payload[ret:ret+redundancyBytes], payload[nbComprBytes:nbComprBytes+redundancyBytes])
				nbComprBytes = ret + redundancyBytes
			}
		}
	}
	if redundancy && !celtToSilk {
		n2 := st.fs / 200
		ce.Reset()
		ce.SetStartBand(0)
		ce.SetPrediction(0)
		ce.SetVBR(false)
		ce.SetBitrate(celt.BitrateMax)
		if hybrid {
			nbComprBytes = ret
			enc.Shrink(uint32(nbComprBytes))
		}
		ce.Encode(pcmBuf[ch*(frameSize-n2-n4):], n4, st.dummy[:], 2, nil)
		if nbComprBytes+redundancyBytes > len(payload) {
			return 0, ErrInternal
		}
		if _, err := ce.Encode(pcmBuf[ch*(frameSize-n2):], n2, payload[nbComprBytes:], redundancyBytes, nil); err != nil {
			return 0, ErrInternal
		}
		redundantRng = ce.FinalRange()
	}

	data[0] = genTOC(st.mode, st.fs/frameSize, currBandwidth, st.streamChannels)
	st.rangeFinal = enc.Rng() ^ redundantRng
	if toCelt {
		st.prevMode = modeCELT
	} else {
		st.prevMode = st.mode
	}
	st.prevChannels = st.streamChannels
	st.prevFramesize = frameSize
	st.first = false

	if st.useDTX && (ai.Valid || isSilence) {
		if decideDTXMode(activity, &st.nbNoActivityMsQ1, 2*1000*frameSize/st.fs) {
			st.rangeFinal = 0
			data[0] = genTOC(st.mode, st.fs/frameSize, currBandwidth, st.streamChannels)
			return 1, nil
		}
	} else {
		st.nbNoActivityMsQ1 = 0
	}

	if enc.Tell() > (maxDataBytes-1)*8 {
		if maxDataBytes < 2 {
			return 0, ErrBufferTooSmall
		}
		data[1] = 0
		ret = 1
		st.rangeFinal = 0
	} else if st.mode == modeSILK && !redundancy {
		for ret > 2 && data[ret] == 0 {
			ret--
		}
	}
	ret += 1 + redundancyBytes
	if !st.useVBR {
		if packetPad(data, ret, maxDataBytes, st.padScratch[:]) != nil {
			return 0, ErrInternal
		}
		ret = maxDataBytes
	}
	return ret, nil
}

// SILK fixed-point helpers used by the Opus layer (silk/macros.h,
// lin2log.c, log2lin.c).
func smulbb(a, b int32) int32    { return int32(int16(a)) * int32(int16(b)) }
func smulww(a, b int32) int32    { return int32((int64(a) * int64(b)) >> 16) }
func smulwb(a, b int32) int32    { return int32((int64(a) * int64(int16(b))) >> 16) }
func smlawb(a, b, c int32) int32 { return a + int32((int64(b)*int64(int16(c)))>>16) }

func silkLin2log(inLin int32) int32 {
	lz := int32(clz32(uint32(inLin)))
	fracQ7 := int32(rotr32(uint32(inLin), 24-lz) & 0x7f)
	return smlawb(fracQ7, fracQ7*(128-fracQ7), 179) + (31-lz)<<7
}

func silkLog2lin(inLogQ7 int32) int32 {
	if inLogQ7 < 0 {
		return 0
	} else if inLogQ7 >= 3967 {
		return math.MaxInt32
	}
	out := int32(1) << uint(inLogQ7>>7)
	fracQ7 := inLogQ7 & 0x7f
	if inLogQ7 < 2048 {
		out = out + (out*smlawb(fracQ7, smulbb(fracQ7, 128-fracQ7), -174))>>7
	} else {
		out = out + (out>>7)*smlawb(fracQ7, smulbb(fracQ7, 128-fracQ7), -174)
	}
	return out
}

func clz32(x uint32) int {
	n := 0
	if x == 0 {
		return 32
	}
	for x&0x80000000 == 0 {
		x <<= 1
		n++
	}
	return n
}

// rotr32 is silk_ROR32.
func rotr32(a uint32, rot int32) uint32 {
	m := uint32(-rot)
	if rot == 0 {
		return a
	} else if rot < 0 {
		return (a << m) | (a >> (32 - m))
	}
	return (a << (32 - uint32(rot))) | (a >> uint32(rot))
}
