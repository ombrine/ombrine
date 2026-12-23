package opus

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// encRefPackets parses the lab harness packet file format: per packet a
// little-endian uint32 length, uint32 final range, then the bytes.
func encRefPackets(path string) (pkts [][]byte, rngs []uint32, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	for len(b) >= 8 {
		n := binary.LittleEndian.Uint32(b)
		r := binary.LittleEndian.Uint32(b[4:])
		if int(n) > len(b)-8 {
			return nil, nil, fmt.Errorf("truncated")
		}
		pkts = append(pkts, b[8:8+n])
		rngs = append(rngs, r)
		b = b[8+n:]
	}
	return pkts, rngs, nil
}

func encReadPCM16(path string) ([]float32, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := make([]float32, len(b)/2)
	for i := range out {
		out[i] = float32(int16(binary.LittleEndian.Uint16(b[2*i:]))) / 32768
	}
	return out, nil
}

// encRefConfig is an encoder configuration parsed from a reference file
// name: o_tvNN_appA_cC_RRk_vV[_cvN][_fMODE][_lLOSS][_dtx][_chN][_rRATE][_msN][_bwN].bin
type encRefConfig struct {
	tv                        string
	app, complexity, bitrate  int
	vbr, cvbr, dtx            bool
	force, loss, ch, rate, bw int
	fec                       int
	frameMs                   float64
}

func parseEncRefName(name string) (c encRefConfig, ok bool) {
	name = strings.TrimSuffix(filepath.Base(name), ".bin")
	parts := strings.Split(name, "_")
	if len(parts) < 2 || parts[0] != "o" {
		return c, false
	}
	c = encRefConfig{app: 0, complexity: 9, bitrate: 32000, vbr: true, cvbr: true, ch: 1, rate: 48000, frameMs: 20}
	for _, p := range parts[1:] {
		num := func(prefix string) int {
			v, _ := strconv.Atoi(strings.TrimPrefix(p, prefix))
			return v
		}
		switch {
		case strings.HasPrefix(p, "tv"):
			c.tv = strings.TrimPrefix(p, "tv")
		case strings.HasPrefix(p, "app"):
			c.app = num("app")
		case strings.HasPrefix(p, "cv"):
			c.cvbr = num("cv") != 0
		case strings.HasPrefix(p, "ch"):
			c.ch = num("ch")
		case strings.HasPrefix(p, "c"):
			c.complexity = num("c")
		case strings.HasSuffix(p, "k"):
			v, _ := strconv.Atoi(strings.TrimSuffix(p, "k"))
			c.bitrate = v * 1000
		case strings.HasPrefix(p, "v"):
			c.vbr = num("v") != 0
		case strings.HasPrefix(p, "fec"):
			c.fec = num("fec")
		case strings.HasPrefix(p, "f"):
			c.force = num("f")
		case strings.HasPrefix(p, "l"):
			c.loss = num("l")
		case p == "dtx":
			c.dtx = true
		case strings.HasPrefix(p, "r"):
			c.rate = num("r")
		case strings.HasPrefix(p, "ms"):
			c.frameMs, _ = strconv.ParseFloat(strings.TrimPrefix(p, "ms"), 64)
		case strings.HasPrefix(p, "bw"):
			c.bw = num("bw")
		}
	}
	return c, true
}

func (c encRefConfig) newEncoder(t testing.TB) *StreamEncoder {
	app := []int{ApplicationVoIP, ApplicationAudio, ApplicationRestrictedLowDelay}[c.app]
	e, err := NewStreamEncoder(c.rate, c.ch, app)
	if err != nil {
		t.Fatal(err)
	}
	e.SetBitrate(c.bitrate)
	e.SetComplexity(c.complexity)
	e.SetVBR(c.vbr)
	e.SetVBRConstraint(c.cvbr)
	e.SetInbandFEC(c.fec)
	e.SetPacketLossPerc(c.loss)
	e.SetDTX(c.dtx)
	if c.force != 0 {
		e.SetForceMode(c.force)
	}
	if c.bw != 0 {
		e.SetBandwidth(c.bw)
	}
	return e
}

// TestEncoderMatchesReference compares whole Opus packets with libopus
// (float build) output from the lab harness: OPUSENC_REF=dir holding
// sig/tvNN_RATE_CH.pcm and refo/o_*.bin.
func TestEncoderMatchesReference(t *testing.T) {
	dir := os.Getenv("OPUSENC_REF")
	if dir == "" {
		t.Skip("OPUSENC_REF not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "refo", "o_*.bin"))
	for _, f := range files {
		c, ok := parseEncRefName(f)
		if !ok {
			continue
		}
		pcm, err := encReadPCM16(filepath.Join(dir, "sig", fmt.Sprintf("tv%s_%d_%d.pcm", c.tv, c.rate, c.ch)))
		if err != nil {
			t.Error(err)
			continue
		}
		pkts, rngs, err := encRefPackets(f)
		if err != nil {
			t.Fatal(err)
		}
		e := c.newEncoder(t)
		fs := int(float64(c.rate) * c.frameMs / 1000)
		buf := make([]byte, 1275)
		same, firstBad := 0, -1
		for i, p := range pkts {
			n, err := e.Encode(pcm[i*fs*c.ch:(i+1)*fs*c.ch], fs, buf)
			if err != nil {
				t.Fatalf("%s frame %d: %v", filepath.Base(f), i, err)
			}
			if bytes.Equal(buf[:n], p) && e.FinalRange() == rngs[i] {
				same++
			} else if firstBad < 0 {
				firstBad = i
				if testing.Verbose() {
					t.Logf("frame %d\n go %x\n  c %x", i, buf[:min(n, 24)], p[:min(len(p), 24)])
				}
			}
		}
		t.Logf("%s: %d/%d identical, first mismatch %d", filepath.Base(f), same, len(pkts), firstBad)
		// CELT-only paths are bit-exact; SILK/hybrid use the fixed-point
		// SILK encoder, the reference the float one.
		if (c.app == 2 || c.force == modeCELT) && same != len(pkts) {
			t.Errorf("%s: CELT path not bit-exact", filepath.Base(f))
		}
	}
}

// encDecode48 decodes packets to 48 kHz stereo int16 (DTX and 1-byte
// packets are concealed).
func encDecode48(t testing.TB, pkts [][]byte, frame48 int) []int16 {
	d, err := NewStreamDecoder(48000, 2)
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]float32, maxPacketSamples*2)
	var out []int16
	for i, p := range pkts {
		var n int
		if len(p) <= 1 {
			n, err = d.Decode(nil, pcm, frame48, false)
		} else {
			n, err = d.Decode(p, pcm, maxPacketSamples, false)
		}
		if err != nil {
			t.Fatalf("decode packet %d: %v", i, err)
		}
		for _, v := range pcm[:2*n] {
			out = append(out, floatToInt16(v))
		}
	}
	return out
}

// TestEncoderQualityVsReference encodes the reference configurations
// with our encoder and compares both decodes with the original input
// using the opus_compare weighted error (lower is better). SILK and
// hybrid packets are not bit-exact with the float libopus build (we
// port the fixed-point SILK encoder), so this is the quality check for
// them.
func TestEncoderQualityVsReference(t *testing.T) {
	dir := os.Getenv("OPUSENC_REF")
	if dir == "" {
		t.Skip("OPUSENC_REF not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "refo", "o_*.bin"))
	for _, f := range files {
		c, ok := parseEncRefName(f)
		if !ok || c.rate != 48000 {
			continue
		}
		in, err := encReadPCM16(filepath.Join(dir, "sig", fmt.Sprintf("tv%s_%d_%d.pcm", c.tv, c.rate, c.ch)))
		if err != nil {
			t.Error(err)
			continue
		}
		ref, _, err := encRefPackets(f)
		if err != nil {
			t.Fatal(err)
		}
		e := c.newEncoder(t)
		fs := int(float64(c.rate) * c.frameMs / 1000)
		var ours [][]byte
		for i := range ref {
			buf := make([]byte, 1275)
			n, err := e.Encode(in[i*fs*c.ch:(i+1)*fs*c.ch], fs, buf)
			if err != nil {
				t.Fatal(err)
			}
			ours = append(ours, buf[:n])
		}
		la := e.Lookahead()
		orig := make([]int16, 2*la, 2*(la+len(in)/c.ch))
		for i := 0; i < len(in)/c.ch; i++ {
			l := floatToInt16(in[i*c.ch])
			r := floatToInt16(in[i*c.ch+c.ch-1])
			orig = append(orig, l, r)
		}
		decRef := encDecode48(t, ref, fs)
		decOur := encDecode48(t, ours, fs)
		n := min(len(orig), len(decRef), len(decOur)) &^ 1
		_, wRef, err1 := opusCompare(orig[:n], decRef[:n], 2, 48000)
		_, wOur, err2 := opusCompare(orig[:n], decOur[:n], 2, 48000)
		if err1 != nil || err2 != nil {
			t.Errorf("%s: compare: %v %v", filepath.Base(f), err1, err2)
			continue
		}
		bytesRef, bytesOur := 0, 0
		for i := range ref {
			bytesRef += len(ref[i])
			bytesOur += len(ours[i])
		}
		t.Logf("%-40s werr libopus %.3f ours %.3f (ratio %.2f), bytes ratio %.3f",
			filepath.Base(f), wRef, wOur, wOur/wRef, float64(bytesOur)/float64(bytesRef))
	}
}

// TestEncoderWriteStreams writes our encoder's packets for every
// reference configuration to OPUSENC_OUT/our_NAME in the harness format,
// so the lab can check that libopus decodes them with matching final
// ranges.
func TestEncoderWriteStreams(t *testing.T) {
	dir, out := os.Getenv("OPUSENC_REF"), os.Getenv("OPUSENC_OUT")
	if dir == "" || out == "" {
		t.Skip("OPUSENC_REF/OPUSENC_OUT not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "refo", "o_*.bin"))
	for _, f := range files {
		c, ok := parseEncRefName(f)
		if !ok {
			continue
		}
		in, err := encReadPCM16(filepath.Join(dir, "sig", fmt.Sprintf("tv%s_%d_%d.pcm", c.tv, c.rate, c.ch)))
		if err != nil {
			t.Error(err)
			continue
		}
		e := c.newEncoder(t)
		fs := int(float64(c.rate) * c.frameMs / 1000)
		var w []byte
		buf := make([]byte, 1275)
		for i := 0; (i+1)*fs*c.ch <= len(in); i++ {
			n, err := e.Encode(in[i*fs*c.ch:(i+1)*fs*c.ch], fs, buf)
			if err != nil {
				t.Fatal(err)
			}
			w = binary.LittleEndian.AppendUint32(w, uint32(n))
			w = binary.LittleEndian.AppendUint32(w, e.FinalRange())
			w = append(w, buf[:n]...)
		}
		if err := os.WriteFile(filepath.Join(out, "our_"+filepath.Base(f)), w, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
