// Band energy quantisation: a port of the encoder side of libopus
// celt/quant_bands.c (float build).
//
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2009 Xiph.Org Foundation
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package celt

import (
	"math"

	"browser/media/codec/audio/opus/internal/ec"
)

func lossDistortion(eb, oldEB []float32, start, end, length, c int) float32 {
	var dist float32
	for ch := 0; ch < c; ch++ {
		for i := start; i < end; i++ {
			d := eb[i+ch*length] - oldEB[i+ch*length]
			dist = dist + d*d
		}
	}
	return min(200, dist)
}

func quantCoarseEnergyImpl(start, end int, eb, oldEB []float32, budget, tell int32,
	prob []uint8, errv []float32, enc *ec.Encoder, c, lm int, intra bool, maxDecay float32, lfe bool) int {
	badness := 0
	var prev [2]float32
	var coef, beta float32
	if tell+3 <= budget {
		enc.BitLogp(intra, 3)
	}
	if intra {
		coef = 0
		beta = betaIntra
	} else {
		beta = betaCoef[lm]
		coef = predCoef[lm]
	}
	for i := start; i < end; i++ {
		for ch := 0; ch < c; ch++ {
			k := i + ch*nbEBands
			x := eb[k]
			oldE := max(-9, oldEB[k])
			f := x - coef*oldE - prev[ch]
			qi := int(math.Floor(float64(.5 + f)))
			decayBound := max(-28, oldEB[k]) - maxDecay
			if qi < 0 && x < decayBound {
				qi += int(decayBound - x)
				if qi > 0 {
					qi = 0
				}
			}
			qi0 := qi
			tell = int32(enc.Tell())
			bitsLeft := budget - tell - 3*int32(c*(end-i))
			if i != start && bitsLeft < 30 {
				if bitsLeft < 24 {
					qi = min(1, qi)
				}
				if bitsLeft < 16 {
					qi = max(-1, qi)
				}
			}
			if lfe && i >= 2 {
				qi = min(qi, 0)
			}
			switch {
			case budget-tell >= 15:
				pi := 2 * min(i, 20)
				qi = enc.Laplace(qi, uint32(prob[pi])<<7, int(prob[pi+1])<<6)
			case budget-tell >= 2:
				qi = max(-1, min(qi, 1))
				s := 2 * qi
				if qi < 0 {
					s = ^s
				}
				enc.ICDF(s, smallEnergyICDF, 2)
			case budget-tell >= 1:
				qi = min(0, qi)
				enc.BitLogp(qi != 0, 1)
			default:
				qi = -1
			}
			errv[k] = f - float32(qi)
			badness += abs(qi0 - qi)
			q := float32(qi)
			tmp := coef*oldE + prev[ch] + q
			oldEB[k] = tmp
			prev[ch] = prev[ch] + q - beta*q
		}
	}
	if lfe {
		return 0
	}
	return badness
}

type coarseScratch struct {
	oldEIntra  [2 * nbEBands]float32
	errIntra   [2 * nbEBands]float32
	intraBytes [1275]byte
}

func quantCoarseEnergy(start, end, effEnd int, eb, oldEB []float32, budget uint32,
	errv []float32, enc *ec.Encoder, c, lm, nbAvailableBytes int, forceIntra bool,
	delayedIntra *float32, twoPass bool, lossRate int, lfe bool, s *coarseScratch) {
	intra := forceIntra || (!twoPass && *delayedIntra > float32(2*c*(end-start)) && nbAvailableBytes > (end-start)*c)
	intraBias := int32(float32(budget) * *delayedIntra * float32(lossRate) / float32(c*512))
	newDistortion := lossDistortion(eb, oldEB, start, effEnd, nbEBands, c)
	tell := uint32(enc.Tell())
	if tell+3 > budget {
		twoPass = false
		intra = false
	}
	maxDecay := float32(16)
	if end-start > 10 {
		maxDecay = min(maxDecay, .125*float32(nbAvailableBytes))
	}
	if lfe {
		maxDecay = 3
	}
	encStart := *enc
	oldEIntra := s.oldEIntra[:c*nbEBands]
	errIntra := s.errIntra[:c*nbEBands]
	copy(oldEIntra, oldEB[:c*nbEBands])
	badness1 := 0
	if twoPass || intra {
		badness1 = quantCoarseEnergyImpl(start, end, eb, oldEIntra, int32(budget), int32(tell),
			eProbModel[(lm*2+1)*42:(lm*2+1)*42+42], errIntra, enc, c, lm, true, maxDecay, lfe)
	}
	if !intra {
		tellIntra := int32(enc.TellFrac())
		encIntra := *enc
		nstart := encStart.RangeBytes()
		nintra := encIntra.RangeBytes()
		buf := encIntra.Buffer()
		saved := s.intraBytes[:nintra-nstart]
		copy(saved, buf[nstart:nintra])
		*enc = encStart
		badness2 := quantCoarseEnergyImpl(start, end, eb, oldEB, int32(budget), int32(tell),
			eProbModel[(lm*2)*42:(lm*2)*42+42], errv, enc, c, lm, false, maxDecay, lfe)
		if twoPass && (badness1 < badness2 || (badness1 == badness2 && int32(enc.TellFrac())+intraBias > tellIntra)) {
			*enc = encIntra
			copy(buf[nstart:nintra], saved)
			copy(oldEB[:c*nbEBands], oldEIntra)
			copy(errv[:c*nbEBands], errIntra)
			intra = true
		}
	} else {
		copy(oldEB[:c*nbEBands], oldEIntra)
		copy(errv[:c*nbEBands], errIntra)
	}
	if intra {
		*delayedIntra = newDistortion
	} else {
		*delayedIntra = (predCoef[lm]*predCoef[lm])*(*delayedIntra) + newDistortion
	}
}

func quantFineEnergy(start, end int, oldEB, errv []float32, fineQuant *[nbEBands]int, enc *ec.Encoder, c int) {
	for i := start; i < end; i++ {
		frac := 1 << uint(fineQuant[i])
		if fineQuant[i] <= 0 {
			continue
		}
		for ch := 0; ch < c; ch++ {
			k := i + ch*nbEBands
			q2 := int(math.Floor(float64((errv[k] + .5) * float32(frac))))
			if q2 > frac-1 {
				q2 = frac - 1
			}
			if q2 < 0 {
				q2 = 0
			}
			enc.Bits(uint32(q2), uint(fineQuant[i]))
			offset := (float32(q2)+.5)*float32(int(1)<<(14-fineQuant[i]))*(1./16384) - .5
			oldEB[k] += offset
			errv[k] -= offset
		}
	}
}

func quantEnergyFinalise(start, end int, oldEB, errv []float32, fineQuant, finePriority *[nbEBands]int, bitsLeft int, enc *ec.Encoder, c int) {
	for prio := 0; prio < 2; prio++ {
		for i := start; i < end && bitsLeft >= c; i++ {
			if fineQuant[i] >= maxFineBits || finePriority[i] != prio {
				continue
			}
			for ch := 0; ch < c; ch++ {
				k := i + ch*nbEBands
				q2 := 1
				if errv[k] < 0 {
					q2 = 0
				}
				enc.Bits(uint32(q2), 1)
				offset := (float32(q2) - .5) * float32(int(1)<<(14-fineQuant[i]-1)) * (1. / 16384)
				oldEB[k] += offset
				errv[k] -= offset
				bitsLeft--
			}
		}
	}
}
