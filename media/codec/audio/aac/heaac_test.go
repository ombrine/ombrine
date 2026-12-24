package aac

import (
	"math/rand"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

// HE-AAC and HE-AAC v2 streams for the tests are built from the AAC-LC
// testdata: every raw_data_block gets a fill element with an
// EXT_SBR_DATA payload (a plausible sbr_header followed by filler bits)
// after its channel element, as an HE-AAC encoder writes it. Without an
// SBR tool the decoder must output exactly the LC decode of the core.

func bitAt(b []byte, i int) uint32 { return uint32(b[i>>3]>>(7-uint(i&7))) & 1 }

// endBit returns the bit position of the END element of a raw_data_block
// whose padding bits are zero (as encoders write them).
func endBit(t *testing.T, raw []byte) int {
	for p := len(raw)*8 - 1; p >= 2; p-- {
		if bitAt(raw, p) == 0 {
			continue
		}
		if bitAt(raw, p-1) != 1 || bitAt(raw, p-2) != 1 {
			t.Fatalf("no END element at the end of the raw_data_block")
		}
		return p - 2
	}
	t.Fatalf("empty raw_data_block")
	return 0
}

// sbrPayload returns the bits of a test sbr_extension_data (without
// extension_type): bs_header_flag, an sbr_header and n filler bytes.
func sbrPayload(rng *rand.Rand, n int) *bitWriter {
	w := &bitWriter{}
	w.put(1, 1) // bs_header_flag
	w.put(1, 1) // bs_amp_res
	w.put(5, 4) // bs_start_freq
	w.put(9, 4) // bs_stop_freq
	w.put(0, 3) // bs_xover_band
	w.put(0, 2) // bs_reserved
	w.put(0, 1) // bs_header_extra_1
	w.put(0, 1) // bs_header_extra_2
	for i := 0; i < n; i++ {
		w.put(uint32(rng.Intn(256)), 8)
	}
	return w
}

// withSBR inserts a fill element carrying payload (extension_type
// EXT_SBR_DATA) before the END element of raw.
func withSBR(t *testing.T, raw []byte, payload *bitWriter) []byte {
	end := endBit(t, raw)
	var w bitWriter
	for i := 0; i < end; i++ {
		w.put(bitAt(raw, i), 1)
	}
	cnt := (4 + payload.n + 7) / 8
	w.put(idFIL, 3)
	if cnt < 15 {
		w.put(uint32(cnt), 4)
	} else {
		w.put(15, 4)
		w.put(uint32(cnt-14), 8)
	}
	w.put(extSBR, 4)
	for i := 0; i < payload.n; i++ {
		w.put(bitAt(payload.b, i), 1)
	}
	for i := 4 + payload.n; i < 8*cnt; i++ {
		w.put(0, 1)
	}
	w.put(idEND, 3)
	for w.n%8 != 0 {
		w.put(0, 1)
	}
	return w.b
}

// adtsWrap puts raw in an ADTS frame (no CRC) with h's stream parameters.
func adtsWrap(h *ADTSHeader, raw []byte) []byte {
	n := 7 + len(raw)
	out := make([]byte, n)
	out[0] = 0xff
	out[1] = 0xf1
	out[2] = byte(h.ObjectType-1)<<6 | byte(h.RateIndex)<<2 | byte(h.ChannelConfig>>2)
	out[3] = byte(h.ChannelConfig&3)<<6 | byte(n>>11)
	out[4] = byte(n >> 3)
	out[5] = byte(n&7)<<5 | 0x1f
	out[6] = 0xfc
	copy(out[7:], raw)
	return out
}

// heStream is an HE-AAC test stream built from an LC testdata file.
type heStream struct {
	hdr      ADTSHeader
	raw      [][]byte // raw_data_blocks with SBR fill elements
	adts     [][]byte // the same in ADTS frames (implicit signalling)
	payloads []*bitWriter
	ref      []float32 // LC decode of the original file
	refCh    int
}

func makeHEStream(t *testing.T, name string, payloadBytes int) *heStream {
	data := readTestdata(t, name)
	s := &heStream{}
	s.ref, _, s.refCh, _ = decodeADTSFile(t, data)
	rng := rand.New(rand.NewSource(int64(len(name))))
	for i, f := range splitADTS(data) {
		var h ADTSHeader
		if err := h.Parse(f); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			s.hdr = h
		}
		p := sbrPayload(rng, payloadBytes+i%7)
		r := withSBR(t, f[h.HeaderLength:h.FrameLength], p)
		s.payloads = append(s.payloads, p)
		s.raw = append(s.raw, r)
		s.adts = append(s.adts, adtsWrap(&h, r))
	}
	return s
}

// ascAOT5 returns an AudioSpecificConfig with explicit hierarchical
// SBR (aot 5) or PS (aot 29) signalling.
func ascAOT5(aot, rateIdx, chcfg, extIdx int) []byte {
	var w bitWriter
	w.put(uint32(aot), 5) // 5 (SBR) or 29 (PS)
	w.put(uint32(rateIdx), 4)
	w.put(uint32(chcfg), 4)
	w.put(uint32(extIdx), 4)
	w.put(AOTLC, 5)
	w.put(0, 3) // GASpecificConfig
	return w.b
}

// ascSync returns an LC AudioSpecificConfig with backward compatible
// explicit SBR (and PS) signalling.
func ascSync(rateIdx, chcfg, extIdx int, ps bool) []byte {
	var w bitWriter
	w.put(AOTLC, 5)
	w.put(uint32(rateIdx), 4)
	w.put(uint32(chcfg), 4)
	w.put(0, 3)
	w.put(0x2b7, 11)
	w.put(AOTSBR, 5)
	w.put(1, 1)
	w.put(uint32(extIdx), 4)
	if ps {
		w.put(0x548, 11)
		w.put(1, 1)
	}
	for w.n%8 != 0 {
		w.put(0, 1)
	}
	return w.b
}

// decodeAll decodes samples and returns the interleaved output and its
// format, failing on format changes.
func decodeAll(t *testing.T, d *Decoder, samples [][]byte, rate int) (pcm []float32, outRate, ch int, lay audio.Layout) {
	t.Helper()
	for i, f := range samples {
		b, err := d.Decode(media.Sample{Data: f, PTS: time.Duration(i) * 1024 * time.Second / time.Duration(rate)})
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if b == nil {
			continue
		}
		if outRate != 0 && (b.SampleRate != outRate || b.Channels != ch) {
			t.Fatalf("frame %d: format changed to %d Hz %d ch", i, b.SampleRate, b.Channels)
		}
		outRate, ch, lay = b.SampleRate, b.Channels, b.Layout
		if r, c := d.OutputFormat(); r != b.SampleRate || c != b.Channels {
			t.Fatalf("OutputFormat %d Hz %d ch, buffer %d Hz %d ch", r, c, b.SampleRate, b.Channels)
		}
		pcm = append(pcm, b.Data...)
	}
	return pcm, outRate, ch, lay
}

type heCase struct {
	name      string
	file      string
	asc       []byte // nil: ADTS
	container int    // channel count the container announces
	rate, ch  int    // expected output without an SBR tool
	toolRate  int    // expected output rate with the test SBR tool
	toolCh    int
}

var heCases = []heCase{
	// HE-AAC v1: stereo core at 44100 Hz, SBR to 88200 Hz.
	{"v1-adts-implicit", "sine_44k_st.aac", nil, 0, 44100, 2, 88200, 2},
	{"v1-aot5", "sine_44k_st.aac", ascAOT5(AOTSBR, 4, 2, 1), 2, 44100, 2, 88200, 2},
	{"v1-sync-ext", "sine_44k_st.aac", ascSync(4, 2, 1, false), 2, 44100, 2, 88200, 2},
	{"v1-lc-asc-implicit", "sine_44k_st.aac", []byte{0x12, 0x10}, 2, 44100, 2, 88200, 2},
	{"v1-downsampled", "sine_44k_st.aac", ascAOT5(AOTSBR, 4, 2, 4), 2, 44100, 2, 44100, 2},
	// HE-AAC v2: mono core at 8000 Hz, SBR to 16000 Hz, PS to stereo.
	{"v2-aot29", "sine_8k_mono.aac", ascAOT5(AOTPS, 11, 1, 8), 2, 8000, 2, 16000, 2},
	{"v2-aot29-container-mono", "sine_8k_mono.aac", ascAOT5(AOTPS, 11, 1, 8), 1, 8000, 1, 16000, 2},
	{"v2-sync-ext", "sine_8k_mono.aac", ascSync(11, 1, 8, true), 2, 8000, 2, 16000, 2},
	{"v2-adts-implicit", "sine_8k_mono.aac", nil, 0, 8000, 1, 16000, 2},
	{"v1-aot5-mono", "sine_8k_mono.aac", ascAOT5(AOTSBR, 11, 1, 8), 1, 8000, 1, 16000, 2},
}

func (c *heCase) open(t *testing.T, s *heStream, tool func(sbrParams) sbrTool) (*Decoder, [][]byte) {
	d := NewDecoder()
	d.newSBR = tool
	if c.asc == nil {
		if err := d.Configure(nil, 0, 0); err != nil {
			t.Fatal(err)
		}
		return d, s.adts
	}
	// MP4 sample entries announce the extension rate for explicit SBR.
	if err := d.Configure(c.asc, 2*s.hdr.SampleRate, c.container); err != nil {
		t.Fatalf("configure %x: %v", c.asc, err)
	}
	return d, s.raw
}

// TestHEAACCoreOnly decodes HE-AAC and HE-AAC v2 streams without an SBR
// tool (whether or not the package has one): the output is the AAC-LC core at the core rate, mono cores
// duplicated to stereo when the container says two channels.
func TestHEAACCoreOnly(t *testing.T) {
	streams := map[string]*heStream{}
	for _, c := range heCases {
		t.Run(c.name, func(t *testing.T) {
			s := streams[c.file]
			if s == nil {
				s = makeHEStream(t, c.file, 40)
				streams[c.file] = s
			}
			d, samples := c.open(t, s, nil)
			pcm, rate, ch, lay := decodeAll(t, d, samples, s.hdr.SampleRate)
			if rate != c.rate || ch != c.ch {
				t.Fatalf("%d Hz %d ch, want %d Hz %d ch", rate, ch, c.rate, c.ch)
			}
			if want := audio.LayoutMono; ch == 1 && lay != want || ch == 2 && lay != audio.LayoutStereo {
				t.Errorf("layout %#x", lay)
			}
			if len(pcm)/ch != len(s.ref)/s.refCh {
				t.Fatalf("%d frames, want %d", len(pcm)/ch, len(s.ref)/s.refCh)
			}
			for i := 0; i < len(pcm)/ch; i++ {
				for k := 0; k < ch; k++ {
					if pcm[i*ch+k] != s.ref[i*s.refCh+min(k, s.refCh-1)] {
						t.Fatalf("sample %d channel %d differs from the LC decode", i, k)
					}
				}
			}
		})
	}
}

// fakeSBR is a stand-in SBR tool: it records the payloads and repeats
// each core sample OutRate/CoreRate times.
type fakeSBR struct {
	p      sbrParams
	bits   []int
	first  [][]byte
	crc    []bool
	resets int
	synths int
}

func (f *fakeSBR) Parse(b []byte, bits int, crc bool) error {
	if bits > 8*len(b) || bits <= 0 {
		panic("bad payload length")
	}
	f.bits = append(f.bits, bits)
	f.first = append(f.first, append([]byte(nil), b...))
	f.crc = append(f.crc, crc)
	return nil
}

func (f *fakeSBR) Synthesize(core, out [2][]float32) {
	f.synths++
	for c := range out {
		if out[c] == nil {
			continue
		}
		src := core[c]
		if src == nil {
			src = core[0]
		}
		k := len(out[c]) / len(src)
		for i := range out[c] {
			out[c][i] = src[i/k]
		}
	}
}

func (f *fakeSBR) Reset() { f.resets++ }

// TestSBRToolInterface checks the plug-in plumbing with a stand-in tool:
// signalling, output format, payload bits and call order.
func TestSBRToolInterface(t *testing.T) {
	streams := map[string]*heStream{}
	for _, c := range heCases {
		t.Run(c.name, func(t *testing.T) {
			s := streams[c.file]
			if s == nil {
				s = makeHEStream(t, c.file, 40)
				streams[c.file] = s
			}
			var tools []*fakeSBR
			d, samples := c.open(t, s, func(p sbrParams) sbrTool {
				f := &fakeSBR{p: p}
				tools = append(tools, f)
				return f
			})
			pcm, rate, ch, _ := decodeAll(t, d, samples, s.hdr.SampleRate)
			if rate != c.toolRate || ch != c.toolCh {
				t.Fatalf("%d Hz %d ch, want %d Hz %d ch", rate, ch, c.toolRate, c.toolCh)
			}
			if len(tools) != 1 {
				t.Fatalf("%d tools", len(tools))
			}
			f := tools[0]
			if f.p.CoreRate != s.hdr.SampleRate || f.p.OutRate != rate || f.p.Channels != s.refCh || f.p.StereoOut != (s.refCh == 1) {
				t.Errorf("params %+v", f.p)
			}
			if f.synths != len(samples) || len(f.bits) != len(samples) {
				t.Fatalf("%d Synthesize, %d Parse calls for %d frames", f.synths, len(f.bits), len(samples))
			}
			for i, p := range s.payloads {
				cnt := (4 + p.n + 7) / 8
				if f.bits[i] != 8*cnt-4 || f.crc[i] {
					t.Fatalf("frame %d: %d bits crc %v, want %d", i, f.bits[i], f.crc[i], 8*cnt-4)
				}
				for k := 0; k < p.n; k++ {
					if bitAt(f.first[i], k) != bitAt(p.b, k) {
						t.Fatalf("frame %d: payload bit %d differs", i, k)
					}
				}
			}
			mul := rate / s.hdr.SampleRate
			if len(pcm)/ch != mul*len(s.ref)/s.refCh {
				t.Fatalf("%d frames, want %d", len(pcm)/ch, mul*len(s.ref)/s.refCh)
			}
			for i := 0; i < len(pcm)/ch; i++ {
				for k := 0; k < ch; k++ {
					if pcm[i*ch+k] != s.ref[(i/mul)*s.refCh+min(k, s.refCh-1)] {
						t.Fatalf("sample %d channel %d", i, k)
					}
				}
			}
			d.Flush()
			if f.resets != 1 {
				t.Errorf("%d resets after Flush", f.resets)
			}
		})
	}
}

// TestSBRPayloadSkipped checks that fill elements with SBR payloads of
// every length (up to the 269-byte maximum) are skipped exactly. It runs
// without an SBR tool: the payloads are random bits.
func TestSBRPayloadSkipped(t *testing.T) {
	data := readTestdata(t, "sine_44k_st.aac")
	ref, _, _, _ := decodeADTSFile(t, data)
	frames := splitADTS(data)
	rng := rand.New(rand.NewSource(7))
	d := NewDecoder()
	d.newSBR = nil
	d.Configure(nil, 0, 0)
	var pcm []float32
	for i, f := range frames {
		var h ADTSHeader
		h.Parse(f)
		n := (i * 37) % 267 // fill element of n+3 bytes, at most 269
		raw := withSBR(t, f[h.HeaderLength:h.FrameLength], sbrPayload(rng, n))
		b, err := d.Decode(media.Sample{Data: adtsWrap(&h, raw)})
		if err != nil {
			t.Fatalf("frame %d (%d payload bytes): %v", i, n, err)
		}
		if b != nil {
			pcm = append(pcm, b.Data...)
		}
	}
	if len(pcm) != len(ref) {
		t.Fatalf("%d samples, want %d", len(pcm), len(ref))
	}
	for i := range pcm {
		if pcm[i] != ref[i] {
			t.Fatalf("sample %d differs", i)
		}
	}
}
