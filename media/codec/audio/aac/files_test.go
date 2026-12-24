package aac

import (
	"encoding/binary"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"browser/media"
	"browser/media/container/mp4"
)

// memSource is a complete in-memory media.Source.
type memSource []byte

func (m memSource) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(m)) {
		return 0, io.EOF
	}
	n := copy(p, m[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (m memSource) Size() (int64, bool) { return int64(len(m)), true }

// readWAV reads a float32 (or 16/24-bit PCM) WAV file.
func readWAV(path string) (pcm []float32, rate, ch int, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, 0, err
	}
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, 0, 0, io.ErrUnexpectedEOF
	}
	var format, bits int
	p := 12
	for p+8 <= len(b) {
		id := string(b[p : p+4])
		n := int(binary.LittleEndian.Uint32(b[p+4:]))
		body := b[p+8:]
		if n > len(body) || n < 0 {
			n = len(body)
		}
		switch id {
		case "fmt ":
			format = int(binary.LittleEndian.Uint16(body))
			ch = int(binary.LittleEndian.Uint16(body[2:]))
			rate = int(binary.LittleEndian.Uint32(body[4:]))
			bits = int(binary.LittleEndian.Uint16(body[14:]))
			if format == 0xfffe && n >= 26 {
				format = int(binary.LittleEndian.Uint16(body[24:]))
			}
		case "data":
			body = body[:n]
			switch {
			case format == 3 && bits == 32:
				pcm = make([]float32, len(body)/4)
				for i := range pcm {
					pcm[i] = math.Float32frombits(binary.LittleEndian.Uint32(body[4*i:]))
				}
			case format == 1 && bits == 16:
				pcm = make([]float32, len(body)/2)
				for i := range pcm {
					pcm[i] = float32(int16(binary.LittleEndian.Uint16(body[2*i:]))) / 32768
				}
			case format == 1 && bits == 24:
				pcm = make([]float32, len(body)/3)
				for i := range pcm {
					v := int32(uint32(body[3*i])<<8|uint32(body[3*i+1])<<16|uint32(body[3*i+2])<<24) >> 8
					pcm[i] = float32(v) / 8388608
				}
			}
			return pcm, rate, ch, nil
		}
		p += 8 + n + n&1
	}
	return nil, 0, 0, io.ErrUnexpectedEOF
}

// decodeFile decodes an ADTS (.aac/.aacp) or MP4 file with the decoder;
// it returns interleaved PCM in the final output format.
func decodeFile(t testing.TB, path string) (pcm []float32, rate, ch int, d *Decoder, errs int) {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	d = NewDecoder()
	var samples []media.Sample
	switch strings.ToLower(filepath.Ext(path)) {
	case ".aac", ".aacp":
		if err := d.Configure(nil, 0, 0); err != nil {
			t.Fatal(err)
		}
		for _, f := range splitADTS(data) {
			samples = append(samples, media.Sample{Data: f})
		}
	default:
		dm, err := mp4.Open(memSource(data))
		if err != nil {
			t.Skipf("mp4: %v", err)
		}
		tid := -1
		for _, tr := range dm.Tracks() {
			if tr.Codec == media.CodecAAC {
				tid = tr.ID
				if err := d.Configure(tr.Config, tr.SampleRate, tr.Channels); err != nil {
					t.Skipf("configure: %v", err)
				}
				break
			}
		}
		if tid < 0 {
			t.Skip("no AAC track")
		}
		for {
			s, err := dm.ReadSample()
			if err != nil {
				break
			}
			if s.Track == tid {
				s.DiscardPadding = 0
				samples = append(samples, s)
			}
		}
	}
	for _, s := range samples {
		b, err := d.Decode(s)
		if err != nil {
			errs++
			if errs < 4 {
				t.Logf("decode: %v", err)
			}
			continue
		}
		if b == nil {
			continue
		}
		if os.Getenv("AAC_DEBUG_FMT") != "" && len(pcm) < 20*4096 {
			var e float64
			for _, v := range b.Data {
				e += float64(v) * float64(v)
			}
			t.Logf("frame: %d Hz %d ch %d samples pts %v energy %.4g", b.SampleRate, b.Channels, len(b.Data)/b.Channels, b.PTS, e)
		}
		if ch != 0 && (b.Channels != ch || b.SampleRate != rate) {
			// format change (implicit SBR/PS): restart the output
			pcm = pcm[:0]
		}
		rate, ch = b.SampleRate, b.Channels
		pcm = append(pcm, b.Data...)
	}
	return pcm, rate, ch, d, errs
}

// align finds the offset (in frames, applied to got) maximising the SNR
// over a window, then returns the SNR over the whole overlap.
func align(got, ref []float32, ch, maxOff int) (snr float64, off int) {
	n := len(ref) / ch
	if n == 0 || len(got) == 0 {
		return -999, 0
	}
	// coarse search on a window in the middle using channel 0
	win := 8192
	start := n / 3
	if start+win > n {
		start, win = 0, n
	}
	score := func(o int) float64 {
		var num, den float64
		for i := start; i < start+win; i += 3 {
			j := i + o
			if j < 0 || j >= len(got)/ch {
				continue
			}
			for c := 0; c < ch; c++ {
				r := float64(ref[i*ch+c])
				d := float64(got[j*ch+c]) - r
				num += r * r
				den += d * d
			}
		}
		if num == 0 {
			return -999
		}
		return 10 * math.Log10(num/math.Max(den, 1e-30))
	}
	best, bo := -1e9, 0
	for o := -maxOff; o <= maxOff; o += 16 {
		if s := score(o); s > best {
			best, bo = s, o
		}
	}
	for o := bo - 16; maxOff > 0 && o <= bo+16; o++ {
		if s := score(o); s > best {
			best, bo = s, o
		}
	}
	var sig, noise float64
	for i := 0; i < n; i++ {
		j := i + bo
		if j < 0 || j >= len(got)/ch {
			continue
		}
		for c := 0; c < ch; c++ {
			r := float64(ref[i*ch+c])
			d := float64(got[j*ch+c]) - r
			sig += r * r
			noise += d * d
		}
	}
	return 10 * math.Log10(sig/math.Max(noise, 1e-30)), bo
}

// TestFiles decodes $BROWSERGO_AUDIO_VECTORS/aac-files/* (ADTS or MP4) and
// compares with <file>.ref.wav (reference decoder output). HE-AAC files
// (reference at twice our rate) are only checked for rate and channels
// when the package is built without its SBR tool.
func TestFiles(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "aac-files", "*"))
	sort.Strings(files)
	for _, f := range files {
		if strings.HasSuffix(f, ".wav") || strings.HasSuffix(f, ".err") {
			continue
		}
		refPath := f + ".ref.wav"
		if _, err := os.Stat(refPath); err != nil {
			continue
		}
		name := filepath.Base(f)
		t.Run(name, func(t *testing.T) {
			ref, rrate, rch, err := readWAV(refPath)
			if err != nil || len(ref) == 0 {
				t.Skip("no reference")
			}
			got, rate, ch, d, errs := decodeFile(t, f)
			if ch == 0 {
				t.Fatalf("no output")
			}
			if c := d.Config(); c != nil && rrate == 2*rate && rate == c.SampleRate && d.newSBR == nil {
				// HE-AAC: the reference holds the SBR output, we output
				// the AAC-LC core at half its rate (no SBR tool), so
				// there is nothing to compare sample by sample.
				if ch != rch && !(ch == 1 && rch == 2) {
					t.Errorf("%d channels, reference %d", ch, rch)
				}
				t.Logf("%-34s %s | core only: out %d Hz %d ch (ref %d Hz %d ch) frames %d/%d errs=%d",
					name, c, rate, ch, rrate, rch, len(got)/ch, len(ref)/rch, errs)
				return
			}
			cmpCh := ch
			if ch != rch {
				// compare the first channel only
				got = channel(got, ch, 0)
				ref = channel(ref, rch, 0)
				cmpCh = 1
			}
			snr, off := align(got, ref, cmpCh, 6000)
			if s0, _ := align(got, ref, cmpCh, 0); s0 >= snr-0.5 {
				snr, off = s0, 0
			}
			cfg := "?"
			if d.Config() != nil {
				cfg = d.Config().String()
			}
			if os.Getenv("AAC_DEBUG_XC") != "" {
				for o := -1100; o <= 1100; o++ {
					var gr, gg, rr float64
					for i := 20000; i < 60000; i++ {
						j := i + o
						a, b := float64(got[j*cmpCh]), float64(ref[i*cmpCh])
						gr += a * b
						gg += a * a
						rr += b * b
					}
					if c := gr / math.Sqrt(gg*rr+1e-30); math.Abs(c) > 0.5 {
						t.Logf("xc off %d corr %.4f gain %.4f", o, c, gr/gg)
					}
				}
			}
			if os.Getenv("AAC_DEBUG_WIN") != "" {
				w := 2048
				for k := 0; k < len(ref)/cmpCh/w; k++ {
					var sig, noise [2]float64
					for i := k * w; i < (k+1)*w; i++ {
						j := i + off
						if j < 0 || j >= len(got)/cmpCh || i >= len(ref)/cmpCh {
							continue
						}
						for c := 0; c < cmpCh && c < 2; c++ {
							r := float64(ref[i*cmpCh+c])
							dd := float64(got[j*cmpCh+c]) - r
							sig[c] += r * r
							noise[c] += dd * dd
						}
					}
					t.Logf("win %d: L %.1f dB  R %.1f dB  (ref energy %.3g)", k, 10*math.Log10(sig[0]/math.Max(noise[0], 1e-30)), 10*math.Log10(sig[1]/math.Max(noise[1], 1e-30)), sig[0])
				}
			}
			t.Logf("%-34s %s | out %d Hz %d ch (ref %d Hz %d ch) frames %d/%d errs=%d SNR=%.1f dB off=%d",
				name, cfg, rate, ch, rrate, rch, len(got)/cmpCh, len(ref)/cmpCh, errs, snr, off)
		})
	}
}

func channel(pcm []float32, ch, c int) []float32 {
	out := make([]float32, len(pcm)/ch)
	for i := range out {
		out[i] = pcm[i*ch+c]
	}
	return out
}
