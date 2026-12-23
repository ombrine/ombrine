package wav

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"runtime"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

type wavGen struct {
	b []byte
}

func (g *wavGen) u8() byte {
	if len(g.b) == 0 {
		return 0
	}
	v := g.b[0]
	g.b = g.b[1:]
	return v
}

func (g *wavGen) u16() uint16 { return uint16(g.u8())<<8 | uint16(g.u8()) }
func (g *wavGen) u32() uint32 { return uint32(g.u16())<<16 | uint32(g.u16()) }
func (g *wavGen) u64() uint64 { return uint64(g.u32())<<32 | uint64(g.u32()) }
func (g *wavGen) bytes(n int) []byte {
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

func buildStructuredWAV(raw []byte) []byte {
	g := &wavGen{b: raw}
	var out bytes.Buffer

	magic := []string{"RIFF", "RF64", "BW64"}[g.u8()%3]
	out.WriteString(magic)
	binary.Write(&out, binary.LittleEndian, uint32(0xffffffff))
	out.WriteString("WAVE")

	// Optional ds64 chunk with lying 64-bit data sizes
	if magic != "RIFF" || g.u8()&1 != 0 {
		var ds64 [28]byte
		binary.LittleEndian.PutUint64(ds64[0:8], g.u64())
		dataSz := g.u64()
		if g.u8()&3 == 0 {
			dataSz = (1 << 61) + uint64(g.u16()) // test Duration overflow!
		}
		binary.LittleEndian.PutUint64(ds64[8:16], dataSz)
		binary.LittleEndian.PutUint64(ds64[16:24], g.u64())
		out.WriteString("ds64")
		binary.Write(&out, binary.LittleEndian, uint32(len(ds64)))
		out.Write(ds64[:])
	}

	// Extra chunks before fmt/data (including odd-length chunks)
	nExtra := int(g.u8() % 4)
	for i := 0; i < nExtra; i++ {
		sz := int(g.u8() % 17)
		out.WriteString("JUNK")
		binary.Write(&out, binary.LittleEndian, uint32(sz))
		out.Write(g.bytes(sz))
		if sz&1 != 0 {
			out.WriteByte(0)
		}
	}

	// fmt chunk
	ch := 1 + int(g.u8()%8)
	rates := []int{1, 8000, 16000, 44100, 48000, 192000, 384000}
	rate := rates[int(g.u8())%len(rates)]
	tagMode := g.u8() % 5
	var fc chunk
	switch tagMode {
	case 0: // PCM
		bits := []int{8, 16, 24, 32}[g.u8()%4]
		fc = fmtChunk(tagPCM, ch, rate, ch*(bits/8), bits)
	case 1: // IEEE float
		bits := []int{32, 64}[g.u8()%2]
		fc = fmtChunk(tagIEEEFloat, ch, rate, ch*(bits/8), bits)
	case 2: // A-law
		fc = fmtChunk(tagALaw, ch, rate, ch, 8)
	case 3: // mu-law
		fc = fmtChunk(tagMuLaw, ch, rate, ch, 8)
	default: // WAVE_FORMAT_EXTENSIBLE
		sub := []int{tagPCM, tagIEEEFloat}[g.u8()%2]
		bits := 16
		if sub == tagIEEEFloat {
			bits = 32
		}
		fc = extFmt(sub, ch, rate, ch*(bits/8), bits, uint32(audio.DefaultLayout(ch)))
	}
	out.WriteString(fc.id)
	binary.Write(&out, binary.LittleEndian, uint32(len(fc.body)))
	out.Write(fc.body)
	if len(fc.body)&1 != 0 {
		out.WriteByte(0)
	}

	// data chunk (may lie about size: 0, 0xFFFFFFFF, huge uint32, or actual)
	payload := g.bytes(int(g.u16()%512) + 8)
	declSz := uint32(len(payload))
	switch g.u8() % 4 {
	case 1:
		declSz = 0
	case 2:
		declSz = 0xFFFFFFFF
	case 3:
		declSz = g.u32()
	}
	out.WriteString("data")
	binary.Write(&out, binary.LittleEndian, declSz)
	out.Write(payload)
	return out.Bytes()
}

// FuzzDeepStructured exercises WAV/RF64/BW64 with lying 32/64-bit sizes,
// WAVE_FORMAT_EXTENSIBLE, extreme sample rates, and strict invariants:
// demuxed sample bytes <= input size, non-negative Duration/PTS, memory bounds.
func FuzzDeepStructured(f *testing.F) {
	f.Add([]byte{0, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2, 0})
	f.Add(append([]byte{1}, riff("RIFF", fmtChunk(1, 2, 8000, 4, 16), chunk{"data", make([]byte, 64)})...))
	f.Add(append([]byte{1}, riff("RF64", chunk{"ds64", make([]byte, 28)}, fmtChunk(7, 1, 8000, 1, 8), chunk{"data", make([]byte, 16)})...))

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) == 0 || len(raw) > 512<<10 {
			return
		}
		var data []byte
		if raw[0]&3 == 1 {
			data = raw[1:]
		} else {
			data = buildStructuredWAV(raw[1:])
		}
		if len(data) == 0 || len(data) > 2<<20 {
			return
		}

		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("wav FuzzDeepStructured hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)
		start := time.Now()

		d, err := Open(newSrc(data))
		if err != nil {
			runtime.ReadMemStats(&msAfter)
			limit := uint64(4<<20) + 64*uint64(max(len(data), 1))
			if delta := msAfter.TotalAlloc - msBefore.TotalAlloc; delta > limit {
				t.Fatalf("memory amplification in Open error: %d bytes for %d input", delta, len(data))
			}
			return
		}
		if dur := d.Duration(); dur < 0 {
			t.Fatalf("negative Duration %v (dataSize=%d rate=%d align=%d)", dur, d.dataSize, d.rate, d.blockAlign)
		}
		if tr := d.Tracks(); len(tr) != 1 || tr[0].Duration < 0 {
			t.Fatalf("bad track: %+v", tr)
		}

		var totalBytes int64
		for i := 0; ; i++ {
			if i&63 == 63 && time.Since(start) > 3*time.Second {
				t.Fatalf("ReadSample too slow (%v)", time.Since(start))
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
				t.Fatalf("negative sample timing: PTS=%v Dur=%v", s.PTS, s.Duration)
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
			if err := d.Seek(target); err != nil {
				t.Fatalf("Seek(%v): %v", target, err)
			}
			_, _ = d.ReadSample()
		}

		runtime.ReadMemStats(&msAfter)
		limit := uint64(4<<20) + 64*uint64(max(len(data), 1))
		if delta := msAfter.TotalAlloc - msBefore.TotalAlloc; delta > limit {
			t.Fatalf("memory amplification: %d bytes for %d input (limit %d)", delta, len(data), limit)
		}
	})
}
