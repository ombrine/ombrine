package aac

import (
	"math"

	"browser/media/codec/audio"
)

// Window sequences.
const (
	onlyLong   = 0
	longStart  = 1
	eightShort = 2
	longStop   = 3
)

// Section codebooks beyond the spectral ones.
const (
	zeroHCB       = 0
	escHCB        = 11
	noiseHCB      = 13
	intensityHCB2 = 14
	intensityHCB  = 15
)

const maxSfb = 64

type icsInfo struct {
	windowSequence int
	windowShape    int
	maxSfb         int
	numWindows     int
	numGroups      int
	groupLen       [8]int
	swb            []uint16 // band offsets for the window type
	numSwb         int
	tnsMaxBands    int
	winLen         int // coefficients per window (frameLen or frameLen/8)
}

type tnsFilter struct {
	length int
	order  int
	dir    bool
	lpc    [13]float32 // lpc[1..order]
}

type icsData struct {
	info       *icsInfo
	globalGain int
	sfbCb      [8][maxSfb]uint8
	sf         [8][maxSfb]int
	pulse      bool
	numPulse   int
	pulsePos   [4]int
	pulseAmp   [4]int
	tns        bool
	nFilt      [8]int
	filt       [8][3]tnsFilter
	quant      [1024]int32
	coef       [1024]float32
}

// readICSInfo parses ics_info().
func (d *Decoder) readICSInfo(r *bitReader, info *icsInfo) error {
	if r.bit() {
		return audio.Corruptf("aac: ics reserved bit set")
	}
	info.windowSequence = r.readInt(2)
	info.windowShape = r.readInt(1)
	if info.windowSequence == eightShort {
		info.maxSfb = r.readInt(4)
		grouping := r.readInt(7)
		info.numWindows = 8
		info.numGroups = 1
		info.groupLen = [8]int{1}
		for i := 0; i < 7; i++ {
			if grouping&(1<<uint(6-i)) != 0 {
				info.groupLen[info.numGroups-1]++
			} else {
				info.numGroups++
				info.groupLen[info.numGroups-1] = 1
			}
		}
		info.swb = d.swbShort
		info.tnsMaxBands = d.tnsMaxShort
		info.winLen = d.frameLen / 8
	} else {
		info.maxSfb = r.readInt(6)
		info.numWindows = 1
		info.numGroups = 1
		info.groupLen = [8]int{1}
		if r.bit() { // predictor_data_present
			return audio.Unsupportedf("aac: prediction (Main/LTP profile)")
		}
		info.swb = d.swbLong
		info.tnsMaxBands = d.tnsMaxLong
		info.winLen = d.frameLen
	}
	info.numSwb = len(info.swb) - 1
	if info.maxSfb > info.numSwb {
		return audio.Corruptf("aac: max_sfb %d > %d", info.maxSfb, info.numSwb)
	}
	return nil
}

// readICS parses individual_channel_stream() and dequantizes the
// spectrum into cd.coef (PNS included, stereo tools and TNS not).
func (d *Decoder) readICS(r *bitReader, cd *icsData, info *icsInfo, commonWindow bool) error {
	cd.globalGain = r.readInt(8)
	if !commonWindow {
		if err := d.readICSInfo(r, info); err != nil {
			return err
		}
	}
	cd.info = info
	if err := readSectionData(r, cd, info); err != nil {
		return err
	}
	if err := readScalefactors(r, cd, info); err != nil {
		return err
	}
	cd.pulse = r.bit()
	if cd.pulse {
		if info.windowSequence == eightShort {
			return audio.Corruptf("aac: pulse data in short window")
		}
		cd.numPulse = r.readInt(2) + 1
		start := r.readInt(6)
		if start >= info.numSwb {
			return audio.Corruptf("aac: pulse start band")
		}
		pos := int(info.swb[start])
		for i := 0; i < cd.numPulse; i++ {
			pos += r.readInt(5)
			if pos >= info.winLen {
				return audio.Corruptf("aac: pulse position")
			}
			cd.pulsePos[i] = pos
			cd.pulseAmp[i] = r.readInt(4)
		}
	}
	cd.tns = r.bit()
	if cd.tns {
		if err := readTNS(r, cd, info); err != nil {
			return err
		}
	}
	if r.bit() {
		return audio.Unsupportedf("aac: gain control (SSR)")
	}
	if r.overrun() {
		return audio.Corruptf("aac: truncated ics")
	}
	if err := readSpectral(r, cd, info); err != nil {
		return err
	}
	d.dequantize(cd, info)
	return nil
}

func readSectionData(r *bitReader, cd *icsData, info *icsInfo) error {
	bits := uint(5)
	if info.windowSequence == eightShort {
		bits = 3
	}
	esc := 1<<bits - 1
	for g := 0; g < info.numGroups; g++ {
		k := 0
		for k < info.maxSfb {
			if r.overrun() {
				return audio.Corruptf("aac: truncated section data")
			}
			cb := r.readInt(4)
			if cb == 12 {
				return audio.Corruptf("aac: reserved codebook")
			}
			l := 0
			for {
				inc := r.readInt(bits)
				l += inc
				if inc != esc {
					break
				}
				if r.overrun() || l > maxSfb {
					return audio.Corruptf("aac: bad section length")
				}
			}
			if k+l > info.maxSfb {
				return audio.Corruptf("aac: section beyond max_sfb")
			}
			for i := k; i < k+l; i++ {
				cd.sfbCb[g][i] = uint8(cb)
			}
			k += l
		}
	}
	return nil
}

func readScalefactors(r *bitReader, cd *icsData, info *icsInfo) error {
	sf := cd.globalGain
	noise := cd.globalGain - 90
	is := 0
	noiseFirst := true
	for g := 0; g < info.numGroups; g++ {
		for sfb := 0; sfb < info.maxSfb; sfb++ {
			switch cd.sfbCb[g][sfb] {
			case zeroHCB:
				cd.sf[g][sfb] = 0
			case intensityHCB, intensityHCB2:
				v, ok := sfVLC.decode(r)
				if !ok {
					return audio.Corruptf("aac: bad scalefactor code")
				}
				is += v - 60
				if is < -155 {
					is = -155
				} else if is > 100 {
					is = 100
				}
				cd.sf[g][sfb] = is
			case noiseHCB:
				if noiseFirst {
					noiseFirst = false
					noise += r.readInt(9) - 256
				} else {
					v, ok := sfVLC.decode(r)
					if !ok {
						return audio.Corruptf("aac: bad scalefactor code")
					}
					noise += v - 60
				}
				if noise < -100 {
					noise = -100
				} else if noise > 155 {
					noise = 155
				}
				cd.sf[g][sfb] = noise
			default:
				v, ok := sfVLC.decode(r)
				if !ok {
					return audio.Corruptf("aac: bad scalefactor code")
				}
				sf += v - 60
				if sf < 0 || sf > 255 {
					return audio.Corruptf("aac: scalefactor out of range")
				}
				cd.sf[g][sfb] = sf
			}
		}
	}
	return nil
}

func readTNS(r *bitReader, cd *icsData, info *icsInfo) error {
	short := info.windowSequence == eightShort
	nBits, lBits, oBits, maxOrder := uint(2), uint(6), uint(5), 12
	if short {
		nBits, lBits, oBits, maxOrder = 1, 4, 3, 7
	}
	for w := 0; w < info.numWindows; w++ {
		cd.nFilt[w] = r.readInt(nBits)
		if cd.nFilt[w] == 0 {
			continue
		}
		coefRes := r.readInt(1)
		for f := 0; f < cd.nFilt[w]; f++ {
			flt := &cd.filt[w][f]
			flt.length = r.readInt(lBits)
			flt.order = r.readInt(oBits)
			if flt.order > maxOrder {
				return audio.Corruptf("aac: TNS order %d", flt.order)
			}
			if flt.order == 0 {
				continue
			}
			flt.dir = r.bit()
			compress := r.readInt(1)
			bits := uint(coefRes + 3 - compress)
			var tmp [12]float64
			resBits := coefRes + 3
			iqfac := (float64(int(1)<<uint(resBits-1)) - 0.5) / (math.Pi / 2)
			iqfacM := (float64(int(1)<<uint(resBits-1)) + 0.5) / (math.Pi / 2)
			for i := 0; i < flt.order; i++ {
				v := int(r.read(bits))
				if v >= 1<<(bits-1) {
					v -= 1 << bits
				}
				if v >= 0 {
					tmp[i] = math.Sin(float64(v) / iqfac)
				} else {
					tmp[i] = math.Sin(float64(v) / iqfacM)
				}
			}
			// PARCOR to LPC (step-up recursion).
			var a, b [13]float64
			a[0] = 1
			for m := 1; m <= flt.order; m++ {
				for i := 1; i < m; i++ {
					b[i] = a[i] + tmp[m-1]*a[m-i]
				}
				for i := 1; i < m; i++ {
					a[i] = b[i]
				}
				a[m] = tmp[m-1]
			}
			for i := 1; i <= flt.order; i++ {
				flt.lpc[i] = float32(a[i])
			}
		}
	}
	return nil
}

// readSpectral decodes the quantized spectrum into cd.quant (window-major,
// winLen coefficients per window) and applies pulses.
func readSpectral(r *bitReader, cd *icsData, info *icsInfo) error {
	q := cd.quant[:info.winLen*info.numWindows]
	for i := range q {
		q[i] = 0
	}
	win := 0
	swb := info.swb
	for g := 0; g < info.numGroups; g++ {
		glen := info.groupLen[g]
		for sfb := 0; sfb < info.maxSfb; sfb++ {
			cb := int(cd.sfbCb[g][sfb])
			if cb == zeroHCB || cb >= noiseHCB {
				continue
			}
			start, end := int(swb[sfb]), int(swb[sfb+1])
			c := &codebooks[cb]
			for w := 0; w < glen; w++ {
				base := (win + w) * info.winLen
				dst := q[base+start : base+end]
				if err := decodeBand(r, c, cb, dst); err != nil {
					return err
				}
			}
			if r.overrun() {
				return audio.Corruptf("aac: truncated spectral data")
			}
		}
		win += glen
	}
	if cd.pulse {
		for i := 0; i < cd.numPulse; i++ {
			p := cd.pulsePos[i]
			if q[p] > 0 {
				q[p] += int32(cd.pulseAmp[i])
			} else {
				q[p] -= int32(cd.pulseAmp[i])
			}
		}
	}
	return nil
}

func decodeBand(r *bitReader, c *codebook, cb int, dst []int32) error {
	if c.dim == 4 {
		for k := 0; k+4 <= len(dst); k += 4 {
			idx, ok := c.vlc.decode(r)
			if !ok {
				return audio.Corruptf("aac: bad spectral code")
			}
			v := c.vals[idx]
			if c.unsigned {
				for j := 0; j < 4; j++ {
					x := int32(v[j])
					if x != 0 && r.bit() {
						x = -x
					}
					dst[k+j] = x
				}
			} else {
				dst[k], dst[k+1], dst[k+2], dst[k+3] = int32(v[0]), int32(v[1]), int32(v[2]), int32(v[3])
			}
		}
		return nil
	}
	for k := 0; k+2 <= len(dst); k += 2 {
		idx, ok := c.vlc.decode(r)
		if !ok {
			return audio.Corruptf("aac: bad spectral code")
		}
		v := c.vals[idx]
		y, z := int32(v[0]), int32(v[1])
		if c.unsigned {
			ys, zs := false, false
			if y != 0 {
				ys = r.bit()
			}
			if z != 0 {
				zs = r.bit()
			}
			if cb == escHCB {
				if y == 16 {
					e, ok := readEscape(r)
					if !ok {
						return audio.Corruptf("aac: bad escape")
					}
					y = e
				}
				if z == 16 {
					e, ok := readEscape(r)
					if !ok {
						return audio.Corruptf("aac: bad escape")
					}
					z = e
				}
			}
			if ys {
				y = -y
			}
			if zs {
				z = -z
			}
		}
		dst[k], dst[k+1] = y, z
	}
	return nil
}

func readEscape(r *bitReader) (int32, bool) {
	n := 0
	for r.bit() {
		n++
		if n > 8 {
			return 0, false
		}
	}
	return int32(1)<<uint(n+4) + int32(r.read(uint(n+4))), true
}

// lcgRandom is the PNS noise generator.
func lcgRandom(s uint32) uint32 { return s*1664525 + 1013904223 }

// dequantize converts cd.quant into cd.coef and fills noise bands.
func (d *Decoder) dequantize(cd *icsData, info *icsInfo) {
	coef := cd.coef[:info.winLen*info.numWindows]
	for i := range coef {
		coef[i] = 0
	}
	q := cd.quant[:]
	swb := info.swb
	win := 0
	for g := 0; g < info.numGroups; g++ {
		glen := info.groupLen[g]
		for sfb := 0; sfb < info.maxSfb; sfb++ {
			cb := cd.sfbCb[g][sfb]
			start, end := int(swb[sfb]), int(swb[sfb+1])
			switch {
			case cb == zeroHCB || cb == intensityHCB || cb == intensityHCB2:
			case cb == noiseHCB:
				gain := float32(math.Exp2(0.25 * float64(cd.sf[g][sfb])))
				for w := 0; w < glen; w++ {
					base := (win + w) * info.winLen
					band := coef[base+start : base+end]
					var energy float32
					for k := range band {
						d.randState = lcgRandom(d.randState)
						v := float32(int32(d.randState))
						band[k] = v
						energy += v * v
					}
					if energy > 0 {
						s := gain / float32(math.Sqrt(float64(energy)))
						for k := range band {
							band[k] *= s
						}
					}
				}
			default:
				gain := sfGainTab[cd.sf[g][sfb]]
				for w := 0; w < glen; w++ {
					base := (win + w) * info.winLen
					src := q[base+start : base+end]
					dst := coef[base+start : base+end]
					for k, v := range src {
						if v == 0 {
							continue
						}
						if v > 0 {
							dst[k] = pow43Tab[v] * gain
						} else {
							dst[k] = -pow43Tab[-v] * gain
						}
					}
				}
			}
		}
		win += glen
	}
}

// applyTNS runs the TNS synthesis filters over cd.coef.
func applyTNS(cd *icsData, info *icsInfo) {
	if !cd.tns {
		return
	}
	swb := info.swb
	lim := info.tnsMaxBands
	if info.maxSfb < lim {
		lim = info.maxSfb
	}
	for w := 0; w < info.numWindows; w++ {
		bottom := info.numSwb
		for f := 0; f < cd.nFilt[w]; f++ {
			flt := &cd.filt[w][f]
			top := bottom
			bottom = top - flt.length
			if bottom < 0 {
				bottom = 0
			}
			if flt.order == 0 {
				continue
			}
			b, t := bottom, top
			if b > lim {
				b = lim
			}
			if t > lim {
				t = lim
			}
			start, end := int(swb[b]), int(swb[t])
			size := end - start
			if size <= 0 {
				continue
			}
			x := cd.coef[w*info.winLen : (w+1)*info.winLen]
			order := flt.order
			lpc := flt.lpc[:order+1]
			if !flt.dir {
				for n := 0; n < size; n++ {
					i := start + n
					y := x[i]
					m := order
					if n < m {
						m = n
					}
					for j := 1; j <= m; j++ {
						y -= lpc[j] * x[i-j]
					}
					x[i] = y
				}
			} else {
				for n := 0; n < size; n++ {
					i := end - 1 - n
					y := x[i]
					m := order
					if n < m {
						m = n
					}
					for j := 1; j <= m; j++ {
						y -= lpc[j] * x[i+j]
					}
					x[i] = y
				}
			}
		}
	}
}

// applyMS applies mid/side stereo; msUsed per group/band.
func applyMS(l, r *icsData, info *icsInfo, msUsed *[8][maxSfb]bool) {
	swb := info.swb
	win := 0
	for g := 0; g < info.numGroups; g++ {
		for sfb := 0; sfb < info.maxSfb; sfb++ {
			if !msUsed[g][sfb] || l.sfbCb[g][sfb] >= noiseHCB || r.sfbCb[g][sfb] >= noiseHCB {
				continue
			}
			start, end := int(swb[sfb]), int(swb[sfb+1])
			for w := 0; w < info.groupLen[g]; w++ {
				base := (win + w) * info.winLen
				a := l.coef[base+start : base+end]
				b := r.coef[base+start : base+end]
				for k := range a {
					m, s := a[k], b[k]
					a[k] = m + s
					b[k] = m - s
				}
			}
		}
		win += info.groupLen[g]
	}
}

// applyIS applies intensity stereo to the right channel.
func applyIS(l, r *icsData, info *icsInfo, msUsed *[8][maxSfb]bool, msPresent int) {
	swb := info.swb
	win := 0
	for g := 0; g < info.numGroups; g++ {
		for sfb := 0; sfb < info.maxSfb; sfb++ {
			cb := r.sfbCb[g][sfb]
			if cb != intensityHCB && cb != intensityHCB2 {
				continue
			}
			scale := float32(math.Exp2(-0.25 * float64(r.sf[g][sfb])))
			if cb == intensityHCB2 {
				scale = -scale
			}
			if msPresent == 1 && msUsed[g][sfb] {
				scale = -scale
			}
			start, end := int(swb[sfb]), int(swb[sfb+1])
			for w := 0; w < info.groupLen[g]; w++ {
				base := (win + w) * info.winLen
				a := l.coef[base+start : base+end]
				b := r.coef[base+start : base+end]
				for k := range a {
					b[k] = a[k] * scale
				}
			}
		}
		win += info.groupLen[g]
	}
}

// correlatePNS copies the left channel's noise into the right channel for
// bands where both use PNS and M/S is signalled (4.6.13.3), keeping the
// right channel's energy.
func correlatePNS(l, r *icsData, info *icsInfo, msUsed *[8][maxSfb]bool) {
	swb := info.swb
	win := 0
	for g := 0; g < info.numGroups; g++ {
		for sfb := 0; sfb < info.maxSfb; sfb++ {
			if !msUsed[g][sfb] || l.sfbCb[g][sfb] != noiseHCB || r.sfbCb[g][sfb] != noiseHCB {
				continue
			}
			ratio := float32(math.Exp2(0.25 * float64(r.sf[g][sfb]-l.sf[g][sfb])))
			start, end := int(swb[sfb]), int(swb[sfb+1])
			for w := 0; w < info.groupLen[g]; w++ {
				base := (win + w) * info.winLen
				a := l.coef[base+start : base+end]
				b := r.coef[base+start : base+end]
				for k := range a {
					b[k] = a[k] * ratio
				}
			}
		}
		win += info.groupLen[g]
	}
}
