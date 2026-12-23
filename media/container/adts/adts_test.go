package adts

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio/aac"
)

type memSource struct {
	data  []byte
	avail int
}

func newSrc(b []byte) *memSource { return &memSource{data: b, avail: len(b)} }

func (m *memSource) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	lim := int64(m.avail)
	if off >= lim {
		if m.avail < len(m.data) {
			return 0, media.ErrNeedMore
		}
		return 0, io.EOF
	}
	n := copy(p, m.data[off:lim])
	if n < len(p) {
		if m.avail < len(m.data) {
			return n, media.ErrNeedMore
		}
		return n, io.EOF
	}
	return n, nil
}

func (m *memSource) Size() (int64, bool) { return int64(m.avail), m.avail == len(m.data) }

func testdata(t testing.TB, name string) []byte {
	b, err := os.ReadFile(filepath.Join("..", "..", "codec", "audio", "aac", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func id3v2(size int) []byte {
	b := []byte{'I', 'D', '3', 4, 0, 0, byte(size >> 21 & 0x7f), byte(size >> 14 & 0x7f), byte(size >> 7 & 0x7f), byte(size & 0x7f)}
	return append(b, make([]byte, size)...)
}

func readAll(t testing.TB, d *Demuxer) []media.Sample {
	t.Helper()
	var out []media.Sample
	for i := 0; i < 1<<20; i++ {
		s, err := d.ReadSample()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	t.Fatal("no EOF")
	return nil
}

// countFrames counts the ADTS frames of a file.
func countFrames(b []byte) int {
	n := 0
	for len(b) >= 7 {
		var h aac.ADTSHeader
		if h.Parse(b) != nil || h.FrameLength > len(b) {
			b = b[1:]
			continue
		}
		n++
		b = b[h.FrameLength:]
	}
	return n
}

func TestDemux(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rate, ch int
	}{
		{"sine_44k_st.aac", 44100, 2},
		{"sine_8k_mono.aac", 8000, 1},
		{"sine_48k_51.aac", 48000, 6},
		{"sine_48k_3ch_pce.aac", 48000, 0},
	} {
		data := testdata(t, tc.name)
		if !Sniff(data[:min(len(data), 512)]) {
			t.Errorf("%s: not sniffed", tc.name)
		}
		d, err := Open(newSrc(data))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		tr := d.Tracks()[0]
		if tr.Codec != media.CodecAAC || tr.CodecString != "mp4a.40.2" || tr.SampleRate != tc.rate ||
			tr.Channels != tc.ch || len(tr.Config) != 2 {
			t.Errorf("%s: track %+v", tc.name, tr)
		}
		ss := readAll(t, d)
		if want := countFrames(data); len(ss) != want {
			t.Errorf("%s: %d samples, want %d", tc.name, len(ss), want)
		}
		for i, s := range ss {
			want := time.Duration(int64(i) * 1024 * int64(time.Second) / int64(tc.rate))
			if s.PTS != want || !s.Key || len(s.Data) < 7 {
				t.Fatalf("%s: sample %d PTS %v want %v", tc.name, i, s.PTS, want)
			}
		}
		dur := time.Duration(len(ss)) * 1024 * time.Second / time.Duration(tc.rate)
		if got := d.Duration(); got < dur*8/10 || got > dur*12/10 {
			t.Errorf("%s: duration %v, want about %v", tc.name, got, dur)
		}
		// The decoder accepts the demuxed samples with the track config.
		dec := aac.NewDecoder()
		if err := dec.Configure(tr.Config, tr.SampleRate, tr.Channels); err != nil {
			t.Fatal(err)
		}
		for _, s := range ss {
			if _, err := dec.Decode(s); err != nil {
				t.Fatalf("%s: decode: %v", tc.name, err)
			}
		}
	}
}

func TestGarbageAndTags(t *testing.T) {
	data := testdata(t, "sine_44k_st.aac")
	n := countFrames(data)
	var b []byte
	b = append(b, id3v2(300)...)
	b = append(b, []byte("garbage\xff\xf1junk")...)
	b = append(b, data[:len(data)/2]...)
	b = append(b, bytes.Repeat([]byte{0xff, 0xf1, 0x00}, 50)...)
	b = append(b, id3v2(20)...)
	b = append(b, data[len(data)/2:]...)
	b = append(b, []byte("TAG")...)
	b = append(b, make([]byte, 125)...)
	if !Sniff(b) {
		t.Error("not sniffed after ID3")
	}
	d, err := Open(newSrc(b))
	if err != nil {
		t.Fatal(err)
	}
	ss := readAll(t, d)
	// The frame cut in the middle is lost, plus at most the next one.
	if len(ss) < n-2 || len(ss) > n {
		t.Errorf("%d samples, want about %d", len(ss), n)
	}
}

func TestSeek(t *testing.T) {
	data := testdata(t, "sine_44k_st.aac")
	d, err := Open(newSrc(data))
	if err != nil {
		t.Fatal(err)
	}
	all := readAll(t, d)
	for _, ts := range []time.Duration{0, 100 * time.Millisecond, 250 * time.Millisecond, 10 * time.Second} {
		if err := d.Seek(ts); err != nil {
			t.Fatal(err)
		}
		s, err := d.ReadSample()
		if ts >= time.Second {
			if err != io.EOF && (err != nil || s.PTS < all[len(all)-8].PTS) {
				t.Errorf("seek past end: %v %v", s.PTS, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if diff := s.PTS - ts; diff < -60*time.Millisecond || diff > 60*time.Millisecond {
			t.Errorf("seek %v: got PTS %v", ts, s.PTS)
		}
		// The sample's bytes are a real frame.
		found := false
		for _, a := range all {
			if bytes.Equal(a.Data, s.Data) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("seek %v: sample is not a frame", ts)
		}
	}
}

func TestProgressive(t *testing.T) {
	data := append(id3v2(500), testdata(t, "sine_48k_51.aac")...)
	src := &memSource{data: data, avail: 5}
	var d *Demuxer
	var err error
	for {
		if d, err = Open(src); err != media.ErrNeedMore {
			break
		}
		src.avail = min(len(data), src.avail+97)
	}
	if err != nil {
		t.Fatal(err)
	}
	if d.Duration() != 0 && src.avail < len(data) {
		t.Error("duration known before the source is complete")
	}
	n := 0
	for {
		_, err := d.ReadSample()
		if err == media.ErrNeedMore {
			if src.avail == len(data) {
				t.Fatal("ErrNeedMore with complete source")
			}
			src.avail = min(len(data), src.avail+333)
			continue
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		n++
	}
	ref, _ := Open(newSrc(data))
	if want := len(readAll(t, ref)); n != want {
		t.Errorf("progressive: %d samples, want %d", n, want)
	}
}

func TestErrors(t *testing.T) {
	mp3 := []byte{0xFF, 0xFB, 0x90, 0x64}
	mp3 = append(mp3, make([]byte, 413)...)
	mp3 = append(mp3, mp3...)
	mp3 = append(mp3, mp3...)
	for name, f := range map[string][]byte{
		"empty":       {},
		"text":        bytes.Repeat([]byte("hello world "), 1000),
		"lone header": {0xFF, 0xF1, 0x50, 0x80, 0x01, 0x7F, 0xFC},
		"id3 only":    id3v2(100),
		"mp3":         mp3,
	} {
		if _, err := Open(newSrc(f)); err == nil {
			t.Errorf("%s: no error", name)
		}
		if Sniff(f) {
			t.Errorf("%s: sniffed", name)
		}
	}
}

type segHandler struct {
	inits   int
	tracks  []media.Track
	samples []media.Sample
}

func (h *segHandler) InitSegment(tr []media.Track, _ time.Duration) error {
	h.inits++
	h.tracks = tr
	return nil
}

func (h *segHandler) Samples(s []media.Sample) error {
	h.samples = append(h.samples, s...)
	return nil
}

func TestSegmentParser(t *testing.T) {
	a := testdata(t, "sine_44k_st.aac")
	b := testdata(t, "sine_48k_51.aac")
	stream := append(append(id3v2(40), a...), b...)
	for _, chunk := range []int{1, 7, 100, 4096, len(stream)} {
		p := NewSegmentParser()
		h := &segHandler{}
		for i := 0; i < len(stream); i += chunk {
			if err := p.Append(stream[i:min(len(stream), i+chunk)], h); err != nil {
				t.Fatal(err)
			}
		}
		if h.inits != 2 || h.tracks[0].SampleRate != 48000 || h.tracks[0].Channels != 6 {
			t.Errorf("chunk %d: %d init segments, last %+v", chunk, h.inits, h.tracks)
		}
		if want := countFrames(a) + countFrames(b); len(h.samples) != want {
			t.Errorf("chunk %d: %d samples, want %d", chunk, len(h.samples), want)
		}
	}
	p := NewSegmentParser()
	if err := p.Append(bytes.Repeat([]byte{0, 0xff}, maxPending), &segHandler{}); err != nil || len(p.buf) > 16 {
		t.Errorf("garbage: %v, %d bytes kept", err, len(p.buf))
	}
}

func FuzzDemux(f *testing.F) {
	for _, n := range []string{"sine_44k_st.aac", "sine_8k_mono.aac", "sine_48k_51.aac", "sine_48k_3ch_pce.aac"} {
		b := testdata(f, n)
		f.Add(b[:min(len(b), 3000)], uint16(0))
	}
	f.Add(append(id3v2(20), testdata(f, "sine_8k_mono.aac")[:1000]...), uint16(77))
	f.Fuzz(func(t *testing.T, b []byte, step uint16) {
		// Progressive delivery in steps (0 = complete source).
		src := &memSource{data: b, avail: len(b)}
		if step != 0 {
			src.avail = min(len(b), int(step))
		}
		var d *Demuxer
		var err error
		for i := 0; i < 1<<16; i++ {
			d, err = Open(src)
			if err != media.ErrNeedMore || src.avail == len(b) {
				break
			}
			src.avail = min(len(b), src.avail+int(step))
		}
		if err == nil {
			_ = d.Duration()
			dec := aac.NewDecoder()
			tr := d.Tracks()[0]
			dec.Configure(tr.Config, tr.SampleRate, tr.Channels)
			for i := 0; i < 100; i++ {
				s, err := d.ReadSample()
				if err == media.ErrNeedMore && src.avail < len(b) {
					src.avail = min(len(b), src.avail+int(step))
					continue
				}
				if err != nil {
					break
				}
				if _, err := dec.Decode(s); err != nil && strings.Contains(err.Error(), "internal error") {
					t.Fatal(err)
				}
			}
			for _, t0 := range []time.Duration{time.Second, 0, time.Hour, 37 * time.Millisecond} {
				if d.Seek(t0) == nil {
					d.ReadSample()
				}
			}
		}
		p := NewSegmentParser()
		h := &segHandler{}
		c := max(1, int(step%977))
		for i := 0; i < len(b); i += c {
			if p.Append(b[i:min(len(b), i+c)], h) != nil {
				break
			}
		}
	})
}
