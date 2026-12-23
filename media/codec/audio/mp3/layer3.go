package mp3

// Layer III decoding. The algorithms follow minimp3 (CC0 1.0,
// https://github.com/lieff/minimp3), translated to Go with explicit
// bounds so hostile side information cannot index outside the buffers.

const (
	maxBitReservoir = 511
	// maxFramePayload bounds one frame's bytes after the header (free
	// format at 640 kbit/s and 32 kHz is 2880 bytes).
	maxFramePayload = 4096
	shortBlockType  = 2
	stopBlockType   = 3

	bitsDequantizerOut = -1
	maxScf             = 255 + bitsDequantizerOut*4 - 210
	maxScfi            = (maxScf + 3) &^ 3
)

// bitstream is minimp3's bs_t: limit is in bits and must not exceed
// len(buf)*8.
type bitstream struct {
	buf        []byte
	pos, limit int
}

func (b *bitstream) init(data []byte, bytes int) {
	b.buf, b.pos, b.limit = data, 0, bytes*8
}

func (b *bitstream) getBits(n int) uint32 {
	if n <= 0 {
		return 0
	}
	s := uint(b.pos & 7)
	shl := n + int(s)
	p := b.pos >> 3
	b.pos += n
	if b.pos > b.limit {
		return 0
	}
	next := uint32(b.buf[p]) & (255 >> s)
	p++
	var cache uint32
	for shl -= 8; shl > 0; shl -= 8 {
		cache |= next << uint(shl)
		next = uint32(b.buf[p])
		p++
	}
	return cache | next>>uint(-shl)
}

type grInfo struct {
	sfbtab                                 []uint8
	part23Length, bigValues, scalefacComp  int
	globalGain, blockType, mixedBlockFlag  int
	nLongSfb, nShortSfb                    int
	tableSelect, regionCount, subblockGain [3]int
	preflag, scalefacScale, count1Table    int
	scfsi                                  int
}

// srIndex is minimp3's sr_idx: the scalefactor band table row.
func srIndex(h []byte) int {
	i := int(h[2]>>2&3) + int((h[1]>>3&1)+(h[1]>>4&1))*3
	if i != 0 {
		i--
	}
	return i
}

func myRateIndex(h []byte) int { return int(h[2]>>2&3) + int((h[1]>>3&1)+(h[1]>>4&1))*3 }

func hdrIsMono(h []byte) bool       { return h[3]&0xC0 == 0xC0 }
func hdrIsMS(h []byte) bool         { return h[3]&0xE0 == 0x60 }
func hdrIsIStereo(h []byte) bool    { return h[3]&0xD0 == 0x50 } // joint stereo with intensity bit
func hdrMPEG1(h []byte) bool        { return h[1]&0x08 != 0 }
func hdrIsCRC(h []byte) bool        { return h[1]&1 == 0 }
func hdrIsLayer1(h []byte) bool     { return h[1]&6 == 6 }
func hdrIsFreeFmt(h []byte) bool    { return h[2]&0xF0 == 0 }
func hdrStereoMode(h []byte) int    { return int(h[3] >> 6 & 3) }
func hdrModeExt(h []byte) int       { return int(h[3] >> 4 & 3) }
func hdrSampleRateIdx(h []byte) int { return int(h[2] >> 2 & 3) }

// readSideInfo parses the Layer III side information; it returns
// main_data_begin or -1.
func readSideInfo(bs *bitstream, gr []grInfo, hdr []byte) int {
	var scfsi uint32
	partSum := 0
	grCount := 2
	mono := hdrIsMono(hdr)
	if mono {
		grCount = 1
	}
	sr := srIndex(hdr)
	mpeg1 := hdrMPEG1(hdr)
	var mainDataBegin int
	if mpeg1 {
		grCount *= 2
		mainDataBegin = int(bs.getBits(9))
		// The private bits ahead of scfsi are ignored.
		scfsi = bs.getBits(7 + grCount)
		if mono {
			scfsi &= 0x0F
		} else {
			scfsi &= 0xFF
		}
	} else {
		mainDataBegin = int(bs.getBits(8+grCount) >> uint(grCount))
	}
	for g := 0; g < grCount; g++ {
		gi := &gr[g]
		if mono {
			scfsi <<= 4
		}
		gi.part23Length = int(bs.getBits(12))
		partSum += gi.part23Length
		gi.bigValues = int(bs.getBits(9))
		if gi.bigValues > 288 {
			return -1
		}
		gi.globalGain = int(bs.getBits(8))
		if mpeg1 {
			gi.scalefacComp = int(bs.getBits(4))
		} else {
			gi.scalefacComp = int(bs.getBits(9))
		}
		gi.sfbtab = gScfLong[sr][:]
		gi.nLongSfb = 22
		gi.nShortSfb = 0
		var tables uint32
		if bs.getBits(1) != 0 {
			gi.blockType = int(bs.getBits(2))
			if gi.blockType == 0 {
				return -1
			}
			gi.mixedBlockFlag = int(bs.getBits(1))
			gi.regionCount[0] = 7
			gi.regionCount[1] = 255
			if gi.blockType == shortBlockType {
				scfsi &= 0x0F0F
				if gi.mixedBlockFlag == 0 {
					gi.regionCount[0] = 8
					gi.sfbtab = gScfShort[sr][:]
					gi.nLongSfb = 0
					gi.nShortSfb = 39
				} else {
					gi.sfbtab = gScfMixed[sr][:]
					if mpeg1 {
						gi.nLongSfb = 8
					} else {
						gi.nLongSfb = 6
					}
					gi.nShortSfb = 30
				}
			}
			tables = bs.getBits(10) << 5
			gi.subblockGain[0] = int(bs.getBits(3))
			gi.subblockGain[1] = int(bs.getBits(3))
			gi.subblockGain[2] = int(bs.getBits(3))
		} else {
			gi.blockType = 0
			gi.mixedBlockFlag = 0
			tables = bs.getBits(15)
			gi.regionCount[0] = int(bs.getBits(4))
			gi.regionCount[1] = int(bs.getBits(3))
			gi.regionCount[2] = 255
		}
		gi.tableSelect[0] = int(tables >> 10)
		gi.tableSelect[1] = int(tables >> 5 & 31)
		gi.tableSelect[2] = int(tables & 31)
		if mpeg1 {
			gi.preflag = int(bs.getBits(1))
		} else if gi.scalefacComp >= 500 {
			gi.preflag = 1
		} else {
			gi.preflag = 0
		}
		gi.scalefacScale = int(bs.getBits(1))
		gi.count1Table = int(bs.getBits(1))
		gi.scfsi = int(scfsi >> 12 & 15)
		scfsi <<= 4
	}
	if partSum+bs.pos > bs.limit+mainDataBegin*8 {
		return -1
	}
	return mainDataBegin
}

// readScalefactors is L3_read_scalefactors. scf needs room for the band
// count plus 3; istPos is the per-channel scalefactor memory.
func readScalefactors(scf []uint8, istPos []uint8, scfSize *[4]uint8, scfCount []uint8, bs *bitstream, scfsi int) {
	si, ii := 0, 0
	for i := 0; i < 4 && scfCount[i] != 0; i, scfsi = i+1, scfsi*2 {
		cnt := int(scfCount[i])
		if si+cnt+3 > len(scf) || ii+cnt > len(istPos) {
			break
		}
		if scfsi&8 != 0 {
			copy(scf[si:si+cnt], istPos[ii:ii+cnt])
		} else {
			bits := int(scfSize[i])
			if bits == 0 {
				clear(scf[si : si+cnt])
				clear(istPos[ii : ii+cnt])
			} else {
				maxScfv := -1
				if scfsi < 0 {
					maxScfv = 1<<uint(bits) - 1
				}
				for k := 0; k < cnt; k++ {
					s := int(bs.getBits(bits))
					if s == maxScfv {
						istPos[ii+k] = 255 // "-1": illegal intensity position
					} else {
						istPos[ii+k] = uint8(s)
					}
					scf[si+k] = uint8(s)
				}
			}
		}
		si += cnt
		ii += cnt
	}
	scf[si], scf[si+1], scf[si+2] = 0, 0, 0
}

var gExpfrac = [4]float32{9.31322575e-10, 7.83145814e-10, 6.58544508e-10, 5.53767716e-10}

func ldexpQ2(y float32, expQ2 int) float32 {
	for {
		e := min(30*4, expQ2)
		y *= gExpfrac[e&3] * float32(uint32(1)<<30>>uint(e>>2))
		expQ2 -= e
		if expQ2 <= 0 {
			return y
		}
	}
}

var gScfcDecode = [16]uint8{0, 1, 2, 3, 12, 5, 6, 7, 9, 10, 11, 13, 14, 15, 18, 19}
var gMod = [24]uint8{5, 5, 4, 4, 5, 5, 4, 1, 4, 3, 1, 1, 5, 6, 6, 1, 4, 4, 4, 1, 4, 3, 1, 1}
var gPreamp = [10]uint8{1, 1, 1, 1, 2, 2, 3, 3, 3, 2}

func decodeScalefactors(hdr []byte, istPos []uint8, bs *bitstream, gr *grInfo, scf []float32, ch int) {
	pidx := 0
	if gr.nShortSfb != 0 {
		pidx = 1
	}
	if gr.nLongSfb == 0 {
		pidx++
	}
	part := gScfPartitions[pidx][:]
	var scfSize [4]uint8
	var iscf [40]uint8
	scfShift := gr.scalefacScale + 1
	scfsi := gr.scfsi
	if hdrMPEG1(hdr) {
		p := gScfcDecode[gr.scalefacComp&15]
		scfSize[0], scfSize[1] = p>>2, p>>2
		scfSize[2], scfSize[3] = p&3, p&3
	} else {
		ist := 0
		if hdrIsIStereo(hdr) && ch != 0 {
			ist = 1
		}
		sfc := gr.scalefacComp >> uint(ist)
		k := ist * 3 * 4
		for sfc >= 0 && k+4 <= len(gMod) {
			modprod := 1
			for i := 3; i >= 0; i-- {
				scfSize[i] = uint8(sfc / modprod % int(gMod[k+i]))
				modprod *= int(gMod[k+i])
			}
			sfc -= modprod
			k += 4
		}
		if k > 24 {
			k = 24
		}
		part = part[k:]
		scfsi = -16
	}
	readScalefactors(iscf[:], istPos, &scfSize, part, bs, scfsi)

	n := gr.nLongSfb + gr.nShortSfb
	if n > 39 {
		n = 39
	}
	if gr.nShortSfb != 0 {
		sh := uint(3 - scfShift)
		for i := 0; i < gr.nShortSfb && gr.nLongSfb+i+2 < len(iscf); i += 3 {
			iscf[gr.nLongSfb+i+0] += uint8(gr.subblockGain[0] << sh)
			iscf[gr.nLongSfb+i+1] += uint8(gr.subblockGain[1] << sh)
			iscf[gr.nLongSfb+i+2] += uint8(gr.subblockGain[2] << sh)
		}
	} else if gr.preflag != 0 {
		for i := range gPreamp {
			iscf[11+i] += gPreamp[i]
		}
	}
	gainExp := gr.globalGain + bitsDequantizerOut*4 - 210
	if hdrIsMS(hdr) {
		gainExp -= 2
	}
	gain := ldexpQ2(float32(int(1)<<(maxScfi/4)), maxScfi-gainExp)
	for i := 0; i < n; i++ {
		scf[i] = ldexpQ2(gain, int(iscf[i])<<uint(scfShift))
	}
}

func pow43(x int) float32 {
	if x < 129 {
		return gPow43[16+x]
	}
	mult := float32(256)
	if x < 1024 {
		mult = 16
		x <<= 3
	}
	sign := 2 * x & 64
	frac := float32((x&63)-sign) / float32((x&^63)+sign)
	idx := 16 + (x+sign)>>6
	if idx >= len(gPow43) {
		// Only reachable with linbits values beyond the standard's
		// 8191+15; clamp instead of indexing out of range.
		idx = len(gPow43) - 1
	}
	return gPow43[idx] * (1 + frac*((4.0/3)+frac*(2.0/9))) * mult
}

// huffman decodes one granule/channel's spectral values into dst (576
// floats), scaled by scf, reading bits [bs.pos, limit).
func huffman(dst []float32, bs *bitstream, gr *grInfo, scf []float32, limit int) {
	dst = dst[:576]
	buf := bs.buf
	end := bs.limit / 8
	if end > len(buf) {
		end = len(buf)
	}
	next := bs.pos / 8
	var cache uint32
	for i := 0; i < 4; i++ {
		var b byte
		if next+i < end {
			b = buf[next+i]
		}
		cache = cache<<8 | uint32(b)
	}
	cache <<= uint(bs.pos & 7)
	next += 4
	sh := (bs.pos & 7) - 8
	bspos := func() int { return next*8 - 24 + sh }
	check := func() {
		for sh >= 0 && next < end {
			cache |= uint32(buf[next]) << uint(sh)
			next++
			sh -= 8
		}
	}
	flush := func(n int) {
		cache <<= uint(n)
		sh += n
	}

	var one float32
	ireg := 0
	bigValCnt := gr.bigValues
	sfb := gr.sfbtab
	si := 0  // sfb index
	sci := 0 // scf index
	di := 0  // dst index
	for bigValCnt > 0 && bspos() <= limit && ireg < 3 {
		tabNum := gr.tableSelect[ireg]
		sfbCnt := gr.regionCount[ireg]
		ireg++
		cb := int(huffTabIndex[tabNum])
		linbits := int(gLinbits[tabNum])
		for {
			if si >= len(sfb) || sci >= len(scf) {
				bigValCnt = 0
				break
			}
			np := int(sfb[si]) / 2
			si++
			if np == 0 {
				bigValCnt = 0
				break
			}
			pairs := min(bigValCnt, np)
			one = scf[sci]
			sci++
			for ; pairs > 0; pairs-- {
				if di+2 > len(dst) {
					break
				}
				w := 5
				leaf := int(huffTabs[cb+int(cache>>27)])
				if bspos() > limit {
					break
				}
				for leaf < 0 {
					flush(w)
					w = leaf & 7
					leaf = int(huffTabs[cb+int(cache>>uint(32-w))-(leaf>>3)])
				}
				flush(leaf >> 8)
				for j := 0; j < 2; j++ {
					lsb := leaf & 0x0F
					if linbits != 0 && lsb == 15 {
						lsb += int(cache >> uint(32-linbits))
						flush(linbits)
						check()
						v := one * pow43(lsb)
						if int32(cache) < 0 {
							v = -v
						}
						dst[di] = v
					} else {
						dst[di] = gPow43[16+lsb-16*int(cache>>31)] * one
					}
					if lsb != 0 {
						flush(1)
					}
					di++
					leaf >>= 4
				}
				check()
			}
			bigValCnt -= np
			sfbCnt--
			if bigValCnt <= 0 || sfbCnt < 0 {
				break
			}
		}
	}

	np := 1 - bigValCnt
	for {
		cb1 := tab32[:]
		if gr.count1Table != 0 {
			cb1 = tab33[:]
		}
		leaf := int(cb1[cache>>28])
		if leaf&8 == 0 {
			idx := (leaf >> 3) + int(cache<<4>>uint(32-(leaf&3)))
			if idx >= len(cb1) {
				break
			}
			leaf = int(cb1[idx])
		}
		flush(leaf & 7)
		if bspos() > limit {
			break
		}
		if di+4 > len(dst) {
			break
		}
		// RELOAD_SCALEFACTOR
		np--
		if np == 0 {
			if si >= len(sfb) {
				break
			}
			np = int(sfb[si]) / 2
			si++
			if np == 0 || sci >= len(scf) {
				break
			}
			one = scf[sci]
			sci++
		}
		if leaf&128 != 0 {
			dst[di+0] = sgn(cache, one)
			flush(1)
		}
		if leaf&64 != 0 {
			dst[di+1] = sgn(cache, one)
			flush(1)
		}
		np--
		if np == 0 {
			if si >= len(sfb) {
				break
			}
			np = int(sfb[si]) / 2
			si++
			if np == 0 || sci >= len(scf) {
				break
			}
			one = scf[sci]
			sci++
		}
		if leaf&32 != 0 {
			dst[di+2] = sgn(cache, one)
			flush(1)
		}
		if leaf&16 != 0 {
			dst[di+3] = sgn(cache, one)
			flush(1)
		}
		check()
		di += 4
	}
	bs.pos = limit
}

func sgn(cache uint32, one float32) float32 {
	if int32(cache) < 0 {
		return -one
	}
	return one
}

func midsideStereo(left, right []float32, n int) {
	left, right = left[:n], right[:n]
	for i := range left {
		a, b := left[i], right[i]
		left[i] = a + b
		right[i] = a - b
	}
}

func intensityStereoBand(left, right []float32, n int, kl, kr float32) {
	left, right = left[:n], right[:n]
	for i := range left {
		right[i] = left[i] * kr
		left[i] *= kl
	}
}

func stereoTopBand(right []float32, sfb []uint8, nbands int, maxBand *[3]int) {
	maxBand[0], maxBand[1], maxBand[2] = -1, -1, -1
	off := 0
	for i := 0; i < nbands && i < len(sfb); i++ {
		w := int(sfb[i])
		for k := 0; k+1 < w && off+k+1 < len(right); k += 2 {
			if right[off+k] != 0 || right[off+k+1] != 0 {
				maxBand[i%3] = i
				break
			}
		}
		off += w
	}
}

var gPan = [14]float32{0, 1, 0.21132487, 0.78867513, 0.36602540, 0.63397460, 0.5, 0.5, 0.63397460, 0.36602540, 0.78867513, 0.21132487, 1, 0}

func stereoProcess(left, right []float32, istPos []uint8, sfb []uint8, hdr []byte, maxBand *[3]int, mpeg2Sh int) {
	mpeg1 := hdrMPEG1(hdr)
	maxPos := uint(64)
	if mpeg1 {
		maxPos = 7
	}
	ms := hdrIsMS(hdr)
	off := 0
	for i := 0; i < len(sfb) && sfb[i] != 0; i++ {
		w := int(sfb[i])
		if off+w > len(left) || off+w > len(right) {
			break
		}
		ipos := uint(255)
		if i < len(istPos) {
			ipos = uint(istPos[i])
		}
		if i > maxBand[i%3] && ipos < maxPos {
			s := float32(1)
			if ms {
				s = 1.41421356
			}
			var kl, kr float32
			if mpeg1 {
				kl = gPan[2*ipos]
				kr = gPan[2*ipos+1]
			} else {
				kl = 1
				kr = ldexpQ2(1, int((ipos+1)>>1)<<uint(mpeg2Sh))
				if ipos&1 != 0 {
					kl = kr
					kr = 1
				}
			}
			intensityStereoBand(left[off:], right[off:], w, kl*s, kr*s)
		} else if ms {
			midsideStereo(left[off:], right[off:], w)
		}
		off += w
	}
}

func intensityStereo(left, right []float32, istPos []uint8, gr, grR *grInfo, hdr []byte) {
	var maxBand [3]int
	nSfb := gr.nLongSfb + gr.nShortSfb
	maxBlocks := 1
	if gr.nShortSfb != 0 {
		maxBlocks = 3
	}
	stereoTopBand(right, gr.sfbtab, nSfb, &maxBand)
	if gr.nLongSfb != 0 {
		m := max(maxBand[0], maxBand[1], maxBand[2])
		maxBand[0], maxBand[1], maxBand[2] = m, m, m
	}
	for i := 0; i < maxBlocks; i++ {
		defaultPos := uint8(0)
		if hdrMPEG1(hdr) {
			defaultPos = 3
		}
		itop := nSfb - maxBlocks + i
		prev := itop - maxBlocks
		if itop < 0 || itop >= len(istPos) {
			continue
		}
		if maxBand[i] >= prev || prev < 0 {
			istPos[itop] = defaultPos
		} else {
			istPos[itop] = istPos[prev]
		}
	}
	stereoProcess(left, right, istPos, gr.sfbtab, hdr, &maxBand, grR.scalefacComp&1)
}

func reorder(grbuf []float32, scratch []float32, sfb []uint8) {
	src, dst := 0, 0
	for i := 0; i < len(sfb); i += 3 {
		l := int(sfb[i])
		if l == 0 {
			break
		}
		if src+3*l > len(grbuf) || dst+3*l > len(scratch) {
			break
		}
		for k := 0; k < l; k++ {
			scratch[dst] = grbuf[src+k]
			scratch[dst+1] = grbuf[src+k+l]
			scratch[dst+2] = grbuf[src+k+2*l]
			dst += 3
		}
		src += 3 * l
	}
	copy(grbuf, scratch[:dst])
}

var gAA = [2][8]float32{
	{0.85749293, 0.88174200, 0.94962865, 0.98331459, 0.99551782, 0.99916056, 0.99989920, 0.99999316},
	{0.51449576, 0.47173197, 0.31337745, 0.18191320, 0.09457419, 0.04096558, 0.01419856, 0.00369997},
}

func antialias(grbuf []float32, nbands int) {
	for b := 0; b < nbands; b++ {
		g := grbuf[b*18 : b*18+36]
		for i := 0; i < 8; i++ {
			u := g[18+i]
			d := g[17-i]
			g[18+i] = u*gAA[0][i] - d*gAA[1][i]
			g[17-i] = u*gAA[1][i] + d*gAA[0][i]
		}
	}
}

func dct3_9(y *[9]float32) {
	s0, s2, s4, s6, s8 := y[0], y[2], y[4], y[6], y[8]
	t0 := s0 + s6*0.5
	s0 -= s6
	t4 := (s4 + s2) * 0.93969262
	t2 := (s8 + s2) * 0.76604444
	s6 = (s4 - s8) * 0.17364818
	s4 += s8 - s2

	s2 = s0 - s4*0.5
	y[4] = s4 + s0
	s8 = t0 - t2 + s6
	s0 = t0 - t4 + t2
	s4 = t0 + t4 - s6

	s1, s3, s5, s7 := y[1], y[3], y[5], y[7]
	s3 *= 0.86602540
	t0 = (s5 + s1) * 0.98480775
	t4 = (s5 - s7) * 0.34202014
	t2 = (s1 + s7) * 0.64278761
	s1 = (s1 - s5 - s7) * 0.86602540

	s5 = t0 - s3 - t2
	s7 = t4 - s3 - t0
	s3 = t4 + s3 - t2

	y[0] = s4 - s7
	y[1] = s2 + s1
	y[2] = s0 - s3
	y[3] = s8 + s5
	y[5] = s8 - s5
	y[6] = s0 + s3
	y[7] = s2 - s1
	y[8] = s4 + s7
}

var gTwid9 = [18]float32{
	0.73727734, 0.79335334, 0.84339145, 0.88701083, 0.92387953, 0.95371695, 0.97629601, 0.99144486, 0.99904822,
	0.67559021, 0.60876143, 0.53729961, 0.46174861, 0.38268343, 0.30070580, 0.21643961, 0.13052619, 0.04361938,
}

func imdct36(grbuf, overlap []float32, window *[18]float32, nbands int) {
	for j := 0; j < nbands; j++ {
		g := grbuf[j*18 : j*18+18]
		ov := overlap[j*9 : j*9+9]
		var co, si [9]float32
		co[0] = -g[0]
		si[0] = g[17]
		for i := 0; i < 4; i++ {
			si[8-2*i] = g[4*i+1] - g[4*i+2]
			co[1+2*i] = g[4*i+1] + g[4*i+2]
			si[7-2*i] = g[4*i+4] - g[4*i+3]
			co[2+2*i] = -(g[4*i+3] + g[4*i+4])
		}
		dct3_9(&co)
		dct3_9(&si)
		si[1] = -si[1]
		si[3] = -si[3]
		si[5] = -si[5]
		si[7] = -si[7]
		for i := 0; i < 9; i++ {
			ovl := ov[i]
			sum := co[i]*gTwid9[9+i] + si[i]*gTwid9[i]
			ov[i] = co[i]*gTwid9[i] - si[i]*gTwid9[9+i]
			g[i] = ovl*window[i] - sum*window[9+i]
			g[17-i] = ovl*window[9+i] + sum*window[i]
		}
	}
}

func idct3(x0, x1, x2 float32, dst *[3]float32) {
	m1 := x1 * 0.86602540
	a1 := x0 - x2*0.5
	dst[1] = x0 + x2
	dst[0] = a1 + m1
	dst[2] = a1 - m1
}

var gTwid3 = [6]float32{0.79335334, 0.92387953, 0.99144486, 0.60876143, 0.38268343, 0.13052619}

// imdct12 reads x[0], x[3], ..., x[15] (stride 3).
func imdct12(x []float32, dst []float32, overlap []float32) {
	var co, si [3]float32
	idct3(-x[0], x[6]+x[3], x[12]+x[9], &co)
	idct3(x[15], x[12]-x[9], x[6]-x[3], &si)
	si[1] = -si[1]
	for i := 0; i < 3; i++ {
		ovl := overlap[i]
		sum := co[i]*gTwid3[3+i] + si[i]*gTwid3[i]
		overlap[i] = co[i]*gTwid3[i] - si[i]*gTwid3[3+i]
		dst[i] = ovl*gTwid3[2-i] - sum*gTwid3[5-i]
		dst[5-i] = ovl*gTwid3[5-i] + sum*gTwid3[2-i]
	}
}

func imdctShort(grbuf, overlap []float32, nbands int) {
	for b := 0; b < nbands; b++ {
		g := grbuf[b*18 : b*18+18]
		ov := overlap[b*9 : b*9+9]
		var tmp [18]float32
		copy(tmp[:], g)
		copy(g[:6], ov[:6])
		imdct12(tmp[:], g[6:12], ov[6:9])
		imdct12(tmp[1:], g[12:18], ov[6:9])
		imdct12(tmp[2:], ov[0:6], ov[6:9])
	}
}

func changeSign(grbuf []float32) {
	for b := 0; b < 32; b += 2 {
		g := grbuf[18+b*18 : 18+b*18+18]
		for i := 1; i < 18; i += 2 {
			g[i] = -g[i]
		}
	}
}

var gMdctWindow = [2][18]float32{
	{0.99904822, 0.99144486, 0.97629601, 0.95371695, 0.92387953, 0.88701083, 0.84339145, 0.79335334, 0.73727734, 0.04361938, 0.13052619, 0.21643961, 0.30070580, 0.38268343, 0.46174861, 0.53729961, 0.60876143, 0.67559021},
	{1, 1, 1, 1, 1, 1, 0.99144486, 0.92387953, 0.79335334, 0, 0, 0, 0, 0, 0, 0.13052619, 0.38268343, 0.60876143},
}

func imdctGr(grbuf, overlap []float32, blockType, nLongBands int) {
	if nLongBands > 32 {
		nLongBands = 32
	}
	if nLongBands > 0 {
		imdct36(grbuf, overlap, &gMdctWindow[0], nLongBands)
		grbuf = grbuf[18*nLongBands:]
		overlap = overlap[9*nLongBands:]
	}
	if blockType == shortBlockType {
		imdctShort(grbuf, overlap, 32-nLongBands)
	} else {
		w := &gMdctWindow[0]
		if blockType == stopBlockType {
			w = &gMdctWindow[1]
		}
		imdct36(grbuf, overlap, w, 32-nLongBands)
	}
}

// decodeL3Granule decodes one granule (all channels) from the main data
// bitstream into d.grbuf. With silent, the spectrum stays zero (missing
// main data) but the filterbank state still advances.
func (d *Decoder) decodeL3Granule(gr []grInfo, nch int, silent bool) {
	hdr := d.header[:]
	for ch := 0; ch < nch && !silent; ch++ {
		limit := d.mbs.pos + gr[ch].part23Length
		decodeScalefactors(hdr, d.istPos[ch][:], &d.mbs, &gr[ch], d.scf[:], ch)
		huffman(d.grbuf[ch*576:ch*576+576], &d.mbs, &gr[ch], d.scf[:], limit)
	}
	if nch == 2 && hdrStereoMode(hdr) == ModeJointStereo && !silent {
		if hdrIsIStereo(hdr) {
			intensityStereo(d.grbuf[:576], d.grbuf[576:], d.istPos[1][:], &gr[0], &gr[1], hdr)
		} else if hdrIsMS(hdr) {
			midsideStereo(d.grbuf[:576], d.grbuf[576:], 576)
		}
	}
	for ch := 0; ch < nch; ch++ {
		g := &gr[ch]
		aaBands := 31
		nLongBands := 0
		if g.mixedBlockFlag != 0 {
			nLongBands = 2
			if myRateIndex(hdr) == 2 {
				nLongBands = 4
			}
		}
		buf := d.grbuf[ch*576 : ch*576+576]
		if g.nShortSfb != 0 {
			aaBands = nLongBands - 1
			if g.nLongSfb <= len(g.sfbtab) {
				reorder(buf[nLongBands*18:], d.syn[:], g.sfbtab[g.nLongSfb:])
			}
		}
		antialias(buf, aaBands)
		imdctGr(buf, d.mdctOverlap[ch][:], g.blockType, nLongBands)
		changeSign(buf)
	}
}

func (d *Decoder) saveReservoir() {
	pos := (d.mbs.pos + 7) / 8
	remains := d.mbs.limit/8 - pos
	if remains > maxBitReservoir {
		pos += remains - maxBitReservoir
		remains = maxBitReservoir
	}
	if remains > 0 && pos >= 0 && pos+remains <= len(d.maindata) {
		copy(d.reservBuf[:], d.maindata[pos:pos+remains])
	} else {
		remains = 0
	}
	d.reserv = remains
}

// restoreReservoir builds the main data (reservoir bytes + this frame's
// bytes after the side info). It reports whether the reservoir held all
// main_data_begin bytes.
func (d *Decoder) restoreReservoir(bs *bitstream, mainDataBegin int) bool {
	frameBytes := (bs.limit - bs.pos) / 8
	if frameBytes < 0 {
		frameBytes = 0
	}
	have := min(d.reserv, mainDataBegin)
	copy(d.maindata[:have], d.reservBuf[max(0, d.reserv-mainDataBegin):d.reserv])
	start := bs.pos / 8
	frameBytes = min(frameBytes, len(d.maindata)-have, len(bs.buf)-start)
	copy(d.maindata[have:have+frameBytes], bs.buf[start:start+frameBytes])
	d.mbs.init(d.maindata[:], have+frameBytes)
	return d.reserv >= mainDataBegin
}
