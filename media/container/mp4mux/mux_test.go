package mp4mux

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"

	"browser/media"
	"browser/media/container/mp4"
)

type memSource []byte

func (m memSource) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(m)) {
		return 0, io.EOF
	}
	n := copy(p, m[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (m memSource) Size() (int64, bool) { return int64(len(m)), true }

// a Constrained Baseline 320x240 SPS/PPS (from an x264 stream)
var (
	sps  = []byte{0x67, 0x42, 0xc0, 0x0d, 0xd9, 0x01, 0x41, 0xfb, 0x01, 0x10, 0x00, 0x00, 0x03, 0x00, 0x10, 0x00, 0x00, 0x03, 0x03, 0xc0, 0xf1, 0x42, 0x99, 0x20}
	pps  = []byte{0x68, 0xcb, 0x83, 0xcb, 0x20}
	avcC = append(append(append([]byte{1, 0x42, 0xc0, 0x0d, 0xff, 0xe1, 0, byte(len(sps))}, sps...), 1, 0, byte(len(pps))), pps...)
)

var opusHead = []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")

type blk struct {
	track int
	pts   time.Duration
	key   bool
	data  []byte
}

func genBlocks() []blk {
	var out []blk
	a := 0
	for v := 0; v < 90; v++ {
		vt := time.Duration(v) * time.Second / 30
		for time.Duration(a)*60*time.Millisecond <= vt {
			out = append(out, blk{1, time.Duration(a) * 60 * time.Millisecond, true, []byte{0xfc, byte(a), 1, 2}})
			a++
		}
		nal := append([]byte{0, 0, 0, 6, 0x41, byte(v)}, bytes.Repeat([]byte{byte(v)}, 4)...)
		if v%30 == 0 {
			nal = append([]byte{0, 0, 0, 6, 0x65, byte(v)}, bytes.Repeat([]byte{byte(v)}, 4)...)
		}
		out = append(out, blk{0, vt, v%30 == 0, nal})
	}
	return out
}

func newAV(t *testing.T) *Muxer {
	t.Helper()
	m, err := New([]Track{
		{Video: true, Codec: media.CodecH264, Width: 320, Height: 240, CodecPrivate: avcC},
		{Codec: media.CodecOpus, SampleRate: 48000, Channels: 2, CodecPrivate: opusHead},
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func demux(t *testing.T, file []byte) (*mp4.Demuxer, []media.Sample) {
	t.Helper()
	d, err := mp4.Open(memSource(file))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	var got []media.Sample
	for i := 0; i < 100000; i++ {
		s, err := d.ReadSample()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("sample %d: %v", i, err)
		}
		got = append(got, s)
	}
	return d, got
}

func check(t *testing.T, file []byte, in []blk) *mp4.Demuxer {
	t.Helper()
	d, got := demux(t, file)
	tr := d.Tracks()
	if len(tr) != 2 || tr[0].Codec != media.CodecH264 || tr[1].Codec != media.CodecOpus {
		t.Fatalf("tracks %+v", tr)
	}
	if tr[0].Width != 320 || tr[0].Height != 240 || tr[1].Channels != 2 || tr[1].SampleRate != 48000 || !bytes.Equal(tr[0].Config, avcC) {
		t.Fatalf("track params %+v", tr)
	}
	if len(got) != len(in) {
		t.Fatalf("%d samples, want %d", len(got), len(in))
	}
	byTrack := map[int][]media.Sample{}
	for _, s := range got {
		byTrack[s.Track] = append(byTrack[s.Track], s)
	}
	for k, id := range []int{tr[0].ID, tr[1].ID} {
		var want []blk
		for _, b := range in {
			if b.track == k {
				want = append(want, b)
			}
		}
		ss := byTrack[id]
		if len(ss) != len(want) {
			t.Fatalf("track %d: %d samples, want %d", k, len(ss), len(want))
		}
		for i, s := range ss {
			w := want[i]
			if s.Key != w.key || !bytes.Equal(s.Data, w.data) {
				t.Fatalf("track %d sample %d: key %v len %d, want key %v len %d", k, i, s.Key, len(s.Data), w.key, len(w.data))
			}
			// Opus pre-skip shifts audio by 312 samples (6.5 ms)
			if dt := s.PTS - w.pts.Truncate(time.Millisecond); dt < -7*time.Millisecond || dt > time.Millisecond {
				t.Fatalf("track %d sample %d: pts %v, want %v", k, i, s.PTS, w.pts)
			}
		}
	}
	return d
}

func TestRoundTrip(t *testing.T) {
	for _, live := range []bool{false, true} {
		m := newAV(t)
		in := genBlocks()
		var file []byte
		for i, b := range in {
			if err := m.Write(b.track, b.pts, 33*time.Millisecond, b.key, b.data); err != nil {
				t.Fatal(err)
			}
			if live && i%11 == 0 {
				file = append(file, m.Take()...)
			}
		}
		m.Close()
		file = append(file, m.Take()...)
		if string(file[4:8]) != "ftyp" {
			t.Fatal("no ftyp")
		}
		d := check(t, file, in)
		if !live && (d.Duration() < 2900*time.Millisecond || d.Duration() > 3100*time.Millisecond) {
			t.Errorf("duration %v", d.Duration())
		}
	}
}

func TestOdd(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Error("no tracks")
	}
	if _, err := New([]Track{{Video: true, Codec: media.CodecVP8}}); err == nil {
		t.Error("vp8 accepted")
	}
	if _, err := New([]Track{{Codec: media.CodecOpus, SampleRate: 48000, Channels: 6}}); err == nil {
		t.Error("6 channels accepted")
	}
	m := newAV(t)
	_ = m.Write(0, time.Second, 0, true, []byte{0, 0, 0, 1, 0x65})
	_ = m.Write(0, 0, 0, false, []byte{0, 0, 0, 1, 0x41})
	_ = m.Write(1, -time.Hour, time.Hour, true, nil)
	_ = m.Write(1, 1<<62, 0, true, []byte{1})
	if err := m.Write(5, 0, 0, true, nil); err == nil {
		t.Error("bad track accepted")
	}
	m.Close()
	if err := m.Write(0, 0, 0, true, nil); !errors.Is(err, ErrClosed) {
		t.Error("write after close")
	}
	demux(t, m.Take())
	// an empty file
	m2 := newAV(t)
	m2.Close()
	d, got := demux(t, m2.Take())
	if len(got) != 0 || len(d.Tracks()) != 2 {
		t.Fatalf("empty file: %d samples, %d tracks", len(got), len(d.Tracks()))
	}
}

// FuzzMux drives the muxer with an operation list decoded from the input
// and parses the output back with our MP4 demuxer.
func FuzzMux(f *testing.F) {
	f.Add([]byte{0, 10, 1, 20, 1, 5, 0, 3, 0, 40, 0, 200, 1, 0, 0, 0})
	f.Add([]byte{0x80, 0xff, 0xff, 0xff, 1, 1, 1, 1})
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 4000 {
			return
		}
		m := newAV(t)
		var file []byte
		var pts [2]time.Duration
		writes, total := 0, 0
		for i := 0; i+3 < len(ops); i += 4 {
			tr := int(ops[i] & 1)
			step := time.Duration(int8(ops[i+1])) * time.Duration(1+int(ops[i]>>1)) * time.Millisecond * 7
			pts[tr] += step
			key := ops[i+2]&1 == 1
			n := int(ops[i+3])
			if ops[i+2]&0x80 != 0 && total < 1<<20 {
				n *= 300 // a few large frames (bounded: keep runs fast)
			}
			total += n
			if ops[i+2]&2 != 0 {
				file = append(file, m.Take()...)
			}
			data := bytes.Repeat([]byte{byte(i)}, n)
			if err := m.Write(tr, pts[tr], time.Duration(ops[i+2])*time.Millisecond, key, data); err == nil {
				writes++
			}
		}
		m.Close()
		file = append(file, m.Take()...)
		_, got := demux(t, file)
		if len(got) != writes {
			t.Fatalf("%d samples back, %d written", len(got), writes)
		}
	})
}
