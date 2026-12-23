package vp8enc

import "math"

// CBR rate control for real-time streams (WebRTC): a leaky-bucket buffer
// model in bits, per-frame targets scaled by the buffer level and the
// temporal layer, a bits-per-macroblock model per frame kind with an
// adaptive correction factor, frame dropping when the buffer runs low,
// and a cap on key frame size (libvpx vp8 CBR in spirit: rc_buf_sz,
// rc_buf_optimal_sz, rc_dropframe_thresh, rc_max_intra_target_pct).

// Frame kinds with separate model corrections.
const (
	kindKey = iota
	kindBase
	kindUpper
	numKinds
)

type rateControl struct {
	bitrate float64 // bits per second
	fps     float64

	bufSize, optimal, level float64 // bits

	corr  [numKinds]float64
	lastQ [numKinds]int
	minQ  int
	maxQ  int

	// maxKeyPct caps a key frame at this percentage of the average
	// frame size.
	maxKeyPct float64
	// dropThresh: frames are dropped while the buffer is below this
	// fraction of the optimal level.
	dropThresh float64
	dropped    int // consecutive dropped frames
	frames     int
}

const (
	bufferMs  = 1000.0
	optimalMs = 600.0
	initialMs = 500.0
	maxDrops  = 5 // consecutive drops before a frame is forced through
)

func (rc *rateControl) init(bitrate int, fps float64) {
	rc.minQ, rc.maxQ = 2, 127
	rc.maxKeyPct = 900
	rc.dropThresh = 0.3
	rc.corr = [numKinds]float64{1, 1, 1}
	rc.lastQ = [numKinds]int{-1, -1, -1}
	rc.setRates(bitrate, fps)
	rc.level = rc.bitrate * initialMs / 1000
}

func (rc *rateControl) setRates(bitrate int, fps float64) {
	if fps <= 0 || math.IsNaN(fps) || math.IsInf(fps, 0) {
		fps = 30
	}
	fps = max(1, min(240, fps))
	if bitrate <= 0 {
		bitrate = 300000
	}
	bitrate = max(10000, min(100_000_000, bitrate))
	rc.bitrate = float64(bitrate)
	rc.fps = fps
	rc.bufSize = rc.bitrate * bufferMs / 1000
	rc.optimal = rc.bitrate * optimalMs / 1000
	if rc.level > rc.bufSize {
		rc.level = rc.bufSize
	}
}

func (rc *rateControl) frameBits() float64 { return rc.bitrate / rc.fps }

// shouldDrop reports whether the next (non-key) frame should be skipped
// to let the buffer recover.
func (rc *rateControl) shouldDrop() bool {
	if rc.level >= rc.dropThresh*rc.optimal || rc.dropped >= maxDrops {
		return false
	}
	return true
}

// drop accounts for a frame that was not sent.
func (rc *rateControl) drop() {
	rc.dropped++
	rc.level = min(rc.bufSize, rc.level+rc.frameBits())
}

// target returns the bit budget of the next frame.
func (rc *rateControl) target(kind int, weight float64) float64 {
	avg := rc.frameBits()
	if kind == kindKey {
		t := avg * 6
		if rc.frames == 0 {
			t = avg * 10 // first frame: the buffer starts partly full
		}
		return min(t, avg*rc.maxKeyPct/100, max(avg, rc.level*0.8))
	}
	t := avg * weight
	if rc.level < rc.optimal {
		// Below the optimal level: undershoot by up to 50 %.
		low := (rc.optimal - rc.level) / rc.optimal
		t -= t * min(1, low) * 0.5
	} else {
		// Above: overshoot by up to 15 %.
		high := (rc.level - rc.optimal) / max(1, rc.bufSize-rc.optimal)
		t += t * min(1, high) * 0.15
	}
	return max(t, avg*0.1)
}

// bitsPerMB is the model: bits per macroblock at quantiser index q for a
// frame of the given kind before correction.
func bitsPerMB(q int, kind int) float64 {
	s := float64(acQLookup[clampQ(q)])
	if kind == kindKey {
		return 30000 / math.Pow(s, 1.3)
	}
	return 8000 / math.Pow(s, 1.4)
}

func (rc *rateControl) estimate(q, kind, mbs int) float64 {
	return rc.corr[kind] * float64(mbs) * bitsPerMB(q, kind)
}

// pickQ returns the lowest quantiser index whose estimate fits target.
func (rc *rateControl) pickQ(target float64, kind, mbs int) int {
	lo, hi := rc.minQ, rc.maxQ
	for lo < hi {
		mid := (lo + hi) / 2
		if rc.estimate(mid, kind, mbs) <= target {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	q := lo
	// Limit frame-to-frame swings of inter frames (smooth quality).
	if kind != kindKey && rc.lastQ[kind] >= 0 {
		q = clampInt(q, rc.lastQ[kind]-12, rc.lastQ[kind]+20)
	}
	return clampInt(q, rc.minQ, rc.maxQ)
}

// update records the size of an encoded frame at quantiser q.
func (rc *rateControl) update(bits float64, q, kind, mbs int) {
	est := rc.estimate(q, kind, mbs)
	if est > 0 && bits > 0 {
		ratio := bits / est
		ratio = max(0.25, min(4, ratio))
		damp := 0.6
		if kind == kindKey {
			damp = 1
		}
		rc.corr[kind] *= math.Pow(ratio, damp)
		rc.corr[kind] = max(0.02, min(50, rc.corr[kind]))
		if kind == kindKey {
			// Inter frames after a key frame follow its content.
			rc.corr[kindBase] = max(rc.corr[kindBase], rc.corr[kindKey]*0.5)
			rc.corr[kindUpper] = max(rc.corr[kindUpper], rc.corr[kindKey]*0.5)
		}
	}
	rc.lastQ[kind] = q
	if kind == kindKey {
		rc.lastQ[kindBase] = q
		rc.lastQ[kindUpper] = q
	}
	rc.level = min(rc.bufSize, rc.level+rc.frameBits()-bits)
	rc.dropped = 0
	rc.frames++
}

// overshoot reports whether an encoded non-key frame of bits should be
// discarded because it would drain the buffer far below empty.
func (rc *rateControl) overshoot(bits, target float64) bool {
	if rc.dropped >= maxDrops {
		return false
	}
	return bits > 2*target && rc.level+rc.frameBits()-bits < -0.5*rc.optimal
}

// penalize raises the model after a discarded frame.
func (rc *rateControl) penalize(bits float64, q, kind, mbs int) {
	if est := rc.estimate(q, kind, mbs); est > 0 {
		rc.corr[kind] *= max(1, min(4, bits/est))
		rc.corr[kind] = min(50, rc.corr[kind])
	}
}
