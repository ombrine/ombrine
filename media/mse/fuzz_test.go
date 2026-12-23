package mse

import (
	"testing"
	"time"

	"browser/media"
	"browser/media/internal/fakemedia"
)

// FuzzCodedFrames drives the coded frame processing algorithm with
// arbitrary timestamps, flags and operations (timestampOffset, append
// windows, sequence mode, remove, abort, eviction) and checks the track
// buffer invariants and that readers terminate.
func FuzzCodedFrames(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15})
	f.Add([]byte{0, 10, 10, 1, 1, 0, 20, 10, 1, 0, 3, 5, 9, 4, 0, 0, 7, 0, 30, 8, 2})
	f.Add([]byte{6, 1, 0, 0, 50, 50, 1, 0, 0, 0, 5, 1, 2, 200, 0, 0, 100, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		sb := newSB(t)
		spec := fakemedia.Spec{Video: true, Audio: true, FPS: 10, Duration: time.Second}
		if err := sb.Append(fakemedia.Header(spec)); err != nil {
			t.Fatal(err)
		}
		sb.Quota = 1 << 16
		next := func() int {
			if len(data) == 0 {
				return 0
			}
			b := data[0]
			data = data[1:]
			return int(b)
		}
		for ops := 0; len(data) > 0 && ops < 256; ops++ {
			switch next() % 8 {
			case 0, 1, 2: // a few frames
				n := next()%8 + 1
				var smp []media.Sample
				for i := 0; i < n; i++ {
					track := 1 + next()%2
					pts := time.Duration(next()*20-1000) * time.Millisecond
					dts := pts - time.Duration(next()%4*33)*time.Millisecond
					smp = append(smp, media.Sample{Track: track, PTS: pts, DTS: dts,
						Duration: time.Duration(next()%60) * time.Millisecond, Key: next()%3 != 0, Data: make([]byte, next()%64+1)})
				}
				if err := sb.PrepareAppend(64 * n); err == nil {
					_ = sb.Append(fakemedia.EncodeSamples(smp))
				}
			case 3:
				sb.SetTimestampOffset(time.Duration(next()*50-5000) * time.Millisecond)
			case 4:
				sb.AppendWindowStart = time.Duration(next()*20) * time.Millisecond
				sb.AppendWindowEnd = sb.AppendWindowStart + time.Duration(next()*40+1)*time.Millisecond
				if next()%2 == 0 {
					sb.AppendWindowStart, sb.AppendWindowEnd = 0, Infinity
				}
			case 5:
				s := time.Duration(next()*20) * time.Millisecond
				sb.Remove(s, s+time.Duration(next()*20+1)*time.Millisecond)
			case 6:
				if next()%2 == 0 {
					sb.SetMode(ModeSequence)
				} else {
					sb.SetMode(ModeSegments)
				}
			case 7:
				sb.Abort()
				sb.SetEOS(next()%2 == 0)
			}
		}
		for _, tb := range sb.TrackBuffers() {
			tb.mu.Lock()
			for i := 1; i < len(tb.frames); i++ {
				if tb.frames[i].DTS < tb.frames[i-1].DTS {
					t.Fatalf("frames out of DTS order at %d", i)
				}
			}
			if tb.bytes < 0 {
				t.Fatalf("negative bytes %d", tb.bytes)
			}
			tb.mu.Unlock()
			rs := tb.Ranges()
			for i := range rs {
				if rs[i].End <= rs[i].Start || i > 0 && rs[i].Start <= rs[i-1].End {
					t.Fatalf("ranges not normalized: %v", rs)
				}
			}
			r := tb.NewReader()
			r.Seek(0)
			for i := 0; ; i++ {
				_, _, st := r.Next()
				if st != ReadOK {
					break
				}
				if i > 100000 {
					t.Fatal("reader does not terminate")
				}
			}
			r.Close()
		}
		_ = sb.Buffered(true)
	})
}
