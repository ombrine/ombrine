package mp4

import (
	"io"
	"os"
	"testing"
)

// benchFile returns $MP4_BENCH_DIR/name, or a testdata clip.
func benchFile(b *testing.B, name, fallback string) []byte {
	if dir := os.Getenv("MP4_BENCH_DIR"); dir != "" {
		if data, err := os.ReadFile(dir + "/" + name); err == nil {
			return data
		}
	}
	return readTestdata(b, fallback)
}

// BenchmarkOpen: moov parsing + sample table expansion.
func BenchmarkOpen(b *testing.B) {
	data := benchFile(b, "long.mp4", "h264_aac_moovend.mp4")
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := Open(newMem(data)); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDemux: Open + read every sample.
func BenchmarkDemux(b *testing.B) {
	for _, c := range []struct{ name, file, fallback string }{
		{"progressive", "long.mp4", "h264_aac_moovend.mp4"},
		{"fragmented", "long_frag.mp4", "frag_sidx.mp4"},
	} {
		b.Run(c.name, func(b *testing.B) {
			data := benchFile(b, c.file, c.fallback)
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				d, err := Open(newMem(data))
				if err != nil {
					b.Fatal(err)
				}
				n := 0
				for {
					_, err := d.ReadSample()
					if err == io.EOF {
						break
					}
					if err != nil {
						b.Fatal(err)
					}
					n++
				}
				b.ReportMetric(float64(n), "samples/op")
			}
		})
	}
}

// BenchmarkSegmentParser: MSE append of a fragmented file in 64 KiB chunks.
func BenchmarkSegmentParser(b *testing.B) {
	data := benchFile(b, "long_frag.mp4", "frag_sidx.mp4")
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		p := NewSegmentParser()
		s := &fuzzSink{}
		for off := 0; off < len(data); off += 64 << 10 {
			if err := p.Append(data[off:min(len(data), off+64<<10)], s); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(len(s.samples)), "samples/op")
	}
}
