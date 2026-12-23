package silk

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"browser/media/codec/audio/opus/internal/ec"
)

// encRefConfig mirrors the key=val options of the libopus reference
// harness ("encref silk IN OUT key=val...").
type encRefConfig struct {
	rate, ch, ich, maxrate, minrate, desrate, frame int
	bitrate, loss, complexity, maxbytes             int
	fec, dtx, cbr                                   bool
}

func parseEncRefConfig(args []string) (encRefConfig, error) {
	kv := map[string]int{}
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok {
			return encRefConfig{}, fmt.Errorf("bad arg %q", a)
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			return encRefConfig{}, err
		}
		kv[k] = n
	}
	get := func(k string, def int) int {
		if v, ok := kv[k]; ok {
			return v
		}
		return def
	}
	c := encRefConfig{}
	c.rate = get("rate", 48000)
	c.ch = get("ch", 1)
	c.ich = get("ich", c.ch)
	c.frame = get("frame", c.rate/50)
	c.maxrate = get("maxrate", 16000)
	c.minrate = get("minrate", 8000)
	c.desrate = get("desrate", 16000)
	c.bitrate = get("bitrate", 20000)
	c.loss = get("loss", 0)
	c.complexity = get("complexity", 10)
	c.maxbytes = get("maxbytes", 1275)
	c.fec = get("fec", 0) != 0
	c.dtx = get("dtx", 0) != 0
	c.cbr = get("cbr", 0) != 0
	return c, nil
}

// encodeLikeHarness runs the encoder the way the reference harness does
// and returns the same packet file format: per frame uint32 len, uint32
// final range, payload.
func encodeLikeHarness(tb testing.TB, pcm []int16, c encRefConfig) []byte {
	var e Encoder
	var ctl EncControl
	if err := e.Init(&ctl); err != nil {
		tb.Fatal(err)
	}
	ctl.NChannelsAPI = c.ch
	ctl.NChannelsInternal = c.ich
	ctl.APISampleRate = c.rate
	ctl.MaxInternalSampleRate = c.maxrate
	ctl.MinInternalSampleRate = c.minrate
	ctl.DesiredInternalSampleRate = c.desrate
	ctl.PayloadSizeMs = c.frame * 1000 / c.rate
	ctl.BitRate = c.bitrate
	ctl.PacketLossPercentage = c.loss
	ctl.Complexity = c.complexity
	ctl.UseInBandFEC = c.fec
	ctl.LBRRCoded = c.fec
	ctl.UseDTX = c.dtx
	ctl.UseCBR = c.cbr
	ctl.MaxBits = c.maxbytes * 8
	var out bytes.Buffer
	buf := make([]byte, c.maxbytes)
	var hdr [8]byte
	n := c.frame * c.ch
	for off := 0; off+n <= len(pcm); off += n {
		var enc ec.Encoder
		enc.Init(buf[:c.maxbytes])
		nb := c.maxbytes
		if err := e.Encode(&ctl, pcm[off:off+n], c.frame, &enc, &nb, 0, 1); err != nil {
			tb.Fatalf("frame %d: %v", off/n, err)
		}
		if nb == 0 {
			out.Write(hdr[:0])
			out.Write(make([]byte, 8))
			continue
		}
		enc.Done()
		binary.LittleEndian.PutUint32(hdr[0:], uint32(nb))
		binary.LittleEndian.PutUint32(hdr[4:], enc.Rng())
		out.Write(hdr[:])
		out.Write(buf[:nb])
	}
	return out.Bytes()
}

type refPacket struct {
	rng  uint32
	data []byte
}

func splitPackets(b []byte) ([]refPacket, error) {
	var ps []refPacket
	for len(b) > 0 {
		if len(b) < 8 {
			return nil, fmt.Errorf("truncated header")
		}
		n := binary.LittleEndian.Uint32(b)
		r := binary.LittleEndian.Uint32(b[4:])
		b = b[8:]
		if uint32(len(b)) < n {
			return nil, fmt.Errorf("truncated packet")
		}
		ps = append(ps, refPacket{r, b[:n]})
		b = b[n:]
	}
	return ps, nil
}

func readPCM(tb testing.TB, path string) []int16 {
	raw, err := os.ReadFile(path)
	if err != nil {
		tb.Fatal(err)
	}
	pcm := make([]int16, len(raw)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(raw[2*i:]))
	}
	return pcm
}

// comparePackets returns the number of frames and the number of frames
// whose payload or final range differ.
func comparePackets(got, want []byte) (frames, mismatches, first int, err error) {
	g, err := splitPackets(got)
	if err != nil {
		return 0, 0, -1, err
	}
	w, err := splitPackets(want)
	if err != nil {
		return 0, 0, -1, err
	}
	first = -1
	if len(g) != len(w) {
		return len(w), len(w), 0, fmt.Errorf("frame count %d, want %d", len(g), len(w))
	}
	for i := range w {
		if g[i].rng != w[i].rng || !bytes.Equal(g[i].data, w[i].data) {
			mismatches++
			if first < 0 {
				first = i
			}
		}
	}
	return len(w), mismatches, first, nil
}

// TestSilkEncodeRef compares against libopus reference packets: set
// SILKENC_REF to a directory with cases.txt ("name input.pcm key=val...",
// input relative to the directory) and name.bin files from the harness.
func TestSilkEncodeRef(t *testing.T) {
	dir := os.Getenv("SILKENC_REF")
	if dir == "" {
		t.Skip("SILKENC_REF not set")
	}
	f, err := os.Open(filepath.Join(dir, "cases.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	pcmCache := map[string][]int16{}
	totalFrames, totalMis := 0, 0
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		name, input := fields[0], fields[1]
		cfg, err := parseEncRefConfig(fields[2:])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want, err := os.ReadFile(filepath.Join(dir, name+".bin"))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		pcm, ok := pcmCache[input]
		if !ok {
			pcm = readPCM(t, filepath.Join(dir, input))
			pcmCache[input] = pcm
		}
		got := encodeLikeHarness(t, pcm, cfg)
		frames, mis, first, err := comparePackets(got, want)
		totalFrames += frames
		totalMis += mis
		if err != nil || mis > 0 {
			t.Errorf("%s: %d/%d frames differ (first %d) %v", name, mis, frames, first, err)
		} else {
			t.Logf("%s: %d frames bit-exact", name, frames)
		}
	}
	t.Logf("total: %d frames, %d mismatches", totalFrames, totalMis)
}
