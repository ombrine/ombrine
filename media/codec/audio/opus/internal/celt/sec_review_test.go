package celt

import (
	"math"
	"testing"
)

// TestSecCELTTransientAnalysisNaNInfNoPanic verifies transientAnalysis does
// not panic with slice-index-out-of-range when large finite inputs overflow
// energy to +Inf, causing norm=0 and 0*+Inf=NaN -> int(NaN)=MinInt64.
func TestSecCELTTransientAnalysisNaNInfNoPanic(t *testing.T) {
	// With stereo-to-mono (c=1, cc=2) or clipping disabled, huge finite values
	// reach transientAnalysis without clipping, overflowing tmp[i] and mean to
	// +Inf -> norm=0 -> 64*0*+Inf=NaN -> int(NaN)=MinInt64 -> invTable panic.
	e, err := NewEncoder(48000, 1)
	if err != nil {
		t.Fatal(err)
	}
	e.SetComplexity(9)
	e.SetInputClipping(false)
	const n = 960
	pcm := make([]float32, n)
	for i := 40; i < n; i++ {
		pcm[i] = float32(1e20)
	}
	var dst [1276]byte
	if _, err := e.Encode(pcm, n, dst[:], len(dst), nil); err != nil {
		t.Fatalf("Encode returned error: %v", err)
	}
}

// TestSecCELTStereoToMonoClipThreshold verifies stereo-to-mono encoding
// scans both input channels for sampleMax and clips float PCM exceeding +/-2.
func TestSecCELTStereoToMonoClipThreshold(t *testing.T) {
	e, err := NewEncoder(48000, 2)
	if err != nil {
		t.Fatal(err)
	}
	e.SetStreamChannels(1)
	e.SetInputClipping(true)
	const n = 480
	pcm := make([]float32, 2*n)
	// Put an out-of-range spike in the second half of the stereo buffer (beyond
	// c*(n-overlap) when c=1, cc=2) with amplitude 100.0 (scaled: 3,276,800 > 65536).
	for i := n / 2; i < n; i++ {
		pcm[2*i+1] = 100.0
	}
	var dst [1276]byte
	if _, err := e.Encode(pcm, n, dst[:], len(dst), nil); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	// Check that e.in (post-preemphasis) was actually clipped near 65536*(1+coef),
	// not 3.27 million.
	var maxIn float32
	for _, v := range e.in[:2*(n+overlap)] {
		if a := float32(math.Abs(float64(v))); a > maxIn {
			maxIn = a
		}
	}
	if maxIn > 200000 {
		t.Fatalf("preemphasis input was not clipped: max=%g (want <= ~131072)", maxIn)
	}
}
