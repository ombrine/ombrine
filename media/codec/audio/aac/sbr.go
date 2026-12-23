package aac

import (
	"math"
	"sort"

	"browser/media/codec/audio"
)

// Spectral Band Replication (ISO/IEC 14496-3 4.6.18): bitstream parsing
// and frequency band tables.

const (
	extFill     = 0
	extFillData = 1
	extDataElem = 2
	extDRC      = 11
	extSBR      = 13
	extSBRCRC   = 14
)

const (
	fixFix = 0
	fixVar = 1
	varFix = 2
	varVar = 3
)

// Huffman table indices (sbrHuffTab order).
const (
	tHuffEnv15      = 0
	fHuffEnv15      = 1
	tHuffEnvBal15   = 2
	fHuffEnvBal15   = 3
	tHuffEnv30      = 4
	fHuffEnv30      = 5
	tHuffEnvBal30   = 6
	fHuffEnvBal30   = 7
	tHuffNoise30    = 8
	tHuffNoiseBal30 = 9
)

var sbrVLC [10]*vlc

func initSBRTables() {
	tab := sbrHuffTab[:]
	for i := range sbrVLC {
		n := sbrHuffSizes[i]
		sbrVLC[i] = buildVLC(9, codesFromLengths(tab[:2*n], sbrHuffOffsets[i]))
		tab = tab[2*n:]
	}
	initQMFTables()
	initPSTables()
}

type sbrSpectrum struct {
	startFreq, stopFreq, xoverBand    int
	freqScale, alterScale, noiseBands int
}

// sbrChannel is the per-channel SBR state.
type sbrChannel struct {
	frameClass  int
	numEnv      int
	numEnvOld   int
	freqRes     [7]int // [0]: last envelope of the previous frame
	tEnv        [7]int
	tEnvOld     int // t_env[num_env] of the previous frame
	numNoise    int
	tQ          [3]int
	ampRes      int
	dfEnv       [6]bool
	dfNoise     [2]bool
	invfMode    [2][5]int // [0] current, [1] previous
	envQ        [7][48]int
	noiseQ      [3][5]int
	env         [7][48]float32
	noise       [3][5]float32
	addHarmFlag bool
	addHarm     [48]bool
	eA          [2]int
	sIdxMapped  [8][48]bool
	bw          [5]float32
	gTemp       [42][48]float32
	qTemp       [42][48]float32
	fIdxNoise   int
	fIdxSine    int

	// filterbank state
	anaX   []float32 // 288 history + 1024 new samples
	W      [2][32][32][2]float32
	ypos   int
	Y      [2][38][64][2]float32
	synV   []float32
	synOff int
}

// sbrDecoder decodes the SBR data of one channel element.
type sbrDecoder struct {
	rate     int // output (SBR) sampling rate
	frameLen int
	stereo   bool
	down     bool // downsampled synthesis (single-rate SBR)

	synMDCT                  *imdct // 128-point, for the synthesis QMF
	anaFFT                   *fft   // 64-point, for the analysis QMF
	anaRe, anaIm             [64]float32
	synRe, synIm, synA, synB [64]float32

	start      bool // a header has been decoded
	ready      bool // data decoded for this frame
	resetTabs  bool
	pushed     bool
	spec       sbrSpectrum
	specValid  bool
	ampResHdr  int
	limBands   int
	limGains   int
	interpFreq int
	smoothing  int
	coupling   bool

	k0, k2     int
	kx, m      [2]int // [0] previous frame, [1] current
	n          [2]int // n[0] low, n[1] high resolution bands
	nMaster    int
	nQ, nLim   int
	fMaster    [49]int
	fHigh      [49]int
	fLow       [25]int
	fNoise     [6]int
	fLim       [32]int
	numPatches int
	patchNum   [7]int
	patchStart [7]int

	ch [2]sbrChannel

	// scratch
	xLow        [32][40][2]float32
	xHigh       [64][40][2]float32
	alpha0      [64][2]float32
	alpha1      [64][2]float32
	eOrigMapped [7][48]float32
	qMapped     [7][48]float32
	sMapped     [7][48]bool
	eCurr       [7][48]float32
	qM          [7][48]float32
	sM          [7][48]float32
	gain        [7][48]float32
	X           [2][38][64][2]float32
	z           [320]float32

	ps        *psDecoder
	psPresent bool // PS data decoded at least once
}

func newSBRDecoder(coreRate, frameLen int, stereo, down bool) *sbrDecoder {
	s := &sbrDecoder{rate: 2 * coreRate, frameLen: frameLen, stereo: stereo, down: down,
		synMDCT: newIMDCT(128, 1.0/64), anaFFT: newFFT(64)}
	for c := range s.ch {
		s.ch[c].anaX = make([]float32, 288+1024)
		s.ch[c].synV = make([]float32, synBufSize)
		s.ch[c].synOff = synBufSize - (1280 - 128)
	}
	s.turnOff()
	s.kx[0] = s.kx[1]
	return s
}

const synBufSize = (1280 - 128) * 2

// turnOff switches to pure upsampling until the next valid header.
func (s *sbrDecoder) turnOff() {
	s.start = false
	s.ready = false
	s.kx[1] = 32
	s.m[1] = 0
	s.ch[0].eA[1] = -1
	s.ch[1].eA[1] = -1
	s.specValid = false
}

// reset clears all inter-frame state (Flush).
func (s *sbrDecoder) clear() {
	for c := range s.ch {
		ch := &s.ch[c]
		ana, syn := ch.anaX, ch.synV
		for i := range ana {
			ana[i] = 0
		}
		for i := range syn {
			syn[i] = 0
		}
		*ch = sbrChannel{anaX: ana, synV: syn, synOff: synBufSize - (1280 - 128)}
	}
	s.turnOff()
	s.kx[0] = s.kx[1]
	s.m[0] = s.m[1]
	s.limBands = 0
	s.pushed = false
	if s.ps != nil {
		s.ps.resetState()
	}
}

// handleSBR parses an SBR extension payload of cnt bytes (r positioned at
// the extension_type nibble) for element ei.
func (d *Decoder) handleSBR(r *bitReader, ei, cnt int, crc bool) error {
	le := &d.lay.elems[ei]
	if le.typ == idLFE || d.frameLen != 1024 {
		return nil
	}
	if !d.sbrOn {
		// Implicit signalling: SBR data in a stream not declaring it,
		// honoured in the first frame only (as FFmpeg does) so the
		// output format does not change mid-stream.
		if d.cfg.SBR == 0 || 2*d.cfg.SampleRate > 96000 || d.locked {
			return nil
		}
		d.sbrOn = true
		if d.cfg.PS == -1 && d.lay.channels == 1 {
			d.psOn = true
		}
	}
	e := &d.elems[ei]
	if e.sbr == nil {
		e.sbr = newSBRDecoder(d.cfg.SampleRate, d.frameLen, le.typ == idCPE, d.sbrDown)
	}
	s := e.sbr
	end := r.pos + 8*cnt
	r.read(4) // extension_type
	if crc {
		r.read(10)
	}
	s.kx[0] = s.kx[1]
	s.m[0] = s.m[1]
	s.pushed = true
	s.resetTabs = false
	if r.bit() {
		s.readHeader(r)
	}
	if s.resetTabs {
		if err := s.makeTables(); err != nil {
			s.turnOff()
		}
	}
	if s.start {
		allowPS := le.typ == idSCE && d.cfg.PS != 0 && d.lay.channels == 1
		if err := s.readData(r, end, allowPS); err != nil {
			s.turnOff()
			return err
		}
		if s.psPresent && allowPS && !d.psOn {
			d.psOn = true
		}
	}
	if r.pos > end {
		s.turnOff()
		return audio.Corruptf("aac: SBR payload overrun")
	}
	return nil
}

func (s *sbrDecoder) readHeader(r *bitReader) {
	s.start = true
	s.ready = false
	old := s.spec
	oldValid := s.specValid
	oldLim := s.limBands
	s.ampResHdr = r.flag()
	s.spec.startFreq = r.readInt(4)
	s.spec.stopFreq = r.readInt(4)
	s.spec.xoverBand = r.readInt(3)
	r.read(2)
	extra1 := r.bit()
	extra2 := r.bit()
	if extra1 {
		s.spec.freqScale = r.readInt(2)
		s.spec.alterScale = r.readInt(1)
		s.spec.noiseBands = r.readInt(2)
	} else {
		s.spec.freqScale, s.spec.alterScale, s.spec.noiseBands = 2, 1, 2
	}
	if !oldValid || old != s.spec {
		s.resetTabs = true
	}
	s.specValid = true
	if extra2 {
		s.limBands = r.readInt(2)
		s.limGains = r.readInt(2)
		s.interpFreq = r.readInt(1)
		s.smoothing = r.readInt(1)
	} else {
		s.limBands, s.limGains, s.interpFreq, s.smoothing = 2, 2, 1, 1
	}
	if s.limBands != oldLim && !s.resetTabs && s.nMaster > 0 {
		s.makeLimiterTable()
	}
}

// makeBands splits [start, stop) into num bands of geometrically growing
// width (the band widths are returned).
func makeBands(bands []int, start, stop, num int) {
	base := float32(math.Pow(float64(stop)/float64(start), 1/float64(num)))
	prod := float32(start)
	prev := start
	for k := 0; k < num-1; k++ {
		prod *= base
		present := int(math.RoundToEven(float64(prod)))
		bands[k] = present - prev
		prev = present
	}
	bands[num-1] = stop - prev
}

func lrint(f float32) int { return int(math.RoundToEven(float64(f))) }

func log2f(x float32) float32 { return float32(math.Log2(float64(x))) }

var errSBRTables = audio.Corruptf("aac: invalid SBR frequency tables")

// makeTables derives the master, high/low resolution, noise and limiter
// tables and the patches from the header (4.6.18.3).
func (s *sbrDecoder) makeTables() error {
	s.nMaster = 0
	sp := &s.spec
	fs := s.rate
	var offs int
	switch {
	case fs < 22050:
		offs = 0
	case fs < 24000:
		offs = 1
	case fs < 32000:
		offs = 2
	case fs < 44100:
		offs = 3
	case fs <= 64000:
		offs = 4
	default:
		offs = 5
	}
	temp := 5000
	if fs < 32000 {
		temp = 3000
	} else if fs < 64000 {
		temp = 4000
	}
	startMin := ((temp << 7) + fs>>1) / fs
	stopMin := ((temp << 8) + fs>>1) / fs
	s.k0 = startMin + int(sbrOffset[offs*16+sp.startFreq])
	switch {
	case sp.stopFreq < 14:
		var dk [13]int
		makeBands(dk[:], stopMin, 64, 13)
		sort.Ints(dk[:])
		s.k2 = stopMin
		for k := 0; k < sp.stopFreq; k++ {
			s.k2 += dk[k]
		}
	case sp.stopFreq == 14:
		s.k2 = 2 * s.k0
	default:
		s.k2 = 3 * s.k0
	}
	if s.k2 > 64 {
		s.k2 = 64
	}
	maxQMF := 32
	if fs <= 32000 {
		maxQMF = 48
	} else if fs <= 44100 {
		maxQMF = 35
	}
	if s.k0 <= 0 || s.k0 >= s.k2 || s.k2-s.k0 > maxQMF {
		return errSBRTables
	}
	if sp.freqScale == 0 {
		dk := sp.alterScale + 1
		nm := ((s.k2 - s.k0 + (dk & 2)) >> uint(dk)) << 1
		if nm <= 0 || nm > 48 || sp.xoverBand >= nm {
			return errSBRTables
		}
		for k := 1; k <= nm; k++ {
			s.fMaster[k] = dk
		}
		diff := s.k2 - s.k0 - nm*dk
		if diff < 0 {
			s.fMaster[1]--
			if diff < -1 {
				s.fMaster[2]--
			}
		} else if diff > 0 {
			s.fMaster[nm]++
		}
		s.fMaster[0] = s.k0
		for k := 1; k <= nm; k++ {
			s.fMaster[k] += s.fMaster[k-1]
		}
		s.nMaster = nm
	} else {
		halfBands := 7 - sp.freqScale
		twoRegions := 49*s.k2 > 110*s.k0
		k1 := s.k2
		if twoRegions {
			k1 = 2 * s.k0
		}
		nb0 := lrint(float32(halfBands)*log2f(float32(k1)/float32(s.k0))) * 2
		if nb0 <= 0 || nb0 > 48 {
			return errSBRTables
		}
		var vk0 [49]int
		makeBands(vk0[1:nb0+1], s.k0, k1, nb0)
		sort.Ints(vk0[1 : nb0+1])
		vdk0Max := vk0[nb0]
		vk0[0] = s.k0
		for k := 1; k <= nb0; k++ {
			if vk0[k] <= 0 {
				return errSBRTables
			}
			vk0[k] += vk0[k-1]
		}
		if twoRegions {
			invwarp := float32(1)
			if sp.alterScale != 0 {
				invwarp = 0.76923076923076923077
			}
			nb1 := lrint(float32(halfBands)*invwarp*log2f(float32(s.k2)/float32(k1))) * 2
			if nb1 <= 0 || nb0+nb1 > 48 {
				return errSBRTables
			}
			var vk1 [49]int
			makeBands(vk1[1:nb1+1], k1, s.k2, nb1)
			min := vk1[1]
			for _, v := range vk1[2 : nb1+1] {
				if v < min {
					min = v
				}
			}
			if min < vdk0Max {
				sort.Ints(vk1[1 : nb1+1])
				change := vdk0Max - vk1[1]
				if c2 := (vk1[nb1] - vk1[1]) >> 1; c2 < change {
					change = c2
				}
				vk1[1] += change
				vk1[nb1] -= change
			}
			sort.Ints(vk1[1 : nb1+1])
			vk1[0] = k1
			for k := 1; k <= nb1; k++ {
				if vk1[k] <= 0 {
					return errSBRTables
				}
				vk1[k] += vk1[k-1]
			}
			s.nMaster = nb0 + nb1
			copy(s.fMaster[:], vk0[:nb0+1])
			copy(s.fMaster[nb0+1:], vk1[1:nb1+1])
		} else {
			s.nMaster = nb0
			copy(s.fMaster[:], vk0[:nb0+1])
		}
		if sp.xoverBand >= s.nMaster {
			s.nMaster = 0
			return errSBRTables
		}
	}
	// Derived tables.
	s.n[1] = s.nMaster - sp.xoverBand
	s.n[0] = (s.n[1] + 1) >> 1
	copy(s.fHigh[:], s.fMaster[sp.xoverBand:s.nMaster+1])
	s.m[1] = s.fHigh[s.n[1]] - s.fHigh[0]
	s.kx[1] = s.fHigh[0]
	if s.kx[1]+s.m[1] > 64 || s.kx[1] > 32 || s.m[1] <= 0 || s.m[1] > 48 {
		s.nMaster = 0
		return errSBRTables
	}
	s.fLow[0] = s.fHigh[0]
	odd := s.n[1] & 1
	for k := 1; k <= s.n[0]; k++ {
		s.fLow[k] = s.fHigh[2*k-odd]
	}
	nq := lrint(float32(sp.noiseBands) * log2f(float32(s.k2)/float32(s.kx[1])))
	if nq < 1 {
		nq = 1
	}
	if nq > 5 {
		s.nMaster = 0
		return errSBRTables
	}
	s.nQ = nq
	s.fNoise[0] = s.fLow[0]
	t := 0
	for k := 1; k <= nq; k++ {
		t += (s.n[0] - t) / (nq + 1 - k)
		s.fNoise[k] = s.fLow[t]
	}
	if err := s.makePatches(); err != nil {
		s.nMaster = 0
		return err
	}
	s.makeLimiterTable()
	s.ch[0].fIdxNoise = 0
	s.ch[1].fIdxNoise = 0
	return nil
}

// makePatches builds the HF generation patches (4.6.18.6.3).
func (s *sbrDecoder) makePatches() error {
	lastK, lastMsb := -1, -1
	sb := 0
	msb := s.k0
	usb := s.kx[1]
	goal := ((1000 << 11) + s.rate>>1) / s.rate
	k := s.nMaster
	if goal < s.kx[1]+s.m[1] {
		for k = 0; k < s.nMaster && s.fMaster[k] < goal; k++ {
		}
	}
	s.numPatches = 0
	for iter := 0; ; iter++ {
		if iter > 16 || (k == lastK && msb == lastMsb) {
			return errSBRTables
		}
		lastK, lastMsb = k, msb
		odd := 0
		for i := k; i >= 0 && (i == k || sb > s.k0-1+msb-odd); i-- {
			sb = s.fMaster[i]
			odd = (sb + s.k0) & 1
		}
		if s.numPatches > 5 {
			return errSBRTables
		}
		num := sb - usb
		if num < 0 {
			num = 0
		}
		s.patchNum[s.numPatches] = num
		s.patchStart[s.numPatches] = s.k0 - odd - num
		if num > 0 {
			if s.patchStart[s.numPatches] < 0 {
				return errSBRTables
			}
			usb = sb
			msb = sb
			s.numPatches++
		} else {
			msb = s.kx[1]
		}
		if s.fMaster[k]-sb < 3 {
			k = s.nMaster
		}
		if sb == s.kx[1]+s.m[1] {
			break
		}
	}
	if s.numPatches > 1 && s.patchNum[s.numPatches-1] < 3 {
		s.numPatches--
	}
	if s.numPatches == 0 {
		return errSBRTables
	}
	return nil
}

func (s *sbrDecoder) makeLimiterTable() {
	if s.limBands == 0 {
		s.fLim[0] = s.fLow[0]
		s.fLim[1] = s.fLow[s.n[0]]
		s.nLim = 1
		return
	}
	warp := [3]float32{1.32715174233856803909, 1.18509277094158210129, 1.11987160404675912501}[s.limBands-1]
	var borders [8]int
	borders[0] = s.kx[1]
	for k := 1; k <= s.numPatches; k++ {
		borders[k] = borders[k-1] + s.patchNum[k-1]
	}
	copy(s.fLim[:], s.fLow[:s.n[0]+1])
	if s.numPatches > 1 {
		copy(s.fLim[s.n[0]+1:], borders[1:s.numPatches])
	}
	cnt := s.numPatches + s.n[0]
	sort.Ints(s.fLim[:cnt])
	inTable := func(v int) bool {
		for i := 0; i <= s.numPatches; i++ {
			if borders[i] == v {
				return true
			}
		}
		return false
	}
	s.nLim = s.n[0] + s.numPatches - 1
	out, in := 0, 1
	for out < s.nLim && in < cnt {
		switch {
		case float32(s.fLim[in]) >= float32(s.fLim[out])*warp:
			out++
			s.fLim[out] = s.fLim[in]
			in++
		case s.fLim[in] == s.fLim[out] || !inTable(s.fLim[in]):
			in++
			s.nLim--
		case !inTable(s.fLim[out]):
			s.fLim[out] = s.fLim[in]
			in++
			s.nLim--
		default:
			out++
			s.fLim[out] = s.fLim[in]
			in++
		}
	}
	if s.nLim < 1 {
		s.nLim = 1
	}
}

// readData parses sbr_data() for the element and any extended data (PS).
func (s *sbrDecoder) readData(r *bitReader, end int, allowPS bool) error {
	s.ready = true
	if !s.stereo {
		if r.bit() {
			r.read(4)
		}
		if err := s.readGrid(r, &s.ch[0]); err != nil {
			return err
		}
		s.readDtDf(r, &s.ch[0])
		s.readInvf(r, &s.ch[0])
		if err := s.readEnvelope(r, &s.ch[0], 0); err != nil {
			return err
		}
		if err := s.readNoise(r, &s.ch[0], 0); err != nil {
			return err
		}
		s.readHarmonic(r, &s.ch[0])
	} else {
		if r.bit() {
			r.read(8)
		}
		s.coupling = r.bit()
		c0, c1 := &s.ch[0], &s.ch[1]
		if s.coupling {
			if err := s.readGrid(r, c0); err != nil {
				return err
			}
			copyGrid(c1, c0)
			s.readDtDf(r, c0)
			s.readDtDf(r, c1)
			s.readInvf(r, c0)
			c1.invfMode[1] = c1.invfMode[0]
			c1.invfMode[0] = c0.invfMode[0]
			if err := s.readEnvelope(r, c0, 0); err != nil {
				return err
			}
			if err := s.readNoise(r, c0, 0); err != nil {
				return err
			}
			if err := s.readEnvelope(r, c1, 1); err != nil {
				return err
			}
			if err := s.readNoise(r, c1, 1); err != nil {
				return err
			}
		} else {
			if err := s.readGrid(r, c0); err != nil {
				return err
			}
			if err := s.readGrid(r, c1); err != nil {
				return err
			}
			s.readDtDf(r, c0)
			s.readDtDf(r, c1)
			s.readInvf(r, c0)
			s.readInvf(r, c1)
			if err := s.readEnvelope(r, c0, 0); err != nil {
				return err
			}
			if err := s.readEnvelope(r, c1, 1); err != nil {
				return err
			}
			if err := s.readNoise(r, c0, 0); err != nil {
				return err
			}
			if err := s.readNoise(r, c1, 1); err != nil {
				return err
			}
		}
		s.readHarmonic(r, c0)
		s.readHarmonic(r, c1)
	}
	if r.overrun() || r.pos > end {
		return audio.Corruptf("aac: truncated SBR data")
	}
	if r.bit() { // bs_extended_data
		left := r.readInt(4)
		if left == 15 {
			left += r.readInt(8)
		}
		left *= 8
		if r.pos+left > end {
			return audio.Corruptf("aac: SBR extension overrun")
		}
		for left > 7 {
			id := r.readInt(2)
			left -= 2
			if id == 2 && allowPS {
				if s.ps == nil {
					s.ps = newPSDecoder()
				}
				used := s.ps.read(r, left)
				if s.ps.start {
					s.psPresent = true
				}
				if used > left {
					return audio.Corruptf("aac: PS data overrun")
				}
				left -= used
			} else {
				r.skip(left)
				left = 0
			}
		}
		r.skip(left)
	}
	return nil
}

var ceilLog2 = [6]uint{0, 1, 2, 2, 3, 3}

func (s *sbrDecoder) readGrid(r *bitReader, c *sbrChannel) error {
	const numTimeSlots = 16
	pointer := 0
	absBordTrail := numTimeSlots
	oldNumEnv := c.numEnv
	c.freqRes[0] = c.freqRes[c.numEnv]
	c.ampRes = s.ampResHdr
	c.tEnvOld = c.tEnv[c.numEnv]
	class := r.readInt(2)
	switch class {
	case fixFix:
		n := 1 << uint(r.read(2))
		if n > 5 {
			return audio.Corruptf("aac: too many SBR envelopes")
		}
		c.numEnv = n
		if n == 1 {
			c.ampRes = 0
		}
		c.tEnv[0] = 0
		c.tEnv[n] = absBordTrail
		step := (absBordTrail + n>>1) / n
		for i := 0; i < n-1; i++ {
			c.tEnv[i+1] = c.tEnv[i] + step
		}
		fr := r.readInt(1)
		for i := 1; i <= n; i++ {
			c.freqRes[i] = fr
		}
	case fixVar:
		absBordTrail += r.readInt(2)
		numRelTrail := r.readInt(2)
		c.numEnv = numRelTrail + 1
		c.tEnv[0] = 0
		c.tEnv[c.numEnv] = absBordTrail
		for i := 0; i < numRelTrail; i++ {
			c.tEnv[c.numEnv-1-i] = c.tEnv[c.numEnv-i] - 2*r.readInt(2) - 2
		}
		pointer = r.readInt(ceilLog2[c.numEnv])
		for i := 0; i < c.numEnv; i++ {
			c.freqRes[c.numEnv-i] = r.readInt(1)
		}
	case varFix:
		c.tEnv[0] = r.readInt(2)
		numRelLead := r.readInt(2)
		c.numEnv = numRelLead + 1
		c.tEnv[c.numEnv] = absBordTrail
		for i := 0; i < numRelLead; i++ {
			c.tEnv[i+1] = c.tEnv[i] + 2*r.readInt(2) + 2
		}
		pointer = r.readInt(ceilLog2[c.numEnv])
		for i := 1; i <= c.numEnv; i++ {
			c.freqRes[i] = r.readInt(1)
		}
	case varVar:
		c.tEnv[0] = r.readInt(2)
		absBordTrail += r.readInt(2)
		numRelLead := r.readInt(2)
		numRelTrail := r.readInt(2)
		n := numRelLead + numRelTrail + 1
		if n > 5 {
			return audio.Corruptf("aac: too many SBR envelopes")
		}
		c.numEnv = n
		c.tEnv[n] = absBordTrail
		for i := 0; i < numRelLead; i++ {
			c.tEnv[i+1] = c.tEnv[i] + 2*r.readInt(2) + 2
		}
		for i := 0; i < numRelTrail; i++ {
			c.tEnv[n-1-i] = c.tEnv[n-i] - 2*r.readInt(2) - 2
		}
		pointer = r.readInt(ceilLog2[n])
		for i := 1; i <= n; i++ {
			c.freqRes[i] = r.readInt(1)
		}
	}
	c.frameClass = class
	if pointer > c.numEnv+1 {
		return audio.Corruptf("aac: bad SBR pointer")
	}
	for i := 1; i <= c.numEnv; i++ {
		if c.tEnv[i-1] >= c.tEnv[i] {
			return audio.Corruptf("aac: SBR time borders not monotone")
		}
	}
	if c.tEnv[0] < 0 {
		return audio.Corruptf("aac: SBR time border")
	}
	c.numNoise = 1
	if c.numEnv > 1 {
		c.numNoise = 2
	}
	c.tQ[0] = c.tEnv[0]
	c.tQ[c.numNoise] = c.tEnv[c.numEnv]
	if c.numNoise > 1 {
		var idx int
		switch {
		case class == fixFix:
			idx = c.numEnv >> 1
		case class&1 != 0:
			p := pointer - 1
			if p < 1 {
				p = 1
			}
			idx = c.numEnv - p
		default:
			switch pointer {
			case 0:
				idx = 1
			case 1:
				idx = c.numEnv - 1
			default:
				idx = pointer - 1
			}
		}
		if idx < 0 || idx > c.numEnv {
			return audio.Corruptf("aac: bad SBR noise border")
		}
		c.tQ[1] = c.tEnv[idx]
	}
	if c.eA[1] != oldNumEnv {
		c.eA[0] = -1
	} else {
		c.eA[0] = 0
	}
	c.eA[1] = -1
	if class&1 != 0 && pointer != 0 {
		c.eA[1] = c.numEnv + 1 - pointer
	} else if class == varFix && pointer > 1 {
		c.eA[1] = pointer - 1
	}
	c.numEnvOld = oldNumEnv
	return nil
}

func copyGrid(dst, src *sbrChannel) {
	dst.freqRes[0] = dst.freqRes[dst.numEnv]
	dst.tEnvOld = dst.tEnv[dst.numEnv]
	if dst.eA[1] != dst.numEnv {
		dst.eA[0] = -1
	} else {
		dst.eA[0] = 0
	}
	copy(dst.freqRes[1:], src.freqRes[1:])
	dst.tEnv = src.tEnv
	dst.tQ = src.tQ
	dst.numEnv = src.numEnv
	dst.ampRes = src.ampRes
	dst.numNoise = src.numNoise
	dst.frameClass = src.frameClass
	dst.eA[1] = src.eA[1]
}

func (s *sbrDecoder) readDtDf(r *bitReader, c *sbrChannel) {
	for i := 0; i < c.numEnv; i++ {
		c.dfEnv[i] = r.bit()
	}
	for i := 0; i < c.numNoise; i++ {
		c.dfNoise[i] = r.bit()
	}
}

func (s *sbrDecoder) readInvf(r *bitReader, c *sbrChannel) {
	c.invfMode[1] = c.invfMode[0]
	for i := 0; i < s.nQ; i++ {
		c.invfMode[0][i] = r.readInt(2)
	}
}

func (s *sbrDecoder) readEnvelope(r *bitReader, c *sbrChannel, ch int) error {
	delta := 1
	if ch == 1 && s.coupling {
		delta = 2
	}
	odd := s.n[1] & 1
	var bits uint
	var tH, fH *vlc
	if s.coupling && ch == 1 {
		if c.ampRes != 0 {
			bits, tH, fH = 5, sbrVLC[tHuffEnvBal30], sbrVLC[fHuffEnvBal30]
		} else {
			bits, tH, fH = 6, sbrVLC[tHuffEnvBal15], sbrVLC[fHuffEnvBal15]
		}
	} else {
		if c.ampRes != 0 {
			bits, tH, fH = 6, sbrVLC[tHuffEnv30], sbrVLC[fHuffEnv30]
		} else {
			bits, tH, fH = 7, sbrVLC[tHuffEnv15], sbrVLC[fHuffEnv15]
		}
	}
	for i := 0; i < c.numEnv; i++ {
		res := c.freqRes[i+1]
		nb := s.n[res]
		cur := &c.envQ[i+1]
		prev := &c.envQ[i]
		if c.dfEnv[i] {
			for j := 0; j < nb; j++ {
				k := j
				if res != c.freqRes[i] {
					if res != 0 {
						k = (j + odd) >> 1
					} else if j != 0 {
						k = 2*j - odd
					}
				}
				v, ok := tH.decode(r)
				if !ok {
					return audio.Corruptf("aac: bad SBR envelope code")
				}
				cur[j] = prev[k] + delta*v
				if cur[j] < 0 || cur[j] > 127 {
					return audio.Corruptf("aac: SBR envelope out of range")
				}
			}
		} else {
			cur[0] = delta * r.readInt(bits)
			for j := 1; j < nb; j++ {
				v, ok := fH.decode(r)
				if !ok {
					return audio.Corruptf("aac: bad SBR envelope code")
				}
				cur[j] = cur[j-1] + delta*v
				if cur[j] < 0 || cur[j] > 127 {
					return audio.Corruptf("aac: SBR envelope out of range")
				}
			}
		}
		if r.overrun() {
			return audio.Corruptf("aac: truncated SBR envelope")
		}
	}
	c.envQ[0] = c.envQ[c.numEnv]
	return nil
}

func (s *sbrDecoder) readNoise(r *bitReader, c *sbrChannel, ch int) error {
	delta := 1
	tH, fH := sbrVLC[tHuffNoise30], sbrVLC[fHuffEnv30]
	if ch == 1 && s.coupling {
		delta = 2
		tH, fH = sbrVLC[tHuffNoiseBal30], sbrVLC[fHuffEnvBal30]
	}
	for i := 0; i < c.numNoise; i++ {
		cur := &c.noiseQ[i+1]
		if c.dfNoise[i] {
			for j := 0; j < s.nQ; j++ {
				v, ok := tH.decode(r)
				if !ok {
					return audio.Corruptf("aac: bad SBR noise code")
				}
				cur[j] = c.noiseQ[i][j] + delta*v
				if cur[j] < 0 || cur[j] > 30 {
					return audio.Corruptf("aac: SBR noise out of range")
				}
			}
		} else {
			cur[0] = delta * r.readInt(5)
			for j := 1; j < s.nQ; j++ {
				v, ok := fH.decode(r)
				if !ok {
					return audio.Corruptf("aac: bad SBR noise code")
				}
				cur[j] = cur[j-1] + delta*v
				if cur[j] < 0 || cur[j] > 30 {
					return audio.Corruptf("aac: SBR noise out of range")
				}
			}
		}
	}
	c.noiseQ[0] = c.noiseQ[c.numNoise]
	return nil
}

func (s *sbrDecoder) readHarmonic(r *bitReader, c *sbrChannel) {
	c.addHarmFlag = r.bit()
	if c.addHarmFlag {
		for i := 0; i < s.n[1]; i++ {
			c.addHarm[i] = r.bit()
		}
	}
}
