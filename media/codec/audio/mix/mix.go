// Package mix converts interleaved float32 PCM between channel layouts
// with Chromium's channel mixing rules (media/base/channel_mixing_matrix
// .cc): channels present in both layouts are copied; missing ones are
// folded into the nearest available speakers at equal power (1/sqrt 2),
// mono up-mixes to front L/R at unity, stereo down-mixes to mono at 1/2,
// and LFE is kept (folded into centre or front L/R) rather than dropped.
// No normalisation: the output stage clips, as in Chromium.
package mix

import (
	"math"

	"browser/media/codec/audio"
)

const equalPower = float32(math.Sqrt2 / 2)

// Mixer applies a fixed channel transformation.
type Mixer struct {
	in, out  int
	matrix   []float32 // out*in, row-major [o][i]
	identity bool
	remap    []int // remap[o] = input channel, or -1 for silence (when every output takes at most one input at gain 1)
}

// speakers lists the speaker bits of l in interleaved (bit) order.
func speakers(l audio.Layout, n int) []audio.Layout {
	var s []audio.Layout
	for b := 0; b < 32 && len(s) < n; b++ {
		if l&(1<<b) != 0 {
			s = append(s, 1<<b)
		}
	}
	return s
}

// New returns a mixer from inCh channels in layout inL to outCh channels
// in outL (a zero layout means audio.DefaultLayout for the count). When a
// layout does not describe its channels (more than 8 channels, or a mask
// inconsistent with the count) the channels are treated as discrete:
// channel i maps to channel i and extras are dropped or silent.
func New(inCh int, inL audio.Layout, outCh int, outL audio.Layout) *Mixer {
	if inCh < 1 || outCh < 1 || inCh > 32 || outCh > 32 {
		return nil
	}
	if inL == 0 || inL.Count() != inCh {
		inL = audio.DefaultLayout(inCh)
	}
	if outL == 0 || outL.Count() != outCh {
		outL = audio.DefaultLayout(outCh)
	}
	m := &Mixer{in: inCh, out: outCh, matrix: make([]float32, inCh*outCh)}
	if inL == 0 || outL == 0 || inL.Count() != inCh || outL.Count() != outCh {
		for i := 0; i < min(inCh, outCh); i++ {
			m.matrix[i*inCh+i] = 1
		}
	} else {
		m.build(inL, outL)
	}
	m.analyse()
	return m
}

// build fills the matrix following Chromium's CreateTransformationMatrix.
func (m *Mixer) build(inL, outL audio.Layout) {
	inSp := speakers(inL, m.in)
	outSp := speakers(outL, m.out)
	inIdx := map[audio.Layout]int{}
	outIdx := map[audio.Layout]int{}
	for i, s := range inSp {
		inIdx[s] = i
	}
	for i, s := range outSp {
		outIdx[s] = i
	}
	hasIn := func(s audio.Layout) bool { _, ok := inIdx[s]; return ok }
	hasOut := func(s audio.Layout) bool { _, ok := outIdx[s]; return ok }
	unaccounted := audio.Layout(0)
	for _, s := range inSp {
		if hasOut(s) {
			m.matrix[outIdx[s]*m.in+inIdx[s]] = 1
		} else {
			unaccounted |= s
		}
	}
	isUn := func(s audio.Layout) bool { return unaccounted&s != 0 }
	// mixW adds src into dst without accounting; mix also accounts src.
	mixW := func(src, dst audio.Layout, scale float32) {
		i, ok1 := inIdx[src]
		o, ok2 := outIdx[dst]
		if ok1 && ok2 {
			m.matrix[o*m.in+i] += scale
		}
	}
	mix := func(src, dst audio.Layout, scale float32) {
		mixW(src, dst, scale)
		unaccounted &^= src
	}
	monoIn := inL == audio.LayoutMono
	monoOut := outL == audio.LayoutMono
	const (
		L, R, C, LFE = audio.FrontLeft, audio.FrontRight, audio.FrontCenter, audio.LowFrequency
		BL, BR, BC   = audio.BackLeft, audio.BackRight, audio.BackCenter
		SL, SR       = audio.SideLeft, audio.SideRight
		LC, RC       = audio.FrontLeftOfCenter, audio.FrontRightOfCenter
	)

	// Front L/R into centre.
	if isUn(L) {
		scale := equalPower
		if monoOut && m.in == 2 {
			scale = 0.5
		}
		mix(L, C, scale)
		mix(R, C, scale)
	}
	// Centre into front L/R (mono up-mix copies at unity).
	if isUn(C) {
		scale := equalPower
		if monoIn {
			scale = 1
		}
		mixW(C, L, scale)
		mix(C, R, scale)
	}
	// Back L/R into side L/R, back centre, front L/R or centre.
	if isUn(BL) {
		switch {
		case hasOut(SL):
			scale := float32(1)
			if hasIn(SL) {
				scale = equalPower
			}
			mix(BL, SL, scale)
			mix(BR, SR, scale)
		case hasOut(BC):
			mix(BL, BC, equalPower)
			mix(BR, BC, equalPower)
		case !monoOut:
			mix(BL, L, equalPower)
			mix(BR, R, equalPower)
		default:
			mix(BL, C, equalPower)
			mix(BR, C, equalPower)
		}
	}
	// Side L/R into back L/R, back centre, front L/R or centre.
	if isUn(SL) {
		switch {
		case hasOut(BL):
			scale := float32(1)
			if hasIn(BL) {
				scale = equalPower
			}
			mix(SL, BL, scale)
			mix(SR, BR, scale)
		case hasOut(BC):
			mix(SL, BC, equalPower)
			mix(SR, BC, equalPower)
		case !monoOut:
			mix(SL, L, equalPower)
			mix(SR, R, equalPower)
		default:
			mix(SL, C, equalPower)
			mix(SR, C, equalPower)
		}
	}
	// Back centre into back L/R, side L/R, front L/R or centre.
	if isUn(BC) {
		switch {
		case hasOut(BL):
			mixW(BC, BL, equalPower)
			mix(BC, BR, equalPower)
		case hasOut(SL):
			mixW(BC, SL, equalPower)
			mix(BC, SR, equalPower)
		case !monoOut:
			mixW(BC, L, equalPower)
			mix(BC, R, equalPower)
		default:
			mix(BC, C, equalPower)
		}
	}
	// Left/right of centre into front L/R or centre.
	if isUn(LC) {
		if hasOut(L) {
			mix(LC, L, equalPower)
			mix(RC, R, equalPower)
		} else {
			mix(LC, C, equalPower)
			mix(RC, C, equalPower)
		}
	}
	// LFE into centre or front L/R.
	if isUn(LFE) {
		if !hasOut(C) {
			mixW(LFE, L, equalPower)
			mix(LFE, R, equalPower)
		} else {
			mix(LFE, C, equalPower)
		}
	}
}

// analyse detects identity and pure remapping matrices (fast paths).
func (m *Mixer) analyse() {
	m.remap = make([]int, m.out)
	remap := true
	for o := 0; o < m.out; o++ {
		m.remap[o] = -1
		for i := 0; i < m.in; i++ {
			v := m.matrix[o*m.in+i]
			if v == 0 {
				continue
			}
			if v != 1 || m.remap[o] >= 0 {
				remap = false
			}
			m.remap[o] = i
		}
	}
	if !remap {
		m.remap = nil
		return
	}
	if m.in == m.out {
		m.identity = true
		for o, i := range m.remap {
			if i != o {
				m.identity = false
			}
		}
	}
}

// Coefficient returns the gain from input channel i to output channel o.
func (m *Mixer) Coefficient(o, i int) float32 { return m.matrix[o*m.in+i] }

// Channels returns the input and output channel counts.
func (m *Mixer) Channels() (in, out int) { return m.in, m.out }

// Mix converts interleaved src (len a multiple of the input channel
// count) and appends the result to dst.
func (m *Mixer) Mix(dst, src []float32) []float32 {
	frames := len(src) / m.in
	if m.identity {
		return append(dst, src[:frames*m.in]...)
	}
	base := len(dst)
	need := frames * m.out
	if cap(dst)-base < need {
		nd := make([]float32, base, base+need)
		copy(nd, dst)
		dst = nd
	}
	dst = dst[:base+need]
	out := dst[base:]
	switch {
	case m.remap != nil:
		for f := 0; f < frames; f++ {
			s := src[f*m.in : f*m.in+m.in]
			d := out[f*m.out : f*m.out+m.out]
			for o, i := range m.remap {
				if i >= 0 {
					d[o] = s[i]
				} else {
					d[o] = 0
				}
			}
		}
	case m.in == 2 && m.out == 1:
		a, b := m.matrix[0], m.matrix[1]
		for f := 0; f < frames; f++ {
			out[f] = a*src[2*f] + b*src[2*f+1]
		}
	default:
		for f := 0; f < frames; f++ {
			s := src[f*m.in : f*m.in+m.in]
			d := out[f*m.out : f*m.out+m.out]
			for o := range d {
				row := m.matrix[o*m.in : o*m.in+m.in]
				var v float32
				for i, x := range s {
					v += row[i] * x
				}
				d[o] = v
			}
		}
	}
	return dst
}
