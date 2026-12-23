// Band energy decoding: a port of libopus celt/quant_bands.c (decoder
// side, float build).
//
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2009 Xiph.Org Foundation
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package celt

import "browser/media/codec/audio/opus/internal/ec"

var (
	predCoef  = [4]float32{29440 / 32768., 26112 / 32768., 21248 / 32768., 16384 / 32768.}
	betaCoef  = [4]float32{30147 / 32768., 22282 / 32768., 12124 / 32768., 6554 / 32768.}
	betaIntra = float32(4915 / 32768.)
)

func unquantCoarseEnergy(start, end int, oldE []float32, intra bool, rd *ec.Decoder, c, lm int) {
	intraIdx := 0
	var coef, beta float32
	if intra {
		intraIdx = 1
		coef = 0
		beta = betaIntra
	} else {
		beta = betaCoef[lm]
		coef = predCoef[lm]
	}
	prob := eProbModel[(lm*2+intraIdx)*42 : (lm*2+intraIdx)*42+42]
	var prev [2]float32
	budget := int32(rd.Storage() * 8)
	for i := start; i < end; i++ {
		for ch := 0; ch < c; ch++ {
			var qi int
			tell := int32(rd.Tell())
			switch {
			case budget-tell >= 15:
				pi := 2 * min(i, 20)
				qi = rd.Laplace(uint32(prob[pi])<<7, int(prob[pi+1])<<6)
			case budget-tell >= 2:
				qi = rd.ICDF(smallEnergyICDF, 2)
				qi = (qi >> 1) ^ -(qi & 1)
			case budget-tell >= 1:
				if rd.BitLogp(1) {
					qi = -1
				}
			default:
				qi = -1
			}
			q := float32(qi)
			k := i + ch*nbEBands
			oldE[k] = max(-9, oldE[k])
			tmp := coef*oldE[k] + prev[ch] + q
			oldE[k] = tmp
			prev[ch] = prev[ch] + q - beta*q
		}
	}
}

func unquantFineEnergy(start, end int, oldE []float32, fineQuant *[nbEBands]int, rd *ec.Decoder, c int) {
	for i := start; i < end; i++ {
		if fineQuant[i] <= 0 {
			continue
		}
		for ch := 0; ch < c; ch++ {
			q2 := rd.Bits(uint(fineQuant[i]))
			offset := (float32(q2)+.5)*float32(int(1)<<(14-fineQuant[i]))*(1./16384) - .5
			oldE[i+ch*nbEBands] += offset
		}
	}
}

func unquantEnergyFinalise(start, end int, oldE []float32, fineQuant, finePriority *[nbEBands]int, bitsLeft int, rd *ec.Decoder, c int) {
	for prio := 0; prio < 2; prio++ {
		for i := start; i < end && bitsLeft >= c; i++ {
			if fineQuant[i] >= maxFineBits || finePriority[i] != prio {
				continue
			}
			for ch := 0; ch < c; ch++ {
				q2 := rd.Bits(1)
				offset := (float32(q2) - .5) * float32(int(1)<<(14-fineQuant[i]-1)) * (1. / 16384)
				oldE[i+ch*nbEBands] += offset
				bitsLeft--
			}
		}
	}
}
