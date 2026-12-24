package aac

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"browser/media"
)

// splitADTS returns the ADTS frames of a raw .aac file.
func splitADTS(b []byte) [][]byte {
	var out [][]byte
	for len(b) >= 7 {
		var h ADTSHeader
		if err := h.Parse(b); err != nil || h.FrameLength > len(b) {
			b = b[1:]
			continue
		}
		out = append(out, b[:h.FrameLength])
		b = b[h.FrameLength:]
	}
	return out
}

func readF32(path string) ([]float32, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return out, nil
}

// compare returns the SNR (dB) and max abs error of got against ref,
// trying a few alignments; offset is in frames (got shifted).
func compare(got, ref []float32, ch int) (snr, maxErr float64, offset int) {
	best := -1e9
	for _, off := range []int{0, 1024, -1024, 2048, -2048, 1, -1, 512, -512} {
		var sig, noise, mx float64
		n := 0
		for i := 0; i < len(ref)/ch; i++ {
			j := i + off
			if j < 0 || j >= len(got)/ch {
				continue
			}
			for c := 0; c < ch; c++ {
				r := float64(ref[i*ch+c])
				d := float64(got[j*ch+c]) - r
				sig += r * r
				noise += d * d
				if math.Abs(d) > mx {
					mx = math.Abs(d)
				}
			}
			n++
		}
		if n == 0 || sig == 0 {
			continue
		}
		s := 10 * math.Log10(sig/math.Max(noise, 1e-30))
		if s > best {
			best, maxErr, offset = s, mx, off
		}
	}
	return best, maxErr, offset
}

func decodeADTSFile(t testing.TB, data []byte) ([]float32, int, int, *Decoder) {
	d := NewDecoder()
	if err := d.Configure(nil, 0, 0); err != nil {
		t.Fatal(err)
	}
	var pcm []float32
	rate, ch := 0, 0
	for i, f := range splitADTS(data) {
		b, err := d.Decode(media.Sample{Data: f})
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if b == nil {
			continue
		}
		pcm = append(pcm, b.Data...)
		rate, ch = b.SampleRate, b.Channels
	}
	return pcm, rate, ch, d
}

// TestVectors decodes $BROWSERGO_AUDIO_VECTORS/aac/*.aac and compares with
// the reference decode in the sibling .f32 file (interleaved float32 LE).
func TestVectors(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "aac", "*.aac"))
	sort.Strings(files)
	if len(files) == 0 {
		t.Skip("no vectors")
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".aac")
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			ref, err := readF32(strings.TrimSuffix(f, ".aac") + ".f32")
			if err != nil {
				t.Skip("no reference")
			}
			got, rate, ch, d := decodeADTSFile(t, data)
			he := strings.Contains(name, "he") || strings.Contains(name, "sbr") || strings.Contains(name, "ps")
			if he && d.newSBR == nil {
				// The reference is the SBR decode; without an SBR tool we
				// output the AAC-LC core at the ADTS (core) rate.
				if c := d.Config(); c == nil || rate != c.SampleRate {
					t.Errorf("rate %d, want the core rate", rate)
				}
				t.Skipf("HE-AAC reference needs SBR (not built in): core only, %d Hz %d ch", rate, ch)
			}
			snr, mx, off := compare(got, ref, ch)
			t.Logf("%s: %s rate=%d ch=%d frames=%d/%d SNR=%.1f dB maxerr=%.2g offset=%d", name, d.Config(), rate, ch, len(got)/ch, len(ref)/ch, snr, mx, off)
			if snr < 60 && ch > 2 {
				// Channel order conventions differ for some layouts
				// (ffmpeg reports configuration 7 as 7.1 side/back):
				// match channels individually.
				perm, psnr := matchChannels(got, ref, ch)
				t.Logf("%s: per-channel match %v SNR=%.1f dB", name, perm, psnr)
				snr = psnr
			}
			min := 60.0
			if he {
				min = 20
			}
			if snr < min {
				t.Errorf("SNR %.1f dB below %.0f", snr, min)
			}
		})
	}
}

// matchChannels pairs each decoded channel with the reference channel it
// matches best and returns the permutation and the worst channel SNR.
func matchChannels(got, ref []float32, ch int) ([]int, float64) {
	n := len(ref) / ch
	if g := len(got) / ch; g < n {
		n = g
	}
	perm := make([]int, ch)
	worst := 1e9
	for c := 0; c < ch; c++ {
		best, bi := -1e9, -1
		for rc := 0; rc < ch; rc++ {
			var sig, noise float64
			for i := 0; i < n; i++ {
				r := float64(ref[i*ch+rc])
				d := float64(got[i*ch+c]) - r
				sig += r * r
				noise += d * d
			}
			s := 10 * math.Log10(sig/math.Max(noise, 1e-30))
			if s > best {
				best, bi = s, rc
			}
		}
		perm[c] = bi
		if best < worst {
			worst = best
		}
	}
	return perm, worst
}
