package webaudio

import (
	"sync"
	"testing"
	"time"
)

// goRenderer is a WorkletRenderer in Go for the engine tests.
type goRenderer struct {
	fn    func(io *WorkletIO) (bool, bool)
	calls int
	ends  int
}

func (g *goRenderer) Process(io *WorkletIO) (bool, bool) {
	g.calls++
	io.AtQuantumEnd(g, func() { g.ends++ })
	io.AtQuantumEnd(g, func() { g.ends += 100 }) // same key: ignored
	return g.fn(io)
}

// TestWorkletGainParam: input times an a-rate parameter, the parameter
// array is one value while constant and 128 values under automation.
func TestWorkletGainParam(t *testing.T) {
	const rate = 12800
	ctx := offline(t, 1, 4*Quantum, rate)
	var sizes []int
	g := &goRenderer{fn: func(io *WorkletIO) (bool, bool) {
		p := io.Params[0]
		sizes = append(sizes, len(p))
		in, out := io.Inputs[0], io.Outputs[0]
		for c := range out {
			for i := range out[c] {
				v := p[0]
				if len(p) > 1 {
					v = p[i]
				}
				out[c][i] = in[c][i] * v
			}
		}
		return true, true
	}}
	n, err := ctx.NewWorkletNode(WorkletOptions{Inputs: 1, Outputs: 1, Params: []ParamDescriptor{{Name: "gain", Default: 0.5, Min: -10, Max: 10}}}, g)
	if err != nil {
		t.Fatal(err)
	}
	StartWorklet(n, map[string]float64{"gain": 0.5, "nope": 3})
	src, _ := ctx.NewConstantSource()
	src.Connect(n, 0, 0)
	n.Connect(ctx.Destination(), 0, 0)
	Start(src, 0)
	ctx.Do(func() {
		p := n.Param("gain")
		p.SetValueAtTime(0.5, 0)
		p.SetValueAtTime(0.5, 2*Quantum/float64(rate))
		p.LinearRampToValueAtTime(1, 3*Quantum/float64(rate))
	})
	b := render(t, ctx)
	d := b.Data[0]
	if d[0] != 0.5 || d[Quantum] != 0.5 {
		t.Errorf("constant part: %v %v", d[0], d[Quantum])
	}
	if !(d[2*Quantum+64] > 0.5 && d[2*Quantum+64] < 1) || d[3*Quantum+5] != 1 {
		t.Errorf("ramp: %v %v", d[2*Quantum+64], d[3*Quantum+5])
	}
	if len(sizes) != 4 || sizes[0] != 1 || sizes[2] != Quantum {
		t.Errorf("param array sizes %v", sizes)
	}
	if g.calls != 4 || g.ends != 4 {
		t.Errorf("calls %d, quantum-end hooks %d", g.calls, g.ends)
	}
}

// TestWorkletLifetime: a processor returning false keeps being called
// while its input is active (the spec's lifetime rule), then stops; an
// unconnected input is nil (zero channels); outputs follow the input's
// channel count.
func TestWorkletLifetime(t *testing.T) {
	const rate = 8000
	ctx := offline(t, 1, 4*Quantum, rate)
	var inputs []int
	g := &goRenderer{fn: func(io *WorkletIO) (bool, bool) {
		if io.Inputs[0] == nil {
			inputs = append(inputs, 0)
		} else {
			inputs = append(inputs, len(io.Inputs[0]))
		}
		for _, c := range io.Outputs[0] {
			for i := range c {
				c[i] = 1
			}
		}
		return false, true
	}}
	n, _ := ctx.NewWorkletNode(WorkletOptions{Inputs: 1, Outputs: 1}, g)
	StartWorklet(n, nil)
	src, _ := ctx.NewConstantSource()
	src.Connect(n, 0, 0)
	n.Connect(ctx.Destination(), 0, 0)
	Start(src, 0)
	Stop(src, 2*Quantum/float64(rate))
	b := render(t, ctx)
	d := b.Data[0]
	if d[0] != 1 || d[2*Quantum-1] != 1 || d[2*Quantum] != 0 || d[4*Quantum-1] != 0 {
		t.Errorf("output %v %v %v %v", d[0], d[2*Quantum-1], d[2*Quantum], d[4*Quantum-1])
	}
	if len(inputs) != 2 || inputs[0] != 1 {
		t.Errorf("process calls saw input channels %v", inputs)
	}
}

// TestWorkletDeadAndOptions: a dead processor outputs silence for good;
// option validation; fixed output channel counts; unconnected nodes are
// processed (automatic pull).
func TestWorkletDeadAndOptions(t *testing.T) {
	ctx := offline(t, 2, 3*Quantum, 8000)
	if _, err := ctx.NewWorkletNode(WorkletOptions{}, &goRenderer{}); err != ErrWorkletOptions {
		t.Errorf("0 in 0 out: %v", err)
	}
	if _, err := ctx.NewWorkletNode(WorkletOptions{Outputs: 2, OutputChannels: []int{1}}, &goRenderer{}); err != ErrIndexSize {
		t.Errorf("channel count length: %v", err)
	}
	if _, err := ctx.NewWorkletNode(WorkletOptions{Outputs: 1, OutputChannels: []int{33}}, &goRenderer{}); err != ErrWorkletOptions {
		t.Errorf("33 channels: %v", err)
	}
	var outCh []int
	q := 0
	g := &goRenderer{fn: func(io *WorkletIO) (bool, bool) {
		outCh = append(outCh, len(io.Outputs[0]), len(io.Outputs[1]))
		for _, c := range io.Outputs[1] {
			for i := range c {
				c[i] = 0.25
			}
		}
		q++
		return true, q < 2
	}}
	n, err := ctx.NewWorkletNode(WorkletOptions{Inputs: 0, Outputs: 2, OutputChannels: []int{3, 2}}, g)
	if err != nil {
		t.Fatal(err)
	}
	StartWorklet(n, nil)
	n.Connect(ctx.Destination(), 1, 0)
	lone := &goRenderer{fn: func(io *WorkletIO) (bool, bool) { return true, true }}
	ln, _ := ctx.NewWorkletNode(WorkletOptions{Inputs: 1, Outputs: 1}, lone)
	StartWorklet(ln, nil)
	b := render(t, ctx)
	if b.Data[1][0] != 0.25 || b.Data[0][Quantum] != 0 {
		t.Errorf("output %v %v", b.Data[1][0], b.Data[0][Quantum])
	}
	if len(outCh) != 4 || outCh[0] != 3 || outCh[1] != 2 {
		t.Errorf("output channels %v", outCh)
	}
	if !WorkletDead(n) || g.calls != 2 {
		t.Errorf("dead %v after %d calls", WorkletDead(n), g.calls)
	}
	if lone.calls != 3 {
		t.Errorf("unconnected node processed %d times, want 3", lone.calls)
	}
}

// TestOfflineSuspendAt: suspensions stop rendering at quantum boundaries
// until resumed; invalid times are rejected.
func TestOfflineSuspendAt(t *testing.T) {
	const rate = 12800
	ctx := offline(t, 1, 8*Quantum, rate)
	var mu sync.Mutex
	var frames []int64
	for _, f := range []float64{1, 3.5} { // 3.5 quanta round up to 4
		if err := ctx.SuspendAt(f*Quantum/rate, func() {
			mu.Lock()
			frames = append(frames, ctx.CurrentFrame())
			mu.Unlock()
			if ctx.State() != StateSuspended {
				t.Errorf("state %v while suspended", ctx.State())
			}
			go ctx.ResumeOffline()
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := ctx.SuspendAt(4*Quantum/float64(rate), nil); err != ErrInvalidState {
		t.Errorf("duplicate frame: %v", err)
	}
	if err := ctx.SuspendAt(8*Quantum/float64(rate), nil); err != ErrInvalidState {
		t.Errorf("at the end: %v", err)
	}
	if err := ctx.SuspendAt(-1, nil); err != ErrRange {
		t.Errorf("negative: %v", err)
	}
	if err := ctx.ResumeOffline(); err != ErrInvalidState {
		t.Errorf("resume before start: %v", err)
	}
	render(t, ctx)
	mu.Lock()
	defer mu.Unlock()
	if len(frames) != 2 || frames[0] != Quantum || frames[1] != 4*Quantum {
		t.Errorf("suspended at %v", frames)
	}
	if ctx.CurrentFrame() != 8*Quantum {
		t.Errorf("end frame %d", ctx.CurrentFrame())
	}
}

// TestStreamDestination: the tap sees its input mixed to its channel
// count, connected or not, and has no outputs.
func TestStreamDestination(t *testing.T) {
	ctx := offline(t, 1, 2*Quantum, 8000)
	var got [][]float32
	n, err := ctx.NewStreamDestination(func(bus [][]float32, frames int, at time.Time) {
		cp := make([]float32, 0, len(bus)*frames)
		for _, c := range bus {
			cp = append(cp, c[:frames]...)
		}
		got = append(got, cp)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n.NumberOfOutputs() != 0 || n.ChannelCount() != 2 {
		t.Errorf("outputs %d channels %d", n.NumberOfOutputs(), n.ChannelCount())
	}
	src, _ := ctx.NewConstantSource()
	Start(src, 0)
	src.Connect(n, 0, 0)
	if err := n.Connect(ctx.Destination(), 0, 0); err != ErrIndexSize {
		t.Errorf("connect from tap: %v", err)
	}
	render(t, ctx)
	if len(got) != 2 || len(got[0]) != 2*Quantum || got[0][0] != 1 || got[0][Quantum] != 1 {
		t.Fatalf("tap got %d quanta", len(got))
	}
}
