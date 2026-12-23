// Static CELT mode (48 kHz, 960-sample frames, 120-sample overlap) and
// shared helpers: a port of libopus celt/modes.c, rate.h, mathops.h and
// the small tables of celt.h / quant_bands.c (float build).
//
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2009 Xiph.Org Foundation
// Copyright (c) 2007-2009 Timothy B. Terriberry
// Copyright (c) 2008 Gregory Maxwell
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package celt

import (
	"math"
	"math/bits"
)

const (
	nbEBands     = 21
	effEBands    = 21
	maxLM        = 3
	shortMdct    = 120
	overlap      = 120
	nbAllocVecs  = 11
	maxPeriod    = 1024
	lpcOrder     = 24
	decodeBufSz  = 2048
	combMinPer   = 15
	bitRes       = 3
	maxPseudo    = 40
	logMaxPseudo = 6
	maxFineBits  = 8
	fineOffset   = 21
	qthetaOffset = 4
	qthetaOff2ph = 16
	maxFrame     = shortMdct << maxLM // 960

	spreadNone       = 0
	spreadLight      = 1
	spreadNormal     = 2
	spreadAggressive = 3

	plcPitchLagMax = 720
	plcPitchLagMin = 100

	preemphCoef = float32(0.85000610)
	sigScale    = float32(32768)
	verySmall   = float32(1e-30)
	epsilon     = float32(1e-15)
)

var eBands = eband5ms

var (
	trimICDF        = []uint8{126, 124, 119, 109, 87, 41, 19, 9, 4, 2, 0}
	spreadICDF      = []uint8{25, 23, 2, 0}
	tapsetICDF      = []uint8{2, 1, 0}
	smallEnergyICDF = []uint8{2, 1, 0}
)

// tfSelectTable[LM][4*isTransient+2*tf_select+per_band_flag].
var tfSelectTable = [4][8]int8{
	{0, -1, 0, -1, 0, -1, 0, -1},
	{0, -1, 0, -2, 1, 0, 1, -1},
	{0, -2, 0, -3, 2, 0, 1, -1},
	{0, -2, 0, -3, 3, 0, 1, -1},
}

var eMeans = [25]float32{
	6.437500, 6.250000, 5.750000, 5.312500, 5.062500,
	4.812500, 4.500000, 4.375000, 4.875000, 4.687500,
	4.562500, 4.437500, 4.875000, 4.625000, 4.312500,
	4.500000, 4.375000, 4.625000, 4.750000, 4.437500,
	3.750000, 3.750000, 3.750000, 3.750000, 3.750000,
}

// pvqURow mirrors CELT_PVQ_U_ROW: each row runs to the end of the data,
// like the C pointers.
var pvqURow = [15][]uint32{
	pvqUData[0:], pvqUData[176:], pvqUData[351:],
	pvqUData[525:], pvqUData[698:], pvqUData[870:],
	pvqUData[1041:], pvqUData[1131:], pvqUData[1178:],
	pvqUData[1207:], pvqUData[1226:], pvqUData[1240:],
	pvqUData[1248:], pvqUData[1254:], pvqUData[1257:],
}

func pvqU(n, k int) uint32 {
	return pvqURow[min(n, k)][max(n, k)]
}

func pvqV(n, k int) uint32 { return pvqU(n, k) + pvqU(n, k+1) }

func getPulses(i int) int {
	if i < 8 {
		return i
	}
	return (8 + (i & 7)) << ((i >> 3) - 1)
}

func pulseCache(band, lm int) []uint8 {
	idx := (lm+1)*nbEBands + band
	if idx < 0 || idx >= len(cacheIndex50) || cacheIndex50[idx] < 0 || int(cacheIndex50[idx]) >= len(cacheBits50) {
		// No cache entry (bands narrower than 3 bins at lm = -1); libopus
		// never reads it, as callers check lm first. Keep it well formed.
		return emptyPulseCache[:]
	}
	return cacheBits50[cacheIndex50[idx]:]
}

var emptyPulseCache = [1]uint8{0}

func bits2pulses(band, lm, bits int) int {
	cache := pulseCache(band, lm)
	lo := 0
	hi := int(cache[0])
	bits--
	for i := 0; i < logMaxPseudo; i++ {
		mid := (lo + hi + 1) >> 1
		if int(cache[mid]) >= bits {
			hi = mid
		} else {
			lo = mid
		}
	}
	lov := -1
	if lo != 0 {
		lov = int(cache[lo])
	}
	if bits-lov <= int(cache[hi])-bits {
		return lo
	}
	return hi
}

func pulses2bits(band, lm, pulses int) int {
	if pulses == 0 {
		return 0
	}
	return int(pulseCache(band, lm)[pulses]) + 1
}

func initCaps(cp *[nbEBands]int, lm, c int) {
	for i := 0; i < nbEBands; i++ {
		n := int(eBands[i+1]-eBands[i]) << lm
		cp[i] = (int(cacheCaps50[nbEBands*(2*lm+c-1)+i]) + 64) * c * n >> 2
	}
}

// Float-build math (FLOAT_APPROX off): the C code calls the double
// versions and rounds to float.

func celtSqrt(x float32) float32 { return float32(math.Sqrt(float64(x))) }

func celtRsqrt(x float32) float32 { return 1 / celtSqrt(x) }

// halfPi is .5f*PI with mathops.h's float PI (3.141592653f); the product
// with x is a float multiply before cos() promotes it.
var halfPi = float32(0.5) * float32(3.141592653)

func celtCosNorm(x float32) float32 {
	return float32(math.Cos(float64(halfPi * x)))
}

func celtExp2(x float32) float32 {
	return float32(math.Exp(0.6931471805599453094 * float64(x)))
}

func lcgRand(seed uint32) uint32 { return 1664525*seed + 1013904223 }

func ilog(x uint32) int { return bits.Len32(x) }

func fracMul16(a, b int) int {
	return (16384 + int(int32(int16(a))*int32(int16(b)))) >> 15
}

func bitexactCos(x int) int {
	tmp := (4096 + x*x) >> 13
	x2 := tmp
	x2 = (32767 - x2) + fracMul16(x2, -7651+fracMul16(x2, 8277+fracMul16(-626, x2)))
	return 1 + x2
}

func bitexactLog2tan(isin, icos int) int {
	lc := ilog(uint32(icos))
	ls := ilog(uint32(isin))
	icos <<= 15 - lc
	isin <<= 15 - ls
	return (ls-lc)*(1<<11) +
		fracMul16(isin, fracMul16(isin, -2597)+7932) -
		fracMul16(icos, fracMul16(icos, -2597)+7932)
}

func isqrt32(val uint32) uint32 {
	g := uint32(0)
	bshift := (ilog(val) - 1) >> 1
	if bshift < 0 {
		return 0
	}
	b := uint32(1) << uint(bshift)
	for {
		t := ((g << 1) + b) << uint(bshift)
		if t <= val {
			g += b
			val -= t
		}
		b >>= 1
		bshift--
		if bshift < 0 {
			break
		}
	}
	return g
}

func innerProd(x, y []float32, n int) float32 {
	x = x[:n]
	y = y[:n]
	var xy float32
	for i := range x {
		xy += x[i] * y[i]
	}
	return xy
}

func renormaliseVector(x []float32, n int, gain float32) {
	x = x[:n]
	e := epsilon + innerProd(x, x, n)
	g := celtRsqrt(e) * gain
	for i := range x {
		x[i] = g * x[i]
	}
}
