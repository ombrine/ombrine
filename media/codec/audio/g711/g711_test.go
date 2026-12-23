package g711

import (
	"math"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

// ituMuLaw is the G.711 Table 2a decoded value for a mu-law code, from
// the Recommendation's formula (independent of the Sun-style expansion):
// magnitude ((2q + 33) << seg) - 33 in 14-bit units (scaled by 4 here);
// all bits are inverted on the line, sign bit 1 = positive.
func ituMuLaw(c uint8) int {
	c = ^c
	seg := int(c>>4) & 7
	q := int(c & 15)
	m := ((2*q + 33) << seg) - 33
	if c&0x80 != 0 {
		return -4 * m
	}
	return 4 * m
}

// ituALaw is the G.711 Table 1a decoded value for an A-law code:
// magnitude 2q + 1 (segment 0) or (2q + 33) << (seg - 1) in 12-bit units
// (scaled by 8); even bits are inverted on the line, sign bit 1 =
// positive.
func ituALaw(c uint8) int {
	c ^= 0x55
	seg := int(c>>4) & 7
	q := int(c & 15)
	var m int
	if seg == 0 {
		m = 2*q + 1
	} else {
		m = (2*q + 33) << (seg - 1)
	}
	if c&0x80 != 0 {
		return 8 * m
	}
	return -8 * m
}

func TestDecodeTables(t *testing.T) {
	for c := range 256 {
		if got, want := int(muLawTable[c]), ituMuLaw(uint8(c)); got != want {
			t.Errorf("mu-law %#02x: %d, want %d", c, got, want)
		}
		if got, want := int(aLawTable[c]), ituALaw(uint8(c)); got != want {
			t.Errorf("A-law %#02x: %d, want %d", c, got, want)
		}
	}
	// Spot values of the Recommendation (16-bit scaled).
	if muLawTable[0x00] != -32124 || muLawTable[0x80] != 32124 || muLawTable[0xff] != 0 || muLawTable[0x7f] != 0 {
		t.Error("mu-law end points")
	}
	if aLawTable[0xd5] != 8 || aLawTable[0x55] != -8 || aLawTable[0xaa] != 32256 || aLawTable[0x2a] != -32256 {
		t.Error("A-law end points")
	}
}

// TestEncodeAll checks the table compressors against the reference
// algorithm for every int16 value, and that each value lands in the
// quantization interval whose reconstruction is nearest within the
// segment (|x - decode(encode(x))| bounded by half a step plus the input
// truncation).
func TestEncodeAll(t *testing.T) {
	var src [65536]int16
	for i := range src {
		src[i] = int16(i - 32768)
	}
	var mu, al [65536]byte
	EncodeMuLaw(mu[:], src[:])
	EncodeALaw(al[:], src[:])
	for i, x := range src {
		if mu[i] != muLawCompress(x) {
			t.Fatalf("mu-law %d: %#02x, reference %#02x", x, mu[i], muLawCompress(x))
		}
		if al[i] != aLawCompress(x) {
			t.Fatalf("A-law %d: %#02x, reference %#02x", x, al[i], aLawCompress(x))
		}
		// Error bound: the largest step is 1024 (mu-law, 4 x 256) and
		// 1024 (A-law, 8 x 128); clipping adds up to the overload gap.
		if e := abs(int(x) - int(muLawTable[mu[i]])); e > 1024 && abs(int(x)) < 32124 {
			t.Fatalf("mu-law %d decodes to %d", x, muLawTable[mu[i]])
		}
		if e := abs(int(x) - int(aLawTable[al[i]])); e > 1024 && abs(int(x)) < 32256 {
			t.Fatalf("A-law %d decodes to %d", x, aLawTable[al[i]])
		}
	}
	// Monotonic: larger input never decodes smaller.
	for i := 1; i < len(src); i++ {
		if muLawTable[mu[i]] < muLawTable[mu[i-1]] || aLawTable[al[i]] < aLawTable[al[i-1]] {
			t.Fatalf("not monotonic at %d", src[i])
		}
	}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func TestRoundTripCodes(t *testing.T) {
	for c := range 256 {
		v := muLawTable[c]
		var b [1]byte
		EncodeMuLaw(b[:], []int16{v})
		if muLawTable[b[0]] != v {
			t.Errorf("mu-law %#02x: decode(encode(%d)) = %d", c, v, muLawTable[b[0]])
		}
		if b[0] != uint8(c) && c != 0x7f {
			t.Errorf("mu-law %#02x re-encodes as %#02x", c, b[0])
		}
		v = aLawTable[c]
		EncodeALaw(b[:], []int16{v})
		if b[0] != uint8(c) {
			t.Errorf("A-law %#02x re-encodes as %#02x", c, b[0])
		}
	}
}

func TestFloatEdgeCases(t *testing.T) {
	in := []float32{float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)), 2, -2, 0, 1e-9}
	var mu, al [7]byte
	EncodeMuLawFloat(mu[:], in)
	EncodeALawFloat(al[:], in)
	if mu[1] != 0x80 || mu[2] != 0x00 || mu[3] != 0x80 || mu[4] != 0x00 || mu[5] != 0xff {
		t.Errorf("mu-law edge codes %x", mu)
	}
	if al[1] != 0xaa || al[2] != 0x2a || al[5] != 0xd5 {
		t.Errorf("A-law edge codes %x", al)
	}
}

func TestCodecRegistry(t *testing.T) {
	for _, name := range []string{CodecPCMU, CodecPCMA} {
		enc, err := audio.NewEncoder(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := enc.Configure(audio.EncoderConfig{SampleRate: 16000, Channels: 1}); err == nil {
			t.Error("16 kHz accepted")
		}
		if err := enc.Configure(audio.EncoderConfig{SampleRate: 8000, Channels: 1, FrameDuration: 10 * time.Millisecond}); err != nil {
			t.Fatal(err)
		}
		pcm := make([]float32, 80)
		for i := range pcm {
			pcm[i] = float32(0.5 * math.Sin(2*math.Pi*440*float64(i)/8000))
		}
		buf := make([]byte, 200)
		n, err := enc.Encode(pcm, buf)
		if err != nil || n != 80 {
			t.Fatalf("%s: Encode %d %v", name, n, err)
		}
		dec := audio.New(name)
		if dec == nil {
			t.Fatal("no decoder")
		}
		if err := dec.Configure(nil, 0, 0); err != nil {
			t.Fatal(err)
		}
		b, err := dec.Decode(media.Sample{Data: buf[:n], PTS: time.Second})
		if err != nil || b.Frames() != 80 || b.SampleRate != 8000 || b.PTS != time.Second {
			t.Fatalf("%s: Decode %+v %v", name, b, err)
		}
		var se, ss float64
		for i, v := range b.Data {
			d := float64(v - pcm[i])
			se += d * d
			ss += float64(pcm[i]) * float64(pcm[i])
		}
		if snr := 10 * math.Log10(ss/se); snr < 30 {
			t.Errorf("%s: SNR %.1f dB", name, snr)
		}
	}
}

func BenchmarkEncodeMuLaw(b *testing.B) {
	src := make([]int16, 160)
	for i := range src {
		src[i] = int16(i * 400)
	}
	dst := make([]byte, 160)
	b.SetBytes(160 * 2)
	for b.Loop() {
		EncodeMuLaw(dst, src)
	}
}

func BenchmarkDecodeALawFloat(b *testing.B) {
	src := make([]byte, 160)
	for i := range src {
		src[i] = byte(i)
	}
	dst := make([]float32, 160)
	b.SetBytes(160)
	for b.Loop() {
		DecodeALawFloat(dst, src)
	}
}
