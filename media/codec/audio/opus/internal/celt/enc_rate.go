// Bit allocation, encoder side: clt_compute_allocation and
// interp_bits2pulses of libopus celt/rate.c with encode=1.
//
// Copyright (c) 2007-2009 Xiph.Org Foundation
// Copyright (c) 2007-2009 Timothy B. Terriberry
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package celt

import "browser/media/codec/audio/opus/internal/ec"

func encInterpBits2pulses(start, end, skipStart int, a *allocScratch, cp *[nbEBands]int,
	total int32, balanceOut *int32, skipRsv int32, intensity *int, intensityRsv int32,
	dualStereo *bool, dualStereoRsv int32, bits, ebits, finePriority *[nbEBands]int,
	c, lm int, enc *ec.Encoder, prev, signalBandwidth int) int {
	bits1, bits2, thresh := &a.bits1, &a.bits2, &a.thresh
	allocFloor := c << bitRes
	stereo := 0
	if c > 1 {
		stereo = 1
	}
	logM := lm << bitRes
	lo := 0
	hi := 1 << allocSteps
	for i := 0; i < allocSteps; i++ {
		mid := (lo + hi) >> 1
		psum := int32(0)
		done := false
		for j := end - 1; j >= start; j-- {
			tmp := bits1[j] + int(int32(mid)*int32(bits2[j])>>allocSteps)
			if tmp >= thresh[j] || done {
				done = true
				psum += int32(min(tmp, cp[j]))
			} else if tmp >= allocFloor {
				psum += int32(allocFloor)
			}
		}
		if psum > total {
			hi = mid
		} else {
			lo = mid
		}
	}
	psum := int32(0)
	done := false
	for j := end - 1; j >= start; j-- {
		tmp := bits1[j] + int(int32(lo)*int32(bits2[j])>>allocSteps)
		if tmp < thresh[j] && !done {
			if tmp >= allocFloor {
				tmp = allocFloor
			} else {
				tmp = 0
			}
		} else {
			done = true
		}
		tmp = min(tmp, cp[j])
		bits[j] = tmp
		psum += int32(tmp)
	}
	codedBands := end
	for ; ; codedBands-- {
		j := codedBands - 1
		if j <= skipStart {
			total += skipRsv
			break
		}
		left := total - psum
		percoeff := udiv(left, int32(eBands[codedBands]-eBands[start]))
		left -= int32(eBands[codedBands]-eBands[start]) * percoeff
		rem := max(left-int32(eBands[j]-eBands[start]), 0)
		bandWidth := int32(eBands[codedBands] - eBands[j])
		bandBits := int(int32(bits[j]) + percoeff*bandWidth + rem)
		if bandBits >= max(thresh[j], allocFloor+(1<<bitRes)) {
			depthThreshold := 0
			if codedBands > 17 {
				if j < prev {
					depthThreshold = 7
				} else {
					depthThreshold = 9
				}
			}
			if codedBands <= start+2 || (bandBits > (depthThreshold*int(bandWidth)<<uint(lm)<<bitRes)>>4 && j <= signalBandwidth) {
				enc.BitLogp(true, 1)
				break
			}
			enc.BitLogp(false, 1)
			psum += 1 << bitRes
			bandBits -= 1 << bitRes
		}
		psum -= int32(bits[j]) + intensityRsv
		if intensityRsv > 0 {
			intensityRsv = int32(log2FracTable[j-start])
		}
		psum += intensityRsv
		if bandBits >= allocFloor {
			psum += int32(allocFloor)
			bits[j] = allocFloor
		} else {
			bits[j] = 0
		}
	}
	if intensityRsv > 0 {
		*intensity = min(*intensity, codedBands)
		enc.Uint(uint32(*intensity-start), uint32(codedBands+1-start))
	} else {
		*intensity = 0
	}
	if *intensity <= start {
		total += dualStereoRsv
		dualStereoRsv = 0
	}
	if dualStereoRsv > 0 {
		enc.BitLogp(*dualStereo, 1)
	} else {
		*dualStereo = false
	}
	left := total - psum
	percoeff := udiv(left, int32(eBands[codedBands]-eBands[start]))
	left -= int32(eBands[codedBands]-eBands[start]) * percoeff
	for j := start; j < codedBands; j++ {
		bits[j] += int(percoeff) * int(eBands[j+1]-eBands[j])
	}
	for j := start; j < codedBands; j++ {
		tmp := int(min(left, int32(eBands[j+1]-eBands[j])))
		bits[j] += tmp
		left -= int32(tmp)
	}
	balance := int32(0)
	j := start
	for ; j < codedBands; j++ {
		n0 := int(eBands[j+1] - eBands[j])
		n := n0 << lm
		bit := int32(bits[j]) + balance
		var excess int32
		if n > 1 {
			excess = max(bit-int32(cp[j]), 0)
			bits[j] = int(bit - excess)
			den := c * n
			if c == 2 && n > 2 && !*dualStereo && j < *intensity {
				den++
			}
			nclogn := den * (int(logN400[j]) + logM)
			offset := (nclogn >> 1) - den*fineOffset
			if n == 2 {
				offset += den << bitRes >> 2
			}
			if bits[j]+offset < den*2<<bitRes {
				offset += nclogn >> 2
			} else if bits[j]+offset < den*3<<bitRes {
				offset += nclogn >> 3
			}
			ebits[j] = max(0, bits[j]+offset+(den<<(bitRes-1)))
			ebits[j] = int(udiv(int32(ebits[j]), int32(den))) >> bitRes
			if c*ebits[j] > bits[j]>>bitRes {
				ebits[j] = bits[j] >> stereo >> bitRes
			}
			ebits[j] = min(ebits[j], maxFineBits)
			if ebits[j]*(den<<bitRes) >= bits[j]+offset {
				finePriority[j] = 1
			} else {
				finePriority[j] = 0
			}
			bits[j] -= c * ebits[j] << bitRes
		} else {
			excess = max(0, bit-int32(c<<bitRes))
			bits[j] = int(bit - excess)
			ebits[j] = 0
			finePriority[j] = 1
		}
		if excess > 0 {
			extraFine := min(int(excess>>(stereo+bitRes)), maxFineBits-ebits[j])
			ebits[j] += extraFine
			extraBits := int32(extraFine * c << bitRes)
			if extraBits >= excess-balance {
				finePriority[j] = 1
			} else {
				finePriority[j] = 0
			}
			excess -= extraBits
		}
		balance = excess
	}
	*balanceOut = balance
	for ; j < end; j++ {
		ebits[j] = bits[j] >> stereo >> bitRes
		bits[j] = 0
		if ebits[j] < 1 {
			finePriority[j] = 1
		} else {
			finePriority[j] = 0
		}
	}
	return codedBands
}

// encComputeAllocation is clt_compute_allocation (encoder side).
func encComputeAllocation(start, end int, offsets, cp *[nbEBands]int, allocTrim int,
	intensity *int, dualStereo *bool, total int32, balance *int32,
	pulses, ebits, finePriority *[nbEBands]int, c, lm int, enc *ec.Encoder, prev, signalBandwidth int, a *allocScratch) int {
	total = max(total, 0)
	length := nbEBands
	skipStart := start
	skipRsv := int32(0)
	if total >= 1<<bitRes {
		skipRsv = 1 << bitRes
	}
	total -= skipRsv
	intensityRsv, dualStereoRsv := int32(0), int32(0)
	if c == 2 {
		intensityRsv = int32(log2FracTable[end-start])
		if intensityRsv > total {
			intensityRsv = 0
		} else {
			total -= intensityRsv
			if total >= 1<<bitRes {
				dualStereoRsv = 1 << bitRes
			}
			total -= dualStereoRsv
		}
	}
	thresh, trimOffset := &a.thresh, &a.trimOffset
	for j := start; j < end; j++ {
		w := int(eBands[j+1] - eBands[j])
		thresh[j] = max(c<<bitRes, (3*w<<lm<<bitRes)>>4)
		trimOffset[j] = c * w * (allocTrim - 5 - lm) * (end - j - 1) * (1 << (lm + bitRes)) >> 6
		if w<<lm == 1 {
			trimOffset[j] -= c << bitRes
		}
	}
	lo := 1
	hi := nbAllocVecs - 1
	for lo <= hi {
		done := false
		psum := int32(0)
		mid := (lo + hi) >> 1
		for j := end - 1; j >= start; j-- {
			n := int(eBands[j+1] - eBands[j])
			bitsj := c * n * int(bandAllocation[mid*length+j]) << lm >> 2
			if bitsj > 0 {
				bitsj = max(0, bitsj+trimOffset[j])
			}
			bitsj += offsets[j]
			if bitsj >= thresh[j] || done {
				done = true
				psum += int32(min(bitsj, cp[j]))
			} else if bitsj >= c<<bitRes {
				psum += int32(c << bitRes)
			}
		}
		if psum > total {
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}
	hi = lo
	lo--
	for j := start; j < end; j++ {
		n := int(eBands[j+1] - eBands[j])
		bits1j := c * n * int(bandAllocation[lo*length+j]) << lm >> 2
		var bits2j int
		if hi >= nbAllocVecs {
			bits2j = cp[j]
		} else {
			bits2j = c * n * int(bandAllocation[hi*length+j]) << lm >> 2
		}
		if bits1j > 0 {
			bits1j = max(0, bits1j+trimOffset[j])
		}
		if bits2j > 0 {
			bits2j = max(0, bits2j+trimOffset[j])
		}
		if lo > 0 {
			bits1j += offsets[j]
		}
		bits2j += offsets[j]
		if offsets[j] > 0 {
			skipStart = j
		}
		bits2j = max(0, bits2j-bits1j)
		a.bits1[j] = bits1j
		a.bits2[j] = bits2j
	}
	return encInterpBits2pulses(start, end, skipStart, a, cp, total, balance, skipRsv,
		intensity, intensityRsv, dualStereo, dualStereoRsv, pulses, ebits, finePriority, c, lm, enc, prev, signalBandwidth)
}
