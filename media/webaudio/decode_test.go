package webaudio

import (
	"encoding/binary"
	"math"
	"testing"

	_ "browser/media/codec/audio/pcm"
	_ "browser/media/container/wav"
)

// wav16 builds a 16-bit PCM WAV file.
func wav16(rate, ch int, samples []int16) []byte {
	var b []byte
	le32 := func(v uint32) { b = binary.LittleEndian.AppendUint32(b, v) }
	le16 := func(v uint16) { b = binary.LittleEndian.AppendUint16(b, v) }
	b = append(b, "RIFF"...)
	le32(uint32(36 + 2*len(samples)))
	b = append(b, "WAVEfmt "...)
	le32(16)
	le16(1)
	le16(uint16(ch))
	le32(uint32(rate))
	le32(uint32(rate * ch * 2))
	le16(uint16(ch * 2))
	le16(16)
	b = append(b, "data"...)
	le32(uint32(2 * len(samples)))
	for _, s := range samples {
		le16(uint16(s))
	}
	return b
}

func TestDecodeAudioDataWAV(t *testing.T) {
	const rate, n = 22050, 11025
	s := make([]int16, 2*n)
	for i := 0; i < n; i++ {
		v := int16(16000 * math.Sin(2*math.Pi*1000*float64(i)/rate))
		s[2*i], s[2*i+1] = v, -v
	}
	buf, err := DecodeAudioData(wav16(rate, 2, s), 48000)
	if err != nil {
		t.Fatal(err)
	}
	if buf.Channels() != 2 || buf.Rate != 48000 {
		t.Fatalf("got %d ch at %v Hz", buf.Channels(), buf.Rate)
	}
	if want := n * 48000 / rate; buf.Length < want-2 || buf.Length > want+2 {
		t.Errorf("length %d, want ~%d", buf.Length, want)
	}
	// Check the resampled sine (amplitude 16000/32768) and the inverted
	// right channel.
	amp := 16000.0 / 32768
	for i := 2000; i < buf.Length-2000; i += 97 {
		want := amp * math.Sin(2*math.Pi*1000*float64(i)/48000)
		if math.Abs(float64(buf.Data[0][i])-want) > 2e-3 || math.Abs(float64(buf.Data[1][i])+want) > 2e-3 {
			t.Fatalf("frame %d: %v %v, want %v", i, buf.Data[0][i], buf.Data[1][i], want)
		}
	}
	if _, err := DecodeAudioData([]byte("RIFF\x00\x00\x00\x00WAVEjunk"), 48000); err == nil {
		t.Error("garbage decoded")
	}
	if _, err := DecodeAudioData(nil, 48000); err == nil {
		t.Error("empty input decoded")
	}
}

// FuzzDecodeAudioData: arbitrary bytes through sniffing, demuxing,
// decoding and resampling must fail cleanly.
func FuzzDecodeAudioData(f *testing.F) {
	f.Add(wav16(8000, 1, []int16{0, 1000, -1000, 32767, -32768}))
	f.Add([]byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x02\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		DecodeAudioData(data, 44100)
	})
}
