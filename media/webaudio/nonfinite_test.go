package webaudio

import (
	"math"
	"testing"
)

// TestNonFiniteParamValues: NaN automation values (and Inf-Inf from
// modulation) used to reach processors as NaN; a NaN delayTime indexed
// the delay ring at int(NaN) and crashed the render goroutine (fuzz
// crasher). Computed values are now NaN-free (NaN becomes the default).
func TestNonFiniteParamValues(t *testing.T) {
	ctx := offline(t, 1, 1024, 8000)
	src, _ := ctx.NewConstantSource()
	d, err := ctx.NewDelay(1)
	if err != nil {
		t.Fatal(err)
	}
	d.Param("delayTime").SetValueAtTime(math.NaN(), 0)
	g, _ := ctx.NewGain()
	g.Param("gain").SetValueAtTime(math.Inf(1), 0)
	g.Param("gain").LinearRampToValueAtTime(math.Inf(-1), 0.05)
	// Inf + -Inf modulation of the delay time: NaN before clamping.
	inf, _ := ctx.NewConstantSource()
	inf.Param("offset").SetValueAtTime(math.Inf(1), 0)
	ninf, _ := ctx.NewConstantSource()
	ninf.Param("offset").SetValueAtTime(math.Inf(-1), 0)
	inf.ConnectParam(d.Param("delayTime"), 0)
	ninf.ConnectParam(d.Param("delayTime"), 0)
	src.Connect(g, 0, 0)
	g.Connect(d, 0, 0)
	d.Connect(ctx.Destination(), 0, 0)
	for _, s := range []*Node{src, inf, ninf} {
		Start(s, 0)
	}
	render(t, ctx)
	for _, p := range []*Param{d.Param("delayTime"), g.Param("gain")} {
		for i, v := range p.values {
			if v != v {
				t.Fatalf("%s value %d is NaN", p.Name, i)
			}
		}
	}
}

// TestDelayRingChannelCap: a long DelayNode fed many channels grew one
// ring of maxDelayTime x rate samples per input channel (32 x 2^26
// samples: 8 GB); the node's storage is now capped at MaxBufferSamples.
func TestDelayRingChannelCap(t *testing.T) {
	// Large allocations come from fresh, untouched pages: cheap here.
	d := &delay{ring: [][]float32{make([]float32, MaxBufferSamples/4+1)}}
	d.ensure(MaxChannels)
	if n := int64(len(d.ring)) * int64(len(d.ring[0])); n > MaxBufferSamples || len(d.ring) != 3 {
		t.Fatalf("%d channels, %d samples", len(d.ring), n)
	}
	small := &delay{ring: [][]float32{make([]float32, 1000)}}
	small.ensure(MaxChannels)
	if len(small.ring) != MaxChannels {
		t.Fatalf("small delay: %d channels", len(small.ring))
	}
}
