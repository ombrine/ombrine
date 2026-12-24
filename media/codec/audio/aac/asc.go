package aac

import (
	"fmt"

	"browser/media"
	"browser/media/codec/audio"
)

// Audio object types (ISO/IEC 14496-3 Table 1.17).
const (
	AOTMain = 1
	AOTLC   = 2
	AOTSSR  = 3
	AOTLTP  = 4
	AOTSBR  = 5
	AOTER   = 17 // ER AAC LC
	AOTPS   = 29
)

var sampleRates = [13]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// rateIndex maps an arbitrary sampling frequency to the table index used
// for scalefactor bands (Table 4.82).
func rateIndex(rate int) int {
	switch {
	case rate >= 92017:
		return 0
	case rate >= 75132:
		return 1
	case rate >= 55426:
		return 2
	case rate >= 46009:
		return 3
	case rate >= 37566:
		return 4
	case rate >= 27713:
		return 5
	case rate >= 23004:
		return 6
	case rate >= 18783:
		return 7
	case rate >= 13856:
		return 8
	case rate >= 11502:
		return 9
	case rate >= 9391:
		return 10
	}
	return 11
}

// Config is a parsed AudioSpecificConfig.
type Config struct {
	ObjectType    int // core audio object type (2 = LC)
	SampleRate    int // core sampling frequency
	ChannelConfig int // 0 = described by PCE
	FrameLength   int // 1024 or 960
	// SBR: 1 explicitly signalled, 0 explicitly absent (or not
	// decodable), -1 not signalled (implicit signalling: detected in the
	// first frame carrying SBR data). The decoder only runs SBR when an
	// SBR tool is plugged in (ext.go); otherwise it outputs the core at
	// SampleRate whatever this says.
	SBR int
	// PS: 1 signalled, 0 absent, -1 not signalled.
	PS int
	// ExtSampleRate is the signalled SBR output sampling frequency
	// (extensionSamplingFrequency) when SBR == 1.
	ExtSampleRate int
	// PCE is the program_config_element when ChannelConfig == 0.
	PCE *ProgramConfig
}

// Channels returns the number of output channels of the core layout.
func (c *Config) Channels() int {
	l, err := c.layout()
	if err != nil {
		return 0
	}
	return l.channels
}

// ProgramConfig is a program_config_element.
type ProgramConfig struct {
	Tag             int
	ObjectType      int
	SampleRateIndex int
	Front, Side     []PCEElement
	Back            []PCEElement
	LFE             []int // tags
	AssocData       []int
	CC              []PCEElement
	Comment         []byte
}

// PCEElement is one channel element listed in a PCE.
type PCEElement struct {
	CPE bool // for CC: independently switched
	Tag int
}

// ParseConfig parses an AudioSpecificConfig.
func ParseConfig(b []byte) (*Config, error) {
	if len(b) < 2 {
		return nil, audio.Corruptf("aac: AudioSpecificConfig too short")
	}
	r := newBitReader(b)
	c := &Config{SBR: -1, PS: -1, FrameLength: 1024}
	aot := readAOT(&r)
	rate, err := readRate(&r)
	if err != nil {
		return nil, err
	}
	c.ChannelConfig = r.readInt(4)
	if aot == AOTSBR || aot == AOTPS {
		c.SBR = 1
		if aot == AOTPS {
			c.PS = 1
		}
		ext, err := readRate(&r)
		if err != nil {
			return nil, err
		}
		c.ExtSampleRate = ext
		aot = readAOT(&r)
		if aot == 22 {
			r.read(4) // extensionChannelConfiguration
		}
	}
	c.ObjectType = aot
	c.SampleRate = rate
	switch aot {
	case AOTMain, AOTLC, AOTSSR, AOTLTP, AOTER:
	default:
		return nil, audio.Unsupportedf("aac: audio object type %d", aot)
	}
	if aot != AOTLC && aot != AOTER {
		return nil, audio.Unsupportedf("aac: audio object type %d (only LC/HE-AAC)", aot)
	}
	// GASpecificConfig
	if r.bit() {
		c.FrameLength = 960
	}
	if r.bit() { // dependsOnCoreCoder
		r.read(14)
	}
	extFlag := r.bit()
	if c.ChannelConfig == 0 && r.left() == 0 {
		// No PCE (an ASC derived from an ADTS header): the layout comes
		// from a program_config_element in the stream.
		return c, nil
	}
	if c.ChannelConfig == 0 {
		pce, err := parsePCE(&r, 0)
		if err != nil {
			return nil, err
		}
		c.PCE = pce
	}
	if extFlag {
		if aot == AOTER {
			// aacSectionDataResilienceFlag etc.: error resilient syntax
			return nil, audio.Unsupportedf("aac: error resilient AAC")
		}
		r.read(1) // extensionFlag3
	}
	if aot == AOTER {
		ep := r.read(2)
		if ep != 0 {
			return nil, audio.Unsupportedf("aac: epConfig %d", ep)
		}
		return nil, audio.Unsupportedf("aac: error resilient AAC")
	}
	if r.overrun() {
		return nil, audio.Corruptf("aac: AudioSpecificConfig truncated")
	}
	// Backward compatible explicit SBR/PS signalling.
	if c.SBR != 1 && r.left() >= 16 {
		if r.peek(11) == 0x2b7 {
			r.read(11)
			ext := readAOT(&r)
			if ext == AOTSBR {
				c.SBR = r.flag()
				if c.SBR == 1 {
					er, err := readRate(&r)
					if err != nil {
						return nil, err
					}
					c.ExtSampleRate = er
					if r.left() >= 12 && r.peek(11) == 0x548 {
						r.read(11)
						c.PS = r.flag()
					}
				}
			}
			if r.overrun() {
				// A truncated extension is ignored.
				c.SBR, c.PS, c.ExtSampleRate = -1, -1, 0
			}
		}
	}
	// Single-rate signalling (ExtSampleRate == SampleRate) selects
	// downsampled SBR: SBR still runs at twice the core rate but the
	// output stays at the core rate. An SBR extension with any other
	// rate, or above 96 kHz, cannot be decoded; its AAC-LC core still
	// plays, as in decoders without SBR.
	if c.SBR == 1 && ((c.ExtSampleRate != 2*c.SampleRate && c.ExtSampleRate != c.SampleRate) || 2*c.SampleRate > 96000) {
		c.SBR, c.PS = 0, 0
	}
	if c.PS == 1 && c.SBR != 1 {
		c.PS = 0
	}
	if _, err := c.layout(); err != nil {
		return nil, err
	}
	return c, nil
}

func readAOT(r *bitReader) int {
	aot := r.readInt(5)
	if aot == 31 {
		aot = 32 + r.readInt(6)
	}
	return aot
}

func readRate(r *bitReader) (int, error) {
	idx := r.readInt(4)
	if idx == 15 {
		rate := r.readInt(24)
		if rate < 1000 || rate > 96000 {
			return 0, audio.Unsupportedf("aac: sampling frequency %d", rate)
		}
		return rate, nil
	}
	if idx >= len(sampleRates) {
		return 0, audio.Corruptf("aac: reserved sampling frequency index %d", idx)
	}
	return sampleRates[idx], nil
}

// parsePCE reads a program_config_element; base is the bit position byte
// alignment is relative to.
func parsePCE(r *bitReader, base int) (*ProgramConfig, error) {
	p := &ProgramConfig{}
	p.Tag = r.readInt(4)
	p.ObjectType = r.readInt(2)
	p.SampleRateIndex = r.readInt(4)
	nf := r.readInt(4)
	ns := r.readInt(4)
	nb := r.readInt(4)
	nl := r.readInt(2)
	na := r.readInt(3)
	nc := r.readInt(4)
	if r.bit() {
		r.read(4)
	}
	if r.bit() {
		r.read(4)
	}
	if r.bit() {
		r.read(3)
	}
	readList := func(n int) []PCEElement {
		l := make([]PCEElement, n)
		for i := range l {
			l[i].CPE = r.bit()
			l[i].Tag = r.readInt(4)
		}
		return l
	}
	p.Front = readList(nf)
	p.Side = readList(ns)
	p.Back = readList(nb)
	for i := 0; i < nl; i++ {
		p.LFE = append(p.LFE, r.readInt(4))
	}
	for i := 0; i < na; i++ {
		p.AssocData = append(p.AssocData, r.readInt(4))
	}
	p.CC = readList(nc)
	r.byteAlign(base)
	n := r.readInt(8)
	if r.left() < n*8 {
		return nil, audio.Corruptf("aac: program_config_element truncated")
	}
	p.Comment = make([]byte, n)
	for i := range p.Comment {
		p.Comment[i] = byte(r.read(8))
	}
	return p, nil
}

// Element ids of raw_data_block.
const (
	idSCE = 0
	idCPE = 1
	idCCE = 2
	idLFE = 3
	idDSE = 4
	idPCE = 5
	idFIL = 6
	idEND = 7
)

// chanLayout maps the channel elements of a stream to output channels.
type chanLayout struct {
	elems    []layoutElem
	channels int
	layout   audio.Layout // 0 when the speaker positions are unknown
	byTag    bool         // match elements by (type, tag) (PCE) instead of order
}

type layoutElem struct {
	typ int // idSCE, idCPE, idLFE
	tag int
	out [2]int // output channel indices
}

type spk = audio.Layout

func (c *Config) layout() (*chanLayout, error) {
	type el struct {
		typ int
		tag int
		s   [2]spk
	}
	var els []el
	byTag := false
	switch c.ChannelConfig {
	case 1:
		els = []el{{idSCE, 0, [2]spk{audio.FrontCenter}}}
	case 2:
		els = []el{{idCPE, 0, [2]spk{audio.FrontLeft, audio.FrontRight}}}
	case 3:
		els = []el{{idSCE, 0, [2]spk{audio.FrontCenter}}, {idCPE, 0, [2]spk{audio.FrontLeft, audio.FrontRight}}}
	case 4:
		els = []el{{idSCE, 0, [2]spk{audio.FrontCenter}}, {idCPE, 0, [2]spk{audio.FrontLeft, audio.FrontRight}},
			{idSCE, 1, [2]spk{audio.BackCenter}}}
	case 5:
		els = []el{{idSCE, 0, [2]spk{audio.FrontCenter}}, {idCPE, 0, [2]spk{audio.FrontLeft, audio.FrontRight}},
			{idCPE, 1, [2]spk{audio.BackLeft, audio.BackRight}}}
	case 6:
		els = []el{{idSCE, 0, [2]spk{audio.FrontCenter}}, {idCPE, 0, [2]spk{audio.FrontLeft, audio.FrontRight}},
			{idCPE, 1, [2]spk{audio.BackLeft, audio.BackRight}}, {idLFE, 0, [2]spk{audio.LowFrequency}}}
	case 7:
		// The specification says 7.1(wide) (C, Lc/Rc, L/R, Ls/Rs, LFE),
		// but encoders in practice write 7.1 with the side pair in the
		// second front CPE; decode as 7.1 like FFmpeg (and so Chromium)
		// and FAAD do.
		els = []el{{idSCE, 0, [2]spk{audio.FrontCenter}}, {idCPE, 0, [2]spk{audio.FrontLeft, audio.FrontRight}},
			{idCPE, 1, [2]spk{audio.SideLeft, audio.SideRight}}, {idCPE, 2, [2]spk{audio.BackLeft, audio.BackRight}},
			{idLFE, 0, [2]spk{audio.LowFrequency}}}
	case 11:
		els = []el{{idSCE, 0, [2]spk{audio.FrontCenter}}, {idCPE, 0, [2]spk{audio.FrontLeft, audio.FrontRight}},
			{idCPE, 1, [2]spk{audio.SideLeft, audio.SideRight}}, {idSCE, 1, [2]spk{audio.BackCenter}},
			{idLFE, 0, [2]spk{audio.LowFrequency}}}
	case 12:
		els = []el{{idSCE, 0, [2]spk{audio.FrontCenter}}, {idCPE, 0, [2]spk{audio.FrontLeft, audio.FrontRight}},
			{idCPE, 1, [2]spk{audio.SideLeft, audio.SideRight}}, {idCPE, 2, [2]spk{audio.BackLeft, audio.BackRight}},
			{idLFE, 0, [2]spk{audio.LowFrequency}}}
	case 0:
		p := c.PCE
		if p == nil {
			return nil, audio.Corruptf("aac: channel configuration 0 without PCE")
		}
		byTag = true
		// Front elements run from the centre outwards.
		frontPairs := 0
		for _, e := range p.Front {
			if e.CPE {
				frontPairs++
			}
		}
		pairIdx := 0
		centerUsed := false
		for _, e := range p.Front {
			if e.CPE {
				s := [2]spk{audio.FrontLeft, audio.FrontRight}
				if frontPairs > 1 && pairIdx == 0 {
					s = [2]spk{audio.FrontLeftOfCenter, audio.FrontRightOfCenter}
				} else if pairIdx > 1 {
					s = [2]spk{} // more front pairs than WAVE positions
				}
				pairIdx++
				els = append(els, el{idCPE, e.Tag, s})
			} else {
				s := [2]spk{}
				if !centerUsed {
					s[0] = audio.FrontCenter
					centerUsed = true
				}
				els = append(els, el{idSCE, e.Tag, s})
			}
		}
		for i, e := range p.Side {
			s := [2]spk{}
			if e.CPE && i == 0 {
				s = [2]spk{audio.SideLeft, audio.SideRight}
			}
			els = append(els, el{boolTyp(e.CPE), e.Tag, s})
		}
		backPairs := 0
		for _, e := range p.Back {
			s := [2]spk{}
			if e.CPE {
				if backPairs == 0 {
					s = [2]spk{audio.BackLeft, audio.BackRight}
				}
				backPairs++
			} else {
				s[0] = audio.BackCenter
			}
			els = append(els, el{boolTyp(e.CPE), e.Tag, s})
		}
		for _, t := range p.LFE {
			els = append(els, el{idLFE, t, [2]spk{audio.LowFrequency}})
		}
	default:
		return nil, audio.Unsupportedf("aac: channel configuration %d", c.ChannelConfig)
	}
	l := &chanLayout{byTag: byTag}
	n := 0
	var mask spk
	ok := true
	for _, e := range els {
		cnt := 1
		if e.typ == idCPE {
			cnt = 2
		}
		for i := 0; i < cnt; i++ {
			if e.s[i] == 0 || mask&e.s[i] != 0 {
				ok = false
			}
			mask |= e.s[i]
		}
		n += cnt
	}
	if n == 0 {
		return nil, audio.Corruptf("aac: no channels")
	}
	if n > media.MaxChannels {
		return nil, audio.Unsupportedf("aac: %d channels", n)
	}
	l.channels = n
	idx := 0
	for _, e := range els {
		le := layoutElem{typ: e.typ, tag: e.tag}
		cnt := 1
		if e.typ == idCPE {
			cnt = 2
		}
		for i := 0; i < cnt; i++ {
			if ok {
				le.out[i] = (mask & (e.s[i] - 1)).Count()
			} else {
				le.out[i] = idx
			}
			idx++
		}
		l.elems = append(l.elems, le)
	}
	if ok {
		l.layout = mask
	}
	return l, nil
}

func boolTyp(cpe bool) int {
	if cpe {
		return idCPE
	}
	return idSCE
}

func (c *Config) String() string {
	return fmt.Sprintf("aot=%d rate=%d chcfg=%d frame=%d sbr=%d ps=%d ext=%d", c.ObjectType, c.SampleRate, c.ChannelConfig, c.FrameLength, c.SBR, c.PS, c.ExtSampleRate)
}
