package vorbis

import (
	"bufio"
	"errors"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

func readTestdata(t testing.TB, name string) []byte {
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// readRef reads testdata/X.ref.txt: total sample count, stride and every
// stride-th sample of FFmpeg's decode.
func readRef(t *testing.T, name string) (total, stride int, vals []float64) {
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	first := true
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		if first {
			fs := strings.Fields(line)
			total, _ = strconv.Atoi(fs[0])
			stride, _ = strconv.Atoi(fs[1])
			first = false
			continue
		}
		v, err := strconv.ParseFloat(line, 64)
		if err != nil {
			t.Fatal(err)
		}
		vals = append(vals, v)
	}
	return
}

func TestTestdataMatchesReference(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ch     int
		rate   int
		frames int
	}{
		{"st44q5", 2, 44100, 44100},
		{"mono8kq0", 1, 8000, 10400},
		// FFmpeg does not trim a single-page stream: 24064 frames.
		{"ch6q-1", 6, 48000, 24000},
	} {
		pcm, info := decodeOggFile(t, readTestdata(t, tc.name+".ogg"))
		if info.Channels != tc.ch || info.SampleRate != tc.rate {
			t.Errorf("%s: info %v", tc.name, info)
		}
		total, stride, ref := readRef(t, tc.name+".ref.txt")
		if len(pcm) != tc.frames*tc.ch || total < len(pcm) {
			t.Errorf("%s: %d samples, want %d (reference %d)", tc.name, len(pcm), tc.frames*tc.ch, total)
		}
		maxErr := 0.0
		for i, v := range ref {
			j := i * stride
			if j >= len(pcm) {
				break
			}
			if e := math.Abs(float64(pcm[j]) - v); e > maxErr {
				maxErr = e
			}
		}
		if maxErr > 2e-6 {
			t.Errorf("%s: max error %g", tc.name, maxErr)
		}
	}
}

func TestDecoderAPI(t *testing.T) {
	pkts, _ := oggPackets(readTestdata(t, "st44q5.ogg"))
	cfg := XiphLace(pkts[0], pkts[1], pkts[2])
	d := audio.New(media.CodecVorbis)
	if d == nil {
		t.Fatal("vorbis not registered")
	}
	if _, err := d.Decode(media.Sample{Data: pkts[3]}); !errors.Is(err, audio.ErrNotConfigured) {
		t.Fatalf("decode before configure: %v", err)
	}
	if err := d.Configure(cfg, 44100, 2); err != nil {
		t.Fatal(err)
	}
	// First packet primes; the second produces output with the sample PTS.
	if b, err := d.Decode(media.Sample{Data: pkts[3]}); b != nil || err != nil {
		t.Fatalf("first packet: %v %v", b, err)
	}
	b, err := d.Decode(media.Sample{Data: pkts[4], PTS: time.Second})
	if err != nil || b == nil {
		t.Fatalf("second packet: %v %v", b, err)
	}
	if b.PTS != time.Second || b.Channels != 2 || b.SampleRate != 44100 || b.Layout != audio.LayoutStereo || b.Frames() == 0 {
		t.Fatalf("buffer %+v", b)
	}
	full := b.Frames()
	// DiscardPadding trims the end.
	d.Flush()
	d.Decode(media.Sample{Data: pkts[3]})
	b, _ = d.Decode(media.Sample{Data: pkts[4], DiscardPadding: time.Duration(10) * time.Second / 44100})
	if b == nil || b.Frames() != full-10 {
		t.Fatalf("discard padding: got %d frames, want %d", b.Frames(), full-10)
	}
	// Corrupt packets return ErrCorrupt and leave the decoder usable.
	d.Decode(media.Sample{Data: []byte{0xfe}}) // floors hit end of packet: silence
	if _, err := d.Decode(media.Sample{Data: []byte{0xff, 1, 2}}); !errors.Is(err, audio.ErrCorrupt) {
		t.Errorf("bad packet type: %v", err)
	}
	if _, err := d.Decode(media.Sample{Data: pkts[5]}); err != nil {
		t.Fatalf("after corrupt packet: %v", err)
	}
	// Alternative configuration forms.
	for name, c := range map[string][]byte{
		"concat":    append(append(append([]byte(nil), pkts[0]...), pkts[1]...), pkts[2]...),
		"len16":     len16(pkts[0], pkts[1], pkts[2]),
		"nocomment": append(append([]byte(nil), pkts[0]...), pkts[2]...),
	} {
		if err := NewDecoder().Configure(c, 0, 0); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, bad := range [][]byte{{2}, {2, 255, 255}, {0, 30, 0}, pkts[0], cfg[:len(cfg)-1]} {
		if len(bad) == 0 {
			continue
		}
		if err := NewDecoder().Configure(bad, 0, 0); err == nil {
			t.Errorf("config %x accepted", bad[:min(len(bad), 8)])
		}
	}
	// In-band headers configure an unconfigured decoder.
	d2 := NewDecoder()
	for _, p := range pkts[:3] {
		if _, err := d2.Decode(media.Sample{Data: p}); err != nil {
			t.Fatal(err)
		}
	}
	if d2.Info().SampleRate != 44100 {
		t.Fatal("in-band configuration failed")
	}
}

func len16(ps ...[]byte) []byte {
	var b []byte
	for _, p := range ps {
		b = append(b, byte(len(p)>>8), byte(len(p)))
		b = append(b, p...)
	}
	return b
}

func TestPacketSizer(t *testing.T) {
	pkts, last := oggPackets(readTestdata(t, "st44q5.ogg"))
	ps, err := NewPacketSizer(pkts[0], pkts[2])
	if err != nil {
		t.Fatal(err)
	}
	total, prev := 0, 0
	for _, p := range pkts[3:] {
		bs := ps.BlockSize(p)
		if bs == 0 {
			t.Fatal("bad block size")
		}
		if prev != 0 {
			total += prev/4 + bs/4
		}
		prev = bs
	}
	if int64(total) < last || int64(total)-last > 2048 {
		t.Fatalf("total %d, last granule %d", total, last)
	}
}

func BenchmarkDecode(b *testing.B) {
	pkts, _ := oggPackets(readTestdata(b, "st44q5.ogg"))
	d := NewDecoder()
	if err := d.Configure(XiphLace(pkts[0], pkts[1], pkts[2]), 0, 0); err != nil {
		b.Fatal(err)
	}
	frames := 0
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d.Flush()
		for _, p := range pkts[3:] {
			buf, err := d.Decode(media.Sample{Data: p})
			if err != nil {
				b.Fatal(err)
			}
			frames += buf.Frames()
		}
	}
	sec := float64(frames) / 44100
	b.ReportMetric(sec/b.Elapsed().Seconds(), "x-realtime")
}
