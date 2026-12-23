// LPC, NLSF and LTP analysis/quantization: ports of libopus
// silk/fixed/find_pred_coefs_FIX.c, find_LPC_FIX.c, burg_modified_FIX.c,
// find_LTP_FIX.c, corrMatrix_FIX.c, LTP_analysis_filter_FIX.c,
// LTP_scale_ctrl_FIX.c, residual_energy_FIX.c, process_gains_FIX.c,
// vector_ops_FIX.c and silk/A2NLSF.c, interpolate.c, process_NLSFs.c,
// NLSF_encode.c, NLSF_VQ.c, NLSF_del_dec_quant.c,
// NLSF_VQ_weights_laroia.c, quant_LTP_gains.c, VQ_WMat_EC.c.
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "math/bits"

const (
	burgQA          = 25
	burgNBitsHead   = 3
	burgMinRShifts  = -16
	burgMaxRShifts  = 32 - burgQA
	silkMaxOrderLPC = 24
	lsfCosTabSzFix  = 128
	nlsfQuantDDLog2 = 2
	nlsfQuantDD     = 1 << nlsfQuantDDLog2
	nlsfQuantMaxExt = 10 // NLSF_QUANT_MAX_AMPLITUDE_EXT
	nlsfVQMaxVecs   = 32
)

// innerProd16 is silk_inner_prod16_c (64-bit accumulation).
func innerProd16(x, y []int16, n int) int64 {
	x = x[:n]
	y = y[:n]
	var s int64
	for i := range x {
		s += int64(int32(x[i]) * int32(y[i]))
	}
	return s
}

// burgModified is silk_burg_modified_c.
func burgModified(aQ16 []int32, x []int16, minInvGainQ30 int32, subfrLength, nbSubfr, D int) (resNrg int32, resNrgQ int) {
	var cFirstRow, cLastRow, afQA, xcorr [silkMaxOrderLPC]int32
	var CAf, CAb [silkMaxOrderLPC + 1]int32
	c064 := innerProd16(x, x, subfrLength*nbSubfr)
	lz := bits.LeadingZeros64(uint64(c064))
	rshifts := 32 + 1 + burgNBitsHead - lz
	rshifts = min(rshifts, burgMaxRShifts)
	rshifts = max(rshifts, burgMinRShifts)
	var C0 int32
	if rshifts > 0 {
		C0 = int32(c064 >> uint(rshifts))
	} else {
		C0 = int32(c064) << uint(-rshifts)
	}
	condFac := fixcf(1e-5, 32)
	if rshifts > 0 {
		for s := 0; s < nbSubfr; s++ {
			xp := x[s*subfrLength:]
			for n := 1; n < D+1; n++ {
				cFirstRow[n-1] += int32(innerProd16(xp, xp[n:], subfrLength-n) >> uint(rshifts))
			}
		}
	} else {
		for s := 0; s < nbSubfr; s++ {
			xp := x[s*subfrLength:]
			pitchXcorr(xp, xp[1:], xcorr[:], subfrLength-D, D)
			for n := 1; n < D+1; n++ {
				var d int32
				for i := n + subfrLength - D; i < subfrLength; i++ {
					d += int32(xp[i]) * int32(xp[i-n])
				}
				xcorr[n-1] += d
			}
			for n := 1; n < D+1; n++ {
				cFirstRow[n-1] += xcorr[n-1] << uint(-rshifts)
			}
		}
	}
	cLastRow = cFirstRow
	CAf[0] = C0 + smmul(condFac, C0) + 1
	CAb[0] = CAf[0]
	invGainQ30 := int32(1 << 30)
	reachedMaxGain := false
	for n := 0; n < D; n++ {
		if rshifts > -2 {
			for s := 0; s < nbSubfr; s++ {
				xp := x[s*subfrLength:]
				x1 := -(int32(xp[n]) << uint(16-rshifts))
				x2 := -(int32(xp[subfrLength-n-1]) << uint(16-rshifts))
				tmp1 := int32(xp[n]) << (burgQA - 16)
				tmp2 := int32(xp[subfrLength-n-1]) << (burgQA - 16)
				for k := 0; k < n; k++ {
					cFirstRow[k] = smlawb(cFirstRow[k], x1, int32(xp[n-k-1]))
					cLastRow[k] = smlawb(cLastRow[k], x2, int32(xp[subfrLength-n+k]))
					atmpQA := afQA[k]
					tmp1 = smlawb(tmp1, atmpQA, int32(xp[n-k-1]))
					tmp2 = smlawb(tmp2, atmpQA, int32(xp[subfrLength-n+k]))
				}
				tmp1 = (-tmp1) << uint(32-burgQA-rshifts)
				tmp2 = (-tmp2) << uint(32-burgQA-rshifts)
				for k := 0; k <= n; k++ {
					CAf[k] = smlawb(CAf[k], tmp1, int32(xp[n-k]))
					CAb[k] = smlawb(CAb[k], tmp2, int32(xp[subfrLength-n+k-1]))
				}
			}
		} else {
			for s := 0; s < nbSubfr; s++ {
				xp := x[s*subfrLength:]
				x1 := -(int32(xp[n]) << uint(-rshifts))
				x2 := -(int32(xp[subfrLength-n-1]) << uint(-rshifts))
				tmp1 := int32(xp[n]) << 17
				tmp2 := int32(xp[subfrLength-n-1]) << 17
				for k := 0; k < n; k++ {
					cFirstRow[k] += x1 * int32(xp[n-k-1])
					cLastRow[k] += x2 * int32(xp[subfrLength-n+k])
					atmp1 := rshiftRound(afQA[k], burgQA-17)
					tmp1 += int32(xp[n-k-1]) * atmp1
					tmp2 += int32(xp[subfrLength-n+k]) * atmp1
				}
				tmp1 = -tmp1
				tmp2 = -tmp2
				for k := 0; k <= n; k++ {
					CAf[k] = smlaww(CAf[k], tmp1, int32(xp[n-k])<<uint(-rshifts-1))
					CAb[k] = smlaww(CAb[k], tmp2, int32(xp[subfrLength-n+k-1])<<uint(-rshifts-1))
				}
			}
		}
		tmp1 := cFirstRow[n]
		tmp2 := cLastRow[n]
		var num int32
		nrg := CAb[0] + CAf[0]
		for k := 0; k < n; k++ {
			atmpQA := afQA[k]
			lz := int(clz32(absInt32(atmpQA))) - 1
			lz = min(32-burgQA, lz)
			atmp1 := atmpQA << uint(lz)
			sh := uint(32 - burgQA - lz)
			tmp1 += smmul(cLastRow[n-k-1], atmp1) << sh
			tmp2 += smmul(cFirstRow[n-k-1], atmp1) << sh
			num += smmul(CAb[n-k], atmp1) << sh
			nrg += smmul(CAb[k+1]+CAf[k+1], atmp1) << sh
		}
		CAf[n+1] = tmp1
		CAb[n+1] = tmp2
		num += tmp2
		num = (-num) << 1
		var rcQ31 int32
		if absInt32(num) < nrg {
			rcQ31 = div32varQ(num, nrg, 31)
		} else if num > 0 {
			rcQ31 = int32Max
		} else {
			rcQ31 = int32Min
		}
		tmp1 = (1 << 30) - smmul(rcQ31, rcQ31)
		tmp1 = smmul(invGainQ30, tmp1) << 2
		if tmp1 <= minInvGainQ30 {
			tmp2 = (1 << 30) - div32varQ(minInvGainQ30, invGainQ30, 30)
			rcQ31 = sqrtApprox(tmp2)
			if rcQ31 > 0 {
				rcQ31 = (rcQ31 + tmp2/rcQ31) >> 1
				rcQ31 <<= 16
				if num < 0 {
					rcQ31 = -rcQ31
				}
			}
			invGainQ30 = minInvGainQ30
			reachedMaxGain = true
		} else {
			invGainQ30 = tmp1
		}
		for k := 0; k < (n+1)>>1; k++ {
			tmp1 = afQA[k]
			tmp2 = afQA[n-k-1]
			afQA[k] = tmp1 + smmul(tmp2, rcQ31)<<1
			afQA[n-k-1] = tmp2 + smmul(tmp1, rcQ31)<<1
		}
		afQA[n] = rcQ31 >> (31 - burgQA)
		if reachedMaxGain {
			for k := n + 1; k < D; k++ {
				afQA[k] = 0
			}
			break
		}
		for k := 0; k <= n+1; k++ {
			tmp1 = CAf[k]
			tmp2 = CAb[n-k+1]
			CAf[k] = tmp1 + smmul(tmp2, rcQ31)<<1
			CAb[n-k+1] = tmp2 + smmul(tmp1, rcQ31)<<1
		}
	}
	if reachedMaxGain {
		for k := 0; k < D; k++ {
			aQ16[k] = -rshiftRound(afQA[k], burgQA-16)
		}
		if rshifts > 0 {
			for s := 0; s < nbSubfr; s++ {
				xp := x[s*subfrLength:]
				C0 -= int32(innerProd16(xp, xp, D) >> uint(rshifts))
			}
		} else {
			for s := 0; s < nbSubfr; s++ {
				xp := x[s*subfrLength:]
				C0 -= innerProd(xp, xp, D) << uint(-rshifts)
			}
		}
		return smmul(invGainQ30, C0) << 2, -rshifts
	}
	nrg := CAf[0]
	tmp1 := int32(1 << 16)
	for k := 0; k < D; k++ {
		atmp1 := rshiftRound(afQA[k], burgQA-16)
		nrg = smlaww(nrg, CAf[k+1], atmp1)
		tmp1 = smlaww(tmp1, atmp1, atmp1)
		aQ16[k] = -atmp1
	}
	return smlaww(nrg, smmul(condFac, C0), -tmp1), -rshifts
}

// interpolate is silk_interpolate.
func interpolate(xi, x0, x1 []int16, ifactQ2, d int) {
	for i := 0; i < d; i++ {
		xi[i] = int16(int32(x0[i]) + smulbb(int32(x1[i])-int32(x0[i]), int32(ifactQ2))>>2)
	}
}

func a2nlsfTransPoly(p []int32, dd int) {
	for k := 2; k <= dd; k++ {
		for n := dd; n > k; n-- {
			p[n-2] -= p[n]
		}
		p[k-2] -= p[k] << 1
	}
}

func a2nlsfEvalPoly(p []int32, x int32, dd int) int32 {
	y32 := p[dd]
	xQ16 := x << 4
	for n := dd - 1; n >= 0; n-- {
		y32 = smlaww(p[n], y32, xQ16)
	}
	return y32
}

func a2nlsfInit(aQ16 []int32, P, Q []int32, dd int) {
	P[dd] = 1 << 16
	Q[dd] = 1 << 16
	for k := 0; k < dd; k++ {
		P[k] = -aQ16[dd-k-1] - aQ16[dd+k]
		Q[k] = -aQ16[dd-k-1] + aQ16[dd+k]
	}
	for k := dd; k > 0; k-- {
		P[k-1] -= P[k]
		Q[k-1] += Q[k]
	}
	a2nlsfTransPoly(P, dd)
	a2nlsfTransPoly(Q, dd)
}

// a2nlsf is silk_A2NLSF (aQ16 is modified).
func a2nlsf(nlsf []int16, aQ16 []int32, d int) {
	const binDivSteps = 3
	const maxIterations = 16
	var P, Q [silkMaxOrderLPC/2 + 1]int32
	PQ := [2][]int32{P[:], Q[:]}
	dd := d >> 1
	a2nlsfInit(aQ16, P[:], Q[:], dd)
	p := P[:]
	xlo := int32(tLSFCosTab_FIX_Q12[0])
	ylo := a2nlsfEvalPoly(p, xlo, dd)
	var rootIx int
	if ylo < 0 {
		nlsf[0] = 0
		p = Q[:]
		ylo = a2nlsfEvalPoly(p, xlo, dd)
		rootIx = 1
	}
	k := 1
	i := 0
	var thr int32
	for {
		xhi := int32(tLSFCosTab_FIX_Q12[k])
		yhi := a2nlsfEvalPoly(p, xhi, dd)
		if (ylo <= 0 && yhi >= thr) || (ylo >= 0 && yhi <= -thr) {
			if yhi == 0 {
				thr = 1
			} else {
				thr = 0
			}
			ffrac := int32(-256)
			for m := 0; m < binDivSteps; m++ {
				xmid := rshiftRound(xlo+xhi, 1)
				ymid := a2nlsfEvalPoly(p, xmid, dd)
				if (ylo <= 0 && ymid >= 0) || (ylo >= 0 && ymid <= 0) {
					xhi = xmid
					yhi = ymid
				} else {
					xlo = xmid
					ylo = ymid
					ffrac += 128 >> uint(m)
				}
			}
			if absInt32(ylo) < 65536 {
				den := ylo - yhi
				nom := ylo<<(8-binDivSteps) + den>>1
				if den != 0 {
					ffrac += nom / den
				}
			} else {
				ffrac += ylo / ((ylo - yhi) >> (8 - binDivSteps))
			}
			nlsf[rootIx] = int16(min(int32(k)<<8+ffrac, int16Max))
			rootIx++
			if rootIx >= d {
				break
			}
			p = PQ[rootIx&1]
			xlo = int32(tLSFCosTab_FIX_Q12[k-1])
			ylo = int32(1-(rootIx&2)) << 12
		} else {
			k++
			xlo = xhi
			ylo = yhi
			thr = 0
			if k > lsfCosTabSzFix {
				i++
				if i > maxIterations {
					nlsf[0] = int16((1 << 15) / (d + 1))
					for k = 1; k < d; k++ {
						nlsf[k] = nlsf[k-1] + nlsf[0]
					}
					return
				}
				bwexpander32(aQ16[:d], 65536-int32(1)<<uint(i))
				a2nlsfInit(aQ16, P[:], Q[:], dd)
				p = P[:]
				xlo = int32(tLSFCosTab_FIX_Q12[0])
				ylo = a2nlsfEvalPoly(p, xlo, dd)
				if ylo < 0 {
					nlsf[0] = 0
					p = Q[:]
					ylo = a2nlsfEvalPoly(p, xlo, dd)
					rootIx = 1
				} else {
					rootIx = 0
				}
				k = 1
			}
		}
	}
}

// findLPC is silk_find_LPC_FIX.
func (e *encChan) findLPC(nlsfQ15 []int16, x []int16, minInvGainQ30 int32) {
	var aQ16, aTmpQ16 [maxLPCOrder]int32
	var aTmpQ12, nlsf0Q15 [maxLPCOrder]int16
	order := e.predictLPCOrder
	subfrLength := e.subfrLength + order
	e.indices.nlsfInterpCoefQ2 = 4
	resNrg, resNrgQ := burgModified(aQ16[:], x, minInvGainQ30, subfrLength, e.nbSubfr, order)
	if e.useInterpolatedNLSFs && !e.firstFrameAfterReset && e.nbSubfr == maxNbSubfr {
		resTmpNrg, resTmpNrgQ := burgModified(aTmpQ16[:], x[2*subfrLength:], minInvGainQ30, subfrLength, 2, order)
		shift := resTmpNrgQ - resNrgQ
		if shift >= 0 {
			if shift < 32 {
				resNrg -= resTmpNrg >> uint(shift)
			}
		} else {
			resNrg = resNrg>>uint(-shift) - resTmpNrg
			resNrgQ = resTmpNrgQ
		}
		a2nlsf(nlsfQ15, aTmpQ16[:], order)
		lpcRes := e.scr.lpcRes[:2*subfrLength]
		for k := 3; k >= 0; k-- {
			interpolate(nlsf0Q15[:], e.prevNLSFqQ15[:], nlsfQ15, k, order)
			nlsf2a(aTmpQ12[:order], nlsf0Q15[:order], order)
			lpcAnalysisFilterEnc(lpcRes, x, aTmpQ12[:order], 2*subfrLength, order)
			resNrg0, rshift0 := sumSqrShift(lpcRes[order : order+subfrLength-order])
			resNrg1, rshift1 := sumSqrShift(lpcRes[order+subfrLength : order+2*subfrLength-order])
			shift = rshift0 - rshift1
			var resNrgInterpQ int
			if shift >= 0 {
				resNrg1 >>= uint(shift)
				resNrgInterpQ = -rshift0
			} else {
				resNrg0 >>= uint(-shift)
				resNrgInterpQ = -rshift1
			}
			resNrgInterp := resNrg0 + resNrg1
			shift = resNrgInterpQ - resNrgQ
			isInterpLower := false
			if shift >= 0 {
				isInterpLower = resNrgInterp>>uint(shift) < resNrg
			} else if -shift < 32 {
				isInterpLower = resNrgInterp < resNrg>>uint(-shift)
			}
			if isInterpLower {
				resNrg = resNrgInterp
				resNrgQ = resNrgInterpQ
				e.indices.nlsfInterpCoefQ2 = int8(k)
			}
		}
	}
	if e.indices.nlsfInterpCoefQ2 == 4 {
		a2nlsf(nlsfQ15, aQ16[:], order)
	}
}

// nlsfVQWeightsLaroia is silk_NLSF_VQ_weights_laroia.
func nlsfVQWeightsLaroia(w []int16, nlsf []int16, D int) {
	const num = int32(1) << (15 + nlsfWQ)
	tmp1 := max(int32(nlsf[0]), 1)
	tmp1 = num / tmp1
	tmp2 := max(int32(nlsf[1])-int32(nlsf[0]), 1)
	tmp2 = num / tmp2
	w[0] = int16(min(tmp1+tmp2, int16Max))
	for k := 1; k < D-1; k += 2 {
		tmp1 = max(int32(nlsf[k+1])-int32(nlsf[k]), 1)
		tmp1 = num / tmp1
		w[k] = int16(min(tmp1+tmp2, int16Max))
		tmp2 = max(int32(nlsf[k+2])-int32(nlsf[k+1]), 1)
		tmp2 = num / tmp2
		w[k+1] = int16(min(tmp1+tmp2, int16Max))
	}
	tmp1 = max(1<<15-int32(nlsf[D-1]), 1)
	tmp1 = num / tmp1
	w[D-1] = int16(min(tmp1+tmp2, int16Max))
}

// processNLSFs is silk_process_NLSFs.
func (e *encChan) processNLSFs(predCoefQ12 *[2][maxLPCOrder]int16, nlsfQ15 []int16, prevNLSFqQ15 []int16) {
	var nlsf0TempQ15, nlsfWQW, nlsfW0TempQW [maxLPCOrder]int16
	order := e.predictLPCOrder
	nlsfMuQ20 := smlawb(fixc(0.003, 20), fixc(-0.001, 28), int32(e.speechActivityQ8))
	if e.nbSubfr == 2 {
		nlsfMuQ20 += nlsfMuQ20 >> 1
	}
	nlsfVQWeightsLaroia(nlsfWQW[:], nlsfQ15, order)
	doInterpolate := e.useInterpolatedNLSFs && e.indices.nlsfInterpCoefQ2 < 4
	if doInterpolate {
		interpolate(nlsf0TempQ15[:], prevNLSFqQ15, nlsfQ15, int(e.indices.nlsfInterpCoefQ2), order)
		nlsfVQWeightsLaroia(nlsfW0TempQW[:], nlsf0TempQ15[:], order)
		c := int32(e.indices.nlsfInterpCoefQ2)
		iSqrQ15 := int32(int16(smulbb(c, c) << 11))
		for i := 0; i < order; i++ {
			nlsfWQW[i] = int16(int32(nlsfWQW[i])>>1 + smulbb(int32(nlsfW0TempQW[i]), iSqrQ15)>>16)
		}
	}
	nlsfEncode(&e.indices.nlsfIndices, nlsfQ15, e.nlsfCB, nlsfWQW[:], nlsfMuQ20, e.nlsfMSVQSurvivors,
		int(e.indices.signalType), &e.scr.nlsf)
	nlsf2a(predCoefQ12[1][:order], nlsfQ15[:order], order)
	if doInterpolate {
		interpolate(nlsf0TempQ15[:], prevNLSFqQ15, nlsfQ15, int(e.indices.nlsfInterpCoefQ2), order)
		nlsf2a(predCoefQ12[0][:order], nlsf0TempQ15[:order], order)
	} else {
		copy(predCoefQ12[0][:order], predCoefQ12[1][:order])
	}
}

// nlsfScratch holds the VARDECL buffers of silk_NLSF_encode.
type nlsfScratch struct {
	errQ24       [nlsfVQMaxVecs]int32
	rdQ25        [nlsfVQMaxVecs]int32
	tempIndices1 [nlsfVQMaxVecs]int
	tempIndices2 [nlsfVQMaxVecs * maxLPCOrder]int8
}

// nlsfEncode is silk_NLSF_encode.
func nlsfEncode(nlsfIndices *[maxLPCOrder + 1]int8, nlsfQ15 []int16, cb *nlsfCB, wQ2 []int16, nlsfMuQ20 int32,
	nSurvivors, signalType int, sc *nlsfScratch) int32 {
	var resQ10, nlsfTmpQ15, wAdjQ5 [maxLPCOrder]int16
	var predQ8 [maxLPCOrder]uint8
	var ecIx [maxLPCOrder]int16
	order := cb.order
	invQStepQ6, ratesQ5 := nlsfEncTables(cb)
	nlsfStabilize(nlsfQ15[:order], cb.deltaMinQ15)
	errQ24 := sc.errQ24[:cb.nVectors]
	nlsfVQ(errQ24, nlsfQ15, cb.cb1NLSFQ8, cb.cb1WghtQ9, cb.nVectors, order)
	nSurvivors = min(nSurvivors, cb.nVectors)
	tempIndices1 := sc.tempIndices1[:nSurvivors]
	insertionSortIncreasing(errQ24, tempIndices1, cb.nVectors, nSurvivors)
	rdQ25 := sc.rdQ25[:nSurvivors]
	for s := 0; s < nSurvivors; s++ {
		ind1 := tempIndices1[s]
		cbElem := cb.cb1NLSFQ8[ind1*order:]
		cbWght := cb.cb1WghtQ9[ind1*order:]
		for i := 0; i < order; i++ {
			nlsfTmpQ15[i] = int16(uint16(cbElem[i]) << 7)
			wTmpQ9 := int32(cbWght[i])
			resQ10[i] = int16(smulbb(int32(nlsfQ15[i])-int32(nlsfTmpQ15[i]), wTmpQ9) >> 14)
			wAdjQ5[i] = int16(div32varQ(int32(wQ2[i]), smulbb(wTmpQ9, wTmpQ9), 21))
		}
		nlsfUnpack(&ecIx, &predQ8, cb, ind1)
		rdQ25[s] = nlsfDelDecQuant(sc.tempIndices2[s*maxLPCOrder:], resQ10[:], wAdjQ5[:], predQ8[:], ecIx[:],
			ratesQ5, int(cb.quantStepSizeQ16), invQStepQ6, nlsfMuQ20, order)
		icdf := cb.cb1ICDF[(signalType>>1)*cb.nVectors:]
		var probQ8 int32
		if ind1 == 0 {
			probQ8 = 256 - int32(icdf[ind1])
		} else {
			probQ8 = int32(icdf[ind1-1]) - int32(icdf[ind1])
		}
		bitsQ7 := (8 << 7) - lin2log(probQ8)
		rdQ25[s] = smlabb(rdQ25[s], bitsQ7, nlsfMuQ20>>2)
	}
	var bestIndex [1]int
	insertionSortIncreasing(rdQ25, bestIndex[:], nSurvivors, 1)
	nlsfIndices[0] = int8(tempIndices1[bestIndex[0]])
	copy(nlsfIndices[1:1+order], sc.tempIndices2[bestIndex[0]*maxLPCOrder:bestIndex[0]*maxLPCOrder+order])
	nlsfDecode(nlsfQ15, nlsfIndices, cb)
	return rdQ25[0]
}

// nlsfVQ is silk_NLSF_VQ.
func nlsfVQ(errQ24 []int32, inQ15 []int16, cbQ8 []uint8, wghtQ9 []int16, K, order int) {
	for i := 0; i < K; i++ {
		cb := cbQ8[i*order : (i+1)*order]
		w := wghtQ9[i*order : (i+1)*order]
		var sumErrorQ24, predQ24 int32
		for m := order - 2; m >= 0; m -= 2 {
			diffQ15 := int32(inQ15[m+1]) - int32(cb[m+1])<<7
			diffwQ24 := smulbb(diffQ15, int32(w[m+1]))
			sumErrorQ24 += absInt32(diffwQ24 - predQ24>>1)
			predQ24 = diffwQ24
			diffQ15 = int32(inQ15[m]) - int32(cb[m])<<7
			diffwQ24 = smulbb(diffQ15, int32(w[m]))
			sumErrorQ24 += absInt32(diffwQ24 - predQ24>>1)
			predQ24 = diffwQ24
		}
		errQ24[i] = sumErrorQ24
	}
}

// nlsfDelDecQuant is silk_NLSF_del_dec_quant.
func nlsfDelDecQuant(indices []int8, xQ10, wQ5 []int16, predCoefQ8 []uint8, ecIx []int16, ecRatesQ5 []uint8,
	quantStepSizeQ16 int, invQuantStepSizeQ6 int16, muQ20 int32, order int) int32 {
	var indSort [nlsfQuantDD]int
	var ind [nlsfQuantDD][maxLPCOrder]int8
	var prevOutQ10 [2 * nlsfQuantDD]int16
	var rdQ25 [2 * nlsfQuantDD]int32
	var rdMinQ25, rdMaxQ25 [nlsfQuantDD]int32
	var out0Table, out1Table [2 * nlsfQuantMaxExt]int32
	const adj = 102 // SILK_FIX_CONST(NLSF_QUANT_LEVEL_ADJ, 10)
	qs := int32(quantStepSizeQ16)
	for i := -nlsfQuantMaxExt; i <= nlsfQuantMaxExt-1; i++ {
		out0 := int16(i << 10)
		out1 := out0 + 1024
		if i > 0 {
			out0 -= adj
			out1 -= adj
		} else if i == 0 {
			out1 -= adj
		} else if i == -1 {
			out0 += adj
		} else {
			out0 += adj
			out1 += adj
		}
		out0Table[i+nlsfQuantMaxExt] = smulbb(int32(out0), qs) >> 16
		out1Table[i+nlsfQuantMaxExt] = smulbb(int32(out1), qs) >> 16
	}
	nStates := 1
	rdQ25[0] = 0
	prevOutQ10[0] = 0
	for i := order - 1; i >= 0; i-- {
		rates := ecRatesQ5[ecIx[i]:]
		inQ10 := int32(xQ10[i])
		for j := 0; j < nStates; j++ {
			predQ10 := smulbb(int32(int16(predCoefQ8[i])), int32(prevOutQ10[j])) >> 8
			resQ10 := inQ10 - predQ10
			indTmp := int(smulbb(int32(invQuantStepSizeQ6), resQ10) >> 16)
			indTmp = limitInt(indTmp, -nlsfQuantMaxExt, nlsfQuantMaxExt-1)
			ind[j][i] = int8(indTmp)
			out0 := int16(out0Table[indTmp+nlsfQuantMaxExt] + predQ10)
			out1 := int16(out1Table[indTmp+nlsfQuantMaxExt] + predQ10)
			prevOutQ10[j] = out0
			prevOutQ10[j+nStates] = out1
			var rate0, rate1 int32
			if indTmp+1 >= nlsfQuantMaxAmp {
				if indTmp+1 == nlsfQuantMaxAmp {
					rate0 = int32(rates[indTmp+nlsfQuantMaxAmp])
					rate1 = 280
				} else {
					rate0 = smlabb(280-43*nlsfQuantMaxAmp, 43, int32(indTmp))
					rate1 = rate0 + 43
				}
			} else if indTmp <= -nlsfQuantMaxAmp {
				if indTmp == -nlsfQuantMaxAmp {
					rate0 = 280
					rate1 = int32(rates[indTmp+1+nlsfQuantMaxAmp])
				} else {
					rate0 = smlabb(280-43*nlsfQuantMaxAmp, -43, int32(indTmp))
					rate1 = rate0 - 43
				}
			} else {
				rate0 = int32(rates[indTmp+nlsfQuantMaxAmp])
				rate1 = int32(rates[indTmp+1+nlsfQuantMaxAmp])
			}
			rdTmp := rdQ25[j]
			diff := inQ10 - int32(out0)
			rdQ25[j] = smlabb(rdTmp+smulbb(diff, diff)*int32(wQ5[i]), muQ20, rate0)
			diff = inQ10 - int32(out1)
			rdQ25[j+nStates] = smlabb(rdTmp+smulbb(diff, diff)*int32(wQ5[i]), muQ20, rate1)
		}
		if nStates <= nlsfQuantDD/2 {
			for j := 0; j < nStates; j++ {
				ind[j+nStates][i] = ind[j][i] + 1
			}
			nStates <<= 1
			for j := nStates; j < nlsfQuantDD; j++ {
				ind[j][i] = ind[j-nStates][i]
			}
		} else {
			for j := 0; j < nlsfQuantDD; j++ {
				if rdQ25[j] > rdQ25[j+nlsfQuantDD] {
					rdMaxQ25[j] = rdQ25[j]
					rdMinQ25[j] = rdQ25[j+nlsfQuantDD]
					rdQ25[j] = rdMinQ25[j]
					rdQ25[j+nlsfQuantDD] = rdMaxQ25[j]
					prevOutQ10[j], prevOutQ10[j+nlsfQuantDD] = prevOutQ10[j+nlsfQuantDD], prevOutQ10[j]
					indSort[j] = j + nlsfQuantDD
				} else {
					rdMinQ25[j] = rdQ25[j]
					rdMaxQ25[j] = rdQ25[j+nlsfQuantDD]
					indSort[j] = j
				}
			}
			// Each pass zeroes one RD_min and saturates one RD_max, so the
			// loop ends within nlsfQuantDD passes.
			for {
				minMax := int32(int32Max)
				maxMin := int32(0)
				indMinMax, indMaxMin := 0, 0
				for j := 0; j < nlsfQuantDD; j++ {
					if minMax > rdMaxQ25[j] {
						minMax = rdMaxQ25[j]
						indMinMax = j
					}
					if maxMin < rdMinQ25[j] {
						maxMin = rdMinQ25[j]
						indMaxMin = j
					}
				}
				if minMax >= maxMin {
					break
				}
				indSort[indMaxMin] = indSort[indMinMax] ^ nlsfQuantDD
				rdQ25[indMaxMin] = rdQ25[indMinMax+nlsfQuantDD]
				prevOutQ10[indMaxMin] = prevOutQ10[indMinMax+nlsfQuantDD]
				rdMinQ25[indMaxMin] = 0
				rdMaxQ25[indMinMax] = int32Max
				ind[indMaxMin] = ind[indMinMax]
			}
			for j := 0; j < nlsfQuantDD; j++ {
				ind[j][i] += int8(indSort[j] >> nlsfQuantDDLog2)
			}
		}
	}
	indTmp := 0
	minQ25 := int32(int32Max)
	for j := 0; j < 2*nlsfQuantDD; j++ {
		if minQ25 > rdQ25[j] {
			minQ25 = rdQ25[j]
			indTmp = j
		}
	}
	for j := 0; j < order; j++ {
		indices[j] = ind[indTmp&(nlsfQuantDD-1)][j]
	}
	indices[0] += int8(indTmp >> nlsfQuantDDLog2)
	return minQ25
}

// corrVector is silk_corrVector_FIX.
func corrVector(x []int16, xo int, t []int16, L, order int, Xt []int32, rshifts int) {
	p1 := xo + order - 1
	if rshifts > 0 {
		for lag := 0; lag < order; lag++ {
			var ip int32
			for i := 0; i < L; i++ {
				ip += smulbb(int32(x[p1+i]), int32(t[i])) >> uint(rshifts)
			}
			Xt[lag] = ip
			p1--
		}
	} else {
		for lag := 0; lag < order; lag++ {
			Xt[lag] = innerProd(x[p1:], t, L)
			p1--
		}
	}
}

// corrMatrix is silk_corrMatrix_FIX; x[xo:] is the x vector.
func corrMatrix(x []int16, xo, L, order int, XX []int32) (nrg int32, rshifts int) {
	nrg, rshifts = sumSqrShift(x[xo : xo+L+order-1])
	rs := uint(rshifts)
	energy := nrg
	for i := 0; i < order-1; i++ {
		energy -= smulbb(int32(x[xo+i]), int32(x[xo+i])) >> rs
	}
	XX[0] = energy
	p1 := xo + order - 1
	for j := 1; j < order; j++ {
		energy -= smulbb(int32(x[p1+L-j]), int32(x[p1+L-j])) >> rs
		energy += smulbb(int32(x[p1-j]), int32(x[p1-j])) >> rs
		XX[j*order+j] = energy
	}
	p2 := xo + order - 2
	if rshifts > 0 {
		for lag := 1; lag < order; lag++ {
			energy = 0
			for i := 0; i < L; i++ {
				energy += smulbb(int32(x[p1+i]), int32(x[p2+i])) >> rs
			}
			XX[lag*order] = energy
			XX[lag] = energy
			for j := 1; j < order-lag; j++ {
				energy -= smulbb(int32(x[p1+L-j]), int32(x[p2+L-j])) >> rs
				energy += smulbb(int32(x[p1-j]), int32(x[p2-j])) >> rs
				XX[(lag+j)*order+j] = energy
				XX[j*order+lag+j] = energy
			}
			p2--
		}
	} else {
		for lag := 1; lag < order; lag++ {
			energy = innerProd(x[p1:], x[p2:], L)
			XX[lag*order] = energy
			XX[lag] = energy
			for j := 1; j < order-lag; j++ {
				energy -= smulbb(int32(x[p1+L-j]), int32(x[p2+L-j]))
				energy = smlabb(energy, int32(x[p1-j]), int32(x[p2-j]))
				XX[(lag+j)*order+j] = energy
				XX[j*order+lag+j] = energy
			}
			p2--
		}
	}
	return nrg, rshifts
}

// findLTP is silk_find_LTP_FIX; r[ro:] is the residual of the frame.
func findLTP(XXLTPQ17, xXLTPQ17 []int32, r []int16, ro int, lag *[maxNbSubfr]int, subfrLength, nbSubfr int) {
	for k := 0; k < nbSubfr; k++ {
		XX := XXLTPQ17[k*ltpOrder*ltpOrder : (k+1)*ltpOrder*ltpOrder]
		xX := xXLTPQ17[k*ltpOrder : (k+1)*ltpOrder]
		lagO := ro - (lag[k] + ltpOrder/2)
		xx, xxShifts := sumSqrShift(r[ro : ro+subfrLength+ltpOrder])
		nrg, XXShifts := corrMatrix(r, lagO, subfrLength, ltpOrder, XX)
		extraShifts := xxShifts - XXShifts
		var xXShifts int
		if extraShifts > 0 {
			xXShifts = xxShifts
			for i := range XX {
				XX[i] >>= uint(extraShifts)
			}
			nrg >>= uint(extraShifts)
		} else if extraShifts < 0 {
			xXShifts = XXShifts
			xx >>= uint(-extraShifts)
		} else {
			xXShifts = xxShifts
		}
		corrVector(r, lagO, r[ro:], subfrLength, ltpOrder, xX, xXShifts)
		temp := smlawb(1, nrg, fixcf(0.03, 16))
		temp = max(temp, xx)
		for i := range XX {
			XX[i] = int32((int64(XX[i]) << 17) / int64(temp))
		}
		for i := range xX {
			xX[i] = int32((int64(xX[i]) << 17) / int64(temp))
		}
		ro += subfrLength
	}
}

// vqWMatEC is silk_VQ_WMat_EC_c.
func vqWMatEC(ind *int8, resNrgQ15, rateDistQ8 *int32, gainQ7 *int, XX, xX []int32, cbQ7 []int8,
	cbGainQ7, clQ5 []uint8, subfrLen int, maxGainQ7 int32, L int) {
	var negXXQ24 [5]int32
	for i := 0; i < 5; i++ {
		negXXQ24[i] = -(xX[i] << 7)
	}
	*rateDistQ8 = int32Max
	*resNrgQ15 = int32Max
	*ind = 0
	for k := 0; k < L; k++ {
		cb := cbQ7[k*ltpOrder : k*ltpOrder+ltpOrder]
		c0, c1, c2, c3, c4 := int32(cb[0]), int32(cb[1]), int32(cb[2]), int32(cb[3]), int32(cb[4])
		gainTmpQ7 := int32(cbGainQ7[k])
		sum1Q15 := fixc(1.001, 15)
		penalty := max(gainTmpQ7-maxGainQ7, 0) << 11
		sum2Q24 := negXXQ24[0] + XX[1]*c1
		sum2Q24 += XX[2] * c2
		sum2Q24 += XX[3] * c3
		sum2Q24 += XX[4] * c4
		sum2Q24 <<= 1
		sum2Q24 += XX[0] * c0
		sum1Q15 = smlawb(sum1Q15, sum2Q24, c0)
		sum2Q24 = negXXQ24[1] + XX[7]*c2
		sum2Q24 += XX[8] * c3
		sum2Q24 += XX[9] * c4
		sum2Q24 <<= 1
		sum2Q24 += XX[6] * c1
		sum1Q15 = smlawb(sum1Q15, sum2Q24, c1)
		sum2Q24 = negXXQ24[2] + XX[13]*c3
		sum2Q24 += XX[14] * c4
		sum2Q24 <<= 1
		sum2Q24 += XX[12] * c2
		sum1Q15 = smlawb(sum1Q15, sum2Q24, c2)
		sum2Q24 = negXXQ24[3] + XX[19]*c4
		sum2Q24 <<= 1
		sum2Q24 += XX[18] * c3
		sum1Q15 = smlawb(sum1Q15, sum2Q24, c3)
		sum2Q24 = negXXQ24[4] << 1
		sum2Q24 += XX[24] * c4
		sum1Q15 = smlawb(sum1Q15, sum2Q24, c4)
		if sum1Q15 >= 0 {
			bitsResQ8 := smulbb(int32(subfrLen), lin2log(sum1Q15+penalty)-(15<<7))
			bitsTotQ8 := bitsResQ8 + int32(clQ5[k])<<(3-1)
			if bitsTotQ8 <= *rateDistQ8 {
				*rateDistQ8 = bitsTotQ8
				*resNrgQ15 = sum1Q15 + penalty
				*ind = int8(k)
				*gainQ7 = int(gainTmpQ7)
			}
		}
	}
}

var (
	ltpGainBitsQ5Ptrs = [3][]uint8{tLTP_gain_BITS_Q5_0[:], tLTP_gain_BITS_Q5_1[:], tLTP_gain_BITS_Q5_2[:]}
	ltpVQGainPtrsQ7   = [3][]uint8{tLTP_gain_vq_0_gain[:], tLTP_gain_vq_1_gain[:], tLTP_gain_vq_2_gain[:]}
)

// quantLTPGains is silk_quant_LTP_gains.
func quantLTPGains(BQ14 []int16, cbkIndex *[maxNbSubfr]int8, periodicityIndex *int8, sumLogGainQ7 *int32,
	predGainDBQ7 *int, XXQ17, xXQ17 []int32, subfrLen, nbSubfr int) {
	var tempIdx [maxNbSubfr]int8
	minRateDistQ7 := int32(int32Max)
	var bestSumLogGainQ7, resNrgQ15 int32
	for k := 0; k < 3; k++ {
		gainSafety := fixc(0.4, 7)
		clQ5 := ltpGainBitsQ5Ptrs[k]
		cbQ7 := ltpVQPtrsQ7[k]
		cbGainQ7 := ltpVQGainPtrsQ7[k]
		cbkSize := int(tLTP_vq_sizes[k])
		resNrgQ15 = 0
		var rateDistQ7 int32
		sumLogGainTmpQ7 := *sumLogGainQ7
		for j := 0; j < nbSubfr; j++ {
			maxGainQ7 := log2lin((fixc(250.0/6.0, 7)-sumLogGainTmpQ7)+fixc(7, 7)) - gainSafety
			var resNrgQ15Subfr, rateDistQ7Subfr int32
			var gainQ7 int
			vqWMatEC(&tempIdx[j], &resNrgQ15Subfr, &rateDistQ7Subfr, &gainQ7,
				XXQ17[j*ltpOrder*ltpOrder:], xXQ17[j*ltpOrder:], cbQ7, cbGainQ7, clQ5, subfrLen, maxGainQ7, cbkSize)
			resNrgQ15 = addPosSat32(resNrgQ15, resNrgQ15Subfr)
			rateDistQ7 = addPosSat32(rateDistQ7, rateDistQ7Subfr)
			sumLogGainTmpQ7 = max(0, sumLogGainTmpQ7+lin2log(gainSafety+int32(gainQ7))-fixc(7, 7))
		}
		if rateDistQ7 <= minRateDistQ7 {
			minRateDistQ7 = rateDistQ7
			*periodicityIndex = int8(k)
			copy(cbkIndex[:nbSubfr], tempIdx[:nbSubfr])
			bestSumLogGainQ7 = sumLogGainTmpQ7
		}
	}
	cbQ7 := ltpVQPtrsQ7[*periodicityIndex]
	for j := 0; j < nbSubfr; j++ {
		for k := 0; k < ltpOrder; k++ {
			BQ14[j*ltpOrder+k] = int16(int32(cbQ7[int(cbkIndex[j])*ltpOrder+k]) << 7)
		}
	}
	// As in libopus, the residual energy used below is the one of the last
	// periodicity tried.
	if nbSubfr == 2 {
		resNrgQ15 >>= 1
	} else {
		resNrgQ15 >>= 2
	}
	*sumLogGainQ7 = bestSumLogGainQ7
	*predGainDBQ7 = int(smulbb(-3, lin2log(resNrgQ15)-(15<<7)))
}

// ltpScaleCtrl is silk_LTP_scale_ctrl_FIX.
func (e *encChan) ltpScaleCtrl(ctrl *encCtrl, condCoding int) {
	if condCoding == codeIndependently {
		roundLoss := int32(e.packetLossPerc * e.nFramesPerPacket)
		if e.lbrrFlag != 0 {
			roundLoss = 2 + smulbb(roundLoss, roundLoss)/100
		}
		v := smulbb(int32(ctrl.ltpPredCodGainQ7), roundLoss)
		idx := 0
		if v > log2lin(128*7+2900-int32(e.snrDBQ7)) {
			idx++
		}
		if v > log2lin(128*7+3900-int32(e.snrDBQ7)) {
			idx++
		}
		e.indices.ltpScaleIndex = int8(idx)
	} else {
		e.indices.ltpScaleIndex = 0
	}
	ctrl.ltpScaleQ14 = int(tLTPScales_table_Q14[e.indices.ltpScaleIndex])
}

// ltpAnalysisFilter is silk_LTP_analysis_filter_FIX; x[xo:] is the input.
func ltpAnalysisFilter(ltpRes []int16, x []int16, xo int, ltpCoefQ14 []int16, pitchL *[maxNbSubfr]int,
	invGainsQ16 *[maxNbSubfr]int32, subfrLength, nbSubfr, preLength int) {
	ro := 0
	for k := 0; k < nbSubfr; k++ {
		xl := xo - pitchL[k]
		b := ltpCoefQ14[k*ltpOrder : k*ltpOrder+ltpOrder]
		b0, b1, b2, b3, b4 := int32(b[0]), int32(b[1]), int32(b[2]), int32(b[3]), int32(b[4])
		for i := 0; i < subfrLength+preLength; i++ {
			ltpEst := smulbb(int32(x[xl+ltpOrder/2]), b0)
			ltpEst = smlabb(ltpEst, int32(x[xl+1]), b1)
			ltpEst = smlabb(ltpEst, int32(x[xl]), b2)
			ltpEst = smlabb(ltpEst, int32(x[xl-1]), b3)
			ltpEst = smlabb(ltpEst, int32(x[xl-2]), b4)
			ltpEst = rshiftRound(ltpEst, 14)
			v := int16(sat16(int32(x[xo+i]) - ltpEst))
			ltpRes[ro+i] = int16(smulwb(invGainsQ16[k], int32(v)))
			xl++
		}
		ro += subfrLength + preLength
		xo += subfrLength
	}
}

// residualEnergy is silk_residual_energy_FIX.
func residualEnergy(nrgs *[maxNbSubfr]int32, nrgsQ *[maxNbSubfr]int, x []int16, aQ12 *[2][maxLPCOrder]int16,
	gains *[maxNbSubfr]int32, subfrLength, nbSubfr, order int, lpcRes []int16) {
	offset := order + subfrLength
	xo := 0
	half := maxNbSubfr >> 1
	lpcRes = lpcRes[:half*offset]
	for i := 0; i < nbSubfr>>1; i++ {
		lpcAnalysisFilterEnc(lpcRes, x[xo:], aQ12[i][:order], half*offset, order)
		ro := order
		for j := 0; j < half; j++ {
			nrg, rshift := sumSqrShift(lpcRes[ro : ro+subfrLength])
			nrgs[i*half+j] = nrg
			nrgsQ[i*half+j] = -rshift
			ro += offset
		}
		xo += half * offset
	}
	for i := 0; i < nbSubfr; i++ {
		lz1 := clz32(nrgs[i]) - 1
		lz2 := clz32(gains[i]) - 1
		tmp32 := gains[i] << uint(lz2)
		tmp32 = smmul(tmp32, tmp32)
		nrgs[i] = smmul(tmp32, nrgs[i]<<uint(lz1))
		nrgsQ[i] += int(lz1) + 2*int(lz2) - 32 - 32
	}
}

// processGains is silk_process_gains_FIX.
func (e *encChan) processGains(ctrl *encCtrl, condCoding int) {
	ss := &e.sShape
	if e.indices.signalType == typeVoiced {
		sQ16 := -sigmQ15(rshiftRound(int32(ctrl.ltpPredCodGainQ7)-fixc(12.0, 7), 4))
		for k := 0; k < e.nbSubfr; k++ {
			ctrl.gainsQ16[k] = smlawb(ctrl.gainsQ16[k], ctrl.gainsQ16[k], sQ16)
		}
	}
	invMaxSqrValQ16 := log2lin(smulwb(fixc(21+16/0.33, 7)-int32(e.snrDBQ7), fixc(0.33, 16))) / int32(e.subfrLength)
	for k := 0; k < e.nbSubfr; k++ {
		resNrg := ctrl.resNrg[k]
		resNrgPart := smulww(resNrg, invMaxSqrValQ16)
		if ctrl.resNrgQ[k] > 0 {
			resNrgPart = rshiftRound(resNrgPart, uint(ctrl.resNrgQ[k]))
		} else if resNrgPart >= int32Max>>uint(-ctrl.resNrgQ[k]) {
			resNrgPart = int32Max
		} else {
			resNrgPart <<= uint(-ctrl.resNrgQ[k])
		}
		gain := ctrl.gainsQ16[k]
		gainSquared := addSat32(resNrgPart, smmul(gain, gain))
		if gainSquared < int16Max {
			gainSquared = smlaww(resNrgPart<<16, gain, gain)
			gain = sqrtApprox(gainSquared)
			gain = min(gain, int32Max>>8)
			ctrl.gainsQ16[k] = lshiftSat32(gain, 8)
		} else {
			gain = sqrtApprox(gainSquared)
			gain = min(gain, int32Max>>16)
			ctrl.gainsQ16[k] = lshiftSat32(gain, 16)
		}
	}
	ctrl.gainsUnqQ16 = ctrl.gainsQ16
	ctrl.lastGainIndexPrev = ss.lastGainIndex
	gainsQuant(&e.indices.gainsIndices, &ctrl.gainsQ16, &ss.lastGainIndex, condCoding == codeConditionally, e.nbSubfr)
	if e.indices.signalType == typeVoiced {
		if int32(ctrl.ltpPredCodGainQ7)+int32(e.inputTiltQ15>>8) > fixc(1.0, 7) {
			e.indices.quantOffsetType = 0
		} else {
			e.indices.quantOffsetType = 1
		}
	}
	quantOffsetQ10 := int32(tQuantization_Offsets_Q10[int(e.indices.signalType>>1)*2+int(e.indices.quantOffsetType)])
	ctrl.lambdaQ10 = int(fixcf(1.2, 10) +
		smulbb(fixcf(-0.05, 10), int32(e.nStatesDelayedDecision)) +
		smulwb(fixcf(-0.2, 18), int32(e.speechActivityQ8)) +
		smulwb(fixcf(-0.1, 12), int32(ctrl.inputQualityQ14)) +
		smulwb(fixcf(-0.2, 12), int32(ctrl.codingQualityQ14)) +
		smulwb(fixcf(0.8, 16), quantOffsetQ10))
}

// findPredCoefs is silk_find_pred_coefs_FIX; resPitch[ro:] and x[xo:] are
// the frame (with history before them).
func (e *encChan) findPredCoefs(ctrl *encCtrl, resPitch []int16, ro int, x []int16, xo int, condCoding int) {
	var invGainsQ16, localGains [maxNbSubfr]int32
	var nlsfQ15 [maxLPCOrder]int16
	order := e.predictLPCOrder
	minGainQ16 := int32(int32Max >> 6)
	for i := 0; i < e.nbSubfr; i++ {
		minGainQ16 = min(minGainQ16, ctrl.gainsQ16[i])
	}
	for i := 0; i < e.nbSubfr; i++ {
		invGainsQ16[i] = div32varQ(minGainQ16, ctrl.gainsQ16[i], 16-2)
		invGainsQ16[i] = max(invGainsQ16[i], 100)
		localGains[i] = (1 << 16) / invGainsQ16[i]
	}
	lpcInPre := e.scr.lpcInPre[:e.nbSubfr*order+e.frameLength]
	if e.indices.signalType == typeVoiced {
		xXLTPQ17 := e.scr.xXLTPQ17[:e.nbSubfr*ltpOrder]
		XXLTPQ17 := e.scr.XXLTPQ17[:e.nbSubfr*ltpOrder*ltpOrder]
		findLTP(XXLTPQ17, xXLTPQ17, resPitch, ro, &ctrl.pitchL, e.subfrLength, e.nbSubfr)
		quantLTPGains(ctrl.ltpCoefQ14[:], &e.indices.ltpIndex, &e.indices.perIndex, &e.sumLogGainQ7,
			&ctrl.ltpPredCodGainQ7, XXLTPQ17, xXLTPQ17, e.subfrLength, e.nbSubfr)
		e.ltpScaleCtrl(ctrl, condCoding)
		ltpAnalysisFilter(lpcInPre, x, xo-order, ctrl.ltpCoefQ14[:], &ctrl.pitchL, &invGainsQ16,
			e.subfrLength, e.nbSubfr, order)
	} else {
		xp := xo - order
		po := 0
		for i := 0; i < e.nbSubfr; i++ {
			n := e.subfrLength + order
			for j := 0; j < n; j++ {
				lpcInPre[po+j] = int16(smulwb(invGainsQ16[i], int32(x[xp+j])))
			}
			po += n
			xp += e.subfrLength
		}
		clear(ctrl.ltpCoefQ14[:e.nbSubfr*ltpOrder])
		ctrl.ltpPredCodGainQ7 = 0
		e.sumLogGainQ7 = 0
	}
	var minInvGainQ30 int32
	if e.firstFrameAfterReset {
		minInvGainQ30 = fixcf(1.0/100, 30)
	} else {
		minInvGainQ30 = log2lin(smlawb(16<<7, int32(ctrl.ltpPredCodGainQ7), fixc(1.0/3, 16)))
		minInvGainQ30 = div32varQ(minInvGainQ30,
			smulww(10000, smlawb(fixc(0.25, 18), fixc(0.75, 18), int32(ctrl.codingQualityQ14))), 14)
	}
	e.findLPC(nlsfQ15[:], lpcInPre, minInvGainQ30)
	e.processNLSFs(&ctrl.predCoefQ12, nlsfQ15[:], e.prevNLSFqQ15[:])
	residualEnergy(&ctrl.resNrg, &ctrl.resNrgQ, lpcInPre, &ctrl.predCoefQ12, &localGains,
		e.subfrLength, e.nbSubfr, order, e.scr.lpcRes[:])
	e.prevNLSFqQ15 = nlsfQ15
}
