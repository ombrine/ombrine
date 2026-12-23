package vorbis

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

// oggPackets is a minimal test-only Ogg reader for a single logical
// stream: it returns the packets and the last granule position.
func oggPackets(data []byte) (pkts [][]byte, lastGranule int64) {
	var cur []byte
	for len(data) >= 27 && string(data[:4]) == "OggS" {
		nseg := int(data[26])
		if len(data) < 27+nseg {
			break
		}
		segs := data[27 : 27+nseg]
		body := 0
		for _, s := range segs {
			body += int(s)
		}
		if len(data) < 27+nseg+body {
			break
		}
		g := int64(binary.LittleEndian.Uint64(data[6:]))
		if g != -1 {
			lastGranule = g
		}
		p := data[27+nseg:]
		off := 0
		for _, s := range segs {
			cur = append(cur, p[off:off+int(s)]...)
			off += int(s)
			if s < 255 {
				pkts = append(pkts, cur)
				cur = nil
			}
		}
		data = data[27+nseg+body:]
	}
	return pkts, lastGranule
}

// decodeOggFile decodes a single-stream Ogg Vorbis file to interleaved
// PCM, trimmed to the final granule position.
func decodeOggFile(t testing.TB, data []byte) ([]float32, Info) {
	pkts, last := oggPackets(data)
	if len(pkts) < 3 {
		t.Fatalf("only %d packets", len(pkts))
	}
	d := NewDecoder()
	if err := d.Configure(XiphLace(pkts[0], pkts[1], pkts[2]), 0, 0); err != nil {
		t.Fatalf("configure: %v", err)
	}
	var pcm []float32
	for i, p := range pkts[3:] {
		b, err := d.Decode(media.Sample{Data: p})
		if err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		if b != nil {
			pcm = append(pcm, b.Data...)
		}
	}
	ch := d.Info().Channels
	if n := int(last) * ch; n >= 0 && n < len(pcm) {
		pcm = pcm[:n]
	}
	return pcm, d.Info()
}

func readF32(path string) ([]float32, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f := make([]float32, len(b)/4)
	for i := range f {
		f[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return f, nil
}

func compare(got, want []float32) (maxErr, snr float64) {
	n := len(got)
	if len(want) < n {
		n = len(want)
	}
	var sig, noise float64
	for i := 0; i < n; i++ {
		e := float64(got[i]) - float64(want[i])
		if math.Abs(e) > maxErr {
			maxErr = math.Abs(e)
		}
		sig += float64(want[i]) * float64(want[i])
		noise += e * e
	}
	if noise == 0 {
		return maxErr, math.Inf(1)
	}
	return maxErr, 10 * math.Log10(sig/noise)
}

// TestVectors compares against reference decodes: for every X.ogg in
// $BROWSERGO_AUDIO_VECTORS/vorbis, X.ref.f32 (FFmpeg's decoder) and
// X.lib.f32 (libvorbis), raw float32 little-endian interleaved.
func TestVectors(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "vorbis", "*.ogg"))
	// vorbis-fate: real-world/historic streams (FFmpeg FATE samples,
	// truncated, some chained or floor 0); lengths are not checked.
	fate, _ := filepath.Glob(filepath.Join(dir, "vorbis-fate", "*.ogg"))
	files = append(files, fate...)
	sort.Strings(files)
	if len(files) == 0 {
		t.Skip("no vorbis vectors")
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".ogg")
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		got, info := decodeOggFile(t, data)
		for _, ref := range []string{"ref", "lib"} {
			want, err := readF32(strings.TrimSuffix(f, ".ogg") + "." + ref + ".f32")
			if err != nil {
				continue
			}
			var maxErr, snr float64
			if ref == "lib" {
				// FFmpeg's libvorbis wrapper outputs clipped s16 (scale 32767,
				// read back as /32768): compare unclipped samples loosely.
				// It also keeps the Vorbis channel order: remap to WAVE.
				ch := info.Channels
				re := make([]float32, len(want))
				for i := 0; i+ch <= len(want); i += ch {
					for c := 0; c < ch; c++ {
						re[i+outOrder[ch][c]] = want[i+c]
					}
				}
				maxErr, snr = compareS16(got, re)
			} else {
				maxErr, snr = compare(got, want)
			}
			t.Logf("%-18s %-4s %s: frames got %d want %d, max err %.3g, SNR %.1f dB",
				name, ref, info, len(got)/info.Channels, len(want)/info.Channels, maxErr, snr)
			isFate := strings.Contains(f, "vorbis-fate")
			if len(got) != len(want) && !isFate {
				t.Errorf("%s %s: length %d, want %d", name, ref, len(got), len(want))
			}
			if (ref == "ref" && maxErr > 1e-5) || maxErr > 1.5e-4 {
				t.Errorf("%s %s: max error %g", name, ref, maxErr)
			}
		}
	}
}

func compareS16(got, want []float32) (maxErr, snr float64) {
	n := len(got)
	if len(want) < n {
		n = len(want)
	}
	var sig, noise float64
	for i := 0; i < n; i++ {
		w := float64(want[i]) * 32768 / 32767
		if math.Abs(w) >= 0.9999 {
			continue
		}
		e := float64(got[i]) - w
		if math.Abs(e) > maxErr {
			maxErr = math.Abs(e)
		}
		sig += w * w
		noise += e * e
	}
	if noise == 0 {
		return maxErr, math.Inf(1)
	}
	return maxErr, 10 * math.Log10(sig/noise)
}
