package silk

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"browser/media/codec/audio/opus/internal/ec"
)

// lossSim mimics libopus opus_decode_native/opus_decode_frame for
// SILK-only streams, as driven by opus_demo -lossfile (PLC for lost
// packets, LBRR FEC from the next packet).
type lossSim struct {
	d         Decoder
	ctl       DecControl
	rate      int
	chans     int
	lastDur   int // last packet duration at rate
	out       []int16
	pcm       []int16
	t         *testing.T
	started   bool
	nPLC      int
	nFEC      int
	redundant []int
	skip      [][2]int
}

func (s *lossSim) silkLoop(lost int, rd *ec.Decoder, frameSize int) {
	s.ctl.PayloadSizeMs = max(10, 1000*frameSize/s.rate)
	done := 0
	for done < frameSize {
		n, err := s.d.Decode(&s.ctl, lost, done == 0, rd, s.out)
		if err != nil {
			if lost == DecodeNormal {
				s.t.Fatalf("decode: %v", err)
			}
			n = frameSize
			for i := range s.out[:n*s.chans] {
				s.out[i] = 0
			}
		}
		s.pcm = append(s.pcm, s.out[:n*s.chans]...)
		done += n
	}
}

// plc is opus_decode_native(NULL, n) for a SILK-only previous mode.
func (s *lossSim) plc(n int) {
	if !s.started {
		s.pcm = append(s.pcm, make([]int16, n*s.chans)...)
		return
	}
	f20 := s.rate / 50
	f10 := f20 / 2
	for n > 0 {
		a := n
		if a > f20 {
			a = f20
		} else if a < f20 && a > f10 {
			a = f10
		}
		s.silkLoop(PacketLost, nil, a)
		s.nPLC++
		n -= a
	}
}

func (s *lossSim) setPacket(toc byte) int {
	cfg := int(toc >> 3)
	s.ctl.InternalSampleRate = []int{8000, 12000, 16000}[cfg>>2]
	s.ctl.ChannelsInternal = 1 + int(toc>>2&1)
	return []int{10, 20, 40, 60}[cfg&3] * s.rate / 1000
}

func hasLBRR(toc byte, f []byte) bool {
	pfs := []int{480, 960, 1920, 2880}[toc>>3&3]
	nb := 1
	if pfs > 960 {
		nb = pfs / 960
	}
	if len(f) == 0 {
		return false
	}
	l := (f[0] >> uint(7-nb)) & 1
	if toc&4 != 0 && (f[0]>>uint(6-2*nb))&1 != 0 {
		l = 1
	}
	return l != 0
}

func TestSILKLoss(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	refDir := os.Getenv("SILK_FLOATREF_DIR")
	if dir == "" || refDir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS / SILK_FLOATREF_DIR not set")
	}
	lf, err := os.Open(filepath.Join(refDir, "loss.txt"))
	if err != nil {
		t.Skip(err)
	}
	var loss []bool
	sc := bufio.NewScanner(lf)
	for sc.Scan() {
		loss = append(loss, sc.Text() == "1")
	}
	lf.Close()
	streams := map[string]string{
		"tv02": filepath.Join(dir, "opus", "testvector02.bit"),
		"tv03": filepath.Join(dir, "opus", "testvector03.bit"),
		"tv04": filepath.Join(dir, "opus", "testvector04.bit"),
	}
	// Streams encoded by libopus opus_demo with -inbandfec (and -dtx).
	for _, x := range []string{"A", "B", "C", "D", "E"} {
		streams["fec"+x] = filepath.Join(refDir, "fec"+x+".bit")
	}
	for v, path := range streams {
		for _, c := range [][2]int{{48000, 2}, {48000, 1}, {16000, 1}, {8000, 1}, {12000, 2}, {24000, 1}} {
			ref, err := os.ReadFile(filepath.Join(refDir, fmt.Sprintf("loss_%s_%d_%d.pcm", v, c[0], c[1])))
			if err != nil {
				continue
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			s := runLossSim(t, data, loss, c[0], c[1])
			diffs, first := 0, -1
			nref := len(ref) / 2
			for i := 0; i < min(nref, len(s.pcm)); i++ {
				skip := false
				for _, r := range s.skip {
					if i >= r[0] && i < r[1] {
						skip = true
					}
				}
				if !skip && int16(binary.LittleEndian.Uint16(ref[2*i:])) != s.pcm[i] {
					if first < 0 {
						first = i
					}
					diffs++
				}
			}
			t.Logf("%s %d/%d: %d/%d samples differ (first %d), lengths %d/%d, %d PLC chunks, %d FEC frames", v, c[0], c[1], diffs, nref, first, len(s.pcm), nref, s.nPLC, s.nFEC)
			if len(s.redundant) > 0 {
				t.Logf("%s: packets with CELT redundancy (not decoded here): %v", v, s.redundant)
			}
			if diffs != 0 || nref != len(s.pcm) {
				t.Errorf("%s %d/%d: mismatch", v, c[0], c[1])
			}
		}
	}
}

// runLossSim decodes an opus_demo .bit stream of SILK-only packets the
// way opus_demo -lossfile does with libopus.
func runLossSim(t *testing.T, data []byte, loss []bool, rate, chans int) *lossSim {
	c := [2]int{rate, chans}
	s := &lossSim{rate: c[0], chans: c[1], t: t, out: make([]int16, 2*MaxFrameSamples)}
	s.d.Init()
	s.ctl = DecControl{ChannelsAPI: c[1], APISampleRate: c[0]}
	lostCount, k := 0, 0
	for len(data) >= 8 {
		n := int(binary.BigEndian.Uint32(data))
		data = data[8:]
		if n > len(data) {
			break
		}
		p := data[:n]
		data = data[n:]
		lost := k < len(loss) && loss[k]
		k++
		if lost || n == 0 { // opus_demo treats empty packets as lost
			lostCount++
			continue
		}
		toc, frames, ok := parseFrames(p)
		if !ok {
			t.Fatalf("bad packet %d", k)
		}
		for fr := 0; fr < lostCount; fr++ {
			if fr == lostCount-1 && hasLBRR(toc, frames[0]) {
				// opus_decode_native with decode_fec.
				pfs := []int{10, 20, 40, 60}[toc>>3&3] * s.rate / 1000
				dur := s.lastDur
				if dur < pfs || !s.started {
					s.plc(dur)
				} else {
					if dur-pfs > 0 {
						s.plc(dur - pfs)
					}
					s.setPacket(toc)
					var rd ec.Decoder
					rd.Init(frames[0])
					s.silkLoop(DecodeLBRR, &rd, pfs)
					s.nFEC++
				}
			} else {
				s.plc(s.lastDur)
			}
		}
		lostCount = 0
		fs := s.setPacket(toc)
		for _, f := range frames {
			start := len(s.pcm)
			if len(f) <= 1 {
				// DTX: opus_decode_frame runs the PLC.
				s.plc(fs)
				continue
			}
			var rd ec.Decoder
			rd.Init(f)
			s.silkLoop(DecodeNormal, &rd, fs)
			if rd.Tell()+17 <= 8*len(f) {
				// The Opus layer cross-fades a CELT redundancy
				// frame here: skip this frame and the next 20 ms.
				s.redundant = append(s.redundant, k-1)
				s.skip = append(s.skip, [2]int{start, len(s.pcm) + s.rate/50*s.chans})
			}
		}
		s.started = true
		s.lastDur = fs * len(frames)
	}
	return s
}

// TestSILKSmall checks two short streams encoded by libopus (synthetic
// speech-like input; 20 ms stereo WB with LBRR, 10 ms mono NB) against the
// SHA-256 of libopus 1.5.2 opus_demo's output, without and with losses.
func TestSILKSmall(t *testing.T) {
	var loss []bool
	for k := 0; k < 100; k++ {
		switch k {
		case 10, 11, 25, 40, 41, 42, 55, 70:
			loss = append(loss, true)
		default:
			loss = append(loss, false)
		}
	}
	for _, tc := range []struct {
		file        string
		rate, chans int
		lossy       bool
		want        string
	}{
		{"silk_fecA_head.bit", 48000, 2, false, "801911749ecd3c137399f7f2cc2e71e6299fb03d50823167098b44d8b4b5c9f6"},
		{"silk_fecA_head.bit", 16000, 1, true, "c8f460ec44a95a8de5bb7d2ec38b93b1d966b2166e1faa73674fae8246159039"},
		{"silk_fecD_head.bit", 48000, 2, false, "8930b49647d55152e9ba4808f756d74c5f555454f9715229bbdddc48d084582c"},
		{"silk_fecD_head.bit", 16000, 1, true, "ea924bea9c8c85cb95128161bae7d412b13e168464c9991d93f3b1c15814a201"},
	} {
		data, err := os.ReadFile(filepath.Join("testdata", tc.file))
		if err != nil {
			t.Fatal(err)
		}
		var l []bool
		if tc.lossy {
			l = loss
		}
		s := runLossSim(t, data, l, tc.rate, tc.chans)
		buf := make([]byte, 2*len(s.pcm))
		for i, v := range s.pcm {
			binary.LittleEndian.PutUint16(buf[2*i:], uint16(v))
		}
		sum := sha256.Sum256(buf)
		if got := hex.EncodeToString(sum[:]); got != tc.want {
			t.Errorf("%s %d/%d lossy=%v: sha256 %s, want %s (%d samples)", tc.file, tc.rate, tc.chans, tc.lossy, got, tc.want, len(s.pcm))
		}
	}
}
