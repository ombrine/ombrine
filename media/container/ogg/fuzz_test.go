package ogg

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/media"
)

// FuzzDemux opens arbitrary bytes as Ogg (complete and partially
// received), reads every sample, seeks and reads again.
func FuzzDemux(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.ogg")
	var all [][]byte
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			f.Fatal(err)
		}
		all = append(all, b)
		f.Add(b, uint16(20000), uint16(0))
	}
	// Chained: two links back to back.
	if len(all) >= 2 {
		f.Add(append(append([]byte(nil), all[len(all)-1]...), all[0]...), uint16(50000), uint16(3000))
	}
	f.Fuzz(func(t *testing.T, data []byte, seek uint16, cut uint16) {
		for _, avail := range []int{len(data), len(data) * int(cut) / 65536} {
			m := &memSource{b: data, avail: avail}
			d, err := Open(m)
			if err != nil {
				continue
			}
			tr := d.Tracks()
			if len(tr) == 0 {
				t.Fatal("no tracks")
			}
			n := drain(t, d, len(data))
			dur := d.Duration()
			target := time.Duration(seek) * time.Millisecond / 4
			if dur > 0 {
				target = time.Duration(int64(dur) / 65536 * int64(seek))
			}
			if err := d.Seek(target); err != nil {
				t.Fatalf("seek: %v", err)
			}
			if m2 := drain(t, d, len(data)); m2 > n+len(data) {
				t.Fatalf("seek read %d samples, full read %d", m2, n)
			}
			d.Seek(0)
			drain(t, d, len(data))
		}
	})
}

// drain reads samples until EOF/ErrNeedMore; the count is bounded by the
// input size (every sample consumes at least a lacing byte, plus in-band
// headers of chained links).
func drain(t *testing.T, d *Demuxer, size int) int {
	n := 0
	for {
		s, err := d.ReadSample()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, media.ErrNeedMore) {
				t.Fatalf("read: %v", err)
			}
			return n
		}
		if s.DiscardPadding < 0 || s.Duration < 0 {
			t.Fatalf("negative duration/padding: %+v", s)
		}
		n++
		if n > 4*size+16 {
			t.Fatalf("%d samples from %d bytes", n, size)
		}
	}
}
