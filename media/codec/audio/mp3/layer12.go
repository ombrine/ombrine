package mp3

// Layer I and II decoding (minimp3's L12_* routines).

type l12SubbandAlloc struct {
	tabOffset, codeTabWidth, bandCount uint8
}

type l12ScaleInfo struct {
	scf         [3 * 64]float32
	totalBands  int
	stereoBands int
	bitalloc    [64]uint8
	scfcod      [64]uint8
}

var (
	gAllocL1        = []l12SubbandAlloc{{76, 4, 32}}
	gAllocL2M2      = []l12SubbandAlloc{{60, 4, 4}, {44, 3, 7}, {44, 2, 19}}
	gAllocL2M1      = []l12SubbandAlloc{{0, 4, 3}, {16, 4, 8}, {32, 3, 12}, {40, 2, 7}}
	gAllocL2M1Lower = []l12SubbandAlloc{{44, 4, 2}, {44, 3, 10}}
)

func hdrBitrateKbps(h []byte) int {
	m1 := 0
	if hdrMPEG1(h) {
		m1 = 1
	}
	layer := int(h[1] >> 1 & 3)
	return 2 * int(halfrate[m1][layer-1][h[2]>>4])
}

func l12SubbandAllocTable(hdr []byte, sci *l12ScaleInfo) []l12SubbandAlloc {
	mode := hdrStereoMode(hdr)
	stereoBands := 32
	switch mode {
	case ModeMono:
		stereoBands = 0
	case ModeJointStereo:
		stereoBands = hdrModeExt(hdr)<<2 + 4
	}
	var alloc []l12SubbandAlloc
	var nbands int
	switch {
	case hdrIsLayer1(hdr):
		alloc, nbands = gAllocL1, 32
	case !hdrMPEG1(hdr):
		alloc, nbands = gAllocL2M2, 30
	default:
		srIdx := hdrSampleRateIdx(hdr)
		kbps := hdrBitrateKbps(hdr)
		if mode != ModeMono {
			kbps >>= 1
		}
		if kbps == 0 { // free format
			kbps = 192
		}
		alloc, nbands = gAllocL2M1, 27
		if kbps < 56 {
			alloc = gAllocL2M1Lower
			nbands = 8
			if srIdx == 2 {
				nbands = 12
			}
		} else if kbps >= 96 && srIdx != 1 {
			nbands = 30
		}
	}
	sci.totalBands = nbands
	sci.stereoBands = min(stereoBands, nbands)
	return alloc
}

var gDeqL12 = func() (t [18 * 3]float32) {
	div := [18]float32{3, 7, 15, 31, 63, 127, 255, 511, 1023, 2047, 4095, 8191, 16383, 32767, 65535, 3, 5, 9}
	for i, x := range div {
		t[3*i+0] = 9.53674316e-07 / x
		t[3*i+1] = 7.56931807e-07 / x
		t[3*i+2] = 6.00777173e-07 / x
	}
	return
}()

func l12ReadScalefactors(bs *bitstream, pba []uint8, scfcod []uint8, bands int, scf []float32) {
	si := 0
	for i := 0; i < bands; i++ {
		var s float32
		ba := int(pba[i])
		mask := 0
		if ba != 0 {
			mask = 4 + (19>>scfcod[i])&3
		}
		for m := 4; m != 0; m >>= 1 {
			if mask&m != 0 {
				b := int(bs.getBits(6))
				idx := ba*3 - 6 + b%3
				if idx >= 0 && idx < len(gDeqL12) {
					s = gDeqL12[idx] * float32(uint32(1)<<21>>uint(b/3))
				} else {
					s = 0
				}
			}
			scf[si] = s
			si++
		}
	}
}

func l12ReadScaleInfo(hdr []byte, bs *bitstream, sci *l12ScaleInfo) {
	alloc := l12SubbandAllocTable(hdr, sci)
	k, baBits, ai := 0, 0, 0
	codeTab := gBitallocCodeTab[:]
	for i := 0; i < sci.totalBands; i++ {
		if i == k && ai < len(alloc) {
			k += int(alloc[ai].bandCount)
			baBits = int(alloc[ai].codeTabWidth)
			codeTab = gBitallocCodeTab[alloc[ai].tabOffset:]
			ai++
		}
		ba := codeTab[bs.getBits(baBits)]
		sci.bitalloc[2*i] = ba
		if i < sci.stereoBands {
			ba = codeTab[bs.getBits(baBits)]
		}
		if sci.stereoBands != 0 {
			sci.bitalloc[2*i+1] = ba
		} else {
			sci.bitalloc[2*i+1] = 0
		}
	}
	for i := 0; i < 2*sci.totalBands; i++ {
		switch {
		case sci.bitalloc[i] == 0:
			sci.scfcod[i] = 6
		case hdrIsLayer1(hdr):
			sci.scfcod[i] = 2
		default:
			sci.scfcod[i] = uint8(bs.getBits(2))
		}
	}
	l12ReadScalefactors(bs, sci.bitalloc[:], sci.scfcod[:], sci.totalBands*2, sci.scf[:])
	for i := sci.stereoBands; i < sci.totalBands; i++ {
		sci.bitalloc[2*i+1] = 0
	}
}

func l12DequantizeGranule(grbuf []float32, base int, bs *bitstream, sci *l12ScaleInfo, groupSize int) int {
	for j := 0; j < 4; j++ {
		dst := base + groupSize*j
		choff := 576
		for i := 0; i < 2*sci.totalBands; i++ {
			ba := int(sci.bitalloc[i])
			if ba != 0 && dst >= 0 && dst+groupSize <= len(grbuf) {
				if ba < 17 {
					half := (1 << uint(ba-1)) - 1
					for k := 0; k < groupSize; k++ {
						grbuf[dst+k] = float32(int(bs.getBits(ba)) - half)
					}
				} else {
					mod := uint32(2<<uint(ba-17)) + 1 // 3, 5, 9
					code := bs.getBits(int(mod + 2 - mod>>3))
					for k := 0; k < groupSize; k++ {
						grbuf[dst+k] = float32(int(code%mod) - int(mod/2))
						code /= mod
					}
				}
			}
			dst += choff
			choff = 18 - choff
		}
	}
	return groupSize * 4
}

func l12ApplyScf384(sci *l12ScaleInfo, scfOff int, dst []float32) {
	sb := sci.stereoBands * 18
	n := (sci.totalBands - sci.stereoBands) * 18
	if n > 0 {
		copy(dst[576+sb:576+sb+n], dst[sb:sb+n])
	}
	scf := sci.scf[scfOff:]
	for i := 0; i < sci.totalBands; i++ {
		d := dst[i*18:]
		s0, s3 := scf[6*i], scf[6*i+3]
		for k := 0; k < 12; k++ {
			d[k] *= s0
			d[k+576] *= s3
		}
	}
}
