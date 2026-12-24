package webaudio

import (
	"math"
	"testing"
)

// toneRMS renders an f Hz sine through the node built by mk and returns
// the output RMS over the second half.
func toneRMS(t *testing.T, f float64, mk func(ctx *Context) *Node) float64 {
	t.Helper()
	const rate = 48000
	ctx := offline(t, 1, rate/4, rate)
	osc, _ := ctx.NewOscillator()
	osc.Param("frequency").SetValue(f)
	n := mk(ctx)
	osc.Connect(n, 0, 0)
	n.Connect(ctx.Destination(), 0, 0)
	Start(osc, 0)
	d := render(t, ctx).Data[0]
	var e float64
	for _, v := range d[len(d)/2:] {
		e += float64(v) * float64(v)
	}
	return math.Sqrt(e / float64(len(d)/2))
}

func TestBiquadResponses(t *testing.T) {
	sine := 1 / math.Sqrt2
	lp := func(typ string, f, q, g float64) func(*Context) *Node {
		return func(ctx *Context) *Node {
			n, err := ctx.NewBiquadFilter()
			if err != nil {
				t.Fatal(err)
			}
			SetBiquadType(n, typ)
			n.Param("frequency").SetValue(f)
			n.Param("Q").SetValue(q)
			n.Param("gain").SetValue(g)
			return n
		}
	}
	cases := []struct {
		typ        string
		f, q, g    float64
		tone, want float64 // gain at tone
	}{
		{"lowpass", 1000, 0, 0, 100, 1},
		{"lowpass", 1000, 0, 0, 8000, 0.0286}, // 2nd order: ~-31 dB at 3 octaves
		{"highpass", 1000, 0, 0, 8000, 1},
		{"highpass", 1000, 0, 0, 100, 0.01},
		{"bandpass", 1000, 1, 0, 1000, 1},
		{"notch", 1000, 1, 0, 1000, 0},
		{"peaking", 1000, 1, 12, 1000, math.Pow(10, 12.0/20)},
		{"lowshelf", 1000, 0, -6, 50, math.Pow(10, -6.0/20)},
		{"highshelf", 1000, 0, 6, 15000, math.Pow(10, 6.0/20)},
		{"allpass", 1000, 1, 0, 3000, 1},
	}
	for _, c := range cases {
		got := toneRMS(t, c.tone, lp(c.typ, c.f, c.q, c.g)) / sine
		if math.Abs(got-c.want) > 0.02+0.05*c.want {
			t.Errorf("%s f=%v at %v Hz: gain %.4f, want %.4f", c.typ, c.f, c.tone, got, c.want)
		}
	}
	// getFrequencyResponse agrees with the rendered gain.
	ctx := offline(t, 1, 128, 48000)
	n, _ := ctx.NewBiquadFilter()
	SetBiquadType(n, "peaking")
	n.Param("Q").SetValue(1)
	n.Param("gain").SetValue(12)
	n.Param("frequency").SetValue(1000)
	mag, ph := make([]float32, 3), make([]float32, 3)
	BiquadFrequencyResponse(n, []float32{1000, -1, 30000}, mag, ph)
	if math.Abs(float64(mag[0])-math.Pow(10, 12.0/20)) > 1e-3 || !math.IsNaN(float64(mag[1])) || !math.IsNaN(float64(mag[2])) {
		t.Errorf("frequency response %v", mag)
	}
}

func TestDelay(t *testing.T) {
	ctx := offline(t, 1, 2048, 8000)
	src, _ := ctx.NewConstantSource()
	d, err := ctx.NewDelay(1)
	if err != nil {
		t.Fatal(err)
	}
	d.Param("delayTime").SetValue(0.01) // 80 frames
	src.Connect(d, 0, 0)
	d.Connect(ctx.Destination(), 0, 0)
	Start(src, 0.005) // frame 40
	out := render(t, ctx).Data[0]
	if math.Abs(float64(out[119])) > 1e-5 || math.Abs(float64(out[121])-1) > 1e-5 {
		t.Errorf("delay edge: out[119]=%v out[121]=%v", out[119], out[121])
	}
	if _, err := ctx.NewDelay(0); err != ErrNotSupported {
		t.Errorf("maxDelayTime 0: %v", err)
	}
	if _, err := ctx.NewDelay(180); err != ErrNotSupported {
		t.Errorf("maxDelayTime 180: %v", err)
	}
}

func TestDelayFeedbackLoop(t *testing.T) {
	// A click into a feedback loop through a DelayNode (gain 0.5) gives
	// echoes every delay period, at least one quantum apart even if the
	// delayTime asks for less.
	const rate = 8000
	ctx := offline(t, 1, 4096, rate)
	buf, _ := NewBuffer(1, 1, rate)
	buf.Data[0][0] = 1
	src, _ := ctx.NewBufferSource()
	SetBuffer(src, buf)
	d, _ := ctx.NewDelay(1)
	d.Param("delayTime").SetValue(500.0 / rate)
	g, _ := ctx.NewGain()
	g.Param("gain").SetValue(0.5)
	src.Connect(d, 0, 0)
	d.Connect(g, 0, 0)
	g.Connect(d, 0, 0)
	d.Connect(ctx.Destination(), 0, 0)
	StartBuffer(src, 0, 0, -1)
	out := render(t, ctx).Data[0]
	for k, want := range []float64{1, 0.5, 0.25, 0.125} {
		i := 500 * (k + 1)
		if math.Abs(float64(out[i])-want) > 1e-6 {
			t.Errorf("echo %d at %d = %v, want %v", k, i, out[i], want)
		}
	}

	// delayTime below a quantum in a cycle is clamped to one quantum.
	ctx = offline(t, 1, 1024, rate)
	src, _ = ctx.NewBufferSource()
	SetBuffer(src, buf)
	d, _ = ctx.NewDelay(1)
	g, _ = ctx.NewGain()
	g.Param("gain").SetValue(0.5)
	src.Connect(d, 0, 0)
	d.Connect(g, 0, 0)
	g.Connect(d, 0, 0)
	d.Connect(ctx.Destination(), 0, 0)
	StartBuffer(src, 0, 0, -1)
	out = render(t, ctx).Data[0]
	if math.Abs(float64(out[Quantum])-1) > 1e-6 || math.Abs(float64(out[2*Quantum])-0.5) > 1e-6 {
		t.Errorf("clamped loop: %v %v", out[Quantum], out[2*Quantum])
	}
}

func TestStereoPanner(t *testing.T) {
	ctx := offline(t, 2, 256, 8000)
	src, _ := ctx.NewConstantSource()
	p, _ := ctx.NewStereoPanner()
	p.Param("pan").SetValue(1)
	src.Connect(p, 0, 0)
	p.Connect(ctx.Destination(), 0, 0)
	Start(src, 0)
	b := render(t, ctx)
	if math.Abs(float64(b.Data[0][10])) > 1e-6 || math.Abs(float64(b.Data[1][10])-1) > 1e-6 {
		t.Errorf("pan right: L=%v R=%v", b.Data[0][10], b.Data[1][10])
	}
	if err := p.SetChannelCount(3); err != ErrNotSupported {
		t.Errorf("channelCount 3: %v", err)
	}
	if err := p.SetChannelCountMode(ModeMax); err != ErrNotSupported {
		t.Errorf("mode max: %v", err)
	}
}

func TestSplitterMerger(t *testing.T) {
	// Swap left and right through a splitter and a merger.
	ctx := offline(t, 2, 256, 8000)
	l, _ := ctx.NewConstantSource()
	l.Param("offset").SetValue(0.25)
	r, _ := ctx.NewConstantSource()
	r.Param("offset").SetValue(0.75)
	m0, _ := ctx.NewChannelMerger(2)
	l.Connect(m0, 0, 0)
	r.Connect(m0, 0, 1)
	sp, _ := ctx.NewChannelSplitter(2)
	m0.Connect(sp, 0, 0)
	m1, _ := ctx.NewChannelMerger(2)
	sp.Connect(m1, 0, 1)
	sp.Connect(m1, 1, 0)
	m1.Connect(ctx.Destination(), 0, 0)
	Start(l, 0)
	Start(r, 0)
	b := render(t, ctx)
	if b.Data[0][5] != 0.75 || b.Data[1][5] != 0.25 {
		t.Errorf("swap: %v %v", b.Data[0][5], b.Data[1][5])
	}
	if err := sp.SetChannelInterpretation(InterpSpeakers); err != ErrInvalidState {
		t.Errorf("splitter interpretation: %v", err)
	}
	if err := m1.SetChannelCount(2); err != ErrInvalidState {
		t.Errorf("merger channelCount: %v", err)
	}
	if _, err := ctx.NewChannelSplitter(33); err != ErrIndexSize {
		t.Errorf("33 outputs: %v", err)
	}
}

func TestWaveShaperAndCompressor(t *testing.T) {
	ctx := offline(t, 1, 512, 8000)
	src, _ := ctx.NewConstantSource()
	src.Param("offset").SetValue(0.5)
	ws, _ := ctx.NewWaveShaper()
	if err := SetWaveShaperCurve(ws, []float32{-1, 0, 4}); err != nil {
		t.Fatal(err)
	}
	src.Connect(ws, 0, 0)
	ws.Connect(ctx.Destination(), 0, 0)
	Start(src, 0)
	if v := render(t, ctx).Data[0][10]; math.Abs(float64(v)-2) > 1e-6 {
		t.Errorf("waveshaper: %v, want 2", v)
	}
	if err := SetWaveShaperCurve(ws, []float32{1}); err != ErrInvalidState {
		t.Errorf("1-point curve: %v", err)
	}

	// A loud tone is reduced; reduction is reported.
	ctx = offline(t, 1, 8000, 8000)
	osc, _ := ctx.NewOscillator()
	c, _ := ctx.NewDynamicsCompressor()
	osc.Connect(c, 0, 0)
	c.Connect(ctx.Destination(), 0, 0)
	Start(osc, 0)
	d := render(t, ctx).Data[0]
	var peak float64
	for _, v := range d[4000:] {
		peak = math.Max(peak, math.Abs(float64(v)))
	}
	// Chromium 156 reports -6.2872443199157715 dB for this graph.
	if r := CompressorReduction(c); math.Abs(r-(-6.2872443199157715)) > 1e-3 {
		t.Errorf("reduction %v dB, Chromium -6.2872443", r)
	}
	if !(peak > 0.1 && peak < 1.5) {
		t.Errorf("compressed peak %v", peak)
	}
	if err := c.Param("ratio").SetValueAtTime(4, 0); err != nil {
		t.Errorf("k-rate param automation: %v", err)
	}
}

func TestCustomWaveIsSine(t *testing.T) {
	const rate = 48000
	ctx := offline(t, 1, 4800, rate)
	osc, _ := ctx.NewOscillator()
	pw, err := NewPeriodicWave([]float32{0, 0, 0}, []float32{0, 1, 0}, false)
	if err != nil {
		t.Fatal(err)
	}
	SetPeriodicWave(osc, pw)
	osc.Connect(ctx.Destination(), 0, 0)
	Start(osc, 0)
	d := render(t, ctx).Data[0]
	for i := 0; i < len(d); i += 37 {
		want := math.Sin(2 * math.Pi * 440 * float64(i) / rate)
		if math.Abs(float64(d[i])-want) > 2e-3 {
			t.Fatalf("sample %d = %v, want %v", i, d[i], want)
		}
	}
}
