package vp9

import (
	"errors"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
)

var testClips = []string{"tiny-420", "tiny-lossless", "tiny-444", "tiny-10bit", "tiny-422-12bit", "tiny-tiles"}

// TestTestdata decodes the committed clips with several thread counts and
// compares the per-frame MD5s with libvpx's.
func TestTestdata(t *testing.T) {
	for _, name := range testClips {
		path := filepath.Join("testdata", name+".ivf")
		want, err := readMD5File(path + ".md5")
		if err != nil {
			t.Fatal(err)
		}
		for _, th := range []int{1, 3} {
			if _, err := checkVector(path, want, th); err != nil {
				t.Errorf("%s threads=%d: %v", name, th, err)
			}
		}
	}
}

func TestRegistered(t *testing.T) {
	d := video.NewWithOptions(media.CodecVP9, video.Options{Threads: 2})
	if d == nil {
		t.Fatal("vp9 not registered")
	}
	if _, ok := d.(*Decoder); !ok {
		t.Fatalf("registered decoder is %T", d)
	}
	d.Close()
}

// TestNeedKeyFrame checks that inter frames before a key frame (and after
// Flush) are rejected with ErrNeedKeyFrame and that the decoder recovers.
func TestNeedKeyFrame(t *testing.T) {
	samples, err := readSamples(filepath.Join("testdata", "tiny-420.ivf"))
	if err != nil {
		t.Fatal(err)
	}
	d := New(video.Options{Threads: 2})
	defer d.Close()
	if _, err := d.Decode(samples[1]); !errors.Is(err, video.ErrNeedKeyFrame) {
		t.Fatalf("inter frame first: err %v, want ErrNeedKeyFrame", err)
	}
	fr, err := d.Decode(samples[0])
	if err != nil || len(fr) != 1 {
		t.Fatalf("key frame: %d frames, err %v", len(fr), err)
	}
	fr[0].Release()
	d.Flush()
	if _, err := d.Decode(samples[1]); !errors.Is(err, video.ErrNeedKeyFrame) {
		t.Fatalf("after Flush: err %v, want ErrNeedKeyFrame", err)
	}
}

// TestFrameImmutable checks that a returned frame keeps its content while
// later frames are decoded (buffers are recycled only after Release).
func TestFrameImmutable(t *testing.T) {
	samples, err := readSamples(filepath.Join("testdata", "tiny-420.ivf"))
	if err != nil {
		t.Fatal(err)
	}
	d := New(video.Options{Threads: 1})
	defer d.Close()
	var kept []*video.Frame
	var sums []string
	for _, s := range samples {
		fr, err := d.Decode(s)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fr {
			kept = append(kept, f)
			sums = append(sums, frameMD5(f))
		}
	}
	for i, f := range kept {
		if got := frameMD5(f); got != sums[i] {
			t.Errorf("frame %d changed after later decodes", i)
		}
		f.Release()
		f.Release() // double release must be harmless
	}
}

// TestCorruptInputs feeds truncated and bit-flipped samples: errors are
// fine, panics and hangs are not, and the decoder must stay usable.
func TestCorruptInputs(t *testing.T) {
	for _, name := range testClips {
		samples, err := readSamples(filepath.Join("testdata", name+".ivf"))
		if err != nil {
			t.Fatal(err)
		}
		d := New(video.Options{Threads: 2})
		for i, s := range samples {
			for _, cut := range []int{1, 2, 7, len(s.Data) / 2, len(s.Data) - 1} {
				if cut <= 0 || cut >= len(s.Data) {
					continue
				}
				decodeDiscard(d, s.Data[:cut])
			}
			b := append([]byte(nil), s.Data...)
			for k := 0; k < len(b); k += 7 {
				b[k] ^= byte(0x5a + i)
			}
			decodeDiscard(d, b)
			decodeDiscard(d, s.Data)
		}
		d.Close()
	}
}

func decodeDiscard(d *Decoder, data []byte) {
	fr, _ := d.Decode(media.Sample{Data: data})
	for _, f := range fr {
		f.Release()
	}
}

// TestNoGoroutineLeak checks that Close stops the workers and that an
// unclosed, unreachable decoder's workers are stopped by its cleanup.
func TestNoGoroutineLeak(t *testing.T) {
	samples, err := readSamples(filepath.Join("testdata", "tiny-tiles.ivf"))
	if err != nil {
		t.Fatal(err)
	}
	base := runtime.NumGoroutine()
	run := func(close bool) {
		d := New(video.Options{Threads: 6})
		for _, s := range samples {
			fr, _ := d.Decode(s)
			for _, f := range fr {
				f.Release()
			}
		}
		if close {
			d.Close()
		}
	}
	run(true)
	run(false)
	for i := 0; i < 50 && runtime.NumGoroutine() > base; i++ {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > base {
		t.Fatalf("%d goroutines left, started with %d", n, base)
	}
}

// TestFramesPerSampleCap: a sample without superframe index holding a key
// frame followed by many 1-byte show_existing_frame headers decodes at
// most maxFramesPerSample frames.
func TestFramesPerSampleCap(t *testing.T) {
	samples, err := readSamples(filepath.Join("testdata", "tiny-lossless.ivf"))
	if err != nil {
		t.Fatal(err)
	}
	data := append([]byte(nil), samples[0].Data...)
	for i := 0; i < 50; i++ {
		data = append(data, 0x88) // show_existing_frame of slot 0
	}
	d := New(video.Options{Threads: 1})
	defer d.Close()
	fr, err := d.Decode(media.Sample{Data: data})
	for _, f := range fr {
		f.Release()
	}
	if len(fr) != maxFramesPerSample || err == nil {
		t.Fatalf("got %d frames, err %v; want %d frames and an error", len(fr), err, maxFramesPerSample)
	}
}

func TestColorInfo(t *testing.T) {
	if c := colorInfo(csUnknown, 0); c.Matrix != media.MatrixUnspecified || c.Primaries != 2 || c.Transfer != 2 {
		t.Errorf("unknown: %+v", c)
	}
	if c := colorInfo(csSRGB, 1); c.Matrix != media.MatrixIdentity || !c.FullRange {
		t.Errorf("rgb: %+v", c)
	}
	cont := media.ColorInfo{Matrix: media.MatrixBT709, Primaries: 9, Transfer: 16}
	c := mergeContainerColor(colorInfo(csUnknown, 0), cont, csUnknown)
	if c.Matrix != media.MatrixBT709 || c.Primaries != 9 || c.Transfer != 16 || c.FullRange {
		t.Errorf("unknown+container: %+v", c)
	}
	c = mergeContainerColor(colorInfo(csBT2020, 0), cont, csBT2020)
	if c.Matrix != media.MatrixBT2020NCL || c.Transfer != 16 {
		t.Errorf("bt2020+container: %+v", c)
	}
	var _ video.ContainerColorSetter = (*Decoder)(nil)
}
