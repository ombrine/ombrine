package neteq

import "math"

// Time stretching by whole pitch periods (NetEq's Accelerate and
// PreemptiveExpand). media/codec/audio/stretch (continuous-rate WSOLA)
// does not fit here: it holds back 10-20 ms of input at every rate and
// changes tempo continuously, whereas the jitter buffer needs discrete,
// zero-latency operations on audio it has already decoded: remove or
// repeat one pitch period of a 30 ms block when the playout delay drifts
// off target, and do nothing otherwise.

const (
	minLag        = rate / 400       // 2.5 ms
	maxLag        = rate * 15 / 1000 // 15 ms
	stretchBlock  = 2 * maxLag       // 30 ms of audio needed for one operation
	decim         = 4                // coarse search at 12 kHz
	corrThreshold = 0.9              // active speech: periods must match this well
	passiveEnergy = 1e-6             // mean square below this (about -60 dBFS) is "passive": stretch freely
)

// downmix writes the mono mix of frames [0, n) of interleaved x to dst.
func downmix(dst, x []float32, ch, n int) []float32 {
	dst = dst[:n]
	if ch == 1 {
		copy(dst, x[:n])
		return dst
	}
	inv := 1 / float32(ch)
	for i := 0; i < n; i++ {
		var s float32
		for c := 0; c < ch; c++ {
			s += x[i*ch+c]
		}
		dst[i] = s * inv
	}
	return dst
}

// normCorr returns the normalised correlation of a[0:n] and b[0:n].
func normCorr(a, b []float32, n int) float64 {
	var ab, aa, bb float64
	a, b = a[:n], b[:n]
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		ab += x * y
		aa += x * x
		bb += y * y
	}
	if aa <= 0 || bb <= 0 {
		return 0
	}
	return ab / math.Sqrt(aa*bb)
}

// findPeriod returns the lag L in [lo, hi] for which the mono signal x
// best repeats (x[0:L] against x[L:2L]), its normalised correlation, and
// whether the signal is passive (near silent). len(x) >= 2*hi. dec is
// scratch of at least len(x)/decim.
func findPeriod(x []float32, lo, hi int, dec []float32) (lag int, corr float64, passive bool) {
	var e float64
	for _, v := range x[:2*hi] {
		e += float64(v) * float64(v)
	}
	if e/float64(2*hi) < passiveEnergy {
		return hi, 1, true
	}
	// Coarse search on a 4:1 decimated copy (box filter).
	nd := 2 * hi / decim
	dec = dec[:nd]
	for i := range dec {
		j := i * decim
		dec[i] = (x[j] + x[j+1] + x[j+2] + x[j+3]) * 0.25
	}
	best, bestC := lo, -2.0
	for l := lo / decim; l <= hi/decim; l++ {
		if l < 1 || 2*l > nd {
			continue
		}
		if c := normCorr(dec[:l], dec[l:2*l], l); c > bestC {
			best, bestC = l*decim, c
		}
	}
	// Refine at full rate.
	bestC = -2
	center := best
	for l := center - decim; l <= center+decim; l++ {
		if l < lo || l > hi {
			continue
		}
		if c := normCorr(x[:l], x[l:2*l], l); c > bestC {
			best, bestC = l, c
		}
	}
	return best, bestC, false
}

// accelerateAt removes lag frames from interleaved buf starting at frame
// 0 by cross-fading period 1 into period 2; buf must hold >= 2*lag
// frames. It returns the new length in samples.
func accelerateAt(buf []float32, ch, lag int) int {
	n := len(buf) / ch
	if 2*lag > n || lag <= 0 {
		return len(buf)
	}
	inv := 1 / float32(lag)
	for i := 0; i < lag; i++ {
		w := (float32(i) + 0.5) * inv
		for c := 0; c < ch; c++ {
			k := i*ch + c
			buf[k] = (1-w)*buf[k] + w*buf[k+lag*ch]
		}
	}
	copy(buf[lag*ch:], buf[2*lag*ch:])
	return len(buf) - lag*ch
}

// expandAt inserts lag frames after frame lag of interleaved buf (which
// must have capacity for lag more frames and hold >= 2*lag frames): the
// inserted period cross-fades from period 2 back into period 1, so the
// audio continues seamlessly. It returns the grown slice.
func expandAt(buf []float32, ch, lag int) []float32 {
	n := len(buf) / ch
	if 2*lag > n || lag <= 0 || cap(buf)-len(buf) < lag*ch {
		return buf
	}
	old := len(buf)
	buf = buf[:old+lag*ch]
	copy(buf[2*lag*ch:], buf[lag*ch:old])
	// buf[lag:2lag) still holds the old period 2; buf[0:lag) period 1.
	inv := 1 / float32(lag)
	for i := 0; i < lag; i++ {
		w := (float32(i) + 0.5) * inv
		for c := 0; c < ch; c++ {
			k := (lag+i)*ch + c
			buf[k] = (1-w)*buf[k] + w*buf[i*ch+c]
		}
	}
	return buf
}
