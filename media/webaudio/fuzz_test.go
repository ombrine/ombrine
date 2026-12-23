package webaudio

import (
	"math"
	"testing"
	"time"
)

// FuzzGraph interprets the input as a program building and automating an
// audio graph (what page script can do), renders it offline and checks
// that rendering terminates without panicking and the output is finite.
func FuzzGraph(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20})
	f.Add([]byte{3, 3, 10, 1, 0, 10, 0, 1, 10, 1, 0, 20, 0, 0})
	f.Add([]byte{1, 4, 2, 10, 0, 1, 10, 1, 2, 10, 2, 1, 10, 2, 0, 13, 1, 13, 0})
	f.Fuzz(func(t *testing.T, prog []byte) {
		if len(prog) > 4096 {
			return
		}
		rate := 8000.0 + float64(len(prog)%5)*11025
		ctx, err := NewOfflineContext(1+len(prog)%3, 2048, rate, func(fn func()) { fn() })
		if err != nil {
			t.Fatal(err)
		}
		nodes := []*Node{ctx.Destination()}
		pos := 0
		next := func() int {
			if pos >= len(prog) {
				return 0
			}
			pos++
			return int(prog[pos-1])
		}
		num := func() float64 {
			// A small set of interesting values plus a byte-derived range.
			switch v := next(); v {
			case 0:
				return 0
			case 1:
				return -1
			case 2:
				return 1e30
			case 3:
				return -1e30
			case 4:
				return math.SmallestNonzeroFloat32
			case 5:
				return 1e-3
			default:
				return float64(v-128) / 16
			}
		}
		node := func() *Node { return nodes[next()%len(nodes)] }
		param := func() *Param {
			n := node()
			if len(n.params) == 0 {
				return nil
			}
			return n.params[next()%len(n.params)]
		}
		for steps := 0; pos < len(prog) && steps < 512; steps++ {
			var n *Node
			var err error
			switch op := next() % 28; op {
			case 0:
				n, err = ctx.NewGain()
			case 1:
				n, err = ctx.NewOscillator()
				if err == nil {
					SetOscillatorType(n, []string{WaveSine, WaveSquare, WaveSawtooth, WaveTriangle}[next()%4])
				}
			case 2:
				n, err = ctx.NewConstantSource()
			case 3:
				n, err = ctx.NewBufferSource()
				if err == nil {
					b, e := NewBuffer(1+next()%3, 1+next()*7, rate/float64(1+next()%4))
					if e == nil {
						for c := range b.Data {
							for i := range b.Data[c] {
								b.Data[c][i] = float32(math.Sin(float64(i * (c + 1))))
							}
						}
						SetBuffer(n, b)
					}
					SetLoop(n, next()%2 == 0, num(), num())
				}
			case 4:
				n, err = ctx.NewAnalyser()
			case 5:
				n, err = ctx.NewBiquadFilter()
				if err == nil {
					SetBiquadType(n, BiquadTypes[next()%len(BiquadTypes)])
				}
			case 6:
				n, err = ctx.NewDelay(0.001 + float64(next())/64)
			case 7:
				n, err = ctx.NewStereoPanner()
			case 8:
				n, err = ctx.NewChannelSplitter(1 + next()%8)
			case 9:
				n, err = ctx.NewChannelMerger(1 + next()%8)
			case 10, 11:
				a, b := node(), node()
				a.Connect(b, next()%2, next()%2)
			case 12:
				a, p := node(), param()
				if p != nil {
					a.ConnectParam(p, next()%2)
				}
			case 13:
				a := node()
				a.Disconnect(-1, nil, -1, nil)
			case 14:
				if p := param(); p != nil {
					ctx.Do(func() { p.SetValue(num()) })
				}
			case 15:
				if p := param(); p != nil {
					ctx.Do(func() { p.SetValueAtTime(num(), math.Abs(num())) })
				}
			case 16:
				if p := param(); p != nil {
					ctx.Do(func() { p.LinearRampToValueAtTime(num(), math.Abs(num())) })
				}
			case 17:
				if p := param(); p != nil {
					ctx.Do(func() { p.ExponentialRampToValueAtTime(num(), math.Abs(num())) })
				}
			case 18:
				if p := param(); p != nil {
					ctx.Do(func() { p.SetTargetAtTime(num(), math.Abs(num()), math.Abs(num())) })
				}
			case 19:
				if p := param(); p != nil {
					curve := make([]float32, 2+next()%8)
					for i := range curve {
						curve[i] = float32(num())
					}
					ctx.Do(func() { p.SetValueCurveAtTime(curve, math.Abs(num()), math.Abs(num())+1e-3) })
				}
			case 20:
				Start(node(), math.Abs(num()))
			case 21:
				Stop(node(), math.Abs(num()))
			case 22:
				if p := param(); p != nil {
					ctx.Do(func() { p.CancelAndHoldAtTime(math.Abs(num())) })
				}
			case 23:
				n, err = ctx.NewWaveShaper()
				if err == nil {
					c := make([]float32, 2+next()%5)
					for i := range c {
						c[i] = float32(num())
					}
					SetWaveShaperCurve(n, c)
				}
			case 24:
				n, err = ctx.NewDynamicsCompressor()
			case 25:
				node().SetChannelCount(next() % 40)
			case 26:
				node().SetChannelCountMode(ChannelCountMode(next() % 3))
			case 27:
				StartBuffer(node(), math.Abs(num()), num(), num())
			}
			if err == nil && n != nil {
				nodes = append(nodes, n)
			}
		}
		done := make(chan *Buffer, 1)
		t0 := time.Now()
		if err := ctx.StartRendering(func(b *Buffer, err error) { done <- b }); err != nil {
			t.Fatal(err)
		}
		var b *Buffer
		select {
		case b = <-done:
		case <-time.After(20 * time.Second):
			t.Fatalf("rendering 2048 frames with %d nodes did not finish", len(nodes))
		}
		if d := time.Since(t0); d > 5*time.Second {
			t.Fatalf("rendering 2048 frames with %d nodes took %v", len(nodes), d)
		}
		if b == nil {
			t.Fatal("no rendered buffer")
		}
		for _, ch := range b.Data {
			for i, v := range ch {
				if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
					t.Fatalf("non-finite output %v at %d", v, i)
				}
			}
		}
	})
}
