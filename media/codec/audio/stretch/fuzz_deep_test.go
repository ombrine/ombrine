package stretch

import (
	"encoding/binary"
	"math"
	"runtime"
	"testing"
	"time"
)

// FuzzStretchDeep exercises the full parameter space of Stretcher:
// 1..32 channels, 1000..768000 Hz, arbitrary float64 rates (including tiny
// positive rates, 0, negative, NaN, Inf, muted/audible transitions),
// Reset, Flush, double Flush, non-multiple src lengths, finite output,
// and memory/time bounds.
func FuzzStretchDeep(f *testing.F) {
	f.Add(uint8(2), uint32(48000), float64(1.5), []byte{10, 0, 100, 1, 200, 2, 50})
	f.Add(uint8(1), uint32(8000), float64(0.5), []byte{1, 10, 2, 20, 3, 30})
	f.Add(uint8(8), uint32(96000), float64(4.0), []byte{5, 16, 6, 32})
	f.Add(uint8(2), uint32(44100), float64(0.25), []byte{0, 10, 1, 10})
	f.Add(uint8(2), uint32(44100), float64(1.0), []byte{0, 10})
	f.Add(uint8(2), uint32(44100), math.NaN(), []byte{0, 10})
	f.Add(uint8(2), uint32(44100), math.Inf(1), []byte{0, 10})

	f.Fuzz(func(t *testing.T, ch8 uint8, rate32 uint32, initRate float64, ops []byte) {
		// Also test boundary rejections on New.
		ch := int(ch8) % 35
		sr := int(rate32 % 800000)
		s := New(ch, sr)
		if ch < 1 || ch > 32 || sr < 1000 || sr > 768000 {
			if s != nil {
				t.Fatalf("New(%d, %d) returned non-nil for invalid args", ch, sr)
			}
			return
		}
		if s == nil {
			t.Fatalf("New(%d, %d) returned nil for valid args", ch, sr)
		}

		// Cap sample rate for the streaming run to keep memory/time reasonable
		// while still covering up to 192 kHz.
		if sr > 192000 {
			sr = 1000 + sr%191000
			s = New(ch, sr)
		}

		t0 := time.Now()

		s.SetRate(initRate)
		if math.IsNaN(s.Rate()) || math.IsInf(s.Rate(), 0) || s.Rate() <= 0 {
			t.Fatalf("bad rate after SetRate(%v): %v", initRate, s.Rate())
		}

		var out []float32
		pos := 0
		nextByte := func() byte {
			if pos >= len(ops) {
				return 0
			}
			b := ops[pos]
			pos++
			return b
		}
		checkFinite := func(buf []float32) {
			if len(buf)%ch != 0 {
				t.Fatalf("output len %d not multiple of ch %d", len(buf), ch)
			}
			for i, v := range buf {
				if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
					t.Fatalf("non-finite sample %v at %d", v, i)
				}
			}
		}

		for step := 0; pos < len(ops) && step < 32; step++ {
			switch op := nextByte() % 6; op {
			case 0, 1: // Process with bounded chunk
				nFrames := int(nextByte()) * 8
				extra := int(nextByte()) % ch // test trailing partial frame bytes
				src := make([]float32, nFrames*ch+extra)
				for i := range src {
					src[i] = float32(int8(ops[(pos+i)%max(1, len(ops))])) / 128.0
				}
				out = s.Process(out[:0], src)
				checkFinite(out)
				_ = s.Buffered()
				// Output bound: must not explode relative to input frames.
				maxFrames := max(nFrames*32, 0) + 8*(s.win+s.search) + 64
				if len(out)/ch > maxFrames {
					t.Fatalf("output %d frames exceeds bound %d for %d input frames (rate=%g)",
						len(out)/ch, maxFrames, nFrames, s.Rate())
				}
			case 2: // SetRate from special/fuzz float64
				var r float64
				switch sel := nextByte() % 10; sel {
				case 0:
					r = 0
				case 1:
					r = -1
				case 2:
					r = math.NaN()
				case 3:
					r = math.Inf(1)
				case 4:
					r = math.Inf(-1)
				case 5:
					r = 1e-12
				case 6:
					r = math.SmallestNonzeroFloat64
				case 7:
					r = 0.4999
				case 8:
					r = 4.0001
				default:
					if pos+8 <= len(ops) {
						r = math.Float64frombits(binary.LittleEndian.Uint64(ops[pos : pos+8]))
						pos += 8
					} else {
						r = float64(nextByte()) / 32.0
					}
				}
				s.SetRate(r)
				if math.IsNaN(s.Rate()) || math.IsInf(s.Rate(), 0) || s.Rate() <= 0 {
					t.Fatalf("invalid rate %v after SetRate(%v)", s.Rate(), r)
				}
			case 3: // Flush (and double Flush)
				out = s.Flush(out[:0])
				checkFinite(out)
				out2 := s.Flush(nil)
				checkFinite(out2)
			case 4: // Reset
				s.Reset()
				if s.Buffered() != 0 {
					t.Fatalf("Buffered()=%d after Reset", s.Buffered())
				}
			case 5: // Process with extreme finite values
				nFrames := 1 + int(nextByte())%64
				src := make([]float32, nFrames*ch)
				for i := range src {
					if i%2 == 0 {
						src[i] = 1e6
					} else {
						src[i] = -1e6
					}
				}
				out = s.Process(out[:0], src)
				checkFinite(out)
			}
			if time.Since(t0) > 2*time.Second {
				t.Fatalf("stretch took too long (>2s) at step %d", step)
			}
		}
		out = s.Flush(out[:0])
		checkFinite(out)

		if time.Since(t0) > 20*time.Millisecond {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			if ms.Alloc > 128<<20 {
				t.Fatalf("excessive heap alloc: %d MB", ms.Alloc>>20)
			}
		}
	})
}
