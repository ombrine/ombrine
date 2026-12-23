package opus

import (
	"errors"
	"math"
	"os"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

func TestParsePacket(t *testing.T) {
	var p packet
	cases := []struct {
		name   string
		data   []byte
		count  int
		sizes  []int
		hasErr bool
	}{
		{"code0", []byte{0x00, 1, 2, 3}, 1, []int{3}, false},
		{"code0 empty", []byte{0x08}, 1, []int{0}, false},
		{"code1", []byte{0x01, 1, 2, 3, 4}, 2, []int{2, 2}, false},
		{"code1 odd", []byte{0x01, 1, 2, 3}, 0, nil, true},
		{"code2", []byte{0x02, 1, 9, 8, 7}, 2, []int{1, 2}, false},
		{"code2 too long", []byte{0x02, 5, 9}, 0, nil, true},
		{"code2 two-byte size", append([]byte{0x02, 252, 1}, make([]byte, 256+3)...), 2, []int{256, 3}, false},
		{"code3 cbr", []byte{0x03, 0x03, 1, 2, 3, 4, 5, 6}, 3, []int{2, 2, 2}, false},
		{"code3 cbr uneven", []byte{0x03, 0x03, 1, 2, 3, 4, 5}, 0, nil, true},
		{"code3 vbr", []byte{0x03, 0x82, 1, 7, 8, 9}, 2, []int{1, 2}, false},
		{"code3 padding", []byte{0x03, 0x41, 2, 7, 8, 0, 0}, 1, []int{2}, false},
		{"code3 padding 255", append([]byte{0x03, 0x41, 255, 0, 5}, make([]byte, 254)...), 1, []int{1}, false},
		{"code3 zero frames", []byte{0x03, 0x00}, 0, nil, true},
		{"code3 too long", []byte{0x1b, 0x03}, 0, nil, true}, // 3 x 60 ms SILK
		{"code3 missing count", []byte{0x03}, 0, nil, true},
		{"code3 bad padding", []byte{0x03, 0x41, 10, 1}, 0, nil, true},
		{"empty", nil, 0, nil, true},
		{"code0 too big", make([]byte, 1277), 0, nil, true},
	}
	for _, c := range cases {
		err := parsePacket(c.data, false, &p)
		if (err != nil) != c.hasErr {
			t.Errorf("%s: err=%v", c.name, err)
			continue
		}
		if err != nil {
			continue
		}
		if p.count != c.count {
			t.Errorf("%s: count %d want %d", c.name, p.count, c.count)
			continue
		}
		for i, s := range c.sizes {
			if len(p.frames[i]) != s {
				t.Errorf("%s: frame %d size %d want %d", c.name, i, len(p.frames[i]), s)
			}
		}
	}
	// Self-delimited: code 0 with an explicit size, followed by junk.
	if err := parsePacket([]byte{0x00, 2, 5, 6, 0xaa, 0xbb}, true, &p); err != nil || p.selfLen != 4 || len(p.frames[0]) != 2 {
		t.Errorf("self-delimited: %v %d", err, p.selfLen)
	}
}

func TestSamplesPerFrame(t *testing.T) {
	want := map[byte]int{0 << 3: 480, 3 << 3: 2880, 12 << 3: 480, 13 << 3: 960, 16 << 3: 120, 19 << 3: 960, 31 << 3: 960}
	for toc, n := range want {
		if got := SamplesPerFrame(toc, 48000); got != n {
			t.Errorf("toc %#x: %d want %d", toc, got, n)
		}
	}
	if n, err := PacketSamples([]byte{0x03, 0x30}, 48000); err == nil {
		t.Errorf("48 x 10 ms SILK accepted: %d", n)
	}
}

func head(ch, family, streams, coupled int, mapping ...byte) []byte {
	b := []byte("OpusHead")
	b = append(b, 1, byte(ch), 0x38, 0x01, 0x80, 0xbb, 0, 0, 0, 0, byte(family))
	if family != 0 {
		b = append(b, byte(streams), byte(coupled))
		b = append(b, mapping...)
	}
	return b
}

func TestParseHead(t *testing.T) {
	h, err := ParseHead(head(2, 0, 0, 0))
	if err != nil || h.Channels != 2 || h.PreSkip != 312 || h.InputRate != 48000 || h.Streams != 1 || h.Coupled != 1 {
		t.Fatalf("stereo head: %+v %v", h, err)
	}
	h, err = ParseHead(head(6, 1, 4, 2, 0, 4, 1, 2, 3, 5))
	if err != nil || h.Streams != 4 || h.Coupled != 2 || len(h.Mapping) != 6 {
		t.Fatalf("5.1 head: %+v %v", h, err)
	}
	bad := [][]byte{
		nil,
		[]byte("OpusHeax\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00"),
		head(3, 0, 0, 0),
		head(0, 0, 0, 0),
		head(6, 1, 4, 2, 0, 4, 1, 2, 3, 6), // mapping out of range
		head(6, 1, 0, 0, 0, 0, 0, 0, 0, 0), // no streams
		head(2, 1, 1, 2, 0, 1),             // coupled > streams
		head(6, 1, 4, 2, 0, 4, 1),          // short mapping
		head(9, 1, 5, 4, 0, 1, 2, 3, 4, 5, 6, 7, 8),
		head(2, 3, 1, 1, 0, 1),
		append([]byte("OpusHead\x10"), head(1, 0, 0, 0)[9:]...), // version 16
	}
	for i, b := range bad {
		if _, err := ParseHead(b); err == nil {
			t.Errorf("bad head %d accepted", i)
		}
	}
	// Muted channel (255) and family 255.
	if _, err := ParseHead(head(3, 255, 1, 1, 0, 1, 255)); err != nil {
		t.Errorf("family 255: %v", err)
	}
}

// goertzelShare returns the share of x's energy at frequency f (Hz).
func goertzelShare(x []float32, f float64) float64 {
	w := 2 * math.Pi * f / 48000
	c := 2 * math.Cos(w)
	var s1, s2, e float64
	for _, v := range x {
		s := float64(v) + c*s1 - s2
		s2, s1 = s1, s
		e += float64(v) * float64(v)
	}
	p := s1*s1 + s2*s2 - c*s1*s2
	if e == 0 {
		return 0
	}
	return 2 * p / (e * float64(len(x)))
}

func channel(x []float32, ch, c int) []float32 {
	out := make([]float32, len(x)/ch)
	for i := range out {
		out[i] = x[i*ch+c]
	}
	return out
}

func TestTestdataStreams(t *testing.T) {
	cases := []struct {
		file   string
		layout audio.Layout
		freqs  []float64 // per WAVE-order output channel
	}{
		{"silk_nb_mono.opus", audio.LayoutMono, []float64{440}},
		{"hybrid_stereo.opus", audio.LayoutStereo, []float64{440, 1000}},
		{"celt_stereo.opus", audio.LayoutStereo, []float64{440, 3000}},
		{"surround51.opus", audio.Layout5_1, []float64{300, 500, 700, 60, 900, 1100}},
	}
	for _, c := range cases {
		out, ch := decodeOggFile(t, "testdata/"+c.file)
		if ch != len(c.freqs) {
			t.Fatalf("%s: %d channels", c.file, ch)
		}
		if len(out)/ch < 20000 {
			t.Fatalf("%s: only %d samples", c.file, len(out)/ch)
		}
		for i, f := range c.freqs {
			x := channel(out, ch, i)[4800:]
			if s := goertzelShare(x, f); s < 0.8 {
				t.Errorf("%s: channel %d: %.0f Hz share %.2f", c.file, i, f, s)
			}
		}
		d := NewDecoder()
		b, _ := os.ReadFile("testdata/" + c.file)
		pk, _, _ := oggPackets(b)
		if err := d.Configure(pk[0], 0, 0); err != nil {
			t.Fatal(err)
		}
		var buf *audio.Buffer
		for _, p := range pk[2:] {
			if buf, _ = d.Decode(media.Sample{Data: p}); buf != nil {
				break
			}
		}
		if buf == nil || buf.Layout != c.layout || buf.SampleRate != 48000 {
			t.Errorf("%s: buffer %+v", c.file, buf)
		}
	}
}

func loadTestPackets(t testing.TB, file string) (head []byte, pk [][]byte) {
	b, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	all, _, err := oggPackets(b)
	if err != nil {
		t.Fatal(err)
	}
	return all[0], all[2:]
}

func TestPreSkipDiscardAndPTS(t *testing.T) {
	h, pk := loadTestPackets(t, "celt_stereo.opus") // 10 ms packets
	d := NewDecoder()
	if err := d.Configure(h, 48000, 2); err != nil {
		t.Fatal(err)
	}
	pre := d.Head().PreSkip
	if pre == 0 || pre >= 480 {
		t.Fatalf("unexpected pre-skip %d", pre)
	}
	b, err := d.Decode(media.Sample{PTS: time.Second, Data: pk[0]})
	if err != nil || b == nil || b.Frames() != 480-pre {
		t.Fatalf("first packet: %v %v", b, err)
	}
	// the trimmed pre-skip does not advance the PTS (Chromium's
	// AudioDiscardHelper); later buffers follow on from the output
	if want := time.Second; b.PTS != want {
		t.Errorf("PTS %v want %v", b.PTS, want)
	}
	b, err = d.Decode(media.Sample{PTS: time.Second + 10*time.Millisecond, Data: pk[1], DiscardPadding: 5 * time.Millisecond})
	if err != nil || b.Frames() != 240 {
		t.Fatalf("discard padding: %v %v", b, err)
	}
	if want := time.Second + samplesToDur(480-pre); b.PTS != want {
		t.Errorf("second PTS %v want %v", b.PTS, want)
	}
	b, err = d.Decode(media.Sample{Data: pk[2], DiscardPadding: time.Second})
	if err != nil || b != nil {
		t.Fatalf("fully discarded packet: %v %v", b, err)
	}
	d.Flush()
	b, _ = d.Decode(media.Sample{PTS: 3 * time.Second, Data: pk[3]})
	if b == nil || b.Frames() != 480-pre || b.PTS != 3*time.Second {
		t.Fatalf("after Flush: %v", b)
	}
	// a jump in packet timestamps re-bases the output
	b, _ = d.Decode(media.Sample{PTS: 5 * time.Second, Data: pk[4]})
	if b == nil || b.PTS != 5*time.Second {
		t.Fatalf("after a gap: %v", b)
	}
}

func TestCorruptAndConceal(t *testing.T) {
	for _, file := range []string{"celt_stereo.opus", "silk_nb_mono.opus", "hybrid_stereo.opus"} {
		h, pk := loadTestPackets(t, file)
		d := NewDecoder()
		if err := d.Configure(h, 0, 0); err != nil {
			t.Fatal(err)
		}
		var last *audio.Buffer
		for _, p := range pk[:20] {
			b, err := d.Decode(media.Sample{Data: p})
			if err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			last = b
		}
		energy := func(x []float32) float64 {
			e := 0.0
			for _, v := range x {
				e += float64(v) * float64(v)
			}
			return e / float64(len(x))
		}
		e0 := energy(last.Data)
		// Corrupt packet: an error wrapping audio.ErrCorrupt.
		if _, err := d.Decode(media.Sample{Data: []byte{0x03, 0x00}}); !errors.Is(err, audio.ErrCorrupt) {
			t.Errorf("%s: corrupt packet: %v", file, err)
		}
		// Concealment fades out.
		var c audio.Concealer = d
		prev := e0
		for i := 0; i < 15; i++ {
			b, err := c.Conceal(20 * time.Millisecond)
			if err != nil || b == nil || b.Frames() != 960 {
				t.Fatalf("%s: conceal: %v %v", file, b, err)
			}
			for _, v := range b.Data {
				if math.IsNaN(float64(v)) || math.Abs(float64(v)) > 2 {
					t.Fatalf("%s: conceal sample %v", file, v)
				}
			}
			// libopus switches from pitch to noise concealment after a
			// few frames, which may raise the level again, but never
			// above the last decoded audio.
			e := energy(b.Data)
			if e > 2*e0 {
				t.Errorf("%s: concealment energy %g > last decoded %g", file, e, e0)
			}
			prev = e
		}
		if prev > e0*0.5 {
			t.Errorf("%s: concealment does not fade: %g -> %g", file, e0, prev)
		}
		// The decoder keeps working.
		if b, err := d.Decode(media.Sample{Data: pk[21]}); err != nil || b == nil {
			t.Errorf("%s: after concealment: %v %v", file, b, err)
		}
	}
}

func TestNotConfigured(t *testing.T) {
	d := NewDecoder()
	if _, err := d.Decode(media.Sample{Data: []byte{1}}); !errors.Is(err, audio.ErrNotConfigured) {
		t.Errorf("got %v", err)
	}
	if err := d.Configure([]byte("junk"), 48000, 2); !errors.Is(err, audio.ErrUnsupported) {
		t.Errorf("bad head: %v", err)
	}
	if err := d.Configure(nil, 48000, 2); err != nil {
		t.Errorf("headless stereo: %v", err)
	}
	if !audio.Supported(media.CodecOpus) {
		t.Error("opus not registered")
	}
}

func TestUnreferencedStreams(t *testing.T) {
	// 254 streams declared, only stream 0 (coupled) feeds the 2 outputs.
	h := head(2, 255, 254, 1, 0, 1)
	d := NewDecoder()
	if err := d.Configure(h, 48000, 0); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, s := range d.ms.streams {
		if s != nil {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d stream decoders allocated", n)
	}
	// One real stereo CELT frame (self-delimited) followed by 253 empty
	// mono frames of the same duration.
	_, pk := loadTestPackets(t, "celt_stereo.opus")
	first := pk[0]
	// Self-delimited version of stream 0: TOC, size, payload.
	sd := append([]byte{first[0] & 0xfc, byte(len(first) - 1)}, first[1:]...)
	if len(first)-1 >= 252 {
		t.Skip("frame too large for the one-byte size used here")
	}
	pkt := append([]byte(nil), sd...)
	for s := 1; s < 254; s++ {
		toc := first[0] & 0xf8 // mono CELT, same duration, code 0
		if s == 253 {
			pkt = append(pkt, toc) // last stream: not self-delimited
		} else {
			pkt = append(pkt, toc, 0)
		}
	}
	b, err := d.Decode(media.Sample{Data: pkt})
	if err != nil || b == nil || b.Channels != 2 || b.Frames() != 480-d.Head().PreSkip {
		t.Fatalf("decode: %v %v", b, err)
	}
	b, err = d.Conceal(10 * time.Millisecond)
	if err != nil || b == nil || b.Frames() != 480 {
		t.Fatalf("conceal: %v %v", b, err)
	}
}

func TestConcealFEC(t *testing.T) {
	// The ffmpeg test stream with LBRR is not in testdata; the hybrid
	// stream exercises the FEC path (falls back to PLC without LBRR).
	h, pk := loadTestPackets(t, "hybrid_stereo.opus")
	d := NewDecoder()
	if err := d.Configure(h, 0, 0); err != nil {
		t.Fatal(err)
	}
	for _, p := range pk[:5] {
		d.Decode(media.Sample{Data: p})
	}
	b, err := d.ConcealFEC(media.Sample{Data: pk[6]}, 20*time.Millisecond)
	if err != nil || b == nil || b.Frames() != 960 {
		t.Fatalf("ConcealFEC: %v %v", b, err)
	}
	if b, err := d.Decode(media.Sample{Data: pk[6]}); err != nil || b == nil {
		t.Fatalf("after FEC: %v %v", b, err)
	}
}
