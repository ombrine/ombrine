package resample

import (
	"encoding/binary"
	"math"
	"runtime"
	"testing"
	"time"
)

// FuzzResampleDeep tests Resampler across full channel (1..32) and rate
// (1..768000) ranges, invalid arguments, OutputFrames upper-bound invariant,
// finite output on finite input, Reset/Flush/double-Flush, non-multiple src,
// and resource limits.
func FuzzResampleDeep(f *testing.F) {
	f.Add(uint8(2), uint32(44100), uint32(48000), []byte{1, 2, 3, 200, 17, 0, 1})
	f.Add(uint8(1), uint32(48000), uint32(48000), []byte{5, 10, 15})
	f.Add(uint8(8), uint32(8000), uint32(96000), []byte{4, 8, 12})
	f.Add(uint8(32), uint32(96000), uint32(8000), []byte{10, 20})
	f.Add(uint8(2), uint32(44101), uint32(48007), []byte{7, 13, 29}) // interpolated path
	f.Add(uint8(0), uint32(44100), uint32(48000), []byte{1})
	f.Add(uint8(33), uint32(44100), uint32(48000), []byte{1})
	f.Add(uint8(2), uint32(1), uint32(768000), []byte{1})

	f.Fuzz(func(t *testing.T, ch8 uint8, in32, out32 uint32, ops []byte) {
		ch := int(ch8 % 36)
		inRate := int(in32 % 800000)
		outRate := int(out32 % 800000)

		r := New(ch, inRate, outRate)
		if ch < 1 || ch > 32 || inRate < 1 || outRate < 1 || inRate > maxRate || outRate > maxRate {
			if r != nil {
				t.Fatalf("New(%d, %d, %d) returned non-nil for invalid args", ch, inRate, outRate)
			}
			return
		}
		if r == nil {
			t.Fatalf("New(%d, %d, %d) returned nil for valid args", ch, inRate, outRate)
		}
		gi, go_ := r.Rates()
		if gi != inRate || go_ != outRate {
			t.Fatalf("Rates() = (%d,%d), want (%d,%d)", gi, go_, inRate, outRate)
		}

		// Bound ratio for streaming test so 1->768000 doesn't allocate gigabytes
		// in a single fuzz iteration; still allow up to 64x upsampling/downsampling.
		if outRate > inRate*64 {
			outRate = inRate * 64
			if outRate > maxRate {
				outRate = maxRate
			}
			r = New(ch, inRate, outRate)
		}

		t0 := time.Now()

		var dst []float32
		totalIn, totalOut := 0, 0
		checkOut := func(buf []float32, maxFrames int) int {
			if len(buf)%ch != 0 {
				t.Fatalf("output len %d not multiple of ch %d", len(buf), ch)
			}
			frames := len(buf) / ch
			if maxFrames >= 0 && frames > maxFrames {
				t.Fatalf("%d->%d: produced %d frames > OutputFrames bound %d", inRate, outRate, frames, maxFrames)
			}
			for i, v := range buf {
				if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
					t.Fatalf("%d->%d: non-finite output %v at %d", inRate, outRate, v, i)
				}
			}
			return frames
		}

		for i := 0; i < len(ops) && i < 32; i++ {
			b := ops[i]
			switch b & 7 {
			case 6: // Flush + verify count + double Flush
				dst = r.Flush(dst[:0])
				totalOut += checkOut(dst, -1)
				want := int(int64(totalIn) * int64(outRate) / int64(inRate))
				if totalOut < want-2 || totalOut > want+3 {
					t.Fatalf("%d->%d: totalIn=%d totalOut=%d want~%d", inRate, outRate, totalIn, totalOut, want)
				}
				// Second Flush on empty resampler must emit 0 frames.
				dst = r.Flush(dst[:0])
				if len(dst) != 0 {
					t.Fatalf("double Flush emitted %d samples", len(dst))
				}
				totalIn, totalOut = 0, 0
			case 7: // Reset
				r.Reset()
				totalIn, totalOut = 0, 0
			default:
				n := int(b>>3) * 4
				extra := int(b) % ch // trailing partial frame samples
				src := make([]float32, n*ch+extra)
				for j := range src {
					if j%17 == 0 && len(ops) >= 4 {
						off := (i + j) % (len(ops) - 3)
						v := math.Float32frombits(binary.LittleEndian.Uint32(ops[off : off+4]))
						if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
							v = 0
						} else if v > 1e6 {
							v = 1e6
						} else if v < -1e6 {
							v = -1e6
						}
						src[j] = v
					} else {
						src[j] = float32(int8(ops[(i+j)%len(ops)])) / 64.0
					}
				}
				bound := r.OutputFrames(n)
				dst = r.Process(dst[:0], src)
				got := checkOut(dst, bound)
				totalIn += n
				totalOut += got
			}
			if time.Since(t0) > 2*time.Second {
				t.Fatalf("resample took >2s (%d->%d ch=%d)", inRate, outRate, ch)
			}
		}
		dst = r.Flush(dst[:0])
		totalOut += checkOut(dst, -1)
		want := int(int64(totalIn) * int64(outRate) / int64(inRate))
		if totalOut < want-2 || totalOut > want+3 {
			t.Fatalf("%d->%d: final totalIn=%d totalOut=%d want~%d", inRate, outRate, totalIn, totalOut, want)
		}

		if time.Since(t0) > 20*time.Millisecond {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			if ms.Alloc > 128<<20 {
				t.Fatalf("excessive heap alloc: %d MB (%d->%d ch=%d)", ms.Alloc>>20, inRate, outRate, ch)
			}
		}
	})
}
