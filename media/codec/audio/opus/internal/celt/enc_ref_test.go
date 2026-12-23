package celt

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

// readRefPackets parses the reference harness output: per packet a
// little-endian uint32 length, uint32 final range, then the bytes.
func readRefPackets(path string) (pkts [][]byte, rngs []uint32, err error) {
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

func readPCM16(path string) ([]float32, error) {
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

// TestEncoderMatchesReference compares CELT frames with libopus output
// produced by the lab harness (CELTENC_REF=dir holding sig/ and ref/;
// files ref/celt_tvNN_cC_RRk[_cbr].bin, 48 kHz mono, 20 ms frames).
func TestEncoderMatchesReference(t *testing.T) {
	dir := os.Getenv("CELTENC_REF")
	if dir == "" {
		t.Skip("CELTENC_REF not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "ref", "celt_tv*.bin"))
	re := regexp.MustCompile(`celt_tv(\d+)_c(\d+)_(\d+)k(_cbr)?\.bin$`)
	for _, f := range files {
		m := re.FindStringSubmatch(f)
		if m == nil {
			continue
		}
		cx, _ := strconv.Atoi(m[2])
		kb, _ := strconv.Atoi(m[3])
		pcm, err := readPCM16(filepath.Join(dir, "sig", "tv"+m[1]+"_48000_1.pcm"))
		if err != nil {
			t.Fatal(err)
		}
		pkts, rngs, err := readRefPackets(f)
		if err != nil {
			t.Fatal(err)
		}
		enc, _ := NewEncoder(48000, 1)
		enc.SetBitrate(int32(kb * 1000))
		enc.SetVBR(m[4] == "")
		enc.SetComplexity(cx)
		buf := make([]byte, 1275)
		same, firstBad := 0, -1
		for i, p := range pkts {
			n, err := enc.Encode(pcm[i*960:(i+1)*960], 960, buf, 1275, nil)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(buf[:n], p) && enc.FinalRange() == rngs[i] {
				same++
			} else if firstBad < 0 {
				firstBad = i
			}
		}
		t.Logf("%s: %d/%d frames identical, first mismatch %d", filepath.Base(f), same, len(pkts), firstBad)
		if same != len(pkts) {
			t.Errorf("%s: not bit-exact", filepath.Base(f))
		}
	}
}
