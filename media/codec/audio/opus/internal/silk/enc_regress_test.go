package silk

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"browser/media/codec/audio/opus/internal/ec"
)

// genSynth returns n samples per channel of a deterministic integer-only
// test signal: a glottal pulse train with gliding pitch through two
// formant resonators, unvoiced noise bursts and near-silent stretches.
func genSynth(rate, ch, n int) []int16 {
	var coef [4]int32
	switch rate {
	case 8000:
		coef = [4]int32{27101, 15416, 18298, 14787}
	case 16000:
		coef = [4]int32{30592, 15416, 27737, 14787}
	default:
		coef = [4]int32{31652, 15416, 30746, 14787}
	}
	out := make([]int16, n*ch)
	for c := 0; c < ch; c++ {
		seed := uint32(12345 + 777*c)
		var y1, y2, z1, z2 int32
		phase := 0
		for i := 0; i < n; i++ {
			t := i * 1000 / rate
			f0 := 100 + (t%700)/5 + 20*c
			period := rate / f0
			seg := (t / 250) % 4
			seed = seed*1664525 + 1013904223
			noise := int32(seed>>20) - 2048
			var x int32
			switch seg {
			case 0, 1:
				if phase == 0 {
					x = 9000
				} else if phase < period/8 {
					x = -1200
				}
				x += noise >> 3
			case 2:
				x = noise * 2
			default:
				x = noise >> 6
			}
			phase++
			if phase >= period {
				phase = 0
			}
			y := x + (coef[0]*y1-coef[1]*y2)>>14
			y = max(-(1 << 20), min(1<<20, y))
			y2, y1 = y1, y
			z := y + (coef[2]*z1-coef[3]*z2)>>14
			z = max(-(1 << 20), min(1<<20, z))
			z2, z1 = z1, z
			v := z >> 3
			out[i*ch+c] = int16(max(-32768, min(32767, v)))
		}
	}
	return out
}

// regressCases are the committed libopus reference streams
// (testdata/enc_NAME.bin from the reference harness on genSynth input).
var regressCases = []struct {
	name, pcm string
	args      []string
}{
	{"m48c10", "synth_48000_1.pcm", []string{"rate=48000", "complexity=10", "bitrate=20000"}},
	{"m16c2fec", "synth_16000_1.pcm", []string{"rate=16000", "complexity=2", "bitrate=12000", "frame=160", "fec=1", "loss=10"}},
	{"m8c0dtx", "synth_8000_1.pcm", []string{"rate=8000", "complexity=0", "bitrate=8000", "maxrate=8000", "desrate=8000", "dtx=1"}},
	{"s48c5", "synth_48000_2.pcm", []string{"rate=48000", "ch=2", "complexity=5", "bitrate=24000", "frame=1920"}},
	{"m48c9cbr", "synth_48000_1.pcm", []string{"rate=48000", "complexity=9", "bitrate=16000", "cbr=1", "maxbytes=40", "frame=2880"}},
}

func synthPCM(name string) []int16 {
	switch name {
	case "synth_48000_1.pcm":
		return genSynth(48000, 1, 2*48000)
	case "synth_48000_2.pcm":
		return genSynth(48000, 2, 48000)
	case "synth_16000_1.pcm":
		return genSynth(16000, 1, 2*16000)
	default:
		return genSynth(8000, 1, 2*8000)
	}
}

// TestSilkEncodeWriteSynth writes the synthetic inputs (for regenerating
// the reference streams) when SILKENC_WRITE_SYNTH names a directory.
func TestSilkEncodeWriteSynth(t *testing.T) {
	dir := os.Getenv("SILKENC_WRITE_SYNTH")
	if dir == "" {
		t.Skip("SILKENC_WRITE_SYNTH not set")
	}
	for _, name := range []string{"synth_48000_1.pcm", "synth_48000_2.pcm", "synth_16000_1.pcm", "synth_8000_1.pcm"} {
		pcm := synthPCM(name)
		b := make([]byte, 2*len(pcm))
		for i, v := range pcm {
			binary.LittleEndian.PutUint16(b[2*i:], uint16(v))
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSilkEncodeRegression(t *testing.T) {
	for _, tc := range regressCases {
		want, err := os.ReadFile(filepath.Join("testdata", "enc_"+tc.name+".bin"))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := parseEncRefConfig(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		got := encodeLikeHarness(t, synthPCM(tc.pcm), cfg)
		frames, mis, first, err := comparePackets(got, want)
		if err != nil || mis > 0 {
			t.Errorf("%s: %d/%d frames differ from libopus (first %d) %v", tc.name, mis, frames, first, err)
		}
	}
}

// decodeRoundTrip decodes harness-format packets with the SILK decoder
// and checks each packet's final range against the encoder's.
func decodeRoundTrip(tb testing.TB, packets []byte, cfg encRefConfig, internalRates []int) {
	ps, err := splitPackets(packets)
	if err != nil {
		tb.Fatal(err)
	}
	var d Decoder
	d.Init()
	out := make([]int16, 2*MaxFrameSamples)
	ms := cfg.frame * 1000 / cfg.rate
	for i, p := range ps {
		if len(p.data) == 0 {
			continue
		}
		ctl := DecControl{
			ChannelsAPI:        cfg.ch,
			ChannelsInternal:   cfg.ich,
			APISampleRate:      cfg.rate,
			InternalSampleRate: internalRates[i],
			PayloadSizeMs:      ms,
		}
		var rd ec.Decoder
		rd.Init(p.data)
		nFrames := max(ms/20, 1)
		for f := 0; f < nFrames; f++ {
			if _, err := d.Decode(&ctl, DecodeNormal, f == 0, &rd, out); err != nil {
				tb.Fatalf("packet %d: decode: %v", i, err)
			}
		}
		if rd.Rng() != p.rng {
			tb.Fatalf("packet %d: decoder final range %08x, encoder %08x", i, rd.Rng(), p.rng)
		}
	}
}

// encodeRecordingRates is encodeLikeHarness that also records the internal
// sample rate of each packet.
func encodeRecordingRates(tb testing.TB, pcm []int16, c encRefConfig) ([]byte, []int) {
	var e Encoder
	var ctl EncControl
	if err := e.Init(&ctl); err != nil {
		tb.Fatal(err)
	}
	ctl = EncControl{NChannelsAPI: c.ch, NChannelsInternal: c.ich, APISampleRate: c.rate,
		MaxInternalSampleRate: c.maxrate, MinInternalSampleRate: c.minrate, DesiredInternalSampleRate: c.desrate,
		PayloadSizeMs: c.frame * 1000 / c.rate, BitRate: c.bitrate, PacketLossPercentage: c.loss,
		Complexity: c.complexity, UseInBandFEC: c.fec, LBRRCoded: c.fec, UseDTX: c.dtx, UseCBR: c.cbr,
		MaxBits: c.maxbytes * 8}
	var out bytes.Buffer
	var rates []int
	buf := make([]byte, c.maxbytes)
	var hdr [8]byte
	n := c.frame * c.ch
	for off := 0; off+n <= len(pcm); off += n {
		var enc ec.Encoder
		enc.Init(buf)
		nb := c.maxbytes
		if err := e.Encode(&ctl, pcm[off:off+n], c.frame, &enc, &nb, 0, ActivityActive); err != nil {
			tb.Fatal(err)
		}
		rates = append(rates, ctl.InternalSampleRate)
		if nb == 0 {
			out.Write(make([]byte, 8))
			continue
		}
		enc.Done()
		binary.LittleEndian.PutUint32(hdr[0:], uint32(nb))
		binary.LittleEndian.PutUint32(hdr[4:], enc.Rng())
		out.Write(hdr[:])
		out.Write(buf[:nb])
	}
	return out.Bytes(), rates
}

func TestSilkEncodeRoundTrip(t *testing.T) {
	extra := [][]string{
		{"rate=48000", "complexity=10", "bitrate=40000", "frame=480"},
		{"rate=24000", "complexity=4", "bitrate=14000", "maxrate=12000", "desrate=12000"},
		{"rate=16000", "ch=2", "complexity=8", "bitrate=30000", "frame=960", "fec=1", "loss=20"},
		{"rate=48000", "ch=2", "ich=1", "complexity=1", "bitrate=10000"},
	}
	var all [][]string
	for _, tc := range regressCases {
		all = append(all, tc.args)
	}
	all = append(all, extra...)
	for _, args := range all {
		cfg, err := parseEncRefConfig(args)
		if err != nil {
			t.Fatal(err)
		}
		pcm := genSynth(cfg.rate, cfg.ch, cfg.rate*3/2)
		packets, rates := encodeRecordingRates(t, pcm, cfg)
		decodeRoundTrip(t, packets, cfg, rates)
	}
}
