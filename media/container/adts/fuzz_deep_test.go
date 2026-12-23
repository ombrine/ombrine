package adts

import (
	"bytes"
	"errors"
	"io"
	"math"
	"runtime"
	"testing"
	"time"

	"browser/media"
)

type adtsGen struct {
	b []byte
}

func (g *adtsGen) u8() byte {
	if len(g.b) == 0 {
		return 0
	}
	v := g.b[0]
	g.b = g.b[1:]
	return v
}

func (g *adtsGen) bytes(n int) []byte {
	if n <= 0 {
		return nil
	}
	if len(g.b) < n {
		out := make([]byte, n)
		copy(out, g.b)
		g.b = nil
		return out
	}
	out := g.b[:n]
	g.b = g.b[n:]
	return out
}

func mkADTSFrame(mpeg2 bool, profile, srIdx, chCfg, rawBlocks int, payload []byte, withCRC bool) []byte {
	hdrLen := 7
	if withCRC {
		hdrLen = 9
	}
	fl := hdrLen + len(payload)
	if fl > maxFrameLen {
		fl = maxFrameLen
		payload = payload[:fl-hdrLen]
	}
	h := make([]byte, fl)
	h[0] = 0xFF
	b1 := byte(0xF0)
	if mpeg2 {
		b1 |= 0x08
	}
	if !withCRC {
		b1 |= 0x01
	}
	h[1] = b1
	h[2] = byte((profile&3)<<6) | byte((srIdx&15)<<2) | byte((chCfg>>2)&1)
	h[3] = byte((chCfg&3)<<6) | byte((fl>>11)&3)
	h[4] = byte(fl >> 3)
	h[5] = byte((fl&7)<<5) | 0x1f
	h[6] = byte(0xfc | (rawBlocks & 3))
	copy(h[hdrLen:], payload)
	return h
}

func buildStructuredADTS(raw []byte) []byte {
	g := &adtsGen{b: raw}
	var out bytes.Buffer

	// Optional stacked ID3v2 tags (including footer flag and huge lying sizes)
	nID3 := int(g.u8() % 4)
	for i := 0; i < nID3; i++ {
		flags := byte(0)
		if g.u8()&1 != 0 {
			flags = 0x10 // footer
		}
		sz := int(g.u8() % 32)
		if g.u8()&0x1f == 0x1f {
			// huge lying ID3v2 size (syncsafe 28-bit)
			out.Write([]byte{'I', 'D', '3', 4, 0, flags, 0x7f, 0x7f, 0x7f, 0x7f})
		} else {
			out.Write([]byte{'I', 'D', '3', 4, 0, flags, 0, 0, 0, byte(sz)})
			out.Write(g.bytes(sz))
			if flags&0x10 != 0 {
				out.Write(make([]byte, 10))
			}
		}
	}

	nSegs := 1 + int(g.u8()%3)
	for s := 0; s < nSegs; s++ {
		mpeg2 := g.u8()&1 != 0
		profile := int(g.u8() % 4)
		srIdx := int(g.u8() % 13)
		chCfg := int(g.u8() % 8)
		nFrames := 1 + int(g.u8()%8)
		for i := 0; i < nFrames; i++ {
			rb := int(g.u8() % 4)
			withCRC := g.u8()&1 != 0
			pl := g.bytes(1 + int(g.u8()%32))
			out.Write(mkADTSFrame(mpeg2, profile, srIdx, chCfg, rb, pl, withCRC))
			if g.u8()&7 == 0 {
				// garbage between frames
				out.Write(g.bytes(int(g.u8() % 16)))
			}
		}
	}
	return out.Bytes()
}

type deepADTSSink struct {
	inits      int
	sampleCnt  int
	totalBytes int64
}

func (s *deepADTSSink) InitSegment(t []media.Track, d time.Duration) error {
	s.inits++
	return nil
}

func (s *deepADTSSink) Samples(smp []media.Sample) error {
	for _, x := range smp {
		s.sampleCnt++
		s.totalBytes += int64(len(x.Data))
	}
	return nil
}

// FuzzDeepStructured exercises both ADTS Demuxer and MSE SegmentParser with
// structure-aware ADTS/ID3v2 streams and testdata seeds, verifying sample-byte
// bounds, memory bounds, non-negative durations, and whole vs chunked parity.
func FuzzDeepStructured(f *testing.F) {
	f.Add([]byte{0, 13, 1, 0, 4, 2, 1, 3, 2, 5, 0, 1, 2, 3, 4, 5})
	for _, n := range []string{"sine_44k_st.aac", "sine_8k_mono.aac", "sine_48k_51.aac"} {
		b := testdata(f, n)
		f.Add(append([]byte{1, 29}, b[:min(len(b), 4096)]...))
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) < 2 || len(raw) > 512<<10 {
			return
		}
		chunkSeed := raw[1]
		var data []byte
		if raw[0]&3 == 1 {
			data = raw[2:]
		} else {
			data = buildStructuredADTS(raw[2:])
		}
		if len(data) == 0 || len(data) > 2<<20 {
			return
		}

		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("adts FuzzDeepStructured hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)
		start := time.Now()

		// 1) Progressive Demuxer
		if d, err := Open(newSrc(data)); err == nil {
			if dur := d.Duration(); dur < 0 {
				t.Fatalf("negative Duration %v", dur)
			}
			var totalBytes int64
			for i := 0; ; i++ {
				if i&63 == 63 && time.Since(start) > 3*time.Second {
					t.Fatalf("Demuxer ReadSample too slow (%v)", time.Since(start))
				}
				s, err := d.ReadSample()
				if err == io.EOF {
					break
				}
				if errors.Is(err, media.ErrNeedMore) {
					t.Fatalf("ErrNeedMore on complete source")
				}
				if err != nil {
					break
				}
				if s.PTS < 0 || s.Duration < 0 {
					t.Fatalf("negative timing: PTS=%v Dur=%v", s.PTS, s.Duration)
				}
				totalBytes += int64(len(s.Data))
				if totalBytes > int64(len(data)) {
					t.Fatalf("demuxed bytes (%d) exceed input size (%d)", totalBytes, len(data))
				}
				if i > len(data)+1024 {
					t.Fatalf("unbounded sample count %d", i)
				}
			}
			for _, target := range []time.Duration{-time.Second, 0, time.Second, d.Duration() / 2, math.MaxInt64 / 2} {
				if d.Seek(target) == nil {
					_, _ = d.ReadSample()
				}
			}
		}

		// 2) MSE SegmentParser (whole vs chunked)
		whole := &deepADTSSink{}
		pw := NewSegmentParser()
		errW := pw.Append(data, whole)
		if whole.totalBytes > int64(len(data)) {
			t.Fatalf("MSE demuxed bytes (%d) exceed input size (%d)", whole.totalBytes, len(data))
		}

		chunked := &deepADTSSink{}
		pc := NewSegmentParser()
		var errC error
		step := 1 + int(chunkSeed%63)
		for off := 0; off < len(data) && errC == nil; off += step {
			end := min(len(data), off+step)
			errC = pc.Append(data[off:end], chunked)
		}
		if (errW == nil) != (errC == nil) {
			t.Fatalf("SegmentParser whole err %v != chunked err %v", errW, errC)
		}
		if errW == nil && (whole.inits != chunked.inits || whole.sampleCnt != chunked.sampleCnt || whole.totalBytes != chunked.totalBytes) {
			t.Fatalf("SegmentParser mismatch: whole=%+v chunked=%+v", whole, chunked)
		}
		pc.Reset()
		_ = pc.Append(data[:min(len(data), 64)], &deepADTSSink{})

		runtime.ReadMemStats(&msAfter)
		limit := uint64(4<<20) + 64*uint64(max(len(data), 1))
		if delta := msAfter.TotalAlloc - msBefore.TotalAlloc; delta > limit {
			t.Fatalf("memory amplification: %d bytes for %d input (limit %d)", delta, len(data), limit)
		}
	})
}
