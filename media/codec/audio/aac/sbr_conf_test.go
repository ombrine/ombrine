// Written by Claude Opus 5.5 (Anthropic) for Ombrine from ISO/IEC 14496-3
// and 3GPP TS 26.404.

package aac

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestSBRConformance decodes the ISO/IEC 14496-26 SBR and PS
// conformance streams in $BROWSERGO_SBR_CONF (al_sbr_*.mp4 together with
// the reference decodes al_sbr_hq_*.wav and al_sbr_ps_*_ur.wav) and
// compares the output sample by sample. It reports the RMS and maximum
// differences in 16-bit LSBs (the ISO/IEC 14496-4 criteria are stated in
// these terms) after aligning the output to the reference.
func TestSBRConformance(t *testing.T) {
	dir := os.Getenv("BROWSERGO_SBR_CONF")
	if dir == "" {
		t.Skip("BROWSERGO_SBR_CONF not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "al_sbr_*.mp4"))
	sort.Strings(files)
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".mp4")
		var refs []string
		if strings.HasPrefix(name, "al_sbr_ps_") {
			// The _new streams re-encode the same excerpt.
			refs = []string{filepath.Join(dir, strings.TrimSuffix(name, "_new")+"_ur.wav")}
		} else {
			base := filepath.Join(dir, strings.Replace(name, "al_sbr_", "al_sbr_hq_", 1))
			refs = []string{base + ".wav"}
			if _, err := os.Stat(refs[0]); err != nil {
				// Multichannel references come as one file per channel.
				refs, _ = filepath.Glob(base + "_[fl]0[0-9].wav")
			}
		}
		if len(refs) == 0 {
			continue
		}
		if _, err := os.Stat(refs[0]); err != nil {
			continue
		}
		t.Run(name, func(t *testing.T) {
			got, rate, ch, _, errs := decodeFile(t, f)
			if ch == 0 {
				t.Fatal("no output")
			}
			var ref []float32
			var rrate, rch int
			if len(refs) == 1 {
				var err error
				ref, rrate, rch, err = readWAV(refs[0])
				if err != nil {
					t.Fatal(err)
				}
			} else {
				ref, rrate, rch = interleaveRefs(t, refs, got, ch)
			}
			if rch == 1 && ch == 2 {
				// Mono SBR streams that do not rule PS out are rendered
				// as two identical channels.
				for i := 0; i+1 < len(got); i += 2 {
					if got[i] != got[i+1] {
						t.Fatalf("mono stream: channels differ at frame %d", i/2)
					}
				}
				got, ch = channel(got, 2, 0), 1
			}
			if rrate != rate || rch != ch {
				t.Errorf("output %d Hz %d ch, reference %d Hz %d ch", rate, ch, rrate, rch)
				return
			}
			_, off := align(got, ref, ch, 4096)
			if r0, _, _ := lsbDiff(got, ref, ch, 0); r0 < 1 {
				off = 0
			}
			rms, peak, n := lsbDiff(got, ref, ch, off)
			if os.Getenv("SBR_CONF_WIN") != "" && peak > 1 {
				// Debugging aid: list the 2048-frame windows that differ
				// (and with SBR_CONF_SLOTS the largest difference per
				// 64-sample slot).
				for w := 0; w*2048 < len(ref)/ch; w++ {
					a, b := w*2048*ch, min((w+1)*2048*ch, len(ref))
					if b > len(got) {
						break
					}
					r, p, _ := lsbDiff(got[a:b], ref[a:b], ch, 0)
					if p > 1 {
						t.Logf("window %d (frame %d): RMS %.2f max %.0f", w, w*2048, r, p)
						if os.Getenv("SBR_CONF_SLOTS") != "" {
							for c := 0; c < ch; c++ {
								line := ""
								for sl := 0; sl < 32; sl++ {
									var m float64
									for i := 0; i < 64; i++ {
										k := a + (sl*64+i)*ch + c
										if k < len(got) {
											m = math.Max(m, math.Abs(float64(got[k]-ref[k]))*32768)
										}
									}
									line += " " + strconv.Itoa(int(m+0.5))
								}
								t.Logf("  ch%d slots:%s", c, line)
							}
						}
					}
				}
			}
			t.Logf("%-32s %d Hz %d ch off=%d frames=%d errs=%d RMS=%.3f LSB max=%.2f LSB",
				name, rate, ch, off, n, errs, rms, peak)
			// ISO/IEC 14496-4 criterion at 16 bits: RMS of the difference
			// below 2^-15/sqrt(12). The largest difference is 1.3 LSB
			// (al_sbr_sr_32_2_fsaac16, one frame with a strong component
			// at the core Nyquist frequency); the others stay below one.
			if off != 0 || rms > 1/math.Sqrt(12) || peak >= 2 {
				t.Errorf("%s: not conformant (off %d, RMS %.3f LSB, max %.0f LSB)", name, off, rms, peak)
			}
		})
	}
}

// interleaveRefs reads per-channel mono references into one interleaved
// signal. The files follow the stream's element order (front channels,
// then LFE), which differs from the decoder's output order, so each
// output channel of got is paired with the reference closest to it.
func interleaveRefs(t *testing.T, refs []string, got []float32, ch int) ([]float32, int, int) {
	var chans [][]float32
	rate, n := 0, -1
	for _, r := range refs {
		pcm, rr, rc, err := readWAV(r)
		if err != nil || rc != 1 {
			t.Fatalf("%s: %v (%d ch)", r, err, rc)
		}
		rate = rr
		if n < 0 || len(pcm) < n {
			n = len(pcm)
		}
		chans = append(chans, pcm)
	}
	if len(chans) == ch {
		used := make([]bool, len(chans))
		order := make([][]float32, ch)
		for c := 0; c < ch; c++ {
			out := channel(got, ch, c)
			best, bestRMS := -1, math.Inf(1)
			for r := range chans {
				if used[r] {
					continue
				}
				if rms, _, _ := lsbDiff(out, chans[r][:n], 1, 0); rms < bestRMS {
					best, bestRMS = r, rms
				}
			}
			used[best] = true
			order[c] = chans[best]
		}
		chans = order
	}
	out := make([]float32, n*len(chans))
	for i := 0; i < n; i++ {
		for c := range chans {
			out[i*len(chans)+c] = chans[c][i]
		}
	}
	return out, rate, len(chans)
}

// lsbDiff returns the RMS and the largest absolute difference between got
// (shifted by off frames) and ref, in units of 2^-15, over the frames
// both cover.
func lsbDiff(got, ref []float32, ch, off int) (rms, peak float64, n int) {
	var sum float64
	for i := 0; i < len(ref)/ch; i++ {
		j := i + off
		if j < 0 || j >= len(got)/ch {
			continue
		}
		for c := 0; c < ch; c++ {
			d := (float64(got[j*ch+c]) - float64(ref[i*ch+c])) * 32768
			sum += d * d
			peak = math.Max(peak, math.Abs(d))
		}
		n++
	}
	if n == 0 {
		return math.Inf(1), math.Inf(1), 0
	}
	return math.Sqrt(sum / float64(n*ch)), peak, n
}
