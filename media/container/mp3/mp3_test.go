package mp3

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
	mp3dec "browser/media/codec/audio/mp3"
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
	b, err := os.ReadFile(filepath.Join("..", "..", "codec", "audio", "mp3", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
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

// frames splits a stream into its frames (after the first sync).
func frames(t testing.TB, b []byte) [][]byte {
	var out [][]byte
	p := bytes.Index(b, []byte{0xFF})
	for p >= 0 && p+4 <= len(b) {
		h, ok := mp3dec.ParseHeader(b[p:])
		if !ok {
			p++
			continue
		}
		if p+h.FrameSize > len(b) {
			break
		}
		out = append(out, b[p:p+h.FrameSize])
		p += h.FrameSize
	}
	return out
}

func TestGapless(t *testing.T) {
	for _, c := range []struct {
		file      string
		rate, ch  int
		n         int64
		codecStr  string
		wantDelay bool
	}{
		{"sine_44k_st.mp3", 44100, 2, 22050, "mp3", true},
		{"sine_22k_mono.mp3", 22050, 1, 11025, "mp3", true},
		{"sine_8k_mono.mp3", 8000, 1, 8000, "mp3", true},
		{"sine_44k_st.mp2", 44100, 2, 0, "mp4a.6B", false},
	} {
		data := testdata(t, c.file)
		if !Sniff(data) {
			t.Errorf("%s: sniff", c.file)
		}
		d, err := Open(newSrc(data))
		if err != nil {
			t.Fatal(err)
		}
		tr := d.Tracks()[0]
		if tr.SampleRate != c.rate || tr.Channels != c.ch || tr.CodecString != c.codecStr || tr.Codec != media.CodecMP3 {
			t.Errorf("%s: track %+v", c.file, tr)
		}
		if (tr.CodecDelay > 0) != c.wantDelay {
			t.Errorf("%s: codec delay %v", c.file, tr.CodecDelay)
		}
		smp := readAll(t, d)
		// PTS tile the timeline; the first is negative by the delay.
		if c.wantDelay && smp[0].PTS >= 0 {
			t.Errorf("%s: first PTS %v", c.file, smp[0].PTS)
		}
		for i := 1; i < len(smp); i++ {
			if smp[i].PTS < smp[i-1].PTS+smp[i-1].Duration-time.Microsecond || smp[i].PTS > smp[i-1].PTS+smp[i-1].Duration+time.Microsecond {
				t.Fatalf("%s: sample %d PTS %v after %v+%v", c.file, i, smp[i].PTS, smp[i-1].PTS, smp[i-1].Duration)
			}
		}
		if c.n > 0 {
			want := time.Duration(c.n) * time.Second / time.Duration(c.rate)
			if diff := d.Duration() - want; diff < -time.Millisecond || diff > time.Millisecond {
				t.Errorf("%s: duration %v, want %v", c.file, d.Duration(), want)
			}
			last := smp[len(smp)-1]
			end := last.PTS + last.Duration - last.DiscardPadding
			if diff := end - want; diff < -time.Millisecond || diff > time.Millisecond {
				t.Errorf("%s: end after discard %v, want %v", c.file, end, want)
			}
		}
	}
}

func id3v2(body int, footer bool) []byte {
	flags := byte(0)
	if footer {
		flags = 0x10
	}
	b := []byte{'I', 'D', '3', 4, 0, flags, byte(body >> 21 & 0x7f), byte(body >> 14 & 0x7f), byte(body >> 7 & 0x7f), byte(body & 0x7f)}
	// Fake frame syncs inside the tag must be ignored.
	b = append(b, bytes.Repeat([]byte{0xFF, 0xFB, 0x90, 0x64}, body/4)...)
	b = append(b, make([]byte, body%4)...)
	if footer {
		b = append(b, '3', 'D', 'I', 4, 0, flags, b[6], b[7], b[8], b[9])
	}
	return b
}

func TestTags(t *testing.T) {
	data := testdata(t, "sine_44k_st.mp3")
	ref, _ := Open(newSrc(data))
	want := readAll(t, ref)

	ape := append([]byte("APETAGEX"), make([]byte, 24)...)
	ape[8] = 0xD0
	ape[9] = 0x07 // version 2000
	ape[12] = 32  // size incl. footer
	apeFull := append(append([]byte("APETAGEX"), make([]byte, 24)...), ape...)
	apeFull[8], apeFull[9], apeFull[12] = 0xD0, 0x07, 32
	apeFull[23] = 0xA0 // has header, is header

	tagv1 := append([]byte("TAG"), make([]byte, 125)...)
	cases := map[string][]byte{
		"id3v2":           append(id3v2(1001, false), data...),
		"id3v2+footer":    append(id3v2(64, true), data...),
		"two id3v2":       append(append(id3v2(10, false), id3v2(20, false)...), data...),
		"id3v1 tail":      append(append([]byte(nil), data...), tagv1...),
		"apev2+id3v1":     append(append(append([]byte(nil), data...), ape...), tagv1...),
		"junk before":     append(junk(5000), data...),
		"mid-stream id3":  splice(data, 20, id3v2(50, false)),
		"mid-stream junk": splice(data, 20, []byte("garbage that is not a frame header at all")),
	}
	for name, f := range cases {
		if name == "junk before" || name == "mid-stream junk" || name == "mid-stream id3" {
			// Sniff only checks the start.
		} else if !Sniff(f) {
			t.Errorf("%s: sniff", name)
		}
		d, err := Open(newSrc(f))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := readAll(t, d)
		if len(got) != len(want) {
			t.Errorf("%s: %d samples, want %d", name, len(got), len(want))
			continue
		}
		for i := range got {
			if !bytes.Equal(got[i].Data, want[i].Data) {
				t.Errorf("%s: sample %d differs", name, i)
				break
			}
		}
	}
}

// junk returns pseudo-random bytes with many false frame syncs.
func junk(n int) []byte {
	b := make([]byte, n)
	x := uint32(7)
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = byte(x >> 24)
		if x&7 == 0 {
			b[i] = 0xFF
		}
	}
	return b
}

// splice inserts junk after frame k.
func splice(data []byte, k int, junk []byte) []byte {
	fs := frames(nil, data)
	off := bytes.Index(data, fs[k])
	out := append([]byte(nil), data[:off]...)
	out = append(out, junk...)
	return append(out, data[off:]...)
}

// longStream builds a CBR stream of n frames from the audio frames of a
// file, using a padded and an unpadded frame in the encoder's padding
// pattern so that the average frame size matches the bitrate.
func longStream(t *testing.T, n int) []byte {
	var pad, unpad []byte
	for _, f := range frames(t, testdata(t, "sine_44k_st.mp3"))[1:] { // skip Info frame
		if h, _ := mp3dec.ParseHeader(f); h.Padding {
			pad = f
		} else {
			unpad = f
		}
	}
	if pad == nil || unpad == nil {
		t.Fatal("need padded and unpadded frames")
	}
	var out []byte
	rest := 0 // in units of 1/44100 byte: 1152*128000/8 = 18432000 per frame
	for i := 0; i < n; i++ {
		rest += 18432000 % (417 * 44100)
		if rest >= 44100 {
			rest -= 44100
			out = append(out, pad...)
		} else {
			out = append(out, unpad...)
		}
	}
	return out
}

func TestSeekCBR(t *testing.T) {
	const n = 9000 // > maxWalkFrames: exercises estimation
	data := longStream(t, n)
	d, err := Open(newSrc(data))
	if err != nil {
		t.Fatal(err)
	}
	if d.Tracks()[0].CodecDelay != 0 {
		t.Error("codec delay without LAME tag")
	}
	dur := time.Duration(n*1152) * time.Second / 44100
	if diff := d.Duration() - dur; diff < -50*time.Millisecond || diff > 50*time.Millisecond {
		t.Errorf("CBR duration %v, want %v", d.Duration(), dur)
	}
	spf := time.Duration(1152) * time.Second / 44100
	for _, k := range []int{100, 8500, 10, 4000, 0, 8999} {
		target := time.Duration(k*1152)*time.Second/44100 + spf/3
		if err := d.Seek(target); err != nil {
			t.Fatal(err)
		}
		s, err := d.ReadSample()
		if err != nil {
			t.Fatal(err)
		}
		if diff := s.PTS - target; diff > 0 || diff < -2*spf {
			t.Errorf("seek frame %d: PTS %v, target %v", k, s.PTS, target)
		}
		// Sequential reads continue from there.
		s2, err := d.ReadSample()
		if k < n-1 && (err != nil || s2.PTS-s.PTS < spf-time.Microsecond || s2.PTS-s.PTS > spf+time.Microsecond) {
			t.Errorf("after seek: %v %v", s2.PTS-s.PTS, err)
		}
	}
	// After reading everything, seeking back is exact (frame index).
	d.Seek(0)
	all := readAll(t, d)
	if len(all) != n {
		t.Fatalf("%d frames", len(all))
	}
	for _, k := range []int{1234, 4321, 8888} {
		d.Seek(all[k].PTS)
		if s, _ := d.ReadSample(); s.PTS != all[k].PTS || !bytes.Equal(s.Data, all[k].Data) {
			t.Errorf("indexed seek to frame %d landed at %v", k, s.PTS)
		}
	}
	if err := d.Seek(time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ReadSample(); err != io.EOF {
		// Seeking past the end may land on the last frame or EOF.
		if err != nil {
			t.Errorf("seek past end: %v", err)
		}
	}
}

func TestSeekXing(t *testing.T) {
	data := testdata(t, "sine_44k_st.mp3")
	d, _ := Open(newSrc(data))
	all := readAll(t, d)
	d2, _ := Open(newSrc(data))
	for i := len(all) - 1; i >= 0; i -= 3 {
		if err := d2.Seek(all[i].PTS); err != nil {
			t.Fatal(err)
		}
		s, err := d2.ReadSample()
		if err != nil || s.PTS != all[i].PTS {
			t.Errorf("seek to frame %d: %v %v", i, s.PTS, err)
		}
	}
}

func TestProgressive(t *testing.T) {
	data := append(id3v2(500, false), testdata(t, "sine_44k_st.mp3")...)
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
	for name, f := range map[string][]byte{
		"empty":       {},
		"text":        bytes.Repeat([]byte("hello world "), 1000),
		"lone header": {0xFF, 0xFB, 0x90, 0x64, 0, 0, 0},
		"id3 only":    id3v2(100, false),
	} {
		if _, err := Open(newSrc(f)); err == nil {
			t.Errorf("%s: no error", name)
		}
		if Sniff(f) && name != "id3 only" {
			t.Errorf("%s: sniffed", name)
		}
	}
}

func FuzzDemux(f *testing.F) {
	for _, n := range []string{"sine_44k_st.mp3", "sine_22k_mono.mp3", "sine_8k_mono.mp3", "sine_44k_st.mp2"} {
		b := testdata(f, n)
		f.Add(b[:min(len(b), 3000)])
	}
	f.Add(append(id3v2(20, true), testdata(f, "sine_8k_mono.mp3")[:1000]...))
	f.Fuzz(func(t *testing.T, b []byte) {
		d, err := Open(newSrc(b))
		if err != nil {
			return
		}
		_ = d.Duration()
		dec := mp3dec.NewDecoder()
		tr := d.Tracks()[0]
		dec.Configure(tr.Config, tr.SampleRate, tr.Channels)
		dec.SetCodecDelay(tr.CodecDelay)
		for i := 0; i < 200; i++ {
			s, err := d.ReadSample()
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
	})
}
