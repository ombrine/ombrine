package webm

import (
	"io"
	"testing"
)

// benchFile: 60 s of 30 fps video (12 KB frames, 2 s clusters) + 50 fps
// Opus (160 B), about 22 MB.
func benchFile() []byte {
	tracks := M(idTracks, videoTrack(1, "V_VP9", 1280, 720), opusTrack(2))
	var cl [][]byte
	vf := make([]byte, 12000)
	af := make([]byte, 160)
	for c := 0; c < 30; c++ {
		kids := [][]byte{U(idTimestamp, uint64(c*2000))}
		for i := 0; i < 100; i++ {
			kids = append(kids, simpleBlock(2, int16(i*20), 0x80, af))
			if i%5 < 3 {
				f := 0
				if i == 0 {
					f = 0x80
				}
				kids = append(kids, simpleBlock(1, int16(i*20), byte(f), vf))
			}
		}
		cl = append(cl, M(idCluster, kids...))
	}
	return cat(ebmlHeader("webm"), M(idSegment, M(idInfo, U(idTimestampScale, 1000000)), tracks, cat(cl...)))
}

func BenchmarkDemux(b *testing.B) {
	file := benchFile()
	b.SetBytes(int64(len(file)))
	for i := 0; i < b.N; i++ {
		d, err := Open(newMem(file))
		if err != nil {
			b.Fatal(err)
		}
		for {
			if _, err := d.ReadSample(); err == io.EOF {
				break
			} else if err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkSegmentParser(b *testing.B) {
	file := benchFile()
	b.SetBytes(int64(len(file)))
	for i := 0; i < b.N; i++ {
		p := NewSegmentParser()
		c := &discardSink{}
		for off := 0; off < len(file); off += 64 << 10 {
			if err := p.Append(file[off:min(off+64<<10, len(file))], c); err != nil {
				b.Fatal(err)
			}
		}
	}
}
