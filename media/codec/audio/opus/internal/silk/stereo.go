// Stereo prediction: ports of libopus silk/stereo_decode_pred.c and
// stereo_MS_to_LR.c.
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

import "browser/media/codec/audio/opus/internal/ec"

// stereoState is stereo_dec_state.
type stereoState struct {
	predPrevQ13 [2]int32
	sMid        [2]int16
	sSide       [2]int16
}

// stereoDecodePred is silk_stereo_decode_pred.
func stereoDecodePred(rd *ec.Decoder, predQ13 *[2]int32) {
	var ix [2][3]int
	n := rd.ICDF(tStereo_pred_joint_iCDF[:], 8)
	ix[0][2] = n / 5
	ix[1][2] = n - 5*ix[0][2]
	for n := 0; n < 2; n++ {
		ix[n][0] = rd.ICDF(tUniform3_iCDF[:], 8)
		ix[n][1] = rd.ICDF(tUniform5_iCDF[:], 8)
	}
	for n := 0; n < 2; n++ {
		ix[n][0] += 3 * ix[n][2]
		low := int32(tStereo_pred_quant_Q13[ix[n][0]])
		step := smulwb(int32(tStereo_pred_quant_Q13[ix[n][0]+1])-low, 6554) // SILK_FIX_CONST(0.5/5, 16)
		predQ13[n] = smlabb(low, step, int32(2*ix[n][1]+1))
	}
	predQ13[0] -= predQ13[1]
}

// stereoDecodeMidOnly is silk_stereo_decode_mid_only.
func stereoDecodeMidOnly(rd *ec.Decoder) int {
	return rd.ICDF(tStereo_only_code_mid_iCDF[:], 8)
}

// msToLR is silk_stereo_MS_to_LR; x1 and x2 hold frameLength+2 samples.
func (st *stereoState) msToLR(x1, x2 []int16, predQ13 *[2]int32, fsKHz, frameLength int) {
	x1 = x1[:frameLength+2]
	x2 = x2[:frameLength+2]
	x1[0], x1[1] = st.sMid[0], st.sMid[1]
	x2[0], x2[1] = st.sSide[0], st.sSide[1]
	st.sMid[0], st.sMid[1] = x1[frameLength], x1[frameLength+1]
	st.sSide[0], st.sSide[1] = x2[frameLength], x2[frameLength+1]

	pred0 := st.predPrevQ13[0]
	pred1 := st.predPrevQ13[1]
	denomQ16 := int32(1<<16) / int32(stereoInterpLenMs*fsKHz)
	delta0 := rshiftRound(smulbb(predQ13[0]-st.predPrevQ13[0], denomQ16), 16)
	delta1 := rshiftRound(smulbb(predQ13[1]-st.predPrevQ13[1], denomQ16), 16)
	interp := min(stereoInterpLenMs*fsKHz, frameLength)
	n := 0
	for ; n < interp; n++ {
		pred0 += delta0
		pred1 += delta1
		sum := (int32(x1[n]) + int32(x1[n+2]) + int32(x1[n+1])<<1) << 9
		sum = smlawb(int32(x2[n+1])<<8, sum, pred0)
		sum = smlawb(sum, int32(x1[n+1])<<11, pred1)
		x2[n+1] = int16(sat16(rshiftRound(sum, 8)))
	}
	pred0 = predQ13[0]
	pred1 = predQ13[1]
	for ; n < frameLength; n++ {
		sum := (int32(x1[n]) + int32(x1[n+2]) + int32(x1[n+1])<<1) << 9
		sum = smlawb(int32(x2[n+1])<<8, sum, pred0)
		sum = smlawb(sum, int32(x1[n+1])<<11, pred1)
		x2[n+1] = int16(sat16(rshiftRound(sum, 8)))
	}
	st.predPrevQ13[0] = predQ13[0]
	st.predPrevQ13[1] = predQ13[1]
	for n := 0; n < frameLength; n++ {
		sum := int32(x1[n+1]) + int32(x2[n+1])
		diff := int32(x1[n+1]) - int32(x2[n+1])
		x1[n+1] = int16(sat16(sum))
		x2[n+1] = int16(sat16(diff))
	}
}
