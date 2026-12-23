package opus

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The RFC 6716 / RFC 8251 conformance vectors are not in the repository:
// set BROWSERGO_AUDIO_VECTORS to a directory holding opus/testvectorNN.bit
// and .dec files (opus_testvectors-rfc8251.tar.gz). OPUS_VECTOR_RATES
// (comma-separated, default "48000") selects output rates; OPUS_VECTORS
// (e.g. "01,07") a subset.

type bitPacket struct {
	data       []byte
	finalRange uint32
}

func readBitFile(t testing.TB, name string) []bitPacket {
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var pk []bitPacket
	for len(b) >= 8 {
		n := int(binary.BigEndian.Uint32(b))
		rng := binary.BigEndian.Uint32(b[4:])
		b = b[8:]
		if n < 0 || n > len(b) {
			t.Fatalf("%s: truncated packet", name)
		}
		pk = append(pk, bitPacket{b[:n], rng})
		b = b[n:]
	}
	return pk
}

func readPCM16(t testing.TB, name string) []int16 {
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	s := make([]int16, len(b)/2)
	for i := range s {
		s[i] = int16(binary.LittleEndian.Uint16(b[2*i:]))
	}
	return s
}

func float2int16(x float32) int16 {
	v := math.RoundToEven(float64(x) * 32768)
	return int16(max(-32768, min(32767, v)))
}

// decodeLikeOpusDemo decodes packets as opus_demo -d does and returns the
// int16 output plus the number of final-range mismatches.
func decodeLikeOpusDemo(t testing.TB, pk []bitPacket, fs, ch int) ([]int16, int, int) {
	d, err := NewStreamDecoder(fs, ch)
	if err != nil {
		t.Fatal(err)
	}
	maxFrame := 48000 * 2
	pcm := make([]float32, maxFrame*ch)
	var out []int16
	lostPrev := true
	mismatch, firstBad := 0, -1
	for i, p := range pk {
		lost := len(p.data) == 0
		var n int
		if lost {
			n, err = d.Decode(nil, pcm, d.LastPacketDuration(), false)
		} else {
			n, err = d.Decode(p.data, pcm, maxFrame, false)
		}
		if err != nil {
			t.Errorf("packet %d: %v", i, err)
			n = 0
		}
		for _, v := range pcm[:n*ch] {
			out = append(out, float2int16(v))
		}
		if p.finalRange != 0 && !lost && !lostPrev && d.FinalRange() != p.finalRange {
			if firstBad < 0 {
				firstBad = i
			}
			mismatch++
		}
		lostPrev = lost
	}
	return out, mismatch, firstBad
}

func TestVectors(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	dir = filepath.Join(dir, "opus")
	rates := []int{48000}
	if r := os.Getenv("OPUS_VECTOR_RATES"); r != "" {
		rates = nil
		for _, f := range strings.Split(r, ",") {
			var v int
			fmt.Sscan(f, &v)
			rates = append(rates, v)
		}
	}
	names := []string{"01", "02", "03", "04", "05", "06", "07", "08", "09", "10", "11", "12"}
	if v := os.Getenv("OPUS_VECTORS"); v != "" {
		names = strings.Split(v, ",")
	}
	for _, name := range names {
		base := filepath.Join(dir, "testvector"+name)
		pk := readBitFile(t, base+".bit")
		ref := readPCM16(t, base+".dec")
		refm := readPCM16(t, base+"m.dec")
		for _, fs := range rates {
			for _, ch := range []int{1, 2} {
				out, mism, first := decodeLikeOpusDemo(t, pk, fs, ch)
				q1, _, err1 := opusCompare(ref, out, ch, fs)
				q2, _, err2 := opusCompare(refm, out, ch, fs)
				q := math.Max(q1, q2)
				ok := (err1 == nil && q1 >= 0) || (err2 == nil && q2 >= 0)
				t.Logf("testvector%s fs=%d ch=%d: Q=%.1f (dec %.1f, m.dec %.1f) range mismatches %d/%d (first %d)",
					name, fs, ch, q, q1, q2, mism, len(pk), first)
				if !ok {
					t.Errorf("testvector%s fs=%d ch=%d: quality fails (%v %v)", name, fs, ch, err1, err2)
				}
				if fr := os.Getenv("OPUS_FLOATREF_DIR"); fr != "" {
					// Exactness against libopus (float build) opus_demo output.
					if b, err := os.ReadFile(filepath.Join(fr, fmt.Sprintf("tv%s_%d_%d.pcm", name, fs, ch))); err == nil {
						diff, maxd := 0, 0
						n := min(len(b)/2, len(out))
						for i := 0; i < n; i++ {
							v := int(int16(binary.LittleEndian.Uint16(b[2*i:])))
							if dd := v - int(out[i]); dd != 0 {
								diff++
								maxd = max(maxd, dd, -dd)
							}
						}
						t.Logf("  vs libopus float: %d/%d samples differ (max %d), lengths %d/%d", diff, n, maxd, len(b)/2, len(out))
					}
				}
				if mism != 0 {
					t.Errorf("testvector%s fs=%d ch=%d: %d final range mismatches, first at packet %d", name, fs, ch, mism, first)
				}
			}
		}
	}
}
