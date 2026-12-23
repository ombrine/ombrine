package celt_test

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"

	"browser/media/codec/audio/opus"
)

// plcLost is the deterministic loss pattern used to make the references
// (one 0/1 per packet in the loss file): isolated losses, a short burst
// and a long burst (which switches to the noise PLC).
func plcLost(i int) bool {
	return i%11 == 5 || (i >= 200 && i < 206) || (i >= 400 && i < 460)
}

// TestPLCAgainstReference compares CELT decoding and concealment with
// libopus (float build, generic C, FLOAT_APPROX off) on the CELT-only test
// vectors, without and with dropped packets. It needs
// BROWSERGO_AUDIO_VECTORS (opus/testvectorNN.bit) and OPUS_CELTREF_DIR
// holding raw float32 decodes tvNN_CH.f32 and tvNN_loss_CH.f32 (and
// optionally ..._RATE.f32 for other output rates) made by a
// libopus program that mirrors opus_demo's loss handling (a lost packet is
// concealed with OPUS_GET_LAST_PACKET_DURATION samples).
func TestPLCAgainstReference(t *testing.T) {
	vdir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	rdir := os.Getenv("OPUS_CELTREF_DIR")
	if vdir == "" || rdir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS or OPUS_CELTREF_DIR not set")
	}
	for _, tv := range []string{"01", "07", "11"} {
		bit, err := os.ReadFile(filepath.Join(vdir, "opus", "testvector"+tv+".bit"))
		if err != nil {
			t.Fatal(err)
		}
		for _, fs := range []int{48000, 24000, 16000, 12000, 8000} {
			for _, loss := range []bool{false, true} {
				for _, ch := range []int{1, 2} {
					name := fmt.Sprintf("tv%s_%d", tv, ch)
					if loss {
						name = fmt.Sprintf("tv%s_loss_%d", tv, ch)
					}
					if fs != 48000 {
						name += fmt.Sprintf("_%d", fs)
					}
					name += ".f32"
					refb, err := os.ReadFile(filepath.Join(rdir, name))
					if err != nil {
						if fs != 48000 && os.IsNotExist(err) {
							continue
						}
						t.Fatal(err)
					}
					ref := make([]float32, len(refb)/4)
					for i := range ref {
						ref[i] = math.Float32frombits(binary.LittleEndian.Uint32(refb[4*i:]))
					}
					out, starts := decodeWithLoss(t, bit, fs, ch, loss)
					compareF32(t, name, out, ref, starts)
				}
			}
		}
	}
}

func decodeWithLoss(t *testing.T, bit []byte, fs, ch int, loss bool) ([]float32, []int) {
	d, err := opus.NewStreamDecoder(fs, ch)
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]float32, 5760*ch)
	var out []float32
	var starts []int
	lostCount := 0
	for i := 0; len(bit) >= 8; i++ {
		n := int(binary.BigEndian.Uint32(bit))
		if n > len(bit)-8 {
			break
		}
		data := bit[8 : 8+n]
		bit = bit[8+n:]
		if (loss && plcLost(i)) || n == 0 {
			lostCount++
			continue
		}
		for fr := 0; fr <= lostCount; fr++ {
			var k int
			if fr < lostCount {
				k, err = d.Decode(nil, pcm, d.LastPacketDuration(), false)
			} else {
				k, err = d.Decode(data, pcm, 5760, false)
			}
			if err != nil {
				t.Fatalf("packet %d: %v", i, err)
			}
			starts = append(starts, len(out))
			out = append(out, pcm[:k*ch]...)
		}
		lostCount = 0
	}
	return out, starts
}

func compareF32(t *testing.T, name string, out, ref []float32, starts []int) {
	diff, first := 0, -1
	var errE, sigE, maxd float64
	for i := 0; i < min(len(ref), len(out)); i++ {
		dv := float64(out[i]) - float64(ref[i])
		if dv != 0 {
			if first < 0 {
				first = i
			}
			diff++
			maxd = max(maxd, math.Abs(dv))
		}
		errE += dv * dv
		sigE += float64(ref[i]) * float64(ref[i])
	}
	if first >= 0 {
		pk := 0
		for pk+1 < len(starts) && starts[pk+1] <= first {
			pk++
		}
		t.Logf("%s: first difference at sample %d (decode call %d, offset %d): got %g want %g",
			name, first, pk, first-starts[pk], out[first], ref[first])
	}
	snr := 10 * math.Log10(sigE/max(errE, 1e-30))
	t.Logf("%s: %d/%d samples differ (max %.3g), SNR %.1f dB, lengths %d/%d",
		name, diff, len(ref), maxd, snr, len(out), len(ref))
	if len(out) != len(ref) || snr < 80 {
		t.Errorf("%s: output deviates from libopus", name)
	}
}
