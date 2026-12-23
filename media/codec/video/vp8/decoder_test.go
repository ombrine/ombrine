package vp8

import (
	"errors"
	"path/filepath"
	"testing"

	"browser/media"
	"browser/media/codec/video"
)

// testClips are the committed clips (see testdata/README).
var testClips = []string{"tiny-basic", "tiny-odd", "tiny-v1", "tiny-v3", "tiny-rt"}

func loadClip(t testing.TB, name string) ([]media.Sample, []string) {
	t.Helper()
	p := filepath.Join("testdata", name+".ivf")
	s, err := readSamples(p)
	if err != nil {
		t.Fatal(err)
	}
	want, err := readMD5File(p + ".md5")
	if err != nil {
		t.Fatal(err)
	}
	return s, want
}

func TestClips(t *testing.T) {
	for _, name := range testClips {
		for _, th := range []int{1, 2, 4} {
			_, want := loadClip(t, name)
			if _, err := checkVector(filepath.Join("testdata", name+".ivf"), want, th); err != nil {
				t.Errorf("%s threads=%d: %v", name, th, err)
			}
		}
	}
}

func TestRegistered(t *testing.T) {
	if !video.Supported(media.CodecVP8) {
		t.Fatal("vp8 not registered")
	}
	for s, want := range map[string]bool{
		"vp8": true, "vp8.0": true, "vp08.00.10.08": true, "vp08.03.10.08": true,
		"vp08.00.10.10": false,
	} {
		if got := video.SupportsCodecString(s); got != want {
			t.Errorf("SupportsCodecString(%q) = %v, want %v", s, got, want)
		}
	}
	d := video.NewWithOptions(media.CodecVP8, video.Options{Threads: 2})
	if _, ok := d.(video.Tunable); !ok {
		t.Error("decoder is not Tunable")
	}
	d.Close()
}

func TestNeedKeyFrame(t *testing.T) {
	s, _ := loadClip(t, "tiny-basic")
	d := New(video.Options{Threads: 1})
	defer d.Close()
	if _, err := d.Decode(s[1]); !errors.Is(err, video.ErrNeedKeyFrame) {
		t.Fatalf("inter frame first: err %v", err)
	}
	fr, err := d.Decode(s[0])
	if err != nil || len(fr) != 1 {
		t.Fatalf("key frame: %d frames, err %v", len(fr), err)
	}
	fr[0].Release()
	d.Flush()
	if _, err := d.Decode(s[1]); !errors.Is(err, video.ErrNeedKeyFrame) {
		t.Fatalf("inter frame after Flush: err %v", err)
	}
	// Zero-length samples decode nothing.
	if fr, err := d.Decode(media.Sample{}); fr != nil || err != nil {
		t.Fatalf("empty sample: %v %v", fr, err)
	}
}

func keyFrameHeader(w, h, hs, vs int) []byte {
	b := []byte{0x10, 0x00, 0x00, 0x9d, 0x01, 0x2a,
		byte(w), byte(w>>8) | byte(hs<<6), byte(h), byte(h>>8) | byte(vs<<6)}
	return append(b, make([]byte, 32)...)
}

func TestLimits(t *testing.T) {
	d := New(video.Options{Threads: 1, MaxWidth: 64, MaxHeight: 64})
	defer d.Close()
	if _, err := d.Decode(media.Sample{Data: keyFrameHeader(100, 20, 0, 0)}); !errors.Is(err, video.ErrTooLarge) {
		t.Errorf("100x20 with max 64: err %v", err)
	}
	if _, err := d.Decode(media.Sample{Data: keyFrameHeader(0, 20, 0, 0)}); !errors.Is(err, video.ErrCorrupt) {
		t.Errorf("0x20: err %v", err)
	}
	// A minimal (all-zero data) key frame decodes: the bool decoder reads
	// zeros past the end, as libvpx.
	fr, err := d.Decode(media.Sample{Data: keyFrameHeader(17, 9, 1, 3)})
	if err != nil || len(fr) != 1 {
		t.Fatalf("zero key frame: %d frames, err %v", len(fr), err)
	}
	f := fr[0]
	if f.Width != 17 || f.Height != 9 || f.DisplayWidth != 21 || f.DisplayHeight != 18 {
		t.Errorf("size %dx%d display %dx%d", f.Width, f.Height, f.DisplayWidth, f.DisplayHeight)
	}
	if f.Color.Matrix != media.MatrixBT601 || f.Color.FullRange || f.BitDepth != 8 || f.ChromaShiftX != 1 || f.ChromaShiftY != 1 {
		t.Errorf("format %+v", f)
	}
	f.Release()
}

// TestImmutable checks that returned frames are never written again
// while held, and that hidden frames produce no output.
func TestImmutable(t *testing.T) {
	for _, th := range []int{1, 3} {
		s, want := loadClip(t, "tiny-basic")
		d := New(video.Options{Threads: th})
		var held []*video.Frame
		for _, x := range s {
			fr, err := d.Decode(x)
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, fr...)
		}
		if len(held) != len(want) {
			t.Fatalf("%d frames, want %d", len(held), len(want))
		}
		if len(s) <= len(want) {
			t.Errorf("clip has no hidden frames (%d samples, %d shown)", len(s), len(want))
		}
		for i, f := range held {
			if got := frameMD5(f); got != want[i] {
				t.Errorf("threads=%d frame %d changed after later decodes", th, i)
			}
			f.Release()
			f.Release() // harmless
		}
		d.Close()
	}
}

// TestCorruptInputs truncates and damages every sample of the clips: no
// panic, and the decoder recovers at the next key frame.
func TestCorruptInputs(t *testing.T) {
	for _, name := range testClips {
		s, want := loadClip(t, name)
		for _, th := range []int{1, 2} {
			d := New(video.Options{Threads: th})
			for i, x := range s {
				for _, n := range []int{1, 2, 3, 9, 10, 11, len(x.Data) / 2, len(x.Data) - 1} {
					if n <= 0 || n >= len(x.Data) {
						continue
					}
					fr, _ := d.Decode(media.Sample{Data: x.Data[:n]})
					for _, f := range fr {
						f.Release()
					}
				}
				bad := append([]byte(nil), x.Data...)
				for j := 10; j < len(bad); j += 7 {
					bad[j] ^= byte(0x5a + i)
				}
				fr, _ := d.Decode(media.Sample{Data: bad})
				for _, f := range fr {
					f.Release()
				}
			}
			// The decoder is still usable: a fresh pass from the key frame
			// is bit-exact.
			d.Flush()
			n := 0
			for _, x := range s {
				fr, err := d.Decode(x)
				if err != nil {
					t.Fatalf("%s: after corruption: %v", name, err)
				}
				for _, f := range fr {
					if got := frameMD5(f); got != want[n] {
						t.Fatalf("%s threads=%d: frame %d mismatch after recovery", name, th, n)
					}
					n++
					f.Release()
				}
			}
			d.Close()
		}
	}
}
