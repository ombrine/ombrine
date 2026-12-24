// Copyright (C) 2011 Google Inc. All rights reserved.
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions
// are met:
//
// 1.  Redistributions of source code must retain the above copyright
//     notice, this list of conditions and the following disclaimer.
// 2.  Redistributions in binary form must reproduce the above copyright
//     notice, this list of conditions and the following disclaimer in the
//     documentation and/or other materials provided with the distribution.
// 3.  Neither the name of Apple Computer, Inc. ("Apple") nor the names of
//     its contributors may be used to endorse or promote products derived
//     from this software without specific prior written permission.
//
// THIS SOFTWARE IS PROVIDED BY APPLE AND ITS CONTRIBUTORS "AS IS" AND ANY
// EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED
// WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE
// DISCLAIMED. IN NO EVENT SHALL APPLE OR ITS CONTRIBUTORS BE LIABLE FOR ANY
// DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES
// (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES;
// LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND
// ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
// (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF
// THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
//
// (Chromium Blink Web Audio entry in THIRD_PARTY_NOTICES.md.)
//
// DynamicsCompressorNode, ported from Blink:
// platform/audio/dynamics_compressor.cc (the compressor and its former
// DynamicsCompressorKernel) and
// modules/webaudio/dynamics_compressor_handler.cc. The float32/float64
// order of operations follows Blink on x86-64 so that the output matches
// Chromium's (audio fingerprinting compares it); explicit conversions
// keep the Go compiler from fusing multiply-adds.
//
// Go port co-authored by Claude Opus 5.5 (Anthropic) for Ombrine.

package webaudio

import "math"

const (
	// Metering hits peaks instantly, but releases this fast (seconds).
	compMeteringReleaseTimeConstant = float32(0.325)
	compPreDelay                    = float32(0.006) // seconds
	compMaxPreDelayFrames           = 1024
	compMaxPreDelayFramesMask       = compMaxPreDelayFrames - 1
	compDefaultPreDelayFrames       = 256
	compSatReleaseTime              = float32(0.0025) // detector release (s)
	compNumberOfDivisionFrames      = 32
	compUninitialized               = float32(-1)
	compTailTime                    = 5 * float64(compMeteringReleaseTimeConstant)
	compPiOverTwo                   = float32(math.Pi / 2)
)

// Release zone values 0 -> 1, and the coefficients of the 4th order
// polynomial through them (float32 arithmetic, as Blink's constexpr).
const (
	compReleaseZone1 = float32(0.09)
	compReleaseZone2 = float32(0.16)
	compReleaseZone3 = float32(0.42)
	compReleaseZone4 = float32(0.98)
)

var (
	compABase = sum4(0.9999999999999998, compReleaseZone1, 1.8432219684323923e-16, compReleaseZone2, -1.9373394351676423e-16, compReleaseZone3, 8.824516011816245e-18, compReleaseZone4)
	compBBase = sum4(-1.5788320352845888, compReleaseZone1, 2.3305837032074286, compReleaseZone2, -0.9141194204840429, compReleaseZone3, 0.1623677525612032, compReleaseZone4)
	compCBase = sum4(0.5334142869106424, compReleaseZone1, -1.272736789213631, compReleaseZone2, 0.9258856042207512, compReleaseZone3, -0.18656310191776226, compReleaseZone4)
	compDBase = sum4(0.08783463138207234, compReleaseZone1, -0.1694162967925622, compReleaseZone2, 0.08588057951595272, compReleaseZone3, -0.00429891410546283, compReleaseZone4)
	compEBase = sum4(-0.042416883008123074, compReleaseZone1, 0.1115693827987602, compReleaseZone2, -0.09764676325265872, compReleaseZone3, 0.028494263462021576, compReleaseZone4)
)

// sum4 evaluates c1*z1 + c2*z2 + c3*z3 + c4*z4 left to right in float32
// (a subtraction of a positive term is the addition of its negation).
func sum4(c1 float32, z1 float32, c2 float32, z2 float32, c3 float32, z3 float32, c4 float32, z4 float32) float32 {
	s := float32(c1*z1) + float32(c2*z2)
	s = s + float32(c3*z3)
	return s + float32(c4*z4)
}

// log10f, powf and friends: glibc's float functions are computed in
// double precision and rounded, which these reproduce.
func compLinearToDecibels(x float32) float32 {
	return 20 * float32(math.Log10(float64(x)))
}

func compDecibelsToLinear(db float32) float32 {
	return float32(math.Pow(10, float64(0.05*db)))
}

// cmax, cmin and clampTo are C++'s std::max, std::min and Blink's
// ClampTo, which keep the first operand (or the value) when a NaN makes
// the comparison false; Go's max and min would return NaN.
func cmax(a, b float32) float32 {
	if a < b {
		return b
	}
	return a
}

func cmin(a, b float32) float32 {
	if b < a {
		return b
	}
	return a
}

func clampTo(v, lo, hi float32) float32 {
	if v >= hi {
		return hi
	}
	if v <= lo {
		return lo
	}
	return v
}

func ensureFinite(x, def float32) float32 {
	if math.IsInf(float64(x), 0) || x != x {
		return def
	}
	return x
}

func flushDenormal(x float32) float32 {
	if x != 0 && math.Abs(float64(x)) < 0x1p-126 {
		return 0
	}
	return x
}

type compressor struct {
	threshold, knee, ratio, attack, release *Param
	reduction                               float32 // reduction attribute (dB)

	detectorAverage  float32
	compressorGain   float32
	meteringReleaseK float32
	meteringGain     float32

	lastPreDelayFrames int
	preDelay           [2][compMaxPreDelayFrames]float32
	preDelayRead       int
	preDelayWrite      int

	maxAttackCompressionDiffDB float32

	// Static curve parameters (updateCurve).
	ratioV, slope, linearThreshold, dbThreshold, dbKnee     float32
	kneeThreshold, dbKneeThreshold, dbYKneeThreshold, kneeK float32

	lastNonSilent float64 // end time of the last quantum with input (s)
}

// NewDynamicsCompressor creates a DynamicsCompressorNode.
func (ctx *Context) NewDynamicsCompressor() (*Node, error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	c := &compressor{}
	c.reset(float32(ctx.rate))
	n, err := ctx.newNode("DynamicsCompressorNode", 1, 1, 2, ModeClampedMax, InterpSpeakers, c)
	if err != nil {
		return nil, err
	}
	n.maxCount = 2
	n.noMax = true
	c.threshold = ctx.addParam(n, "threshold", -24, -100, 0, KRate)
	c.knee = ctx.addParam(n, "knee", 30, 0, 40, KRate)
	c.ratio = ctx.addParam(n, "ratio", 12, 1, 20, KRate)
	c.attack = ctx.addParam(n, "attack", 0.003, 0, 1, KRate)
	c.release = ctx.addParam(n, "release", 0.25, 0, 1, KRate)
	for _, p := range n.params {
		p.FixedRate = true
	}
	return n, nil
}

// CompressorReduction returns the reduction attribute (dB).
func CompressorReduction(n *Node) float64 {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if c, ok := n.proc.(*compressor); ok {
		return float64(c.reduction)
	}
	return 0
}

func (c *compressor) reset(rate float32) {
	c.detectorAverage = 0
	c.compressorGain = 1
	c.meteringGain = 1
	c.preDelay = [2][compMaxPreDelayFrames]float32{}
	c.preDelayRead = 0
	c.preDelayWrite = compDefaultPreDelayFrames
	c.lastPreDelayFrames = compDefaultPreDelayFrames
	c.maxAttackCompressionDiffDB = -1
	c.ratioV, c.slope, c.linearThreshold, c.dbThreshold, c.dbKnee = compUninitialized, compUninitialized, compUninitialized, compUninitialized, compUninitialized
	c.kneeThreshold, c.dbKneeThreshold, c.dbYKneeThreshold, c.kneeK = compUninitialized, compUninitialized, compUninitialized, compUninitialized
	c.meteringReleaseK = float32(1 - math.Exp(-1/(float64(rate)*float64(compMeteringReleaseTimeConstant))))
}

// kneeCurve is the exponential knee: 1st derivative matched at the
// linear threshold, approaching linearThreshold + 1/k.
func (c *compressor) kneeCurve(x, k float32) float32 {
	if x < c.linearThreshold {
		return x
	}
	e := float32(math.Exp(float64(-k * (x - c.linearThreshold))))
	return c.linearThreshold + (1-e)/k
}

// saturate is the full curve: knee, then a constant ratio.
func (c *compressor) saturate(x, k float32) float32 {
	if x < c.kneeThreshold {
		return c.kneeCurve(x, k)
	}
	dbx := compLinearToDecibels(x)
	dby := c.dbYKneeThreshold + float32(c.slope*(dbx-c.dbKneeThreshold))
	return compDecibelsToLinear(dby)
}

// kAtSlope searches the knee parameter giving the desired slope (in dB
// per dB) at the end of the knee: 15 bisection steps, geometric mean.
func (c *compressor) kAtSlope(desiredSlope float32) float32 {
	dbx := c.dbThreshold + c.dbKnee
	x := compDecibelsToLinear(dbx)
	x2 := float32(1)
	dbx2 := float32(0)
	if !(x < c.linearThreshold) {
		x2 = float32(float64(x) * 1.001)
		dbx2 = compLinearToDecibels(x2)
	}
	minK, maxK, k := float32(0.1), float32(10000), float32(5)
	slope := float32(1)
	for i := 0; i < 15; i++ {
		if !(x < c.linearThreshold) {
			dby := compLinearToDecibels(c.kneeCurve(x, k))
			dby2 := compLinearToDecibels(c.kneeCurve(x2, k))
			slope = (dby2 - dby) / (dbx2 - dbx)
		}
		if slope < desiredSlope {
			maxK = k
		} else {
			minK = k
		}
		k = float32(math.Sqrt(float64(minK * maxK)))
	}
	return k
}

func (c *compressor) updateCurve(dbThreshold, dbKnee, ratio float32) float32 {
	if dbThreshold != c.dbThreshold || dbKnee != c.dbKnee || ratio != c.ratioV {
		c.dbThreshold = dbThreshold
		c.linearThreshold = compDecibelsToLinear(dbThreshold)
		c.dbKnee = dbKnee
		c.ratioV = ratio
		c.slope = 1 / ratio
		k := c.kAtSlope(1 / ratio)
		c.dbKneeThreshold = dbThreshold + dbKnee
		c.kneeThreshold = compDecibelsToLinear(c.dbKneeThreshold)
		c.dbYKneeThreshold = compLinearToDecibels(c.kneeCurve(c.kneeThreshold, k))
		c.kneeK = k
	}
	return c.kneeK
}

// setPreDelay reconfigures the look-ahead delay when its length changes.
func (c *compressor) setPreDelay(rate float32) {
	frames := int(uint32(compPreDelay * rate))
	if frames > compMaxPreDelayFrames-1 || frames < 0 {
		frames = compMaxPreDelayFrames - 1
	}
	if c.lastPreDelayFrames != frames {
		c.lastPreDelayFrames = frames
		c.preDelay = [2][compMaxPreDelayFrames]float32{}
		c.preDelayRead = 0
		c.preDelayWrite = frames
	}
}

func (c *compressor) process(n *Node, in, out []*Bus, frame int64) {
	src, dst := in[0], out[0]
	nch := src.Channels()
	dst.setChannels(nch)
	rate := float32(n.ctx.rate)
	// Silent input: keep rendering while the delay line and the metering
	// tail still matter, then propagate silence (Chromium skips the
	// processing then, freezing the state).
	if !src.silent {
		c.lastNonSilent = float64(frame+Quantum) / n.ctx.rate
	} else if c.lastNonSilent+float64(c.lastPreDelayFrames)/float64(rate)+compTailTime < float64(frame)/n.ctx.rate {
		dst.zero(nch)
		return
	}
	dst.silent = false
	c.render(src, dst, rate)
}

// render runs the stereo-linked compressor over one quantum (Blink
// DynamicsCompressor::Process; a mono input feeds both detector
// channels).
func (c *compressor) render(src, dst *Bus, sampleRate float32) {
	dbThreshold := c.threshold.values[0]
	dbKnee := c.knee.values[0]
	ratio := c.ratio.values[0]
	attackTime := c.attack.values[0]
	releaseTime := c.release.values[0]

	k := c.updateCurve(dbThreshold, dbKnee, ratio)

	// Makeup gain with empirical/perceptual tuning.
	linearPostGain := float32(math.Pow(float64(1/c.saturate(1, k)), float64(float32(0.6))))

	attackFrames := cmax(0.001, attackTime) * sampleRate
	releaseFrames := sampleRate * releaseTime
	satReleaseFrames := compSatReleaseTime * sampleRate

	// Adaptive release: y = a + b*x + c*x^2 + d*x^3 + e*x^4.
	a := releaseFrames * compABase
	b := releaseFrames * compBBase
	cc := releaseFrames * compCBase
	d := releaseFrames * compDBase
	e := releaseFrames * compEBase

	c.setPreDelay(sampleRate)

	src0 := src.ch[0][:]
	src1 := src0
	if src.Channels() > 1 {
		src1 = src.ch[1][:]
	}
	dst0 := dst.ch[0][:]
	var dst1 []float32
	if dst.Channels() > 1 {
		dst1 = dst.ch[1][:]
	}

	frameIndex := 0
	for frameIndex < Quantum {
		c.detectorAverage = ensureFinite(c.detectorAverage, 1)
		desiredGain := c.detectorAverage

		// Pre-warp so we get desiredGain after the sin() warp below.
		scaledDesiredGain := float32(math.Asin(float64(desiredGain))) / compPiOverTwo

		var envelopeRate float32
		isReleasing := scaledDesiredGain > c.compressorGain

		var dbCompressionDiff float32
		if scaledDesiredGain == 0 {
			if isReleasing {
				dbCompressionDiff = -1
			} else {
				dbCompressionDiff = 1
			}
		} else {
			dbCompressionDiff = compLinearToDecibels(c.compressorGain / scaledDesiredGain)
		}

		if isReleasing {
			// Release mode: dbCompressionDiff should be negative dB.
			c.maxAttackCompressionDiffDB = -1
			dbCompressionDiff = ensureFinite(dbCompressionDiff, -1)
			// Higher compression releases faster: map -12..0 dB to 0..3.
			x := clampTo(dbCompressionDiff, -12, 0)
			x = 0.25 * (x + 12)
			x2 := x * x
			x3 := x2 * x
			x4 := x2 * x2
			calcReleaseFrames := a + float32(b*x)
			calcReleaseFrames += float32(cc * x2)
			calcReleaseFrames += float32(d * x3)
			calcReleaseFrames += float32(e * x4)
			const dbSpacing = 5
			dbPerFrame := dbSpacing / calcReleaseFrames
			envelopeRate = compDecibelsToLinear(dbPerFrame)
		} else {
			// Attack mode: dbCompressionDiff should be positive dB.
			dbCompressionDiff = ensureFinite(dbCompressionDiff, 1)
			// While attacking, use the largest difference seen so far.
			if c.maxAttackCompressionDiffDB == -1 || c.maxAttackCompressionDiffDB < dbCompressionDiff {
				c.maxAttackCompressionDiffDB = dbCompressionDiff
			}
			effAttenDiffDB := cmax(0.5, c.maxAttackCompressionDiffDB)
			x := 0.25 / effAttenDiffDB
			envelopeRate = 1 - float32(math.Pow(float64(x), float64(1/attackFrames)))
		}

		// Inner loop: shaped power average, then apply the compression.
		readIndex := c.preDelayRead
		writeIndex := c.preDelayWrite
		detectorAverage := c.detectorAverage
		compressorGain := c.compressorGain

		loopFrames := min(compNumberOfDivisionFrames, Quantum-frameIndex)
		for range loopFrames {
			// Delay the signal; compute the compression amount from the
			// undelayed version.
			s0, s1 := src0[frameIndex], src1[frameIndex]
			c.preDelay[0][writeIndex] = s0
			c.preDelay[1][writeIndex] = s1
			var compressorInput float32
			for _, u := range [2]float32{s0, s1} {
				au := u
				if !(u > 0) {
					au = -u
				}
				if compressorInput < au {
					compressorInput = au
				}
			}

			absInput := compressorInput
			if !(compressorInput > 0) {
				absInput = -compressorInput
			}

			// Linear up to the threshold, then the knee, then the ratio
			// (1st derivative matched at both transitions).
			shapedInput := c.saturate(absInput, k)
			attenuation := float32(1)
			if !(absInput <= 0.0001) {
				attenuation = shapedInput / absInput
			}
			dbAttenuation := cmax(2, -compLinearToDecibels(attenuation))
			dbPerFrame := dbAttenuation / satReleaseFrames
			satReleaseRate := compDecibelsToLinear(dbPerFrame) - 1

			rate := float32(1)
			if attenuation > detectorAverage {
				rate = satReleaseRate
			}
			detectorAverage += float32((attenuation - detectorAverage) * rate)
			detectorAverage = cmin(1, detectorAverage)
			detectorAverage = ensureFinite(detectorAverage, 1)

			// Exponential approach to the desired gain.
			if envelopeRate < 1 {
				compressorGain += float32((scaledDesiredGain - compressorGain) * envelopeRate)
			} else {
				compressorGain *= envelopeRate
				compressorGain = cmin(1, compressorGain)
			}

			// Warp the gain to smooth out sharp exponential transitions.
			postWarpCompressorGain := float32(math.Sin(float64(compPiOverTwo * compressorGain)))
			totalGain := linearPostGain * postWarpCompressorGain

			// Metering.
			dbRealGain := compLinearToDecibels(postWarpCompressorGain)
			if dbRealGain < c.meteringGain {
				c.meteringGain = dbRealGain
			} else {
				c.meteringGain += float32((dbRealGain - c.meteringGain) * c.meteringReleaseK)
			}

			dst0[frameIndex] = c.preDelay[0][readIndex] * totalGain
			if dst1 != nil {
				dst1[frameIndex] = c.preDelay[1][readIndex] * totalGain
			}
			frameIndex++
			readIndex = (readIndex + 1) & compMaxPreDelayFramesMask
			writeIndex = (writeIndex + 1) & compMaxPreDelayFramesMask
		}

		c.preDelayRead = readIndex
		c.preDelayWrite = writeIndex
		c.detectorAverage = flushDenormal(detectorAverage)
		c.compressorGain = flushDenormal(compressorGain)
	}
	c.reduction = c.meteringGain
}
