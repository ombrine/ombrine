package webapi

import (
	"crypto/rand"
	"encoding/binary"
	"math"
)

// High-resolution time coarsening (Spectre and timing side channels), as
// in Chromium: every DOMHighResTimeStamp a script can see
// (performance.now, event.timeStamp, performance entries,
// requestAnimationFrame's argument, AudioContext.getOutputTimestamp) is
// clamped to 100 µs (5 µs in cross-origin isolated contexts, coi.go; the
// description below uses 100) with a deterministic per-context jitter (Chromium's
// TimeClamper): a time t in [k*100µs, (k+1)*100µs) becomes k*100µs below
// a threshold drawn from (k, the context's secret), else (k+1)*100µs. The
// result is monotonic in t, the threshold hides where within the
// interval a tick falls, and repeated reads in one interval agree. Date
// keeps its 1 ms granularity (js).

// timeResolutionUS is the clamping resolution in microseconds of
// contexts that are not cross-origin isolated; isolated ones use
// timeResolutionIsolatedUS (coi.go, Window.timeResolution).
const timeResolutionUS = 100

// clampMS coarsens a time in milliseconds (relative to the time origin)
// with the window's jitter secret.
func (w *Window) clampMS(ms float64) float64 {
	if w.clampKey == 0 {
		var b [8]byte
		_, _ = rand.Read(b[:])
		w.clampKey = binary.LittleEndian.Uint64(b[:]) | 1
	}
	return clampTimeMSRes(ms, w.clampKey, w.timeResolution())
}

// clampTimeMS is the clamping function: monotonic (non-decreasing) in ms
// for a fixed key, values are multiples of timeResolutionUS.
func clampTimeMS(ms float64, key uint64) float64 {
	return clampTimeMSRes(ms, key, timeResolutionUS)
}

// clampTimeMSRes is clampTimeMS at resolution res (microseconds, > 0).
func clampTimeMSRes(ms float64, key uint64, res int64) float64 {
	us := ms * 1000
	if math.IsNaN(us) || math.IsInf(us, 0) || math.Abs(us) > 1<<62 {
		return ms
	}
	t := int64(math.Floor(us))
	lower := t - mod(t, res)
	if t-lower > int64(clampThreshold(lower, key, res)) { // exact multiples stay put
		lower += res
	}
	return float64(lower) / 1000
}

func mod(a, n int64) int64 {
	m := a % n
	if m < 0 {
		m += n
	}
	return m
}

// clampThreshold is the jitter threshold of the interval starting at
// lower: uniform in [0, res) (splitmix64 of the interval and the
// secret).
func clampThreshold(lower int64, key uint64, res int64) uint64 {
	z := uint64(lower) ^ key
	z += 0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	z ^= z >> 31
	return z % uint64(res)
}

// floorResolutionMS rounds an absolute time (performance.timeOrigin) down
// to the clamping resolution, without jitter.
func floorResolutionMS(ms float64) float64 {
	return floorResolutionMSRes(ms, timeResolutionUS)
}

// floorResolutionMSRes is floorResolutionMS at resolution res
// (microseconds).
func floorResolutionMSRes(ms float64, res int64) float64 {
	if math.IsNaN(ms) || math.IsInf(ms, 0) {
		return ms
	}
	r := float64(res)
	return math.Floor(ms*1000/r) * r / 1000
}
