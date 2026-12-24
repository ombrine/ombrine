package webmmux

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"testing"
	"time"

	"browser/media"
	"browser/media/container/webm"
)

// memSource is a complete in-memory media.Source.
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

var opusHead = []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")

type blk struct {
	track int
	pts   time.Duration
	key   bool
	data  []byte
}

// genBlocks returns 3 s of 30 fps video (key frame every 30 frames) and
// 60 ms audio frames, interleaved by timestamp.
func genBlocks() []blk {
	var out []blk
	a := 0
	for v := 0; v < 90; v++ {
		vt := time.Duration(v) * time.Second / 30
		for time.Duration(a)*60*time.Millisecond <= vt {
			at := time.Duration(a) * 60 * time.Millisecond
			out = append(out, blk{1, at, true, []byte{0xfc, byte(a), byte(a >> 8), 1, 2, 3}})
			a++
		}
		out = append(out, blk{0, vt, v%30 == 0, bytes.Repeat([]byte{byte(v)}, 100+v)})
	}
	return out
}

func newAV(t *testing.T) *Muxer {
	t.Helper()
	m, err := New("webm", []Track{
		{Video: true, Codec: media.CodecVP8, Width: 320, Height: 240},
		{Codec: media.CodecOpus, SampleRate: 48000, Channels: 2, CodecPrivate: opusHead},
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func demux(t *testing.T, file []byte) (*webm.Demuxer, []media.Sample) {
	t.Helper()
	d, err := webm.Open(memSource(file))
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
			t.Fatalf("read sample %d: %v", i, err)
		}
		got = append(got, s)
	}
	return d, got
}

func checkRoundTrip(t *testing.T, file []byte, in []blk) *webm.Demuxer {
	t.Helper()
	d, got := demux(t, file)
	tr := d.Tracks()
	if len(tr) != 2 || tr[0].Codec != media.CodecVP8 || tr[1].Codec != media.CodecOpus {
		t.Fatalf("tracks: %+v", tr)
	}
	if tr[0].Width != 320 || tr[0].Height != 240 || tr[1].SampleRate != 48000 || tr[1].Channels != 2 {
		t.Fatalf("track params: %+v", tr)
	}
	if !bytes.Equal(tr[1].Config, opusHead) {
		t.Fatalf("opus config %x", tr[1].Config)
	}
	if len(got) != len(in) {
		t.Fatalf("got %d samples, want %d", len(got), len(in))
	}
	for i, s := range got {
		w := in[i]
		wantTrack := tr[w.track].ID
		if s.Track != wantTrack || s.PTS != w.pts.Truncate(time.Millisecond) || s.Key != w.key || !bytes.Equal(s.Data, w.data) {
			t.Fatalf("sample %d: track %d pts %v key %v len %d; want track %d pts %v key %v len %d",
				i, s.Track, s.PTS, s.Key, len(s.Data), wantTrack, w.pts, w.key, len(w.data))
		}
	}
	return d
}

func TestLiveRoundTrip(t *testing.T) {
	m := newAV(t)
	in := genBlocks()
	var file []byte
	for i, b := range in {
		if err := m.Write(b.track, b.pts, 33*time.Millisecond, b.key, b.data); err != nil {
			t.Fatal(err)
		}
		if i%7 == 0 {
			file = append(file, m.Take()...) // a timeslice
		}
	}
	m.Close()
	file = append(file, m.Take()...)
	// Chromium's live header
	const chromeHead = "1a45dfa39f4286810142f7810142f2810442f381084282847765626d42878104428581021853806701ffffffffffffff"
	if got := hex.EncodeToString(file[:len(chromeHead)/2]); got != chromeHead {
		t.Fatalf("header %s\nwant   %s", got, chromeHead)
	}
	d := checkRoundTrip(t, file, in)
	if d.Duration() != 0 {
		t.Errorf("live file has duration %v", d.Duration())
	}
	if bytes.Contains(file, []byte{0x1C, 0x53, 0xBB, 0x6B}) {
		t.Errorf("live file has Cues")
	}
}

func TestFinalizedRoundTrip(t *testing.T) {
	m := newAV(t)
	in := genBlocks()
	for _, b := range in {
		if err := m.Write(b.track, b.pts, 33*time.Millisecond, b.key, b.data); err != nil {
			t.Fatal(err)
		}
	}
	m.Close()
	file := m.Take()
	if !bytes.HasPrefix(file, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		t.Fatal("no EBML magic")
	}
	// Segment size known and exact
	if got, want := int64(binaryBE(file[40:48])&(1<<56-1)), int64(len(file)-48); got != want {
		t.Fatalf("segment size %d, want %d", got, want)
	}
	d := checkRoundTrip(t, file, in)
	if d.Duration() != 2966*time.Millisecond+33*time.Millisecond {
		t.Errorf("duration %v", d.Duration())
	}
	// three clusters (key frames at 0, 1 s, 2 s) and their cues
	if n := bytes.Count(file, []byte{0x1F, 0x43, 0xB6, 0x75}); n < 3+1 { // + the SeekHead entry
		t.Errorf("%d cluster IDs", n)
	}
	if !bytes.Contains(file, []byte{0x1C, 0x53, 0xBB, 0x6B}) {
		t.Errorf("no Cues")
	}
	// seeking uses the cues
	if err := d.Seek(2100 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	s, err := d.ReadSample()
	if err != nil || s.PTS > 2*time.Second {
		t.Fatalf("after seek: %v %v", s.PTS, err)
	}
}

func binaryBE(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}

func TestEmptyFile(t *testing.T) {
	m, err := New("webm", []Track{{Codec: media.CodecOpus, SampleRate: 48000, Channels: 1, CodecPrivate: opusHead}})
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	file := m.Take()
	d, got := demux(t, file)
	if len(got) != 0 || len(d.Tracks()) != 1 {
		t.Fatalf("samples %d tracks %d", len(got), len(d.Tracks()))
	}
	if err := m.Write(0, 0, 0, true, []byte{1}); !errors.Is(err, ErrClosed) {
		t.Fatalf("write after close: %v", err)
	}
}

func TestPCMMatroska(t *testing.T) {
	if _, err := New("webm", []Track{{Codec: media.CodecPCM, SampleRate: 48000, Channels: 2}}); err == nil {
		t.Fatal("PCM accepted in webm")
	}
	m, err := New("matroska", []Track{{Codec: media.CodecPCM, SampleRate: 48000, Channels: 2}})
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]byte, 480*2*4)
	for i := range pcm {
		pcm[i] = byte(i)
	}
	for i := 0; i < 20; i++ {
		if err := m.Write(0, time.Duration(i)*10*time.Millisecond, 10*time.Millisecond, true, pcm); err != nil {
			t.Fatal(err)
		}
	}
	m.Close()
	d, got := demux(t, m.Take())
	tr := d.Tracks()
	if len(tr) != 1 || tr[0].Codec != media.CodecPCM || tr[0].Channels != 2 || tr[0].SampleRate != 48000 || len(got) != 20 {
		t.Fatalf("tracks %+v, %d samples", tr, len(got))
	}
}

func TestAudioOnlyClusters(t *testing.T) {
	m, err := New("webm", []Track{{Codec: media.CodecOpus, SampleRate: 48000, Channels: 1, CodecPrivate: opusHead}})
	if err != nil {
		t.Fatal(err)
	}
	var in []blk
	for i := 0; i < 1000; i++ { // 60 s
		b := blk{0, time.Duration(i) * 60 * time.Millisecond, true, []byte{0xfc, byte(i)}}
		in = append(in, b)
		if err := m.Write(0, b.pts, 60*time.Millisecond, true, b.data); err != nil {
			t.Fatal(err)
		}
	}
	m.Close()
	file := m.Take()
	_, got := demux(t, file)
	if len(got) != len(in) {
		t.Fatalf("%d samples", len(got))
	}
	for i := range got {
		if got[i].PTS != in[i].pts {
			t.Fatalf("sample %d pts %v want %v", i, got[i].PTS, in[i].pts)
		}
	}
	if n := bytes.Count(file, []byte{0x1F, 0x43, 0xB6, 0x75}); n < 12 {
		t.Errorf("%d clusters for 60 s of audio", n)
	}
}

func TestOddInputs(t *testing.T) {
	m := newAV(t)
	// backwards, negative and huge timestamps, bad tracks, empty frames
	_ = m.Write(0, time.Second, 0, true, []byte{1})
	_ = m.Write(0, 500*time.Millisecond, 0, false, []byte{2})
	_ = m.Write(1, -time.Hour, 0, true, nil)
	_ = m.Write(1, 1<<62, 0, true, []byte{3})
	_ = m.Write(0, 1<<62, 0, true, []byte{4})
	if err := m.Write(2, 0, 0, true, nil); err == nil {
		t.Error("bad track accepted")
	}
	if err := m.Write(-1, 0, 0, true, nil); err == nil {
		t.Error("bad track accepted")
	}
	m.Close()
	_, got := demux(t, m.Take())
	if len(got) != 5 {
		t.Fatalf("%d samples", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i].Track == got[i-1].Track && got[i].PTS < got[i-1].PTS {
			t.Errorf("non-monotonic pts at %d", i)
		}
	}
	if _, err := New("webm", nil); err == nil {
		t.Error("no tracks accepted")
	}
	if _, err := New("mp4", []Track{{Codec: media.CodecOpus, SampleRate: 48000, Channels: 1}}); err == nil {
		t.Error("bad doctype accepted")
	}
	if _, err := New("webm", []Track{{Video: true, Codec: media.CodecH264}}); err == nil {
		t.Error("h264 in webm accepted")
	}
	if _, err := New("webm", []Track{{Codec: media.CodecOpus, SampleRate: 0, Channels: 1}}); err == nil {
		t.Error("0 Hz accepted")
	}
}

func TestLargeElements(t *testing.T) {
	// a CodecPrivate and frames past the 1-byte size range
	m, err := New("webm", []Track{{Video: true, Codec: media.CodecVP9, Width: 8, Height: 8, CodecPrivate: bytes.Repeat([]byte{0x81}, 300)}})
	if err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte{7}, 70000)
	for i := 0; i < 3; i++ {
		_ = m.Write(0, time.Duration(i)*time.Second, time.Second, i == 0, big)
	}
	m.Close()
	d, got := demux(t, m.Take())
	if len(got) != 3 || !bytes.Equal(got[2].Data, big) || d.Tracks()[0].Width != 8 {
		t.Fatalf("%d samples", len(got))
	}
}

// FuzzMux drives the muxer with an operation list decoded from the input
// (track, timestamp step, key flag, frame size, take) and parses the
// output back with our demuxer.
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
			if err := m.Write(tr, pts[tr], time.Duration(ops[i+2])*time.Millisecond, key, bytes.Repeat([]byte{byte(i)}, n)); err == nil {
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
