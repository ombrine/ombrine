package ogg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio/vorbis"
)

// decodeAll decodes the Vorbis track of samples into a PCM timeline:
// frame index (PTS * rate) -> interleaved samples.
func decodeTimeline(t *testing.T, tr media.Track, samples []media.Sample) (map[int64][]float32, []float32) {
	dec := vorbis.NewDecoder()
	if err := dec.Configure(tr.Config, tr.SampleRate, tr.Channels); err != nil {
		t.Fatal(err)
	}
	bufs := map[int64][]float32{}
	var all []float32
	for _, s := range samples {
		if s.Track != tr.ID {
			continue
		}
		b, err := dec.Decode(s)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if b == nil {
			continue
		}
		bufs[toUnits(b.PTS, tr.SampleRate)] = append([]float32(nil), b.Data...)
		all = append(all, b.Data...)
	}
	return bufs, all
}

func checkSeek(t *testing.T, name string, data []byte) {
	d, err := Open(newMem(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := d.Tracks()[0]
	full := readAll(t, d)
	byPTS := map[time.Duration][]byte{}
	for _, s := range full {
		if s.Track == tr.ID {
			byPTS[s.PTS] = s.Data
		}
	}
	var timeline map[int64][]float32
	if tr.Codec == media.CodecVorbis {
		timeline, _ = decodeTimeline(t, tr, full)
	}
	dur := d.Duration()
	if dur <= 0 {
		t.Fatalf("%s: no duration", name)
	}
	for _, frac := range []float64{0, 0.13, 0.5, 0.77, 0.999, 1.5} {
		target := time.Duration(float64(dur) * frac)
		if err := d.Seek(target); err != nil {
			t.Fatalf("%s: seek %v: %v", name, target, err)
		}
		var got []media.Sample
		for len(got) < 400 {
			s, err := d.ReadSample()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("%s: read after seek: %v", name, err)
			}
			if s.Track == tr.ID {
				got = append(got, s)
			}
		}
		if len(got) == 0 {
			if frac < 1 {
				t.Errorf("%s: nothing after seek to %v", name, target)
			}
			continue
		}
		first := got[0]
		limit := target
		if limit > dur {
			limit = dur
		}
		if first.PTS > limit {
			t.Errorf("%s: seek %v: first sample at %v", name, target, first.PTS)
		}
		if limit-first.PTS > 2500*time.Millisecond {
			t.Errorf("%s: seek %v: first sample at %v, too early", name, target, first.PTS)
		}
		for i, s := range got {
			w, ok := byPTS[s.PTS]
			if i == 0 && tr.Codec == media.CodecVorbis {
				ok, w = true, s.Data // first Vorbis packet's PTS depends on the previous block
			}
			if !ok || !bytes.Equal(w, s.Data) {
				t.Fatalf("%s: seek %v: sample %d at %v not in the full read", name, target, i, s.PTS)
			}
		}
		if timeline != nil {
			bufs, _ := decodeTimeline(t, tr, got)
			if len(bufs) == 0 && len(got) > 2 {
				t.Errorf("%s: no audio after seek", name)
			}
			for pts, pcm := range bufs {
				ref, ok := timeline[pts]
				if !ok {
					t.Fatalf("%s: seek %v: output at frame %d not in the full decode", name, target, pts)
				}
				for i := range pcm {
					if pcm[i] != ref[i] {
						t.Fatalf("%s: seek %v: output at frame %d differs", name, target, pts)
					}
				}
			}
		}
	}
}

func TestSeekTestdata(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.ogg")
	files = append(files, "../../codec/audio/vorbis/testdata/st44q5.ogg")
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		checkSeek(t, f, data)
	}
}

func TestSeekVectors(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "ogg", "*.og[gv]"))
	v, _ := filepath.Glob(filepath.Join(dir, "vorbis", "*.ogg"))
	files = append(files, v...)
	sort.Strings(files)
	for _, f := range files {
		if strings.Contains(f, "chain") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		checkSeek(t, filepath.Base(f), data)
	}
}

func readF32(path string) ([]float32, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f := make([]float32, len(b)/4)
	for i := range f {
		f[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return f, nil
}

// TestDecodeVectors demuxes and decodes $BROWSERGO_AUDIO_VECTORS/vorbis*/
// X.ogg and compares with FFmpeg's decode X.ref.f32 (end trimming via
// DiscardPadding included).
func TestDecodeVectors(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "vorbis*", "*.ogg"))
	sort.Strings(files)
	for _, f := range files {
		want, err := readF32(strings.TrimSuffix(f, ".ogg") + ".ref.f32")
		if err != nil {
			continue
		}
		data, _ := os.ReadFile(f)
		d, err := Open(newMem(data))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		tr := d.Tracks()[0]
		_, got := decodeTimeline(t, tr, readAll(t, d))
		n := min(len(got), len(want))
		maxErr := 0.0
		for i := 0; i < n; i++ {
			maxErr = math.Max(maxErr, math.Abs(float64(got[i])-float64(want[i])))
		}
		t.Logf("%s: %d samples (ref %d), max err %.3g", filepath.Base(f), len(got), len(want), maxErr)
		fate := strings.Contains(f, "vorbis-fate")
		if (!fate && len(got) != len(want)) || maxErr > 1e-5 {
			t.Errorf("%s: %d samples (want %d), max err %g", filepath.Base(f), len(got), len(want), maxErr)
		}
	}
}
