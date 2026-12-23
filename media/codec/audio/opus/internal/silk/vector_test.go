package silk

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"browser/media/codec/audio/opus/internal/ec"
)

// parseFrames splits an Opus packet (RFC 6716 3.2) into frames; minimal,
// for SILK-only test vectors.
func parseFrames(p []byte) (toc byte, frames [][]byte, ok bool) {
	if len(p) < 1 {
		return 0, nil, false
	}
	toc = p[0]
	d := p[1:]
	readLen := func() (int, bool) {
		if len(d) < 1 {
			return 0, false
		}
		if d[0] < 252 {
			n := int(d[0])
			d = d[1:]
			return n, true
		}
		if len(d) < 2 {
			return 0, false
		}
		n := int(d[1])*4 + int(d[0])
		d = d[2:]
		return n, true
	}
	switch toc & 3 {
	case 0:
		return toc, [][]byte{d}, true
	case 1:
		if len(d)%2 != 0 {
			return 0, nil, false
		}
		return toc, [][]byte{d[:len(d)/2], d[len(d)/2:]}, true
	case 2:
		n, ok := readLen()
		if !ok || n > len(d) {
			return 0, nil, false
		}
		return toc, [][]byte{d[:n], d[n:]}, true
	}
	if len(d) < 1 {
		return 0, nil, false
	}
	ch := d[0]
	d = d[1:]
	count := int(ch & 63)
	pad := 0
	if ch&64 != 0 {
		for {
			if len(d) < 1 {
				return 0, nil, false
			}
			b := int(d[0])
			d = d[1:]
			if b == 255 {
				pad += 254
			} else {
				pad += b
				break
			}
		}
	}
	if pad > len(d) {
		return 0, nil, false
	}
	d = d[:len(d)-pad]
	if ch&128 != 0 {
		lens := make([]int, count)
		tot := 0
		for i := 0; i < count-1; i++ {
			n, ok := readLen()
			if !ok {
				return 0, nil, false
			}
			lens[i] = n
			tot += n
		}
		if tot > len(d) {
			return 0, nil, false
		}
		lens[count-1] = len(d) - tot
		for _, n := range lens {
			frames = append(frames, d[:n])
			d = d[n:]
		}
		return toc, frames, true
	}
	if count == 0 || len(d)%count != 0 {
		return 0, nil, false
	}
	n := len(d) / count
	for i := 0; i < count; i++ {
		frames = append(frames, d[i*n:(i+1)*n])
	}
	return toc, frames, true
}

// TestSILKVectors decodes the SILK packets of the RFC 8251 vectors
// directly, checks the range coder's final state per packet against the
// .bit files and, with SILK_FLOATREF_DIR set (libopus opus_demo outputs
// tvNN_RATE_CH.pcm), requires bit-exact PCM.
func TestSILKVectors(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	refDir := os.Getenv("SILK_FLOATREF_DIR") // libopus opus_demo outputs tvNN_RATE_CH.pcm
	type cfg struct{ rate, ch int }
	for _, c := range []cfg{{48000, 2}, {48000, 1}, {16000, 2}, {16000, 1}, {8000, 1}, {12000, 2}, {24000, 1}} {
		for _, v := range []string{"02", "03", "04", "12"} {
			testSILKVector(t, dir, refDir, v, c.rate, c.ch)
		}
	}
}

func testSILKVector(t *testing.T, dir, refDir, v string, rate, chans int) {
	{
		data, err := os.ReadFile(filepath.Join(dir, "opus", "testvector"+v+".bit"))
		if err != nil {
			t.Fatal(err)
		}
		var ref []byte
		if refDir != "" {
			ref, _ = os.ReadFile(filepath.Join(refDir, fmt.Sprintf("tv%s_%d_%d.pcm", v, rate, chans)))
		}
		refPos, diffs, compared := 0, 0, 0
		var d Decoder
		d.Init()
		ctl := DecControl{ChannelsAPI: chans, APISampleRate: rate}
		out := make([]int16, 2*MaxFrameSamples)
		pkt, mism, errs := 0, 0, 0
		for len(data) >= 8 {
			n := int(binary.BigEndian.Uint32(data))
			rng := binary.BigEndian.Uint32(data[4:])
			data = data[8:]
			if n > len(data) {
				break
			}
			p := data[:n]
			data = data[n:]
			pkt++
			toc, frames, ok := parseFrames(p)
			if !ok || toc>>3 >= 12 {
				continue
			}
			cfg := int(toc >> 3)
			ctl.InternalSampleRate = []int{8000, 12000, 16000}[cfg>>2]
			ms := []int{10, 20, 40, 60}[cfg&3]
			ctl.PayloadSizeMs = ms
			ctl.ChannelsInternal = 1 + int(toc>>2&1)
			var final uint32
			redundant := false
			for _, f := range frames {
				var rd ec.Decoder
				rd.Init(f)
				done := 0
				for done < ms*48 {
					k, err := d.Decode(&ctl, DecodeNormal, done == 0, &rd, out)
					if err != nil {
						if errs < 5 {
							t.Errorf("tv%s packet %d: %v (ctl %+v)", v, pkt, err, ctl)
						}
						errs++
						break
					}
					done += k * 48000 / rate
					for _, x := range out[:k*chans] {
						if refPos+2 <= len(ref) && !skipPCM[v] {
							compared++
							if int16(binary.LittleEndian.Uint16(ref[refPos:])) != x {
								diffs++
							}
						}
						refPos += 2
					}
				}
				final ^= rd.Rng()
				// Possible CELT redundancy frame after the SILK data
				// (the Opus layer folds its range in): not checked here.
				if rd.Tell()+17 <= 8*len(f) {
					redundant = true
				}
			}
			if final != rng && !redundant {
				if mism < 3 {
					t.Errorf("tv%s packet %d: range %08x want %08x", v, pkt, final, rng)
				}
				mism++
			}
		}
		t.Logf("tv%s %d/%d: %d packets, %d range mismatches, %d errors; pcm %d/%d samples differ", v, rate, chans, pkt, mism, errs, diffs, compared)
		if diffs != 0 {
			t.Errorf("tv%s %d/%d: %d samples differ from libopus", v, rate, chans, diffs)
		}
	}
}

// skipPCM lists vectors whose PCM is not compared: vector 12 mixes in
// hybrid packets and CELT redundancy, which only the Opus layer decodes.
var skipPCM = map[string]bool{"12": true}
