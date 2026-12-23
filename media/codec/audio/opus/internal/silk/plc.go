// Packet loss concealment and comfort noise: ports of libopus silk/PLC.c
// and CNG.c (without the deep-PLC extensions).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

const (
	bweCoefQ16            = 64881 // SILK_FIX_CONST(0.99, 16)
	vPitchGainStartMinQ14 = 11469
	vPitchGainStartMaxQ14 = 15565
	maxPitchLagMs         = 18
	randBufSize           = 128
	randBufMask           = randBufSize - 1
	log2InvLPCGainHighThr = 3
	log2InvLPCGainLowThr  = 8
	pitchDriftFacQ16      = 655
	nbAtt                 = 2
)

var (
	harmAttQ15            = [nbAtt]int32{32440, 31130}
	plcRandAttenuateVQ15  = [nbAtt]int32{31130, 26214}
	plcRandAttenuateUVQ15 = [nbAtt]int32{32440, 29491}
)

// plcReset is silk_PLC_Reset.
func (s *chanState) plcReset() {
	s.plc.pitchLQ8 = int32(s.frameLength) << (8 - 1)
	s.plc.prevGainQ16[0] = 1 << 16
	s.plc.prevGainQ16[1] = 1 << 16
	s.plc.subfrLength = 20
	s.plc.nbSubfr = 2
}

// plc is silk_PLC.
func (s *chanState) runPLC(c *decCtrl, frame []int16, lost bool, sc *scratch) {
	if s.fsKHz != s.plc.fsKHz {
		s.plcReset()
		s.plc.fsKHz = s.fsKHz
	}
	if lost {
		s.plcConceal(c, frame, sc)
		s.lossCnt++
	} else {
		s.plcUpdate(c)
	}
}

// plcUpdate is silk_PLC_update.
func (s *chanState) plcUpdate(c *decCtrl) {
	p := &s.plc
	s.prevSignalType = int(s.indices.signalType)
	ltpGainQ14 := int32(0)
	if s.indices.signalType == typeVoiced {
		for j := 0; j*s.subfrLength < c.pitchL[s.nbSubfr-1]; j++ {
			if j == s.nbSubfr {
				break
			}
			t := int32(0)
			for i := 0; i < ltpOrder; i++ {
				t += int32(c.ltpCoefQ14[(s.nbSubfr-1-j)*ltpOrder+i])
			}
			if t > ltpGainQ14 {
				ltpGainQ14 = t
				copy(p.ltpCoefQ14[:], c.ltpCoefQ14[(s.nbSubfr-1-j)*ltpOrder:])
				p.pitchLQ8 = int32(c.pitchL[s.nbSubfr-1-j]) << 8
			}
		}
		p.ltpCoefQ14 = [ltpOrder]int16{}
		p.ltpCoefQ14[ltpOrder/2] = int16(ltpGainQ14)
		if ltpGainQ14 < vPitchGainStartMinQ14 {
			tmp := int32(vPitchGainStartMinQ14) << 10
			scaleQ10 := tmp / max(ltpGainQ14, 1)
			for i := 0; i < ltpOrder; i++ {
				p.ltpCoefQ14[i] = int16(smulbb(int32(p.ltpCoefQ14[i]), scaleQ10) >> 10)
			}
		} else if ltpGainQ14 > vPitchGainStartMaxQ14 {
			tmp := int32(vPitchGainStartMaxQ14) << 14
			scaleQ14 := tmp / max(ltpGainQ14, 1)
			for i := 0; i < ltpOrder; i++ {
				p.ltpCoefQ14[i] = int16(smulbb(int32(p.ltpCoefQ14[i]), scaleQ14) >> 14)
			}
		}
	} else {
		p.pitchLQ8 = int32(s.fsKHz*18) << 8
		p.ltpCoefQ14 = [ltpOrder]int16{}
	}
	copy(p.prevLPCQ12[:s.lpcOrder], c.predCoefQ12[1][:s.lpcOrder])
	p.prevLTPScaleQ14 = int16(c.ltpScaleQ14)
	p.prevGainQ16[0] = c.gainsQ16[s.nbSubfr-2]
	p.prevGainQ16[1] = c.gainsQ16[s.nbSubfr-1]
	p.subfrLength = s.subfrLength
	p.nbSubfr = s.nbSubfr
}

// plcEnergy is silk_PLC_energy.
func (s *chanState) plcEnergy(prevGainQ10 *[2]int32, sc *scratch) (e1 int32, sh1 int, e2 int32, sh2 int) {
	sl := s.subfrLength
	buf := sc.excBuf[:2*sl]
	for k := 0; k < 2; k++ {
		for i := 0; i < sl; i++ {
			buf[k*sl+i] = int16(sat16(smulww(s.excQ14[i+(k+s.nbSubfr-2)*sl], prevGainQ10[k]) >> 8))
		}
	}
	e1, sh1 = sumSqrShift(buf[:sl])
	e2, sh2 = sumSqrShift(buf[sl:])
	return
}

// plcConceal is silk_PLC_conceal.
func (s *chanState) plcConceal(c *decCtrl, frame []int16, sc *scratch) {
	p := &s.plc
	sLTPQ14 := sc.sLTPQ15[:]
	sLTP := sc.sLTP[:]
	var aQ12 [maxLPCOrder]int16
	var prevGainQ10 [2]int32
	prevGainQ10[0] = p.prevGainQ16[0] >> 6
	prevGainQ10[1] = p.prevGainQ16[1] >> 6
	if s.firstFrameAfterReset {
		p.prevLPCQ12 = [maxLPCOrder]int16{}
	}
	energy1, shift1, energy2, shift2 := s.plcEnergy(&prevGainQ10, sc)
	var randOff int
	if energy1>>uint(shift2) < energy2>>uint(shift1) {
		randOff = max(0, (p.nbSubfr-1)*p.subfrLength-randBufSize)
	} else {
		randOff = max(0, p.nbSubfr*p.subfrLength-randBufSize)
	}
	randPtr := s.excQ14[randOff:]
	B := &p.ltpCoefQ14
	randScaleQ14 := p.randScaleQ14
	harmGainQ15 := harmAttQ15[min(nbAtt-1, s.lossCnt)]
	var randGainQ15 int32
	if s.prevSignalType == typeVoiced {
		randGainQ15 = plcRandAttenuateVQ15[min(nbAtt-1, s.lossCnt)]
	} else {
		randGainQ15 = plcRandAttenuateUVQ15[min(nbAtt-1, s.lossCnt)]
	}
	order := s.lpcOrder
	bwexpander(p.prevLPCQ12[:order], bweCoefQ16)
	copy(aQ12[:order], p.prevLPCQ12[:order])

	if s.lossCnt == 0 {
		randScaleQ14 = 1 << 14
		if s.prevSignalType == typeVoiced {
			for i := 0; i < ltpOrder; i++ {
				randScaleQ14 -= B[i]
			}
			randScaleQ14 = max(3277, randScaleQ14)
			randScaleQ14 = int16(smulbb(int32(randScaleQ14), int32(p.prevLTPScaleQ14)) >> 14)
		} else {
			invGainQ30 := lpcInversePredGain(p.prevLPCQ12[:order])
			down := min(int32(1<<30)>>log2InvLPCGainHighThr, invGainQ30)
			down = max(int32(1<<30)>>log2InvLPCGainLowThr, down)
			down <<= log2InvLPCGainHighThr
			randGainQ15 = smulwb(down, randGainQ15) >> 14
		}
	}

	randSeed := p.randSeed
	maxLag := maxPitchLagMs * s.fsKHz
	lag := int(rshiftRound(p.pitchLQ8, 8))
	lag = limitInt(lag, 0, maxLag) // always true for valid state
	sLTPBufIdx := s.ltpMemLength
	idx := s.ltpMemLength - lag - order - ltpOrder/2
	lpcAnalysisFilter(sLTP[idx:], s.outBuf[idx:], aQ12[:], s.ltpMemLength-idx, order)
	invGainQ30 := inverse32varQ(p.prevGainQ16[1], 46)
	invGainQ30 = min(invGainQ30, int32Max>>1)
	for i := idx + order; i < s.ltpMemLength; i++ {
		sLTPQ14[i] = smulwb(invGainQ30, int32(sLTP[i]))
	}

	for k := 0; k < s.nbSubfr; k++ {
		pl := sLTPBufIdx - lag + ltpOrder/2
		b0, b1, b2, b3, b4 := int32(B[0]), int32(B[1]), int32(B[2]), int32(B[3]), int32(B[4])
		for i := 0; i < s.subfrLength; i++ {
			pr := int32(2)
			pr = smlawb(pr, sLTPQ14[pl], b0)
			pr = smlawb(pr, sLTPQ14[pl-1], b1)
			pr = smlawb(pr, sLTPQ14[pl-2], b2)
			pr = smlawb(pr, sLTPQ14[pl-3], b3)
			pr = smlawb(pr, sLTPQ14[pl-4], b4)
			pl++
			randSeed = silkRand(randSeed)
			ri := (randSeed >> 25) & randBufMask
			sLTPQ14[sLTPBufIdx] = smlawb(pr, randPtr[ri], int32(randScaleQ14)) << 2
			sLTPBufIdx++
		}
		for j := 0; j < ltpOrder; j++ {
			B[j] = int16(smulbb(harmGainQ15, int32(B[j])) >> 15)
		}
		randScaleQ14 = int16(smulbb(int32(randScaleQ14), randGainQ15) >> 15)
		p.pitchLQ8 = smlawb(p.pitchLQ8, p.pitchLQ8, pitchDriftFacQ16)
		p.pitchLQ8 = min(p.pitchLQ8, int32(maxLag)<<8)
		lag = int(rshiftRound(p.pitchLQ8, 8))
	}

	sLPC := sLTPQ14[s.ltpMemLength-maxLPCOrder:]
	copy(sLPC[:maxLPCOrder], s.sLPCQ14Buf[:])
	for i := 0; i < s.frameLength; i++ {
		pred := lpcPred(sLPC, i, &aQ12, order)
		v := addSat32(sLPC[maxLPCOrder+i], lshiftSat32(pred, 4))
		sLPC[maxLPCOrder+i] = v
		frame[i] = int16(sat16(rshiftRound(smulww(v, prevGainQ10[1]), 8)))
	}
	copy(s.sLPCQ14Buf[:], sLPC[s.frameLength:s.frameLength+maxLPCOrder])
	p.randSeed = randSeed
	p.randScaleQ14 = randScaleQ14
	for i := 0; i < maxNbSubfr; i++ {
		c.pitchL[i] = lag
	}
}

// plcGlueFrames is silk_PLC_glue_frames.
func (s *chanState) plcGlueFrames(frame []int16) {
	p := &s.plc
	if s.lossCnt != 0 {
		p.concEnergy, p.concEnergyShift = sumSqrShift(frame)
		p.lastFrameLost = true
		return
	}
	if p.lastFrameLost {
		energy, energyShift := sumSqrShift(frame)
		if energyShift > p.concEnergyShift {
			p.concEnergy >>= uint(energyShift - p.concEnergyShift)
		} else if energyShift < p.concEnergyShift {
			energy >>= uint(p.concEnergyShift - energyShift)
		}
		if energy > p.concEnergy {
			lz := clz32(p.concEnergy) - 1
			p.concEnergy <<= uint(lz)
			energy >>= uint(max(24-lz, 0))
			fracQ24 := p.concEnergy / max(energy, 1)
			gainQ16 := sqrtApprox(fracQ24) << 4
			slopeQ16 := ((int32(1) << 16) - gainQ16) / int32(len(frame))
			slopeQ16 <<= 2
			for i := range frame {
				frame[i] = int16(smulwb(gainQ16, int32(frame[i])))
				gainQ16 += slopeQ16
				if gainQ16 > 1<<16 {
					break
				}
			}
		}
	}
	p.lastFrameLost = false
}

// cngReset is silk_CNG_Reset.
func (s *chanState) cngReset() {
	step := int32(int16Max) / int32(s.lpcOrder+1)
	acc := int32(0)
	for i := 0; i < s.lpcOrder; i++ {
		acc += step
		s.cng.smthNLSFQ15[i] = int16(acc)
	}
	s.cng.smthGainQ16 = 0
	s.cng.randSeed = 3176576
}

// cng is silk_CNG.
func (s *chanState) runCNG(c *decCtrl, frame []int16, sc *scratch) {
	g := &s.cng
	if s.fsKHz != g.fsKHz {
		s.cngReset()
		g.fsKHz = s.fsKHz
	}
	order := s.lpcOrder
	if s.lossCnt == 0 && s.prevSignalType == typeNoVoiceActivity {
		for i := 0; i < order; i++ {
			g.smthNLSFQ15[i] += int16(smulwb(int32(s.prevNLSFQ15[i])-int32(g.smthNLSFQ15[i]), cngNLSFSmthQ16))
		}
		maxGain := int32(0)
		subfr := 0
		for i := 0; i < s.nbSubfr; i++ {
			if c.gainsQ16[i] > maxGain {
				maxGain = c.gainsQ16[i]
				subfr = i
			}
		}
		sl := s.subfrLength
		copy(g.excBufQ14[sl:sl*s.nbSubfr], g.excBufQ14[:(s.nbSubfr-1)*sl])
		copy(g.excBufQ14[:sl], s.excQ14[subfr*sl:subfr*sl+sl])
		for i := 0; i < s.nbSubfr; i++ {
			g.smthGainQ16 += smulwb(c.gainsQ16[i]-g.smthGainQ16, cngGainSmthQ16)
			if smulww(g.smthGainQ16, cngGainSmthThreshQ16) > c.gainsQ16[i] {
				g.smthGainQ16 = c.gainsQ16[i]
			}
		}
	}
	if s.lossCnt != 0 {
		length := len(frame)
		sig := sc.cngSig[:length+maxLPCOrder]
		var aQ12 [maxLPCOrder]int16
		gainQ16 := smulww(int32(s.plc.randScaleQ14), s.plc.prevGainQ16[1])
		if gainQ16 >= 1<<21 || g.smthGainQ16 > 1<<23 {
			gainQ16 = smultt(gainQ16, gainQ16)
			gainQ16 = smultt(g.smthGainQ16, g.smthGainQ16) - gainQ16<<5
			gainQ16 = sqrtApprox(gainQ16) << 16
		} else {
			gainQ16 = smulww(gainQ16, gainQ16)
			gainQ16 = smulww(g.smthGainQ16, g.smthGainQ16) - gainQ16<<5
			gainQ16 = sqrtApprox(gainQ16) << 8
		}
		gainQ10 := gainQ16 >> 6

		// silk_CNG_exc
		excMask := int32(cngBufMaskMax)
		for int(excMask) > length {
			excMask >>= 1
		}
		seed := g.randSeed
		for i := 0; i < length; i++ {
			seed = silkRand(seed)
			sig[maxLPCOrder+i] = g.excBufQ14[(seed>>24)&excMask]
		}
		g.randSeed = seed

		nlsf2a(aQ12[:], g.smthNLSFQ15[:order], order)
		copy(sig[:maxLPCOrder], g.synthState[:])
		for i := 0; i < length; i++ {
			pred := lpcPred(sig, i, &aQ12, order)
			v := addSat32(sig[maxLPCOrder+i], lshiftSat32(pred, 4))
			sig[maxLPCOrder+i] = v
			frame[i] = int16(sat16(int32(frame[i]) + sat16(rshiftRound(smulww(v, gainQ10), 8))))
		}
		copy(g.synthState[:], sig[length:length+maxLPCOrder])
	} else {
		clear(g.synthState[:order])
	}
}
