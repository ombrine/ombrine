// Table glue for the generated libopus SILK tables (tables_gen.go).
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package silk

// nlsfCB is silk_NLSF_CB_struct (decoder fields).
type nlsfCB struct {
	nVectors         int
	order            int
	quantStepSizeQ16 int32
	cb1NLSFQ8        []uint8
	cb1WghtQ9        []int16
	cb1ICDF          []uint8
	predQ8           []uint8
	ecSel            []uint8
	ecICDF           []uint8
	deltaMinQ15      []int16
}

var nlsfCBNBMB = nlsfCB{
	nVectors:         32,
	order:            10,
	quantStepSizeQ16: 11796, // SILK_FIX_CONST(0.18, 16)
	cb1NLSFQ8:        tNLSF_CB1_NB_MB_Q8[:],
	cb1WghtQ9:        tNLSF_CB1_Wght_Q9[:],
	cb1ICDF:          tNLSF_CB1_iCDF_NB_MB[:],
	predQ8:           tNLSF_PRED_NB_MB_Q8[:],
	ecSel:            tNLSF_CB2_SELECT_NB_MB[:],
	ecICDF:           tNLSF_CB2_iCDF_NB_MB[:],
	deltaMinQ15:      tNLSF_DELTA_MIN_NB_MB_Q15[:],
}

var nlsfCBWB = nlsfCB{
	nVectors:         32,
	order:            16,
	quantStepSizeQ16: 9830, // SILK_FIX_CONST(0.15, 16)
	cb1NLSFQ8:        tNLSF_CB1_WB_Q8[:],
	cb1WghtQ9:        tNLSF_CB1_WB_Wght_Q9[:],
	cb1ICDF:          tNLSF_CB1_iCDF_WB[:],
	predQ8:           tNLSF_PRED_WB_Q8[:],
	ecSel:            tNLSF_CB2_SELECT_WB[:],
	ecICDF:           tNLSF_CB2_iCDF_WB[:],
	deltaMinQ15:      tNLSF_DELTA_MIN_WB_Q15[:],
}

var ltpGainICDFPtrs = [3][]uint8{tLTP_gain_iCDF_0[:], tLTP_gain_iCDF_1[:], tLTP_gain_iCDF_2[:]}

var ltpVQPtrsQ7 = [3][]int8{tLTP_gain_vq_0[:], tLTP_gain_vq_1[:], tLTP_gain_vq_2[:]}

var lbrrFlagsICDFPtr = [2][]uint8{tLBRR_flags_2_iCDF[:], tLBRR_flags_3_iCDF[:]}

var shellCodeTables = [4][]uint8{tShell_code_table0[:], tShell_code_table1[:], tShell_code_table2[:], tShell_code_table3[:]}

// Resampler up2 HQ all-pass coefficients (resampler_rom.h).
var (
	resamplerUp2HQ0 = [3]int16{1746, 14986, 39083 - 65536}
	resamplerUp2HQ1 = [3]int16{6854, 25769, 55542 - 65536}
)
