// Package stretch changes the tempo of interleaved float32 PCM without
// changing its pitch, with WSOLA (waveform similarity overlap-add), the
// algorithm Chromium's AudioRendererAlgorithm uses for
// HTMLMediaElement.playbackRate with preservesPitch: 20 ms Hann windows
// overlapped by half, each taken from the input position (searched
// within +-15 ms of the ideal one) whose start best matches the natural
// continuation of the previous window. Like Chromium, rates outside
// [MinRate, MaxRate] produce silence of the right duration.
package stretch

import "math"

// Rate bounds with audible output (Chromium mutes outside them).
const (
	MinRate = 0.5
	MaxRate = 4.0
)

const (
	windowMS = 20
	searchMS = 30
	maxRate  = 16            // larger rates are clamped (silence anyway)
	minRate  = 1.0 / maxRate // smaller ones too: muted output stays bounded
)

// Stretcher is a streaming time-stretcher. Not safe for concurrent use.
type Stretcher struct {
	ch     int
	win    int // window length in frames (even)
	hop    int // output hop = win/2
	search int // search half-width in frames
	rate   float64
	window []float32

	in      []float32 // buffered input, interleaved; in[0] is input frame base
	base    int64     // absolute input frame index of in[0]
	ideal   float64   // absolute ideal input position of the next window
	prev    int64     // absolute start of the previously chosen window (-1: none)
	tail    []float32 // second half of the previous windowed segment (hop*ch)
	mono    []float32 // scratch: mono down-mix for the search
	ref     []float32 // scratch: reference segment (mono)
	muteAcc float64   // fractional output frames owed while muted
}

// New returns a stretcher for interleaved audio.
func New(channels, sampleRate int) *Stretcher {
	if channels < 1 || channels > 32 || sampleRate < 1000 || sampleRate > 768000 {
		return nil
	}
	win := sampleRate * windowMS / 1000
	win -= win % 2
	s := &Stretcher{
		ch:     channels,
		win:    win,
		hop:    win / 2,
		search: sampleRate * searchMS / 2000,
		rate:   1,
		window: make([]float32, win),
	}
	// Periodic Hann: halves overlapped by win/2 sum exactly to 1.
	for i := range s.window {
		s.window[i] = float32(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(win)))
	}
	s.Reset()
	return s
}

// Reset discards all state (seek).
func (s *Stretcher) Reset() {
	s.in = s.in[:0]
	s.base = 0
	s.ideal = 0
	s.prev = -1
	s.tail = make([]float32, s.hop*s.ch)
	s.muteAcc = 0
}

// SetRate sets the tempo factor (2 = twice as fast), clamped to
// [1/16, 16] (Chromium's playbackRate range), so muted output (silence of
// the stretched duration) stays within 16x the input. Non-positive or
// non-finite rates are ignored.
func (s *Stretcher) SetRate(r float64) {
	if !(r > 0) || math.IsInf(r, 0) {
		return
	}
	s.rate = min(max(r, minRate), maxRate)
}

// Rate returns the current rate.
func (s *Stretcher) Rate() float64 { return s.rate }

// Buffered returns the input frames held back (latency, in input frames).
func (s *Stretcher) Buffered() int {
	return int(int64(len(s.in)/s.ch) + s.base - int64(s.ideal))
}

// Process appends the stretched output for src (interleaved) to dst.
func (s *Stretcher) Process(dst, src []float32) []float32 {
	n := len(src) / s.ch
	if s.rate < MinRate || s.rate > MaxRate {
		// Muted: emit silence for the duration, drop the input (and the
		// overlap state, as Chromium does when it mutes).
		s.muteAcc += float64(n) / s.rate
		k := int(s.muteAcc)
		s.muteAcc -= float64(k)
		s.base += int64(n)
		s.ideal = float64(s.base)
		s.in = s.in[:0]
		s.prev = -1
		clear(s.tail)
		return append(dst, make([]float32, k*s.ch)...)
	}
	s.in = append(s.in, src[:n*s.ch]...)
	for {
		var ok bool
		dst, ok = s.step(dst, false)
		if !ok {
			break
		}
	}
	s.trim()
	return dst
}

// Flush emits the remaining buffered audio (input padded with silence)
// and resets.
func (s *Stretcher) Flush(dst []float32) []float32 {
	if s.rate >= MinRate && s.rate <= MaxRate {
		end := float64(s.base) + float64(len(s.in)/s.ch)
		for i := 0; s.ideal < end && i < 1<<20; i++ {
			var ok bool
			dst, ok = s.step(dst, true)
			if !ok {
				break
			}
		}
		// The last tail.
		dst = append(dst, s.tail...)
	}
	s.Reset()
	return dst
}

// frame returns the sample of channel c at absolute input frame f (0
// outside the buffer).
func (s *Stretcher) sample(f int64, c int) float32 {
	i := f - s.base
	if i < 0 || i >= int64(len(s.in)/s.ch) {
		return 0
	}
	return s.in[int(i)*s.ch+c]
}

// step produces one hop of output if enough input is buffered (pad:
// treat missing input as silence).
func (s *Stretcher) step(dst []float32, pad bool) ([]float32, bool) {
	avail := s.base + int64(len(s.in)/s.ch)
	target := int64(math.Round(s.ideal))
	lo, hi := target-int64(s.search), target+int64(s.search)
	if lo < s.base {
		lo = s.base
	}
	if !pad && hi+int64(s.win) > avail {
		return dst, false
	}
	if pad && target >= avail {
		return dst, false
	}
	best := target
	if s.prev >= 0 && hi > lo {
		best = s.bestMatch(lo, hi, s.prev+int64(s.hop))
	}
	// Overlap-add: first half with the previous tail, keep the second.
	ch := s.ch
	out := len(dst)
	dst = append(dst, make([]float32, s.hop*ch)...)
	o := dst[out:]
	for i := 0; i < s.hop; i++ {
		w0, w1 := s.window[i], s.window[i+s.hop]
		for c := 0; c < ch; c++ {
			o[i*ch+c] = s.tail[i*ch+c] + w0*s.sample(best+int64(i), c)
			s.tail[i*ch+c] = w1 * s.sample(best+int64(i+s.hop), c)
		}
	}
	s.prev = best
	s.ideal += float64(s.hop) * s.rate
	return dst, true
}

// bestMatch returns the window start in [lo, hi] whose first hop best
// matches the natural continuation of the previous window (frames from
// ref on), by normalised cross-correlation of mono down-mixes: a coarse
// pass every 4 frames, then a fine pass around the best.
func (s *Stretcher) bestMatch(lo, hi, ref int64) int64 {
	L := s.hop
	// Mono reference.
	if cap(s.ref) < L {
		s.ref = make([]float32, L)
	}
	r := s.ref[:L]
	for i := range r {
		var v float32
		for c := 0; c < s.ch; c++ {
			v += s.sample(ref+int64(i), c)
		}
		r[i] = v
	}
	// Mono input span [lo, hi+L).
	span := int(hi-lo) + L
	if cap(s.mono) < span {
		s.mono = make([]float32, span)
	}
	m := s.mono[:span]
	for i := range m {
		var v float32
		for c := 0; c < s.ch; c++ {
			v += s.sample(lo+int64(i), c)
		}
		m[i] = v
	}
	score := func(off int) float64 {
		x := m[off : off+L]
		var dot, e float64
		for i := 0; i < L; i += 2 { // every other frame: plenty for matching
			dot += float64(x[i]) * float64(r[i])
			e += float64(x[i]) * float64(x[i])
		}
		if e < 1e-12 {
			return 0
		}
		return dot / math.Sqrt(e)
	}
	n := int(hi - lo)
	bestOff, bestScore := int(ref-lo), math.Inf(-1)
	if bestOff < 0 || bestOff > n {
		bestOff = 0
	}
	for off := 0; off <= n; off += 4 {
		if sc := score(off); sc > bestScore {
			bestScore, bestOff = sc, off
		}
	}
	c := bestOff
	for off := max(0, c-3); off <= min(n, c+3); off++ {
		if sc := score(off); sc > bestScore {
			bestScore, bestOff = sc, off
		}
	}
	return lo + int64(bestOff)
}

// trim drops input no longer reachable by future windows.
func (s *Stretcher) trim() {
	keep := int64(math.Floor(s.ideal)) - int64(s.search) - 1
	if s.prev >= 0 && s.prev+int64(s.hop) < keep {
		keep = s.prev + int64(s.hop)
	}
	drop := keep - s.base
	if drop <= 0 {
		return
	}
	drop = min(drop, int64(len(s.in)/s.ch))
	k := copy(s.in, s.in[int(drop)*s.ch:])
	s.in = s.in[:k]
	s.base += drop
}
