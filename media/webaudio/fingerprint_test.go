package webaudio

import (
	"encoding/binary"
	"math"
	"os"
	"testing"
)

// Reference values rendered by Chromium 156 on Linux x86-64 (sums of
// |sample| as JavaScript computes them, in float64).
const (
	// The classic fingerprint graph with the value setters (also the
	// fingerprintjs2 variant, which uses setValueAtTime at time 0).
	chromiumTriangleCompressorSum = 124.04347776696522
	// The same graph built with constructor options (no implied
	// automation event, so every quantum takes the constant-frequency
	// path).
	chromiumTriangleCompressorCtorSum = 124.04348244478024
	chromiumTriangleCompressorRed     = float32(-20.538288116455078)
	chromiumTriangleCompressorCtorRed = float32(-20.53828239440918)
)

// fingerprintGraph builds OfflineAudioContext(1, 5000, 44100) ->
// triangle 10 kHz oscillator -> compressor (threshold -50, knee 40,
// ratio 12, attack 0, release 0.25) -> destination. set applies the
// values: SetValueAttribute (JS value setter), SetValue (constructor
// options) or SetValueAtTime(v, 0).
func fingerprintGraph(t *testing.T, set func(p *Param, v float64), wave *PeriodicWave) (sum float64, reduction float32) {
	t.Helper()
	ctx := offline(t, 1, 5000, 44100)
	osc, _ := ctx.NewOscillator()
	if wave != nil {
		SetPeriodicWave(osc, wave)
	} else {
		SetOscillatorType(osc, WaveTriangle)
	}
	set(osc.Param("frequency"), 10000)
	c, _ := ctx.NewDynamicsCompressor()
	set(c.Param("threshold"), -50)
	set(c.Param("knee"), 40)
	set(c.Param("ratio"), 12)
	set(c.Param("attack"), 0)
	set(c.Param("release"), 0.25)
	osc.Connect(c, 0, 0)
	c.Connect(ctx.Destination(), 0, 0)
	if err := Start(osc, 0); err != nil {
		t.Fatal(err)
	}
	d := render(t, ctx).Data[0]
	for i := 4500; i < 5000; i++ {
		sum += math.Abs(float64(d[i]))
	}
	return sum, float32(CompressorReduction(c))
}

var (
	setAttr = func(p *Param, v float64) { p.SetValueAttribute(v) }
	setOpt  = func(p *Param, v float64) { p.SetValue(v) }
	setAt0  = func(p *Param, v float64) {
		if err := p.SetValueAtTime(v, 0); err != nil {
			panic(err)
		}
	}
)

func relErr(got, want float64) float64 { return math.Abs(got-want) / math.Abs(want) }

// TestChromiumFingerprintTriangleCompressor checks the classic audio
// fingerprint against Chromium. The remaining difference (about 1e-8
// relative) comes from the wave tables: Chromium builds them with a
// float32 FFT whose rounding depends on the CPU's SIMD path; ours are
// computed in float64 and rounded once.
func TestChromiumFingerprintTriangleCompressor(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*Param, float64)
		want float64
		red  float32
	}{
		{"value setter", setAttr, chromiumTriangleCompressorSum, chromiumTriangleCompressorRed},
		{"setValueAtTime", setAt0, chromiumTriangleCompressorSum, chromiumTriangleCompressorRed},
		{"constructor options", setOpt, chromiumTriangleCompressorCtorSum, chromiumTriangleCompressorCtorRed},
	} {
		sum, red := fingerprintGraph(t, tc.set, nil)
		t.Logf("%s: sum %.17g (Chromium %.17g, relative error %.3g), reduction %v", tc.name, sum, tc.want, relErr(sum, tc.want), red)
		if e := relErr(sum, tc.want); e > 1e-7 {
			t.Errorf("%s: sum %.17g, Chromium %.17g (relative error %.3g)", tc.name, sum, tc.want, e)
		}
		if math.Abs(float64(red-tc.red)) > 1e-4 {
			t.Errorf("%s: reduction %v, Chromium %v", tc.name, red, tc.red)
		}
	}
}

// TestChromiumFingerprintBitExact replaces the two tables the 10 kHz
// triangle reads (pitch ranges 30 and 31, both a single partial) with
// the ones Chromium produced, captured from its output. The oscillator
// and compressor must then reproduce Chromium's samples exactly.
func TestChromiumFingerprintBitExact(t *testing.T) {
	raw, err := os.ReadFile("testdata/chromium_triangle_4096_r30.f32")
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 4*periodicWaveSizeMid {
		t.Fatalf("table has %d bytes", len(raw))
	}
	table := make([]float32, periodicWaveSizeMid)
	for i := range table {
		table[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
	}
	real, imag := basicCoefficients(WaveTriangle, periodicWaveSizeMid)
	wave := &PeriodicWave{typ: WaveTriangle, normalize: true}
	s := buildWaveSet(real, imag, periodicWaveSizeMid, true)
	s.tables[30], s.tables[31] = table, table
	wave.sets[sizeClass(periodicWaveSizeMid)] = s
	for _, tc := range []struct {
		name string
		set  func(*Param, float64)
		want float64
		red  float32
	}{
		{"value setter", setAttr, chromiumTriangleCompressorSum, chromiumTriangleCompressorRed},
		{"setValueAtTime", setAt0, chromiumTriangleCompressorSum, chromiumTriangleCompressorRed},
		{"constructor options", setOpt, chromiumTriangleCompressorCtorSum, chromiumTriangleCompressorCtorRed},
	} {
		sum, red := fingerprintGraph(t, tc.set, wave)
		if sum != tc.want {
			t.Errorf("%s: sum %.17g, Chromium %.17g", tc.name, sum, tc.want)
		}
		if red != tc.red {
			t.Errorf("%s: reduction %v, Chromium %v", tc.name, red, tc.red)
		}
	}
}

// TestChromiumOscillatorCompressorSums compares other graphs with
// Chromium 156: an exponential frequency ramp (per-sample path, table
// interpolation), a square wave through the default compressor at
// 48 kHz, a detuned sawtooth at 22.05 kHz (2048-entry tables) and a sine
// through a compressor with attack and release.
func TestChromiumOscillatorCompressorSums(t *testing.T) {
	type graph struct {
		name       string
		length     int
		rate       float64
		build      func(ctx *Context) *Node // returns the compressor, if any
		want       float64
		wantReduct float32
	}
	for _, g := range []graph{
		{"triangle ramp", 2048, 44100, func(ctx *Context) *Node {
			o, _ := ctx.NewOscillator()
			SetOscillatorType(o, WaveTriangle)
			f := o.Param("frequency")
			f.SetValueAtTime(200, 0)
			f.ExponentialRampToValueAtTime(15000, 2048.0/44100)
			o.Connect(ctx.Destination(), 0, 0)
			Start(o, 0)
			return nil
		}, 1031.3674159917282, 0},
		{"square compressor", 8192, 48000, func(ctx *Context) *Node {
			o, _ := ctx.NewOscillator()
			SetOscillatorType(o, WaveSquare)
			o.Param("frequency").SetValueAttribute(440)
			c, _ := ctx.NewDynamicsCompressor()
			o.Connect(c, 0, 0)
			c.Connect(ctx.Destination(), 0, 0)
			Start(o, 0)
			return c
		}, 3837.1957117302363, -11.015421867370605},
		{"sawtooth detune", 4096, 22050, func(ctx *Context) *Node {
			o, _ := ctx.NewOscillator()
			SetOscillatorType(o, WaveSawtooth)
			o.Param("frequency").SetValueAttribute(333)
			o.Param("detune").SetValueAttribute(-700)
			o.Connect(ctx.Destination(), 0, 0)
			Start(o, 0)
			return nil
		}, 1715.0623795464116, 0},
		{"sine compressor", 6000, 44100, func(ctx *Context) *Node {
			o, _ := ctx.NewOscillator()
			o.Param("frequency").SetValueAttribute(3000)
			c, _ := ctx.NewDynamicsCompressor()
			c.Param("threshold").SetValueAttribute(-30)
			c.Param("knee").SetValueAttribute(10)
			c.Param("ratio").SetValueAttribute(4)
			c.Param("attack").SetValueAttribute(0.01)
			c.Param("release").SetValueAttribute(0.1)
			o.Connect(c, 0, 0)
			c.Connect(ctx.Destination(), 0, 0)
			Start(o, 0)
			return c
		}, 1622.2358193095663, 0},
	} {
		ctx := offline(t, 1, g.length, g.rate)
		c := g.build(ctx)
		d := render(t, ctx).Data[0]
		var sum float64
		for _, v := range d {
			sum += math.Abs(float64(v))
		}
		t.Logf("%s: sum %.17g (Chromium %.17g, relative error %.3g)", g.name, sum, g.want, relErr(sum, g.want))
		if e := relErr(sum, g.want); e > 1e-6 {
			t.Errorf("%s: sum %.17g, Chromium %.17g (relative error %.3g)", g.name, sum, g.want, e)
		}
		if c != nil && g.wantReduct != 0 {
			if r := float32(CompressorReduction(c)); math.Abs(float64(r-g.wantReduct)) > 1e-3 {
				t.Errorf("%s: reduction %v, Chromium %v", g.name, r, g.wantReduct)
			}
		}
	}
}

// TestCompressorTailAndSilence: the look-ahead delay keeps the output
// going after the input stops, then the node goes silent.
func TestCompressorTailAndSilence(t *testing.T) {
	const rate = 44100
	ctx := offline(t, 1, 3*rate, rate)
	src, _ := ctx.NewConstantSource()
	src.Param("offset").SetValue(0.5)
	c, _ := ctx.NewDynamicsCompressor()
	src.Connect(c, 0, 0)
	c.Connect(ctx.Destination(), 0, 0)
	Start(src, 0)
	Stop(src, 0.01) // frame 441
	d := render(t, ctx).Data[0]
	if d[441+100] == 0 {
		t.Error("no output from the pre-delay after the source stopped")
	}
	for i := 441 + 300; i < len(d); i++ {
		if d[i] != 0 {
			t.Fatalf("sample %d = %v after the delay line emptied", i, d[i])
		}
	}
}
