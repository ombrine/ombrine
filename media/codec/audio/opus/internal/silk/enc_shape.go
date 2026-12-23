// Noise shaping analysis: ports of libopus
// silk/fixed/noise_shape_analysis_FIX.c and warped_autocorrelation_FIX.c.
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "math/bits"

const (
	warpQC = 10
	warpQS = 13
)

// warpedGain is warped_gain.
func warpedGain(coefsQ24 []int32, lambdaQ16 int32, order int) int32 {
	lambdaQ16 = -lambdaQ16
	gainQ24 := coefsQ24[order-1]
	for i := order - 2; i >= 0; i-- {
		gainQ24 = smlawb(coefsQ24[i], gainQ24, lambdaQ16)
	}
	gainQ24 = smlawb(fixc(1.0, 24), gainQ24, -lambdaQ16)
	return inverse32varQ(gainQ24, 40)
}

// limitWarpedCoefs is limit_warped_coefs.
func limitWarpedCoefs(coefsQ24 []int32, lambdaQ16 int32, limitQ24 int32, order int) {
	ind := 0
	lambdaQ16 = -lambdaQ16
	for i := order - 1; i > 0; i-- {
		coefsQ24[i-1] = smlawb(coefsQ24[i-1], coefsQ24[i], lambdaQ16)
	}
	lambdaQ16 = -lambdaQ16
	nomQ16 := smlawb(fixc(1.0, 16), -lambdaQ16, lambdaQ16)
	denQ24 := smlawb(fixc(1.0, 24), coefsQ24[0], lambdaQ16)
	gainQ16 := div32varQ(nomQ16, denQ24, 24)
	for i := 0; i < order; i++ {
		coefsQ24[i] = smulww(gainQ16, coefsQ24[i])
	}
	limitQ20 := limitQ24 >> 4
	for iter := 0; iter < 10; iter++ {
		maxabsQ24 := int32(-1)
		for i := 0; i < order; i++ {
			tmp := absInt32(coefsQ24[i])
			if tmp > maxabsQ24 {
				maxabsQ24 = tmp
				ind = i
			}
		}
		maxabsQ20 := maxabsQ24 >> 4
		if maxabsQ20 <= limitQ20 {
			return
		}
		for i := 1; i < order; i++ {
			coefsQ24[i-1] = smlawb(coefsQ24[i-1], coefsQ24[i], lambdaQ16)
		}
		gainQ16 = inverse32varQ(gainQ16, 32)
		for i := 0; i < order; i++ {
			coefsQ24[i] = smulww(gainQ16, coefsQ24[i])
		}
		chirpQ16 := fixc(0.99, 16) - div32varQ(
			smulwb(maxabsQ20-limitQ20, smlabb(fixc(0.8, 10), fixc(0.1, 10), int32(iter))),
			maxabsQ20*int32(ind+1), 22)
		bwexpander32(coefsQ24[:order], chirpQ16)
		lambdaQ16 = -lambdaQ16
		for i := order - 1; i > 0; i-- {
			coefsQ24[i-1] = smlawb(coefsQ24[i-1], coefsQ24[i], lambdaQ16)
		}
		lambdaQ16 = -lambdaQ16
		nomQ16 = smlawb(fixc(1.0, 16), -lambdaQ16, lambdaQ16)
		denQ24 = smlawb(fixc(1.0, 24), coefsQ24[0], lambdaQ16)
		gainQ16 = div32varQ(nomQ16, denQ24, 24)
		for i := 0; i < order; i++ {
			coefsQ24[i] = smulww(gainQ16, coefsQ24[i])
		}
	}
}

// warpedAutocorrelation is silk_warped_autocorrelation_FIX_c.
func warpedAutocorrelation(corr []int32, input []int16, warpingQ16 int32, length, order int) (scale int) {
	var stateQS [maxShapeLPCOrder + 1]int32
	var corrQC [maxShapeLPCOrder + 1]int64
	st := stateQS[: order+1 : order+1]
	cq := corrQC[: order+1 : order+1]
	for n := 0; n < length; n++ {
		tmp1QS := int32(input[n]) << warpQS
		s0 := int64(tmp1QS) // state_QS[0] after its update below
		for i := 0; i+2 < len(st); i += 2 {
			tmp2QS := smlawb(st[i], st[i+1]-tmp1QS, warpingQ16)
			st[i] = tmp1QS
			cq[i] += (int64(tmp1QS) * s0) >> (2*warpQS - warpQC)
			tmp1QS = smlawb(st[i+1], st[i+2]-tmp2QS, warpingQ16)
			st[i+1] = tmp2QS
			cq[i+1] += (int64(tmp2QS) * s0) >> (2*warpQS - warpQC)
		}
		st[order] = tmp1QS
		cq[order] += (int64(tmp1QS) * s0) >> (2*warpQS - warpQC)
	}
	lsh := bits.LeadingZeros64(uint64(corrQC[0])) - 35
	lsh = limitInt(lsh, -12-warpQC, 30-warpQC)
	scale = -(warpQC + lsh)
	if lsh >= 0 {
		for i := 0; i < order+1; i++ {
			corr[i] = int32(corrQC[i] << uint(lsh))
		}
	} else {
		for i := 0; i < order+1; i++ {
			corr[i] = int32(corrQC[i] >> uint(-lsh))
		}
	}
	return scale
}

// noiseShapeAnalysis is silk_noise_shape_analysis_FIX. pitchRes is the
// pitch analysis residual; x indexes e.xBuf so that x[xo:] is the frame
// (with la_shape samples of history before it).
func (e *encChan) noiseShapeAnalysis(ctrl *encCtrl, pitchRes []int16, x []int16, xo int) {
	ss := &e.sShape
	var autoCorr [maxShapeLPCOrder + 1]int32
	var reflCoefQ16 [maxShapeLPCOrder]int32
	var arQ24 [maxShapeLPCOrder]int32
	xp := xo - e.laShape

	snrAdjDBQ7 := int32(e.snrDBQ7)
	ctrl.inputQualityQ14 = int((int32(e.inputQualityBandsQ15[0]) + int32(e.inputQualityBandsQ15[1])) >> 2)
	ctrl.codingQualityQ14 = int(sigmQ15(rshiftRound(snrAdjDBQ7-fixc(20.0, 7), 4)) >> 1)
	if !e.useCBR {
		bQ8 := fixc(1.0, 8) - int32(e.speechActivityQ8)
		bQ8 = smulwb(bQ8<<8, bQ8)
		snrAdjDBQ7 = smlawb(snrAdjDBQ7,
			smulbb(fixcf(-2.0, 7)>>(4+1), bQ8),
			smulwb(fixc(1.0, 14)+int32(ctrl.inputQualityQ14), int32(ctrl.codingQualityQ14)))
	}
	if e.indices.signalType == typeVoiced {
		snrAdjDBQ7 = smlawb(snrAdjDBQ7, fixcf(2.0, 8), int32(e.ltpCorrQ15))
	} else {
		snrAdjDBQ7 = smlawb(snrAdjDBQ7,
			smlawb(fixc(6.0, 9), -fixc(0.4, 18), int32(e.snrDBQ7)),
			fixc(1.0, 14)-int32(ctrl.inputQualityQ14))
	}

	if e.indices.signalType == typeVoiced {
		e.indices.quantOffsetType = 0
	} else {
		nSamples := e.fsKHz << 1
		var energyVariationQ7, logEnergyPrevQ7 int32
		pr := 0
		nSegs := subFrameLengthMs * e.nbSubfr / 2
		for k := 0; k < nSegs; k++ {
			nrg, scale := sumSqrShift(pitchRes[pr : pr+nSamples])
			nrg += int32(nSamples >> uint(scale))
			logEnergyQ7 := lin2log(nrg)
			if k > 0 {
				energyVariationQ7 += absInt32(logEnergyQ7 - logEnergyPrevQ7)
			}
			logEnergyPrevQ7 = logEnergyQ7
			pr += nSamples
		}
		if energyVariationQ7 > fixcf(0.6, 7)*int32(nSegs-1) {
			e.indices.quantOffsetType = 0
		} else {
			e.indices.quantOffsetType = 1
		}
	}

	strengthQ16 := smulwb(ctrl.predGainQ16, fixcf(1e-3, 16))
	bwExpQ16 := div32varQ(fixcf(0.94, 16), smlaww(fixc(1.0, 16), strengthQ16, strengthQ16), 16)
	var warpingQ16 int32
	if e.warpingQ16 > 0 {
		warpingQ16 = smlawb(int32(e.warpingQ16), int32(ctrl.codingQualityQ14), fixc(0.01, 18))
	}

	xWin := e.scr.xWindowed[:e.shapeWinLength]
	order := e.shapingLPCOrder
	for k := 0; k < e.nbSubfr; k++ {
		flatPart := e.fsKHz * 3
		slopePart := (e.shapeWinLength - flatPart) >> 1
		applySineWindow(xWin, x[xp:], 1, slopePart)
		shift := slopePart
		copy(xWin[shift:shift+flatPart], x[xp+shift:xp+shift+flatPart])
		shift += flatPart
		applySineWindow(xWin[shift:], x[xp+shift:], 2, slopePart)
		xp += e.subfrLength
		var scale int
		if e.warpingQ16 > 0 {
			scale = warpedAutocorrelation(autoCorr[:], xWin, warpingQ16, e.shapeWinLength, order)
		} else {
			scale = autocorr(autoCorr[:], xWin, e.scr.acXX[:], e.shapeWinLength, order+1)
		}
		autoCorr[0] += max(smulwb(autoCorr[0]>>4, fixcf(3e-5, 20)), 1)
		nrg := schur64(reflCoefQ16[:], autoCorr[:], order)
		k2aQ16(arQ24[:], reflCoefQ16[:], order)
		qnrg := -scale
		if qnrg&1 != 0 {
			qnrg--
			nrg >>= 1
		}
		tmp32 := sqrtApprox(nrg)
		qnrg >>= 1
		ctrl.gainsQ16[k] = lshiftSat32(tmp32, uint(16-qnrg))
		if e.warpingQ16 > 0 {
			gainMultQ16 := warpedGain(arQ24[:], warpingQ16, order)
			if ctrl.gainsQ16[k] < fixc(0.25, 16) {
				ctrl.gainsQ16[k] = smulww(ctrl.gainsQ16[k], gainMultQ16)
			} else {
				ctrl.gainsQ16[k] = smulww(rshiftRound(ctrl.gainsQ16[k], 1), gainMultQ16)
				if ctrl.gainsQ16[k] >= int32Max>>1 {
					ctrl.gainsQ16[k] = int32Max
				} else {
					ctrl.gainsQ16[k] <<= 1
				}
			}
		}
		bwexpander32(arQ24[:order], bwExpQ16)
		if e.warpingQ16 > 0 {
			limitWarpedCoefs(arQ24[:], warpingQ16, fixc(3.999, 24), order)
			for i := 0; i < order; i++ {
				ctrl.arQ13[k*maxShapeLPCOrder+i] = int16(sat16(rshiftRound(arQ24[i], 11)))
			}
		} else {
			lpcFit(ctrl.arQ13[k*maxShapeLPCOrder:k*maxShapeLPCOrder+order], arQ24[:order], 13, 24)
		}
	}

	gainMultQ16 := log2lin(-smlawb(-fixc(16.0, 7), snrAdjDBQ7, fixc(0.16, 16)))
	gainAddQ16 := log2lin(smlawb(fixc(16.0, 7), fixc(minQGainDB, 7), fixc(0.16, 16)))
	for k := 0; k < e.nbSubfr; k++ {
		ctrl.gainsQ16[k] = smulww(ctrl.gainsQ16[k], gainMultQ16)
		ctrl.gainsQ16[k] = addPosSat32(ctrl.gainsQ16[k], gainAddQ16)
	}

	strengthQ16 = fixcf(4.0, 4) * smlawb(fixc(1.0, 12), fixcf(0.5, 13),
		int32(e.inputQualityBandsQ15[0])-fixc(1.0, 15))
	strengthQ16 = (strengthQ16 * int32(e.speechActivityQ8)) >> 8
	var tiltQ16 int32
	if e.indices.signalType == typeVoiced {
		fsKHzInv := fixc(0.2, 14) / int32(e.fsKHz)
		for k := 0; k < e.nbSubfr; k++ {
			bQ14 := fsKHzInv + fixc(3.0, 14)/int32(ctrl.pitchL[k])
			ctrl.lfShpQ14[k] = (fixc(1.0, 14) - bQ14 - smulwb(strengthQ16, bQ14)) << 16
			ctrl.lfShpQ14[k] |= int32(uint16(bQ14 - fixc(1.0, 14)))
		}
		tiltQ16 = -fixcf(0.25, 16) -
			smulwb(fixc(1.0, 16)-fixcf(0.25, 16), smulwb(fixcf(0.35, 24), int32(e.speechActivityQ8)))
	} else {
		bQ14 := 21299 / int32(e.fsKHz)
		ctrl.lfShpQ14[0] = (fixc(1.0, 14) - bQ14 - smulwb(strengthQ16, smulwb(fixc(0.6, 16), bQ14))) << 16
		ctrl.lfShpQ14[0] |= int32(uint16(bQ14 - fixc(1.0, 14)))
		for k := 1; k < e.nbSubfr; k++ {
			ctrl.lfShpQ14[k] = ctrl.lfShpQ14[0]
		}
		tiltQ16 = -fixcf(0.25, 16)
	}

	var harmShapeGainQ16 int32
	if e.indices.signalType == typeVoiced {
		harmShapeGainQ16 = smlawb(fixcf(0.3, 16),
			fixc(1.0, 16)-smulwb(fixc(1.0, 18)-int32(ctrl.codingQualityQ14)<<4, int32(ctrl.inputQualityQ14)),
			fixcf(0.2, 16))
		harmShapeGainQ16 = smulwb(harmShapeGainQ16<<1, sqrtApprox(int32(e.ltpCorrQ15)<<15))
	}
	for k := 0; k < maxNbSubfr; k++ {
		ss.harmShapeGainSmQ16 = smlawb(ss.harmShapeGainSmQ16, harmShapeGainQ16-ss.harmShapeGainSmQ16, fixcf(0.4, 16))
		ss.tiltSmthQ16 = smlawb(ss.tiltSmthQ16, tiltQ16-ss.tiltSmthQ16, fixcf(0.4, 16))
		ctrl.harmShapeGainQ14[k] = int(rshiftRound(ss.harmShapeGainSmQ16, 2))
		ctrl.tiltQ14[k] = int(rshiftRound(ss.tiltSmthQ16, 2))
	}
}
