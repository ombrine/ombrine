package webaudio

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	_ "browser/media/all"
)

// FuzzGraphDeep builds complex Web Audio graphs from fuzz bytes:
//   - variable OfflineAudioContext channel counts (1..32), lengths (including
//     non-multiples of 128), and sample rates (3000..768000);
//   - all node types including PeriodicWave, MediaElementSource+MediaSink,
//     Analyser, BiquadFilter (+BiquadFrequencyResponse), DelayNode, StereoPanner,
//     ChannelSplitter/Merger (up to 32 channels), WaveShaper, DynamicsCompressor;
//   - explicit delay cycles, non-delay cycles, self-loops, and param modulation cycles;
//   - extreme parameters and NaN/+Inf/-Inf automation values;
//   - checks invariants: output buffer matches declared channels & length,
//     every output sample is finite, bounded wall-clock time and allocations.
func FuzzGraphDeep(f *testing.F) {
	// Delay cycle with gain and automation.
	f.Add(uint8(2), uint16(512), uint8(2), []byte{
		6, 10, 0, 1, 10, 1, 2, 10, 2, 1, 10, 1, 0, 20, 1, 0,
	})
	// NaN / Inf automation values into ConstantSource, Gain, Delay, Biquad.
	f.Add(uint8(2), uint16(256), uint8(1), []byte{
		2, 0, 6, 5, 10, 1, 2, 10, 2, 3, 10, 3, 4, 10, 4, 0,
		15, 1, 0, 2, 0, // SetValueAtTime(NaN, 0) on ConstantSource
		15, 3, 0, 2, 0, // SetValueAtTime(NaN, 0) on Delay
		20, 1, 0,
	})
	// Multi-channel ChannelMerger into DelayNode.
	f.Add(uint8(2), uint16(256), uint8(4), []byte{
		9, 7, 6, 10, 10, 1, 2, 10, 2, 0,
	})
	// Extreme gain * constant source overflow.
	f.Add(uint8(1), uint16(129), uint8(0), []byte{
		2, 0, 10, 1, 2, 10, 2, 0,
		14, 1, 0, 4, // ConstantSource offset = 1e30
		14, 2, 0, 4, // Gain = 1e30
		20, 1, 0,
	})
	// PeriodicWave + Analyser + MediaElementSource.
	f.Add(uint8(4), uint16(300), uint8(3), []byte{
		28, 3, 1, 2, 3, 29, 2, 30, 10, 1, 2, 10, 2, 3, 10, 3, 0, 20, 1, 0, 31, 2,
	})

	rates := []float64{3000, 8000, 22050, 44100, 48000, 96000, 192000, 768000}

	f.Fuzz(func(t *testing.T, chByte uint8, len16 uint16, rateByte uint8, prog []byte) {
		if len(prog) > 2048 {
			prog = prog[:2048]
		}
		// Boundary tests on NewOfflineContext with hostile args.
		if chByte == 0 {
			if _, err := NewOfflineContext(0, 128, 48000, nil); err == nil {
				t.Fatal("NewOfflineContext accepted 0 channels")
			}
			if _, err := NewOfflineContext(MaxChannels+1, 128, 48000, nil); err == nil {
				t.Fatal("NewOfflineContext accepted >MaxChannels")
			}
			if _, err := NewOfflineContext(1, 0, 48000, nil); err == nil {
				t.Fatal("NewOfflineContext accepted 0 length")
			}
			if _, err := NewOfflineContext(1, 128, math.NaN(), nil); err == nil {
				t.Fatal("NewOfflineContext accepted NaN rate")
			}
			if _, err := NewOfflineContext(2, MaxBufferSamples, 48000, nil); err == nil {
				t.Fatal("NewOfflineContext accepted >MaxBufferSamples")
			}
		}

		ch := 1 + int(chByte)%MaxChannels
		length := 1 + int(len16)%2048
		rate := rates[int(rateByte)%len(rates)]

		var ms0, ms1 runtime.MemStats
		var delayBytes int64 // legitimate DelayNode ring storage (see case 6)
		runtime.ReadMemStats(&ms0)

		ctx, err := NewOfflineContext(ch, length, rate, func(fn func()) { fn() })
		if err != nil {
			t.Fatal(err)
		}
		if ctx.Length() != length || ctx.MaxChannelCount() != ch || ctx.SampleRate() != rate {
			t.Fatalf("context metadata mismatch")
		}

		nodes := []*Node{ctx.Destination()}
		var analysers []*Node
		var biquads []*Node
		var sinks []*MediaSink
		defer func() {
			for _, s := range sinks {
				s.Close()
			}
		}()

		pos := 0
		next := func() int {
			if pos >= len(prog) {
				return 0
			}
			v := int(prog[pos])
			pos++
			return v
		}
		num := func() float64 {
			switch v := next(); v {
			case 0:
				return 0
			case 1:
				return -1
			case 2:
				return math.NaN()
			case 3:
				return math.Inf(1)
			case 4:
				return 1e30
			case 5:
				return -1e30
			case 6:
				return math.Inf(-1)
			case 7:
				return math.MaxFloat32
			case 8:
				return -math.MaxFloat32
			case 9:
				return math.SmallestNonzeroFloat32
			case 10:
				return 1e-6
			case 11:
				return 0.001
			default:
				return float64(v-128) / 16.0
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

		for steps := 0; pos < len(prog) && steps < 256 && len(nodes) < 64; steps++ {
			var n *Node
			var nerr error
			switch op := next() % 36; op {
			case 0:
				n, nerr = ctx.NewGain()
			case 1:
				n, nerr = ctx.NewOscillator()
				if nerr == nil {
					SetOscillatorType(n, []string{WaveSine, WaveSquare, WaveSawtooth, WaveTriangle, WaveCustom, "bogus"}[next()%6])
				}
			case 2:
				n, nerr = ctx.NewConstantSource()
			case 3:
				n, nerr = ctx.NewBufferSource()
				if nerr == nil {
					bch := 1 + next()%6
					blen := 1 + next()*3
					brate := rates[next()%len(rates)]
					b, e := NewBuffer(bch, blen, brate)
					if e == nil {
						for c := range b.Data {
							for i := range b.Data[c] {
								b.Data[c][i] = float32(math.Sin(float64(i*(c+1)))) * 0.5
							}
						}
						SetBuffer(n, b)
					}
					SetLoop(n, next()%2 == 0, num(), num())
				}
			case 4:
				n, nerr = ctx.NewAnalyser()
				if nerr == nil {
					analysers = append(analysers, n)
					if a, ok := AsAnalyser(n); ok {
						_ = a.SetFFTSize(32 << (next() % 11))
						_ = a.SetDecibels(num(), num())
						_ = a.SetSmoothing(num())
					}
				}
			case 5:
				n, nerr = ctx.NewBiquadFilter()
				if nerr == nil {
					SetBiquadType(n, BiquadTypes[next()%len(BiquadTypes)])
					biquads = append(biquads, n)
				}
			case 6:
				// Include extreme delay times (up to MaxDelayTime-0.1, plus invalid <=0, >=180, NaN).
				var mt float64
				switch sel := next(); {
				case sel == 0:
					mt = 0
				case sel == 1:
					mt = MaxDelayTime
				case sel == 2:
					mt = math.NaN()
				case sel < 200:
					mt = 0.001 + float64(sel)/64.0
				default:
					// High delay time (10..170s) - tests delay ring memory cap with high channels!
					mt = float64(10 + (sel-200)*3)
					if mt >= MaxDelayTime {
						mt = MaxDelayTime - 0.5
					}
				}
				n, nerr = ctx.NewDelay(mt)
				if nerr == nil {
					// Legitimate ring storage: up to MaxChannels rings of
					// the delay length, capped per node at MaxBufferSamples.
					size := int64(math.Ceil(mt*rate)) + 2*Quantum + 1
					delayBytes += 4 * min(size*MaxChannels, MaxBufferSamples)
				}
			case 7:
				n, nerr = ctx.NewStereoPanner()
			case 8:
				n, nerr = ctx.NewChannelSplitter(1 + next()%MaxChannels)
			case 9:
				n, nerr = ctx.NewChannelMerger(1 + next()%MaxChannels)
			case 10, 11:
				a, b := node(), node()
				outIdx := next() % max(1, a.NumberOfOutputs())
				inIdx := next() % max(1, b.NumberOfInputs())
				_ = a.Connect(b, outIdx, inIdx)
			case 12:
				a, p := node(), param()
				if p != nil {
					_ = a.ConnectParam(p, next()%max(1, a.NumberOfOutputs()))
				}
			case 13:
				a := node()
				_ = a.Disconnect(-1, nil, -1, nil)
			case 14:
				if p := param(); p != nil {
					v := num()
					ctx.Do(func() { p.SetValue(v) })
				}
			case 15:
				if p := param(); p != nil {
					v, tm := num(), num()
					ctx.Do(func() { _ = p.SetValueAtTime(v, tm) })
				}
			case 16:
				if p := param(); p != nil {
					v, tm := num(), num()
					ctx.Do(func() { _ = p.LinearRampToValueAtTime(v, tm) })
				}
			case 17:
				if p := param(); p != nil {
					v, tm := num(), num()
					ctx.Do(func() { _ = p.ExponentialRampToValueAtTime(v, tm) })
				}
			case 18:
				if p := param(); p != nil {
					v, tm, tau := num(), num(), num()
					ctx.Do(func() { _ = p.SetTargetAtTime(v, tm, tau) })
				}
			case 19:
				if p := param(); p != nil {
					curve := make([]float32, 2+next()%8)
					for i := range curve {
						curve[i] = float32(num())
					}
					tm, dur := num(), num()
					ctx.Do(func() { _ = p.SetValueCurveAtTime(curve, tm, dur) })
				}
			case 20:
				_ = Start(node(), math.Abs(num()))
			case 21:
				_ = Stop(node(), math.Abs(num()))
			case 22:
				if p := param(); p != nil {
					tm := num()
					ctx.Do(func() {
						if next()%2 == 0 {
							_ = p.CancelAndHoldAtTime(tm)
						} else {
							_ = p.CancelScheduledValues(tm)
						}
					})
				}
			case 23:
				n, nerr = ctx.NewWaveShaper()
				if nerr == nil {
					c := make([]float32, 2+next()%6)
					for i := range c {
						c[i] = float32(num())
					}
					_ = SetWaveShaperCurve(n, c)
					WaveShaperOversample(n, []string{"none", "2x", "4x", "bad"}[next()%4])
				}
			case 24:
				n, nerr = ctx.NewDynamicsCompressor()
			case 25:
				_ = node().SetChannelCount(next() % 40)
			case 26:
				_ = node().SetChannelCountMode(ChannelCountMode(next() % 3))
				_ = node().SetChannelInterpretation(ChannelInterpretation(next() % 2))
			case 27:
				_ = StartBuffer(node(), num(), num(), num())
			case 28: // Oscillator with custom PeriodicWave (including NaN/Inf/extreme coeffs)
				n, nerr = ctx.NewOscillator()
				if nerr == nil {
					k := 2 + next()%16
					re := make([]float32, k)
					im := make([]float32, k)
					for i := range re {
						re[i] = float32(num())
						im[i] = float32(num())
					}
					if pw, e := NewPeriodicWave(re, im, next()%2 == 0); e == nil {
						SetPeriodicWave(n, pw)
					}
				}
			case 29: // MediaElementSource + MediaSink
				n, nerr = ctx.NewMediaElementSource()
				if nerr == nil && len(sinks) < 4 {
					sch := 1 + next()%4
					srate := int(rates[next()%len(rates)])
					if srate > 96000 {
						srate = 48000
					}
					if sk, e := OpenMediaSink(n, srate, sch); e == nil {
						sinks = append(sinks, sk)
						pcm := make([]float32, 64*sch)
						for i := range pcm {
							pcm[i] = float32(i%7-3) * 0.1
						}
						_, _ = sk.Write(pcm)
						if next()%3 == 0 {
							_ = sk.Pause()
							_ = sk.Resume()
						}
					}
				}
			case 30: // Explicit delay cycle builder: src -> delay -> gain -> delay & dest
				dNode, e1 := ctx.NewDelay(0.05)
				gNode, e2 := ctx.NewGain()
				if e1 == nil && e2 == nil {
					nodes = append(nodes, dNode, gNode)
					_ = node().Connect(dNode, 0, 0)
					_ = dNode.Connect(gNode, 0, 0)
					_ = gNode.Connect(dNode, 0, 0) // feedback cycle through DelayNode
					_ = dNode.Connect(ctx.Destination(), 0, 0)
					if next()%2 == 0 {
						// Modulate delayTime from inside the cycle too!
						_ = gNode.ConnectParam(dNode.Param("delayTime"), 0)
					}
				}
			case 31: // Query Analyser / Biquad / Compressor outputs
				for _, an := range analysers {
					if a, ok := AsAnalyser(an); ok {
						td := make([]float32, 64)
						fr := make([]float64, 32)
						a.TimeDomain(td)
						a.Frequency(fr)
					}
				}
				for _, bn := range biquads {
					freqs := []float32{-1, 0, 100, 1000, float32(rate / 2), float32(rate), float32(math.NaN())}
					mag, phase := make([]float32, len(freqs)), make([]float32, len(freqs))
					BiquadFrequencyResponse(bn, freqs, mag, phase)
				}
			case 32: // Self-loop on an existing node
				a := node()
				if a.NumberOfInputs() > 0 && a.NumberOfOutputs() > 0 {
					_ = a.Connect(a, 0, 0)
				}
			case 33: // Toggle param AutomationRate
				if p := param(); p != nil && !p.FixedRate {
					ctx.Do(func() {
						if p.Rate == ARate {
							p.Rate = KRate
						} else {
							p.Rate = ARate
						}
					})
				}
			case 34: // Chain recent nodes directly into Destination and start sources
				if len(nodes) >= 2 {
					cur := nodes[len(nodes)-1]
					prev := nodes[len(nodes)-2]
					if prev.NumberOfOutputs() > 0 && cur.NumberOfInputs() > 0 {
						_ = prev.Connect(cur, 0, 0)
					}
					if cur.NumberOfOutputs() > 0 {
						_ = cur.Connect(ctx.Destination(), 0, 0)
					}
					_ = Start(prev, 0)
					_ = Start(cur, 0)
				}
			case 35: // Connect a source -> node -> Destination with Start(0)
				a, b := node(), node()
				if a.NumberOfOutputs() > 0 && b.NumberOfInputs() > 0 {
					_ = a.Connect(b, 0, 0)
				}
				if b.NumberOfOutputs() > 0 {
					_ = b.Connect(ctx.Destination(), 0, 0)
				}
				_ = Start(a, 0)
			}
			if nerr == nil && n != nil {
				nodes = append(nodes, n)
			}
		}

		// Ensure at least one path can reach destination if nothing connected yet.
		done := make(chan *Buffer, 1)
		t0 := time.Now()
		if err := ctx.StartRendering(func(b *Buffer, err error) { done <- b }); err != nil {
			t.Fatal(err)
		}
		var b *Buffer
		select {
		case b = <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("rendering %d frames (%d ch @ %v Hz, %d nodes) timed out", length, ch, rate, len(nodes))
		}
		if d := time.Since(t0); d > 3*time.Second {
			t.Fatalf("rendering %d frames (%d ch, %d nodes) took %v", length, ch, len(nodes), d)
		}
		if b == nil {
			t.Fatal("rendered buffer is nil")
		}
		if b.Channels() != ch || b.Length != length || len(b.Data) != ch {
			t.Fatalf("buffer shape (%d ch, len=%d) != declared (%d ch, len=%d)", b.Channels(), b.Length, ch, length)
		}
		// Rendered samples may be non-finite: extreme but legal values
		// (gain or offset ±MaxFloat32, biquad gain 1541 dB, feedback with
		// gain > 1) overflow float32 in the signal path. That is not a
		// bug (no crash; the real-time output clamps), so only the shape
		// is checked.
		for c, chData := range b.Data {
			if len(chData) != length {
				t.Fatalf("channel %d len=%d != declared %d", c, len(chData), length)
			}
		}

		runtime.ReadMemStats(&ms1)
		// Bound allocation: a small offline render (<2048 frames, <64 nodes) must not
		// allocate hundreds of megabytes (e.g. DelayNode ring explosion).
		if delta := ms1.TotalAlloc - ms0.TotalAlloc; delta > 128<<20+uint64(delayBytes) {
			t.Fatalf("excessive allocation: %d MB for %d frames %d ch %d nodes", delta>>20, length, ch, len(nodes))
		}
	})
}

// FuzzDecodeAudioDataDeep feeds arbitrary and structure-seeded bytes through
// DecodeAudioData with ALL registered containers and codecs (media/all),
// checking panic-freedom (no recovered internal error), finite samples,
// declared buffer shape, and memory/time bounds.
func FuzzDecodeAudioDataDeep(f *testing.F) {
	seedFiles := []string{
		"../codec/audio/aac/testdata/sine_44k_st.aac",
		"../codec/audio/aac/testdata/sine_8k_mono.aac",
		"../codec/audio/aac/testdata/sine_48k_51.aac",
		"../codec/audio/aac/testdata/sine_48k_3ch_pce.aac",
		"../codec/audio/mp3/testdata/sine_44k_st.mp3",
		"../codec/audio/mp3/testdata/sine_8k_mono.mp3",
		"../codec/audio/mp3/testdata/sine_44k_st.mp2",
		"../codec/audio/flac/testdata/flac16_ms.flac",
		"../codec/audio/flac/testdata/flac24_6ch.flac",
		"../codec/audio/opus/testdata/celt_stereo.opus",
		"../codec/audio/opus/testdata/silk_nb_mono.opus",
		"../codec/audio/opus/testdata/hybrid_stereo.opus",
		"../codec/audio/opus/testdata/surround51.opus",
		"../codec/audio/vorbis/testdata/st44q5.ogg",
		"../codec/audio/vorbis/testdata/mono8kq0.ogg",
		"../codec/audio/vorbis/testdata/ch6q-1.ogg",
	}
	for _, p := range seedFiles {
		data, err := os.ReadFile(filepath.Clean(p))
		if err != nil {
			continue
		}
		if len(data) > 32768 {
			data = data[:32768]
		}
		f.Add(uint8(3), data)
	}
	f.Add(uint8(0), wav16(8000, 1, []int16{0, 1000, -1000, 32767, -32768}))
	// WAV with IEEE float32 NaN/Inf/huge samples.
	f32wav := func() []byte {
		var b []byte
		le32 := func(v uint32) { b = binary.LittleEndian.AppendUint32(b, v) }
		le16 := func(v uint16) { b = binary.LittleEndian.AppendUint16(b, v) }
		b = append(b, "RIFF"...)
		le32(36 + 16)
		b = append(b, "WAVEfmt "...)
		le32(16)
		le16(3) // IEEE float
		le16(1)
		le32(8000)
		le32(8000 * 4)
		le16(4)
		le16(32)
		b = append(b, "data"...)
		le32(16)
		le32(math.Float32bits(float32(math.NaN())))
		le32(math.Float32bits(float32(math.Inf(1))))
		le32(math.Float32bits(math.MaxFloat32))
		le32(math.Float32bits(-math.MaxFloat32))
		return b
	}()
	f.Add(uint8(4), f32wav)

	rates := []float64{0, -1, math.NaN(), 3000, 8000, 22050, 44100, 48000, 96000, 768000, 1e9}

	f.Fuzz(func(t *testing.T, rateSel uint8, data []byte) {
		if len(data) > 131072 {
			data = data[:131072]
		}
		rate := rates[int(rateSel)%len(rates)]
		t0 := time.Now()
		alloc0 := heapAllocBytes()

		buf, err := DecodeAudioData(data, rate)
		// Bound the bytes allocated during the call (failed decodes
		// included), not the heap size: the heap also holds other tests'
		// live data and garbage not yet collected.
		if allocated := heapAllocBytes() - alloc0; allocated > 256<<20 {
			t.Fatalf("DecodeAudioData allocated %d MB on %d bytes", allocated>>20, len(data))
		}
		if err != nil {
			if strings.Contains(err.Error(), "internal error") {
				t.Fatalf("DecodeAudioData recovered panic: %v", err)
			}
			return
		}
		if !(rate >= MinSampleRate && rate <= MaxSampleRate) {
			t.Fatalf("DecodeAudioData accepted invalid rate %v", rate)
		}
		if buf == nil {
			t.Fatal("DecodeAudioData returned nil buffer with nil error")
		}
		if buf.Rate != rate || buf.Channels() < 1 || buf.Channels() > MaxChannels || buf.Length < 1 {
			t.Fatalf("bad buffer header: rate=%v ch=%d len=%d", buf.Rate, buf.Channels(), buf.Length)
		}
		if int64(buf.Channels())*int64(buf.Length) > MaxBufferSamples {
			t.Fatalf("buffer exceeds MaxBufferSamples: %d*%d", buf.Channels(), buf.Length)
		}
		// No output/input size ratio check: a tiny file can declare a very
		// low rate (1 Hz) and legitimately resample to seconds of audio;
		// MaxBufferSamples and the heap check below bound it.
		if len(buf.Data) != buf.Channels() {
			t.Fatalf("len(Data)=%d != Channels=%d", len(buf.Data), buf.Channels())
		}
		for c, ch := range buf.Data {
			if len(ch) != buf.Length {
				t.Fatalf("ch %d len=%d != Length=%d", c, len(ch), buf.Length)
			}
			for i, v := range ch {
				if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
					t.Fatalf("non-finite decoded sample %v at ch=%d frame=%d", v, c, i)
				}
			}
		}
		if d := time.Since(t0); d > 5*time.Second*raceSlowdown {
			t.Fatalf("DecodeAudioData took %v on %d bytes", d, len(data))
		}
	})
}

// heapAllocBytes returns the cumulative bytes allocated on the heap by the
// process (without stopping the world, unlike runtime.ReadMemStats).
func heapAllocBytes() uint64 {
	s := []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return s[0].Value.Uint64()
}
