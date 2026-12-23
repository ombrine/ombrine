package flac

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/media"
	flacdec "browser/media/codec/audio/flac"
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
	b, err := os.ReadFile(filepath.Join("..", "..", "codec", "audio", "flac", "testdata", name))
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

func TestReadAll(t *testing.T) {
	data := testdata(t, "flac16_ms.flac")
	if !Sniff(data) {
		t.Fatal("sniff")
	}
	d, err := Open(newSrc(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := d.Tracks()[0]
	if tr.Codec != media.CodecFLAC || tr.SampleRate != 44100 || tr.Channels != 2 || tr.BitsPerSample != 16 || len(tr.Config) != 34 {
		t.Fatalf("track %+v", tr)
	}
	if want := time.Duration(5000) * time.Second / 44100; d.Duration() != want {
		t.Errorf("duration %v, want %v", d.Duration(), want)
	}
	smp := readAll(t, d)
	checkSamples(t, smp, data)
}

// checkSamples verifies the frames decode and tile the timeline.
func checkSamples(t *testing.T, smp []media.Sample, file []byte) {
	t.Helper()
	dec := flacdec.NewDecoder()
	var next time.Duration
	total := 0
	for i, s := range smp {
		if s.PTS < next-time.Microsecond || s.PTS > next+time.Microsecond || !s.Key {
			t.Fatalf("sample %d: PTS %v, want %v", i, s.PTS, next)
		}
		next = s.PTS + s.Duration
		f, err := dec.DecodeFrame(s.Data)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		total += f.Header.BlockSize
	}
	if total != 5000 {
		t.Fatalf("%d samples", total)
	}
}

// id3 builds an ID3v2.4 tag with a footer and the unsynchronisation flag.
func id3(body int) []byte {
	b := []byte{'I', 'D', '3', 4, 0, 0x80 | 0x10, 0, 0, 0, 0}
	b[6], b[7], b[8], b[9] = byte(body>>21&0x7f), byte(body>>14&0x7f), byte(body>>7&0x7f), byte(body&0x7f)
	b = append(b, bytes.Repeat([]byte{0xFF, 0xF8}, body/2)...) // looks like FLAC syncs
	return append(b, '3', 'D', 'I', 4, 0, 0x90, b[6], b[7], b[8], b[9])
}

func TestID3AndTail(t *testing.T) {
	data := testdata(t, "flac16_ms.flac")
	f := append(append(id3(300), data...), append([]byte("TAG"), make([]byte, 125)...)...)
	if !Sniff(f) {
		t.Fatal("sniff with ID3")
	}
	d, err := Open(newSrc(f))
	if err != nil {
		t.Fatal(err)
	}
	checkSamples(t, readAll(t, d), f)
}

func TestCorruptMiddleFrame(t *testing.T) {
	data := testdata(t, "flac24_6ch.flac")
	d, _ := Open(newSrc(data))
	first, _ := d.ReadSample()
	// Make the file: metadata + frame 0 with a damaged byte + frame 0 again
	// (decodable).
	meta := data[:d.firstFrame]
	bad := append([]byte(nil), first.Data...)
	bad[len(bad)/2] ^= 0xFF
	f := append(append(append([]byte(nil), meta...), bad...), first.Data...)
	d, err := Open(newSrc(f))
	if err != nil {
		t.Fatal(err)
	}
	smp := readAll(t, d)
	if len(smp) != 1 || !bytes.Equal(smp[0].Data, first.Data) {
		t.Fatalf("got %d samples after resync", len(smp))
	}
}

func TestSeek(t *testing.T) {
	for _, name := range []string{"flac16_ms.flac", "flac24_6ch.flac"} {
		data := testdata(t, name)
		d, err := Open(newSrc(data))
		if err != nil {
			t.Fatal(err)
		}
		all := readAll(t, d)
		for _, s := range all {
			for _, off := range []time.Duration{0, s.Duration / 2} {
				target := s.PTS + off
				if err := d.Seek(target); err != nil {
					t.Fatal(err)
				}
				got, err := d.ReadSample()
				if err != nil {
					t.Fatal(err)
				}
				if got.PTS != s.PTS {
					t.Errorf("%s: seek %v landed at %v, want %v", name, target, got.PTS, s.PTS)
				}
			}
		}
		if err := d.Seek(time.Hour); err != nil {
			t.Fatal(err)
		}
		if s, err := d.ReadSample(); err != nil || s.PTS != all[len(all)-1].PTS {
			t.Errorf("seek past end: %v %v", s.PTS, err)
		}
	}
}

// TestSeekLarge builds a long stream by repeating frames with rewritten
// frame numbers (fixed block size), with and without a SEEKTABLE.
func TestSeekLarge(t *testing.T) {
	data := testdata(t, "flac16_ms.flac")
	d, _ := Open(newSrc(data))
	f0, _ := d.ReadSample()
	h, _ := flacdec.ParseFrameHeader(f0.Data)
	meta := append([]byte(nil), data[:d.firstFrame]...)
	const n = 3000
	var body []byte
	var offsets []int
	for i := 0; i < n; i++ {
		offsets = append(offsets, len(body))
		body = append(body, renumber(t, f0.Data, h, i)...)
	}
	for _, withTable := range []bool{false, true} {
		m := append([]byte(nil), meta...)
		if withTable {
			m = addSeekTable(m, offsets, h.BlockSize)
		}
		file := append(m, body...)
		d, err := Open(newSrc(file))
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []int{0, 1, 17, 1000, 1500, 2999} {
			target := time.Duration(int64(k*h.BlockSize)+10) * time.Second / 44100
			if err := d.Seek(target); err != nil {
				t.Fatal(err)
			}
			s, err := d.ReadSample()
			if err != nil {
				t.Fatal(err)
			}
			if want := time.Duration(int64(k*h.BlockSize)) * time.Second / 44100; s.PTS != want {
				t.Errorf("table=%v frame %d: PTS %v, want %v", withTable, k, s.PTS, want)
			}
		}
		// Duration from the last frame (STREAMINFO says 5000 samples, so
		// it is trusted instead; just make sure it does not crash).
		_ = d.Duration()
	}
}

// renumber rewrites the frame number of a fixed-blocksize frame and fixes
// both CRCs.
func renumber(t *testing.T, frame []byte, h flacdec.FrameHeader, num int) []byte {
	var utf []byte
	switch {
	case num < 0x80:
		utf = []byte{byte(num)}
	case num < 0x800:
		utf = []byte{0xC0 | byte(num>>6), 0x80 | byte(num&0x3F)}
	default:
		utf = []byte{0xE0 | byte(num>>12), 0x80 | byte(num>>6&0x3F), 0x80 | byte(num&0x3F)}
	}
	// Old number length.
	c := frame[4]
	old := 1
	switch {
	case c&0xE0 == 0xC0:
		old = 2
	case c&0xF0 == 0xE0:
		old = 3
	}
	out := append([]byte(nil), frame[:4]...)
	out = append(out, utf...)
	rest := frame[4+old : h.Size-1]
	out = append(out, rest...)
	out = append(out, flacdec.CRC8(out))
	out = append(out, frame[h.Size:len(frame)-2]...)
	crc := flacdec.CRC16(out)
	out = append(out, byte(crc>>8), byte(crc))
	if _, err := flacdec.ParseFrameHeader(out); err != nil {
		t.Fatal(err)
	}
	return out
}

func addSeekTable(meta []byte, offsets []int, bs int) []byte {
	// meta = "fLaC" + STREAMINFO block (last flag set) [+ others].
	var tbl []byte
	for i := 0; i < len(offsets); i += 100 {
		var p [18]byte
		binary.BigEndian.PutUint64(p[0:], uint64(i*bs))
		binary.BigEndian.PutUint64(p[8:], uint64(offsets[i]))
		binary.BigEndian.PutUint16(p[16:], uint16(bs))
		tbl = append(tbl, p[:]...)
	}
	placeholder := make([]byte, 18)
	for i := 0; i < 8; i++ {
		placeholder[i] = 0xFF
	}
	tbl = append(tbl, placeholder...)
	out := append([]byte(nil), meta[:8+34]...)
	out[4] &^= 0x80 // STREAMINFO no longer last
	out = append(out, 0x80|3, byte(len(tbl)>>16), byte(len(tbl)>>8), byte(len(tbl)))
	return append(out, tbl...)
}

func TestProgressive(t *testing.T) {
	data := testdata(t, "flac24_6ch.flac")
	src := &memSource{data: data, avail: 20}
	var d *Demuxer
	var err error
	for {
		d, err = Open(src)
		if err != media.ErrNeedMore {
			break
		}
		src.avail += 100
	}
	if err != nil {
		t.Fatal(err)
	}
	var smp []media.Sample
	for {
		s, err := d.ReadSample()
		if err == media.ErrNeedMore {
			src.avail = min(len(data), src.avail+1000)
			continue
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		smp = append(smp, s)
	}
	full, _ := Open(newSrc(data))
	if want := readAll(t, full); len(smp) != len(want) {
		t.Fatalf("progressive read %d samples, want %d", len(smp), len(want))
	}
}

func TestErrors(t *testing.T) {
	data := testdata(t, "flac16_ms.flac")
	for name, f := range map[string][]byte{
		"empty":     {},
		"no marker": data[4:],
		"truncated": data[:20],
		"bad type":  append([]byte("fLaC"), 0xFF, 0, 0, 0),
	} {
		if _, err := Open(newSrc(f)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func FuzzDemux(f *testing.F) {
	f.Add(testdata(f, "flac16_ms.flac"))
	f.Add(testdata(f, "flac24_6ch.flac"))
	f.Fuzz(func(t *testing.T, b []byte) {
		d, err := Open(newSrc(b))
		if err != nil {
			return
		}
		_ = d.Duration()
		dec := flacdec.NewDecoder()
		tr := d.Tracks()[0]
		dec.Configure(tr.Config, tr.SampleRate, tr.Channels)
		for i := 0; i < 64; i++ {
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

// TestDamagedMetadata covers STREAMINFO not first, missing, and with a
// wrong channel count (the first frame header wins), as players accept.
func TestDamagedMetadata(t *testing.T) {
	data := testdata(t, "flac16_ms.flac")
	// data = "fLaC" + STREAMINFO block + other blocks + frames.
	ref, err := Open(newSrc(data))
	if err != nil {
		t.Fatal(err)
	}
	si := data[8 : 8+34]
	frames := data[ref.firstFrame:]
	pad := []byte{0x01, 0, 0, 4, 0, 0, 0, 0}
	notFirst := append(append(append([]byte("fLaC"), pad...), append([]byte{0x80, 0, 0, 34}, si...)...), frames...)
	missing := append(append([]byte("fLaC"), 0x81, 0, 0, 4, 0, 0, 0, 0), frames...)
	wrongSI := append([]byte(nil), si...)
	wrongSI[12] = wrongSI[12]&^0x0E | 5<<1 // 6 channels
	wrongCh := append(append(append([]byte("fLaC"), 0x80, 0, 0, 34), wrongSI...), frames...)
	for name, f := range map[string][]byte{"not first": notFirst, "missing": missing, "wrong channels": wrongCh} {
		d, err := Open(newSrc(f))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		tr := d.Tracks()[0]
		if tr.Channels != 2 || tr.SampleRate != 44100 || tr.BitsPerSample != 16 {
			t.Errorf("%s: track %+v", name, tr)
		}
		dec := flacdec.NewDecoder()
		if err := dec.Configure(tr.Config, tr.SampleRate, tr.Channels); err != nil {
			t.Fatalf("%s: configure: %v", name, err)
		}
		n := 0
		for _, s := range readAll(t, d) {
			b, err := dec.Decode(s)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			n += b.Frames()
		}
		if n != 5000 {
			t.Errorf("%s: %d samples", name, n)
		}
	}
}
