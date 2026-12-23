// Stereo analysis: ports of libopus silk/stereo_LR_to_MS.c,
// stereo_find_predictor.c, stereo_quant_pred.c and
// inner_prod_aligned.c (silk_inner_prod_aligned_scale).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

// innerProdAlignedScale is silk_inner_prod_aligned_scale.
func innerProdAlignedScale(x, y []int16, scale, n int) int32 {
	var sum int32
	for i := 0; i < n; i++ {
		sum += smulbb(int32(x[i]), int32(y[i])) >> uint(scale)
	}
	return sum
}

// stereoFindPredictor is silk_stereo_find_predictor.
func stereoFindPredictor(ratioQ14 *int32, x, y []int16, midResAmpQ0 []int32, length int, smoothCoefQ16 int32) int32 {
	nrgx, scale1 := sumSqrShift(x[:length])
	nrgy, scale2 := sumSqrShift(y[:length])
	scale := max(scale1, scale2)
	scale = scale + (scale & 1)
	nrgy >>= uint(scale - scale2)
	nrgx >>= uint(scale - scale1)
	nrgx = max(nrgx, 1)
	corr := innerProdAlignedScale(x, y, scale, length)
	predQ13 := div32varQ(corr, nrgx, 13)
	predQ13 = limit32(predQ13, -(1 << 14), 1<<14)
	pred2Q10 := smulwb(predQ13, predQ13)
	smoothCoefQ16 = max(smoothCoefQ16, absInt32(pred2Q10))
	scale >>= 1
	midResAmpQ0[0] = smlawb(midResAmpQ0[0], sqrtApprox(nrgx)<<uint(scale)-midResAmpQ0[0], smoothCoefQ16)
	nrgy -= smulwb(corr, predQ13) << (3 + 1)
	nrgy += smulwb(nrgx, pred2Q10) << 6
	midResAmpQ0[1] = smlawb(midResAmpQ0[1], sqrtApprox(nrgy)<<uint(scale)-midResAmpQ0[1], smoothCoefQ16)
	*ratioQ14 = div32varQ(midResAmpQ0[1], max(midResAmpQ0[0], 1), 14)
	*ratioQ14 = limit32(*ratioQ14, 0, 32767)
	return predQ13
}

// stereoQuantPred is silk_stereo_quant_pred.
func stereoQuantPred(predQ13 *[2]int32, ix *[2][3]int8) {
	var quantPredQ13 int32
	for n := 0; n < 2; n++ {
		errMinQ13 := int32(int32Max)
	search:
		for i := 0; i < stereoQuantTabSize-1; i++ {
			lowQ13 := int32(tStereo_pred_quant_Q13[i])
			stepQ13 := smulwb(int32(tStereo_pred_quant_Q13[i+1])-lowQ13, fixc(0.5/stereoQuantSubSteps, 16))
			for j := 0; j < stereoQuantSubSteps; j++ {
				lvlQ13 := smlabb(lowQ13, stepQ13, int32(2*j+1))
				errQ13 := absInt32(predQ13[n] - lvlQ13)
				if errQ13 < errMinQ13 {
					errMinQ13 = errQ13
					quantPredQ13 = lvlQ13
					ix[n][0] = int8(i)
					ix[n][1] = int8(j)
				} else {
					break search
				}
			}
		}
		ix[n][2] = ix[n][0] / 3
		ix[n][0] -= ix[n][2] * 3
		predQ13[n] = quantPredQ13
	}
	predQ13[0] -= predQ13[1]
}

// stereoScratch holds the VARDECL buffers of silk_stereo_LR_to_MS.
type stereoScratch struct {
	side   [maxFrameLength + 2]int16
	lpMid  [maxFrameLength]int16
	hpMid  [maxFrameLength]int16
	lpSide [maxFrameLength]int16
	hpSide [maxFrameLength]int16
}

// stereoLRToMS is silk_stereo_LR_to_MS. buf1 and buf2 are the two
// channels' inputBuf arrays (x1 = buf1[2:], mid = buf1[0:]).
func (st *stereoEncState) lrToMS(sc *stereoScratch, buf1, buf2 []int16, ix *[2][3]int8, midOnlyFlag *int8,
	midSideRatesBps *[2]int32, totalRateBps int32, prevSpeechActQ8 int, toMono bool, fsKHz, frameLength int) {
	mid := buf1
	side := sc.side[:frameLength+2]
	for n := 0; n < frameLength+2; n++ {
		sum := int32(buf1[n]) + int32(buf2[n])
		diff := int32(buf1[n]) - int32(buf2[n])
		mid[n] = int16(rshiftRound(sum, 1))
		side[n] = int16(sat16(rshiftRound(diff, 1)))
	}
	copy(mid[:2], st.sMid[:])
	copy(side[:2], st.sSide[:])
	copy(st.sMid[:], mid[frameLength:frameLength+2])
	copy(st.sSide[:], side[frameLength:frameLength+2])
	lpMid, hpMid := sc.lpMid[:frameLength], sc.hpMid[:frameLength]
	for n := 0; n < frameLength; n++ {
		sum := rshiftRound(int32(mid[n])+int32(mid[n+2])+int32(mid[n+1])<<1, 2)
		lpMid[n] = int16(sum)
		hpMid[n] = int16(int32(mid[n+1]) - sum)
	}
	lpSide, hpSide := sc.lpSide[:frameLength], sc.hpSide[:frameLength]
	for n := 0; n < frameLength; n++ {
		sum := rshiftRound(int32(side[n])+int32(side[n+2])+int32(side[n+1])<<1, 2)
		lpSide[n] = int16(sum)
		hpSide[n] = int16(int32(side[n+1]) - sum)
	}
	is10msFrame := frameLength == 10*fsKHz
	var smoothCoefQ16 int32
	if is10msFrame {
		smoothCoefQ16 = fixc(0.01/2, 16)
	} else {
		smoothCoefQ16 = fixc(0.01, 16)
	}
	smoothCoefQ16 = smulwb(smulbb(int32(prevSpeechActQ8), int32(prevSpeechActQ8)), smoothCoefQ16)
	var predQ13 [2]int32
	var lpRatioQ14, hpRatioQ14 int32
	predQ13[0] = stereoFindPredictor(&lpRatioQ14, lpMid, lpSide, st.midSideAmpQ0[0:2], frameLength, smoothCoefQ16)
	predQ13[1] = stereoFindPredictor(&hpRatioQ14, hpMid, hpSide, st.midSideAmpQ0[2:4], frameLength, smoothCoefQ16)
	fracQ16 := smlabb(hpRatioQ14, lpRatioQ14, 3)
	fracQ16 = min(fracQ16, fixc(1, 16))
	if is10msFrame {
		totalRateBps -= 1200
	} else {
		totalRateBps -= 600
	}
	if totalRateBps < 1 {
		totalRateBps = 1
	}
	minMidRateBps := smlabb(2000, int32(fsKHz), 600)
	frac3Q16 := 3 * fracQ16
	var widthQ14 int32
	midSideRatesBps[0] = div32varQ(totalRateBps, fixc(8+5, 16)+frac3Q16, 16+3)
	if midSideRatesBps[0] < minMidRateBps {
		midSideRatesBps[0] = minMidRateBps
		midSideRatesBps[1] = totalRateBps - midSideRatesBps[0]
		widthQ14 = div32varQ(midSideRatesBps[1]<<1-minMidRateBps,
			smulwb(fixc(1, 16)+frac3Q16, minMidRateBps), 14+2)
		widthQ14 = limit32(widthQ14, 0, fixc(1, 14))
	} else {
		midSideRatesBps[1] = totalRateBps - midSideRatesBps[0]
		widthQ14 = fixc(1, 14)
	}
	st.smthWidthQ14 = int16(smlawb(int32(st.smthWidthQ14), widthQ14-int32(st.smthWidthQ14), smoothCoefQ16))
	smth := int32(st.smthWidthQ14)
	*midOnlyFlag = 0
	if toMono {
		widthQ14 = 0
		predQ13[0] = 0
		predQ13[1] = 0
		stereoQuantPred(&predQ13, ix)
	} else if st.widthPrevQ14 == 0 &&
		(8*totalRateBps < 13*minMidRateBps || smulwb(fracQ16, smth) < fixc(0.05, 14)) {
		predQ13[0] = smulbb(smth, predQ13[0]) >> 14
		predQ13[1] = smulbb(smth, predQ13[1]) >> 14
		stereoQuantPred(&predQ13, ix)
		widthQ14 = 0
		predQ13[0] = 0
		predQ13[1] = 0
		midSideRatesBps[0] = totalRateBps
		midSideRatesBps[1] = 0
		*midOnlyFlag = 1
	} else if st.widthPrevQ14 != 0 &&
		(8*totalRateBps < 11*minMidRateBps || smulwb(fracQ16, smth) < fixc(0.02, 14)) {
		predQ13[0] = smulbb(smth, predQ13[0]) >> 14
		predQ13[1] = smulbb(smth, predQ13[1]) >> 14
		stereoQuantPred(&predQ13, ix)
		widthQ14 = 0
		predQ13[0] = 0
		predQ13[1] = 0
	} else if smth > fixc(0.95, 14) {
		stereoQuantPred(&predQ13, ix)
		widthQ14 = fixc(1, 14)
	} else {
		predQ13[0] = smulbb(smth, predQ13[0]) >> 14
		predQ13[1] = smulbb(smth, predQ13[1]) >> 14
		stereoQuantPred(&predQ13, ix)
		widthQ14 = smth
	}
	if *midOnlyFlag == 1 {
		st.silentSideLen += int16(frameLength - stereoInterpLenMs*fsKHz)
		if int(st.silentSideLen) < laShapeMs*fsKHz {
			*midOnlyFlag = 0
		} else {
			st.silentSideLen = 10000
		}
	} else {
		st.silentSideLen = 0
	}
	if *midOnlyFlag == 0 && midSideRatesBps[1] < 1 {
		midSideRatesBps[1] = 1
		midSideRatesBps[0] = max(1, totalRateBps-midSideRatesBps[1])
	}
	pred0Q13 := -int32(st.predPrevQ13[0])
	pred1Q13 := -int32(st.predPrevQ13[1])
	wQ24 := int32(st.widthPrevQ14) << 10
	denomQ16 := int32(1<<16) / int32(stereoInterpLenMs*fsKHz)
	delta0Q13 := -rshiftRound(smulbb(predQ13[0]-int32(st.predPrevQ13[0]), denomQ16), 16)
	delta1Q13 := -rshiftRound(smulbb(predQ13[1]-int32(st.predPrevQ13[1]), denomQ16), 16)
	deltawQ24 := smulwb(widthQ14-int32(st.widthPrevQ14), denomQ16) << 10
	x2 := buf2[1:]
	for n := 0; n < stereoInterpLenMs*fsKHz; n++ {
		pred0Q13 += delta0Q13
		pred1Q13 += delta1Q13
		wQ24 += deltawQ24
		sum := (int32(mid[n]) + int32(mid[n+2]) + int32(mid[n+1])<<1) << 9
		sum = smlawb(smulwb(wQ24, int32(side[n+1])), sum, pred0Q13)
		sum = smlawb(sum, int32(mid[n+1])<<11, pred1Q13)
		x2[n] = int16(sat16(rshiftRound(sum, 8)))
	}
	pred0Q13 = -predQ13[0]
	pred1Q13 = -predQ13[1]
	wQ24 = widthQ14 << 10
	for n := stereoInterpLenMs * fsKHz; n < frameLength; n++ {
		sum := (int32(mid[n]) + int32(mid[n+2]) + int32(mid[n+1])<<1) << 9
		sum = smlawb(smulwb(wQ24, int32(side[n+1])), sum, pred0Q13)
		sum = smlawb(sum, int32(mid[n+1])<<11, pred1Q13)
		x2[n] = int16(sat16(rshiftRound(sum, 8)))
	}
	st.predPrevQ13[0] = int16(predQ13[0])
	st.predPrevQ13[1] = int16(predQ13[1])
	st.widthPrevQ14 = int16(widthQ14)
}
