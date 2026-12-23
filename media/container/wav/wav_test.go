package wav

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/audio/pcm"
)

// memSource is an in-memory media.Source; avail < len(data) simulates a
// download in progress.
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

type chunk struct {
	id   string
	body []byte
}

func riff(magic string, chunks ...chunk) []byte {
	var b bytes.Buffer
	b.WriteString(magic)
	b.Write([]byte{0, 0, 0, 0})
	b.WriteString("WAVE")
	for _, c := range chunks {
		b.WriteString(c.id)
		binary.Write(&b, binary.LittleEndian, uint32(len(c.body)))
		b.Write(c.body)
		if len(c.body)&1 != 0 {
			b.WriteByte(0)
		}
	}
	out := b.Bytes()
	binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8))
	return out
}

func fmtChunk(tag, ch, rate, align, bits int) chunk {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint16(b[0:], uint16(tag))
	binary.LittleEndian.PutUint16(b[2:], uint16(ch))
	binary.LittleEndian.PutUint32(b[4:], uint32(rate))
	binary.LittleEndian.PutUint32(b[8:], uint32(rate*align))
	binary.LittleEndian.PutUint16(b[12:], uint16(align))
	binary.LittleEndian.PutUint16(b[14:], uint16(bits))
	return chunk{"fmt ", b}
}

func extFmt(subTag, ch, rate, bits, valid int, mask uint32) chunk {
	c := fmtChunk(tagExtensible, ch, rate, ch*bits/8, bits)
	b := append(c.body, make([]byte, 24)...)
	binary.LittleEndian.PutUint16(b[16:], 22)
	binary.LittleEndian.PutUint16(b[18:], uint16(valid))
	binary.LittleEndian.PutUint32(b[20:], mask)
	binary.LittleEndian.PutUint16(b[24:], uint16(subTag))
	copy(b[26:], "\x00\x00\x00\x00\x10\x00\x80\x00\x00\xaa\x00\x38\x9b\x71")
	return chunk{"fmt ", b}
}

// readAll demuxes and decodes everything.
func readAll(t *testing.T, d *Demuxer) []float32 {
	t.Helper()
	tr := d.Tracks()[0]
	dec := audio.New(media.CodecPCM)
	if dec == nil {
		t.Fatal("pcm decoder not registered")
	}
	if err := dec.Configure(tr.Config, tr.SampleRate, tr.Channels); err != nil {
		t.Fatal(err)
	}
	var out []float32
	var next time.Duration
	for {
		s, err := d.ReadSample()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if s.PTS != next {
			t.Fatalf("PTS %v, want %v", s.PTS, next)
		}
		next = s.PTS + s.Duration
		b, err := dec.Decode(s)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b.Data...)
	}
}

func TestFormats(t *testing.T) {
	s16 := []byte{0x00, 0x80, 0xff, 0x7f, 0x00, 0x00, 0x00, 0x40} // -1, ~1, 0, 0.5
	cases := []struct {
		name   string
		file   []byte
		want   []float32
		ch     int
		layout audio.Layout
	}{
		{"s16", riff("RIFF", fmtChunk(1, 2, 8000, 4, 16), chunk{"data", s16}), []float32{-1, 32767.0 / 32768, 0, 0.5}, 2, audio.LayoutStereo},
		{"u8", riff("RIFF", fmtChunk(1, 1, 8000, 1, 8), chunk{"data", []byte{0, 128, 255}}), []float32{-1, 0, 127.0 / 128}, 1, audio.LayoutMono},
		{"s24", riff("RIFF", fmtChunk(1, 1, 8000, 3, 24), chunk{"data", []byte{0, 0, 0x80, 0, 0, 0x40}}), []float32{-1, 0.5}, 1, audio.LayoutMono},
		{"s20in24", riff("RIFF", fmtChunk(1, 1, 8000, 3, 20), chunk{"data", []byte{0, 0, 0x40}}), []float32{0.5}, 1, audio.LayoutMono},
		{"s32", riff("RIFF", fmtChunk(1, 1, 8000, 4, 32), chunk{"data", []byte{0, 0, 0, 0xc0}}), []float32{-0.5}, 1, audio.LayoutMono},
		{"f32", riff("RIFF", fmtChunk(3, 1, 8000, 4, 32), chunk{"data", f32le(0.25, -2, float32(math.NaN()))}), []float32{0.25, -2, 0}, 1, audio.LayoutMono},
		{"f64", riff("RIFF", fmtChunk(3, 1, 8000, 8, 64), chunk{"data", f64le(0.125, math.Inf(1))}), []float32{0.125, 0}, 1, audio.LayoutMono},
		{"alaw", riff("RIFF", fmtChunk(6, 1, 8000, 1, 8), chunk{"data", []byte{0xd5, 0x55, 0xaa, 0x2a}}), []float32{8.0 / 32768, -8.0 / 32768, 32256.0 / 32768, -32256.0 / 32768}, 1, audio.LayoutMono},
		{"mulaw", riff("RIFF", fmtChunk(7, 1, 8000, 1, 8), chunk{"data", []byte{0xff, 0x7f, 0x80, 0x00}}), []float32{0, 0, 32124.0 / 32768, -32124.0 / 32768}, 1, audio.LayoutMono},
		{"ext51", riff("RIFF", extFmt(1, 6, 48000, 16, 16, uint32(audio.Layout5_1)), chunk{"data", make([]byte, 24)}), make([]float32, 12), 6, audio.Layout5_1},
		{"ext-float-quad", riff("RIFF", extFmt(3, 4, 48000, 32, 32, uint32(audio.LayoutQuad)), chunk{"data", f32le(1, 2, 3, 4)}), []float32{1, 2, 3, 4}, 4, audio.LayoutQuad},
		{"ext-unknown-mask", riff("RIFF", extFmt(1, 2, 48000, 16, 16, 1<<17|1), chunk{"data", s16[:4]}), []float32{-1, 32767.0 / 32768}, 2, audio.LayoutStereo},
		{"odd-chunk-padding", riff("RIFF", chunk{"LIST", []byte("abc")}, fmtChunk(1, 1, 8000, 1, 8), chunk{"data", []byte{128, 0}}), []float32{0, -1}, 1, audio.LayoutMono},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !Sniff(c.file) {
				t.Fatal("sniff failed")
			}
			d, err := Open(newSrc(c.file))
			if err != nil {
				t.Fatal(err)
			}
			tr := d.Tracks()[0]
			if tr.Channels != c.ch {
				t.Fatalf("channels %d", tr.Channels)
			}
			f, _ := pcm.ParseConfig(tr.Config)
			if f.Layout != c.layout {
				t.Errorf("layout %#x, want %#x", f.Layout, c.layout)
			}
			got := readAll(t, d)
			if len(got) != len(c.want) {
				t.Fatalf("got %d samples %v, want %v", len(got), got, c.want)
			}
			for i := range got {
				if math.Abs(float64(got[i]-c.want[i])) > 1e-7 {
					t.Fatalf("sample %d = %v, want %v (all %v)", i, got[i], c.want[i], got)
				}
			}
		})
	}
}

func f32le(v ...float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}

func f64le(v ...float64) []byte {
	b := make([]byte, 8*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint64(b[8*i:], math.Float64bits(x))
	}
	return b
}

func TestRF64AndStreaming(t *testing.T) {
	data := make([]byte, 4000)
	for i := range data {
		data[i] = byte(i)
	}
	ds64 := make([]byte, 28)
	binary.LittleEndian.PutUint64(ds64[8:], uint64(len(data)))
	f := riff("RF64", chunk{"ds64", ds64}, fmtChunk(1, 2, 8000, 4, 16), chunk{"data", data})
	// RF64 marks sizes as 0xFFFFFFFF.
	binary.LittleEndian.PutUint32(f[4:], 0xFFFFFFFF)
	i := bytes.Index(f, []byte("data"))
	binary.LittleEndian.PutUint32(f[i+4:], 0xFFFFFFFF)
	d, err := Open(newSrc(append(f, 1, 2, 3, 4, 5, 6))) // trailing junk after data
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Duration(); got != 125*time.Millisecond {
		t.Errorf("duration %v", got)
	}
	if n := len(readAll(t, d)); n != 2000 {
		t.Errorf("rf64: %d samples", n)
	}

	// Streaming: unknown size (0xFFFFFFFF in a RIFF header), source still
	// downloading.
	g := riff("RIFF", fmtChunk(1, 1, 8000, 2, 16), chunk{"data", data})
	j := bytes.Index(g, []byte("data"))
	binary.LittleEndian.PutUint32(g[j+4:], 0xFFFFFFFF)
	src := &memSource{data: g, avail: j + 8 + 1000}
	d, err = Open(src)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for {
		s, err := d.ReadSample()
		if err == media.ErrNeedMore {
			if src.avail == len(src.data) {
				t.Fatal("need more at end")
			}
			src.avail = min(len(src.data), src.avail+777)
			continue
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		total += len(s.Data)
	}
	if total != len(data) {
		t.Errorf("streamed %d bytes, want %d", total, len(data))
	}
	// Header not there yet.
	if _, err := Open(&memSource{data: g, avail: 20}); err != media.ErrNeedMore {
		t.Errorf("partial header: %v", err)
	}
}

func TestSeek(t *testing.T) {
	data := make([]byte, 2*8000*3) // 3 s mono s16 @ 8 kHz
	f := riff("RIFF", fmtChunk(1, 1, 8000, 2, 16), chunk{"data", data})
	d, err := Open(newSrc(f))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ t, want time.Duration }{
		{1500 * time.Millisecond, 1500 * time.Millisecond},
		{0, 0},
		{-time.Second, 0},
		{10 * time.Second, 3 * time.Second},
	} {
		if err := d.Seek(c.t); err != nil {
			t.Fatal(err)
		}
		s, err := d.ReadSample()
		if c.want == 3*time.Second {
			if err != io.EOF {
				t.Errorf("seek past end: %v", err)
			}
			continue
		}
		if err != nil || s.PTS != c.want {
			t.Errorf("seek %v: pts %v err %v", c.t, s.PTS, err)
		}
	}
}

func TestErrors(t *testing.T) {
	cases := map[string][]byte{
		"not wave":        []byte("RIFF\x10\x00\x00\x00AVI LIST"),
		"data before fmt": riff("RIFF", chunk{"data", []byte{1, 2}}, fmtChunk(1, 1, 8000, 2, 16)),
		"no data":         riff("RIFF", fmtChunk(1, 1, 8000, 2, 16)),
		"adpcm":           riff("RIFF", fmtChunk(2, 1, 8000, 256, 4), chunk{"data", []byte{1}}),
		"zero channels":   riff("RIFF", fmtChunk(1, 0, 8000, 2, 16), chunk{"data", []byte{1}}),
		"9 channels":      riff("RIFF", fmtChunk(1, 9, 8000, 18, 16), chunk{"data", []byte{1}}),
		"bad align":       riff("RIFF", fmtChunk(1, 2, 8000, 3, 16), chunk{"data", []byte{1}}),
		"huge rate":       riff("RIFF", fmtChunk(1, 1, 1<<30, 2, 16), chunk{"data", []byte{1}}),
		"short ext":       riff("RIFF", chunk{"fmt ", append(fmtChunk(tagExtensible, 1, 8000, 2, 16).body, 0, 0)}, chunk{"data", []byte{1}}),
	}
	for name, f := range cases {
		if _, err := Open(newSrc(f)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// TestVectors compares with FFmpeg's decode (dev script output).
func TestVectors(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "wav", "*.wav"))
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".wav")
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			d, err := Open(newSrc(b))
			if err != nil {
				t.Fatal(err)
			}
			got := readAll(t, d)
			rb, err := os.ReadFile(strings.TrimSuffix(f, ".wav") + ".ref.f32")
			if err != nil {
				t.Skip(err)
			}
			want := make([]float32, len(rb)/4)
			for i := range want {
				want[i] = math.Float32frombits(binary.LittleEndian.Uint32(rb[4*i:]))
			}
			if len(got) != len(want) {
				t.Fatalf("%d samples, want %d", len(got), len(want))
			}
			var mx float64
			for i := range got {
				mx = max(mx, math.Abs(float64(got[i]-want[i])))
			}
			t.Logf("%s: %d samples, max abs diff %.3g", name, len(got), mx)
			if mx > 1e-7 {
				t.Errorf("max diff %.3g", mx)
			}
		})
	}
}

func FuzzOpen(f *testing.F) {
	f.Add(riff("RIFF", fmtChunk(1, 2, 8000, 4, 16), chunk{"data", make([]byte, 64)}))
	f.Add(riff("RIFF", extFmt(3, 6, 48000, 32, 32, uint32(audio.Layout5_1)), chunk{"data", make([]byte, 48)}))
	f.Add(riff("RF64", chunk{"ds64", make([]byte, 28)}, fmtChunk(7, 1, 8000, 1, 8), chunk{"data", make([]byte, 9)}))
	f.Add(riff("RIFF", chunk{"LIST", []byte("abc")}, fmtChunk(6, 1, 8000, 1, 8), chunk{"data", []byte{1, 2, 3}}))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, avail := range []int{len(b), len(b) / 2} {
			src := &memSource{data: b, avail: avail}
			d, err := Open(src)
			if err != nil {
				continue
			}
			tr := d.Tracks()[0]
			dec := pcm.NewDecoder()
			if dec.Configure(tr.Config, tr.SampleRate, tr.Channels) != nil {
				t.Fatalf("track config rejected: %+v", tr)
			}
			_ = d.Duration()
			for i := 0; i < 10000; i++ {
				s, err := d.ReadSample()
				if err != nil {
					break
				}
				if _, err := dec.Decode(s); err != nil {
					t.Fatalf("decode: %v", err)
				}
				if i == 3 {
					d.Seek(time.Duration(len(b)) * time.Millisecond)
				}
			}
			d.Seek(0)
			d.ReadSample()
		}
	})
}

// BenchmarkDemuxDecode demuxes and decodes 10 s of s16 stereo 44.1 kHz.
func BenchmarkDemuxDecode(b *testing.B) {
	data := make([]byte, 10*44100*4)
	for i := range data {
		data[i] = byte(i * 31)
	}
	f := riff("RIFF", fmtChunk(1, 2, 44100, 4, 16), chunk{"data", data})
	dec := pcm.NewDecoder()
	b.SetBytes(int64(len(data)))
	for i := 0; i < b.N; i++ {
		d, err := Open(newSrc(f))
		if err != nil {
			b.Fatal(err)
		}
		tr := d.Tracks()[0]
		dec.Configure(tr.Config, tr.SampleRate, tr.Channels)
		for {
			s, err := d.ReadSample()
			if err != nil {
				break
			}
			if _, err := dec.Decode(s); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(10*float64(b.N)/b.Elapsed().Seconds(), "x_realtime")
}
