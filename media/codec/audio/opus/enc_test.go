package opus

import (
	"math"
	"math/rand"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

// encTestSignal is a deterministic speech-like test signal: a gliding
// harmonic tone with syllable-rate amplitude modulation, noise bursts and
// pauses (exercises VAD, DTX, transients and pitch tracking).
func encTestSignal(fs, ch int, dur time.Duration) []float32 {
	n := int(int64(fs) * int64(dur) / int64(time.Second))
	out := make([]float32, n*ch)
	r := rand.New(rand.NewSource(1))
	ph := 0.0
	for i := 0; i < n; i++ {
		t := float64(i) / float64(fs)
		f0 := 140 + 40*math.Sin(2*math.Pi*0.7*t)
		ph += 2 * math.Pi * f0 / float64(fs)
		env := 0.5 + 0.5*math.Sin(2*math.Pi*4*t)
		if math.Mod(t, 2) > 1.6 {
			env = 0 // pause
		}
		var v float64
		for h := 1; h <= 12; h++ {
			if f0*float64(h) < float64(fs)/2 {
				v += math.Sin(float64(h)*ph) / float64(h)
			}
		}
		v *= 0.25 * env
		if math.Mod(t, 1) < 0.08 {
			v += 0.1 * (r.Float64()*2 - 1) // fricative-like burst
		}
		for c := 0; c < ch; c++ {
			g := 1.0
			if c == 1 {
				g = 0.8
			}
			out[i*ch+c] = float32(v * g)
		}
	}
	return out
}

func encSNR(ref, dec []float32, delay int) float64 {
	var s, e float64
	for i := 0; i+delay < len(dec) && i < len(ref); i++ {
		x := float64(ref[i])
		y := float64(dec[i+delay])
		s += x * x
		e += (x - y) * (x - y)
	}
	if e == 0 {
		return 99
	}
	return 10 * math.Log10(s/e)
}

type encCase struct {
	name                string
	app, fs, ch         int
	frameMs             float64
	bitrate, complexity int
	vbr, fec, dtx       bool
	loss, force         int
	minSNR              float64 // <= 0: not checked (SILK is not waveform matching)
}

func runEncCase(t *testing.T, c encCase) (kbps float64, snr float64, sizes []int) {
	e, err := NewStreamEncoder(c.fs, c.ch, c.app)
	if err != nil {
		t.Fatal(err)
	}
	e.SetBitrate(c.bitrate)
	e.SetComplexity(c.complexity)
	e.SetVBR(c.vbr)
	if c.fec {
		e.SetInbandFEC(1)
	}
	e.SetPacketLossPerc(c.loss)
	e.SetDTX(c.dtx)
	if c.force != 0 {
		e.SetForceMode(c.force)
	}
	d, err := NewStreamDecoder(c.fs, c.ch)
	if err != nil {
		t.Fatal(err)
	}
	frame := int(float64(c.fs) * c.frameMs / 1000)
	sig := encTestSignal(c.fs, c.ch, 4*time.Second)
	nf := len(sig) / (frame * c.ch)
	dec := make([]float32, 0, len(sig))
	pcm := make([]float32, frame*c.ch)
	buf := make([]byte, 1500)
	total := 0
	for i := 0; i < nf; i++ {
		n, err := e.Encode(sig[i*frame*c.ch:(i+1)*frame*c.ch], frame, buf)
		if err != nil {
			t.Fatalf("%s frame %d: %v", c.name, i, err)
		}
		total += n
		sizes = append(sizes, n)
		var got int
		if n <= 2 && e.FinalRange() == 0 {
			got, err = d.Decode(nil, pcm, frame, false) // DTX: conceal
		} else {
			got, err = d.Decode(buf[:n], pcm, frame, false)
			if err == nil && d.FinalRange() != e.FinalRange() {
				t.Fatalf("%s frame %d: final range enc %08x dec %08x", c.name, i, e.FinalRange(), d.FinalRange())
			}
		}
		if err != nil || got != frame {
			t.Fatalf("%s frame %d: decode %d, %v", c.name, i, got, err)
		}
		dec = append(dec, pcm[:got*c.ch]...)
	}
	kbps = float64(total*8) / (float64(nf*frame) / float64(c.fs)) / 1000
	snr = encSNR(sig, dec, e.Lookahead()*c.ch)
	return
}

var celtEncCases = []encCase{
	{name: "rld-48k-mono-20ms-64k", app: ApplicationRestrictedLowDelay, fs: 48000, ch: 1, frameMs: 20, bitrate: 64000, complexity: 10, vbr: true, minSNR: 10},
	{name: "rld-48k-stereo-10ms-96k-cbr", app: ApplicationRestrictedLowDelay, fs: 48000, ch: 2, frameMs: 10, bitrate: 96000, complexity: 9, minSNR: 8},
	{name: "audio-celt-48k-mono-60ms", app: ApplicationAudio, fs: 48000, ch: 1, frameMs: 60, bitrate: 48000, complexity: 9, vbr: true, force: modeCELT, minSNR: 8},
	{name: "audio-celt-24k-stereo-40ms-cbr", app: ApplicationAudio, fs: 24000, ch: 2, frameMs: 40, bitrate: 64000, complexity: 5, force: modeCELT, minSNR: 8},
	{name: "rld-16k-mono-5ms", app: ApplicationRestrictedLowDelay, fs: 16000, ch: 1, frameMs: 5, bitrate: 48000, complexity: 3, vbr: true, minSNR: 6},
	{name: "rld-8k-mono-2.5ms-cbr", app: ApplicationRestrictedLowDelay, fs: 8000, ch: 1, frameMs: 2.5, bitrate: 32000, complexity: 0, minSNR: 4},
}

func TestEncoderRoundTripCELT(t *testing.T) {
	for _, c := range celtEncCases {
		kbps, snr, _ := runEncCase(t, c)
		t.Logf("%s: %.1f kb/s, SNR %.1f dB", c.name, kbps, snr)
		if snr < c.minSNR {
			t.Errorf("%s: SNR %.1f dB < %.1f", c.name, snr, c.minSNR)
		}
	}
}

var silkEncCases = []encCase{
	{name: "voip-48k-mono-20ms-24k", app: ApplicationVoIP, fs: 48000, ch: 1, frameMs: 20, bitrate: 24000, complexity: 9, vbr: true},
	{name: "voip-48k-mono-20ms-32k-fec", app: ApplicationVoIP, fs: 48000, ch: 1, frameMs: 20, bitrate: 32000, complexity: 9, vbr: true, fec: true, loss: 10},
	{name: "voip-16k-mono-20ms-16k-dtx", app: ApplicationVoIP, fs: 16000, ch: 1, frameMs: 20, bitrate: 16000, complexity: 9, vbr: true, dtx: true},
	{name: "voip-48k-stereo-60ms-cbr", app: ApplicationVoIP, fs: 48000, ch: 2, frameMs: 60, bitrate: 40000, complexity: 5},
	{name: "voip-48k-mono-10ms-hybrid", app: ApplicationVoIP, fs: 48000, ch: 1, frameMs: 10, bitrate: 40000, complexity: 9, vbr: true, force: modeHybrid},
	{name: "voip-8k-mono-40ms-c0", app: ApplicationVoIP, fs: 8000, ch: 1, frameMs: 40, bitrate: 12000, complexity: 0, vbr: true},
}

// TestEncoderRoundTripSILK checks SILK, hybrid, FEC and DTX packets decode
// with our decoder to the same final range (SILK does not match the
// waveform, so SNR is only logged).
func TestEncoderRoundTripSILK(t *testing.T) {
	for _, c := range silkEncCases {
		kbps, snr, _ := runEncCase(t, c)
		t.Logf("%s: %.1f kb/s, SNR %.1f dB", c.name, kbps, snr)
	}
}

func TestEncoderCBRSizes(t *testing.T) {
	for _, br := range []int{16000, 32000, 64000, 128000} {
		c := encCase{name: "cbr", app: ApplicationRestrictedLowDelay, fs: 48000, ch: 1, frameMs: 20, bitrate: br, complexity: 9}
		_, _, sizes := runEncCase(t, c)
		want := br / 8 / 50
		for i, n := range sizes {
			if n != want {
				t.Fatalf("CBR %d: frame %d is %d bytes, want %d", br, i, n, want)
			}
		}
	}
}

func TestEncoderVBRRate(t *testing.T) {
	for _, br := range []int{24000, 48000, 96000} {
		c := encCase{name: "vbr", app: ApplicationRestrictedLowDelay, fs: 48000, ch: 1, frameMs: 20, bitrate: br, complexity: 9, vbr: true}
		kbps, _, _ := runEncCase(t, c)
		if r := kbps * 1000 / float64(br); r < 0.8 || r > 1.2 {
			t.Errorf("VBR %d: average %.1f kb/s", br, kbps)
		}
	}
}

func TestEncoderAllocs(t *testing.T) {
	e, _ := NewStreamEncoder(48000, 2, ApplicationAudio)
	e.SetComplexity(10)
	sig := encTestSignal(48000, 2, time.Second)
	buf := make([]byte, 1500)
	i := 0
	allocs := testing.AllocsPerRun(40, func() {
		off := (i % 40) * 1920
		e.Encode(sig[off:off+1920], 960, buf)
		i++
	})
	if allocs != 0 {
		t.Errorf("Encode allocates %.1f times per frame", allocs)
	}
}

func TestEncoderRegistry(t *testing.T) {
	enc, err := audio.NewEncoder(media.CodecOpus)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	if err := enc.Configure(audio.EncoderConfig{SampleRate: 48000, Channels: 1, Bitrate: 32000, Voice: true,
		FrameDuration: 20 * time.Millisecond, FEC: true, DTX: true, ExpectedLossPercent: 10}); err != nil {
		t.Fatal(err)
	}
	if la := enc.Lookahead(); la != 312 {
		t.Errorf("lookahead %d, want 312", la)
	}
	buf := make([]byte, 1500)
	if _, err := enc.Encode(make([]float32, 959), buf); err == nil {
		t.Error("short frame accepted")
	}
	if err := enc.Configure(audio.EncoderConfig{SampleRate: 44100, Channels: 1}); err == nil {
		t.Error("44.1 kHz accepted")
	}
	if err := enc.Configure(audio.EncoderConfig{SampleRate: 48000, Channels: 1, FrameDuration: 7 * time.Millisecond}); err == nil {
		t.Error("7 ms accepted")
	}
}

func benchEncode(b *testing.B, fs, ch, app, bitrate, complexity, force int) {
	e, _ := NewStreamEncoder(fs, ch, app)
	e.SetBitrate(bitrate)
	e.SetComplexity(complexity)
	if force != 0 {
		e.SetForceMode(force)
	}
	frame := fs / 50
	sig := encTestSignal(fs, ch, 2*time.Second)
	nf := len(sig) / (frame * ch)
	buf := make([]byte, 1500)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		k := i % nf
		if _, err := e.Encode(sig[k*frame*ch:(k+1)*frame*ch], frame, buf); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/20e6*100, "%core")
}

func BenchmarkEncodeCELT48kMono64k(b *testing.B) {
	benchEncode(b, 48000, 1, ApplicationAudio, 64000, 9, modeCELT)
}

func BenchmarkEncodeCELT48kStereo128kC10(b *testing.B) {
	benchEncode(b, 48000, 2, ApplicationAudio, 128000, 10, modeCELT)
}

// BenchmarkEncodeVoIP48kMono32k is libwebrtc's default send configuration
// (48 kHz mono, 20 ms, 32 kb/s, complexity 9, VoIP: SILK wideband or
// hybrid depending on the signal).
func BenchmarkEncodeVoIP48kMono32k(b *testing.B) {
	benchEncode(b, 48000, 1, ApplicationVoIP, 32000, 9, 0)
}

func BenchmarkEncodeHybrid48kMono40k(b *testing.B) {
	benchEncode(b, 48000, 1, ApplicationVoIP, 40000, 9, modeHybrid)
}

func BenchmarkEncodeSILK16kMono16kC10(b *testing.B) {
	benchEncode(b, 16000, 1, ApplicationVoIP, 16000, 10, modeSILK)
}

// TestEncoderFECRecovery drops every 7th packet and checks that decoding
// the next packet's in-band FEC (LBRR) data recovers the lost frame much
// better than plain concealment.
func TestEncoderFECRecovery(t *testing.T) {
	for _, br := range []int{24000, 32000} {
		e, _ := NewStreamEncoder(48000, 1, ApplicationVoIP)
		e.SetBitrate(br)
		e.SetInbandFEC(1)
		e.SetPacketLossPerc(15)
		const frame = 960
		sig := encTestSignal(48000, 1, 4*time.Second)
		var pkts [][]byte
		for i := 0; (i+1)*frame <= len(sig); i++ {
			buf := make([]byte, 1500)
			n, err := e.Encode(sig[i*frame:(i+1)*frame], frame, buf)
			if err != nil {
				t.Fatal(err)
			}
			pkts = append(pkts, buf[:n])
		}
		ref, _ := NewStreamDecoder(48000, 1)
		fec, _ := NewStreamDecoder(48000, 1)
		plc, _ := NewStreamDecoder(48000, 1)
		a := make([]float32, frame)
		b := make([]float32, frame)
		c := make([]float32, frame)
		var errFEC, errPLC, energy float64
		for i, p := range pkts {
			ref.Decode(p, a, frame, false)
			if i%7 == 3 && i+1 < len(pkts) {
				fec.Decode(pkts[i+1], b, frame, true)
				plc.Decode(nil, c, frame, false)
				for k := range a {
					energy += float64(a[k]) * float64(a[k])
					errFEC += (float64(a[k]) - float64(b[k])) * (float64(a[k]) - float64(b[k]))
					errPLC += (float64(a[k]) - float64(c[k])) * (float64(a[k]) - float64(c[k]))
				}
				continue
			}
			fec.Decode(p, b, frame, false)
			plc.Decode(p, c, frame, false)
		}
		snrFEC := 10 * math.Log10(energy/errFEC)
		snrPLC := 10 * math.Log10(energy/errPLC)
		t.Logf("%d b/s: lost-frame SNR vs lossless decode: FEC %.1f dB, PLC %.1f dB", br, snrFEC, snrPLC)
		if snrFEC < snrPLC+3 {
			t.Errorf("%d b/s: FEC does not help (FEC %.1f dB, PLC %.1f dB)", br, snrFEC, snrPLC)
		}
	}
}

// TestEncoderDTX checks DTX: after 200 ms of silence the encoder emits
// 1-byte packets, refreshes at least every 400 ms, and reports InDTX.
func TestEncoderDTX(t *testing.T) {
	for _, cx := range []int{5, 9} { // SILK DTX below complexity 7, Opus DTX above
		e, _ := NewStreamEncoder(48000, 1, ApplicationVoIP)
		e.SetBitrate(32000)
		e.SetComplexity(cx)
		e.SetDTX(true)
		const frame = 960
		sig := encTestSignal(48000, 1, 1*time.Second)
		sig = append(sig, make([]float32, 48000*2)...) // 2 s of digital silence
		buf := make([]byte, 1500)
		dtx, run, maxRun := 0, 0, 0
		inDTX := false
		for i := 0; (i+1)*frame <= len(sig); i++ {
			n, err := e.Encode(sig[i*frame:(i+1)*frame], frame, buf)
			if err != nil {
				t.Fatal(err)
			}
			if n <= 2 {
				dtx++
				run++
				maxRun = max(maxRun, run)
			} else {
				run = 0
			}
			if i == 140 {
				inDTX = e.InDTX()
			}
		}
		t.Logf("complexity %d: %d DTX frames of 150, longest run %d", cx, dtx, maxRun)
		if dtx < 70 || maxRun > 20 || !inDTX {
			t.Errorf("complexity %d: DTX frames %d, longest run %d, InDTX %v", cx, dtx, maxRun, inDTX)
		}
	}
}
