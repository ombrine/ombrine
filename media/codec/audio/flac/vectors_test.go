package flac_test

import (
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/media/codec/audio/flac"
	flacc "browser/media/container/flac"
)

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

// decodeInts demuxes and decodes a FLAC file to interleaved integers
// left-justified to 32 bits (FFmpeg's pcm_s32le convention).
func decodeInts(t testing.TB, data []byte) (out []int32, ch, bps int) {
	t.Helper()
	dmx, err := flacc.Open(memSource(data))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	tr := dmx.Tracks()[0]
	dec := flac.NewDecoder()
	if err := dec.Configure(tr.Config, tr.SampleRate, tr.Channels); err != nil {
		t.Fatal(err)
	}
	for {
		s, err := dmx.ReadSample()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		f, err := dec.DecodeFrame(s.Data)
		if err != nil {
			t.Fatalf("decode at %v: %v", s.PTS, err)
		}
		ch, bps = len(f.Samples), f.BitsPerSample
		sh := uint(32 - bps)
		for i := range f.Samples[0] {
			for c := range f.Samples {
				out = append(out, int32(uint32(f.Samples[c][i])<<sh))
			}
		}
	}
	return out, ch, bps
}

// wavInts reads the PCM of a canonical WAV written by FFmpeg (s16/s24/s32)
// left-justified to 32 bits.
func wavInts(t testing.TB, b []byte) []int32 {
	off := 12
	var bits int
	for off+8 <= len(b) {
		id := string(b[off : off+4])
		n := int(binary.LittleEndian.Uint32(b[off+4:]))
		body := b[off+8:]
		switch id {
		case "fmt ":
			bits = int(binary.LittleEndian.Uint16(body[14:]))
		case "data":
			body = body[:min(n, len(body))]
			bs := bits / 8
			out := make([]int32, len(body)/bs)
			for i := range out {
				var v uint32
				for k := 0; k < bs; k++ {
					v |= uint32(body[i*bs+k]) << (8 * uint(k))
				}
				out[i] = int32(v << uint(32-bits))
			}
			return out
		}
		off += 8 + n + n&1
	}
	t.Fatal("no data chunk")
	return nil
}

// TestVectors checks bit-exact output against the source PCM of
// FFmpeg-encoded streams and against FFmpeg's own decode (dev script).
func TestVectors(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "flac", "*.flac"))
	if len(files) == 0 {
		t.Skip("no vectors")
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".flac")
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			got, ch, bps := decodeInts(t, data)
			base := strings.TrimSuffix(f, ".flac")
			if src, err := os.ReadFile(base + ".src.wav"); err == nil {
				want := wavInts(t, src)
				checkEqual(t, "source", got, want, ch)
			}
			if rb, err := os.ReadFile(base + ".ref.s32"); err == nil {
				want := make([]int32, len(rb)/4)
				for i := range want {
					want[i] = int32(binary.LittleEndian.Uint32(rb[4*i:]))
				}
				checkEqual(t, "ffmpeg", got, want, ch)
			}
			t.Logf("%s: %d ch %d bits, %d samples bit-exact", name, ch, bps, len(got))
		})
	}
}

func checkEqual(t *testing.T, what string, got, want []int32, ch int) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: %d samples, want %d", what, len(got), len(want))
	}
	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			t.Errorf("%s: first mismatch at sample %d (frame %d ch %d): %d != %d", what, i, i/ch, i%ch, got[i], want[i])
			return
		}
	}
}

// md5Of hashes decoded samples the way STREAMINFO's MD5 is defined:
// interleaved, little-endian, (bps+7)/8 bytes per sample.
func md5Of(samples []int32, bps int) [16]byte {
	h := md5.New()
	bs := (bps + 7) / 8
	sh := uint(32 - bps)
	buf := make([]byte, 0, 4096)
	for _, v := range samples {
		x := v >> sh
		for k := 0; k < bs; k++ {
			buf = append(buf, byte(x>>(8*uint(k))))
		}
		if len(buf) > 4000 {
			h.Write(buf)
			buf = buf[:0]
		}
	}
	h.Write(buf)
	var out [16]byte
	copy(out[:], h.Sum(nil))
	return out
}

// TestIETFSuite decodes the IETF CELLAR FLAC decoder testbench
// (github.com/ietf-wg-cellar/flac-test-files) and checks the STREAMINFO
// MD5 of the output. "subset" must all match; "uncommon" files that
// change format mid-stream or lack the fLaC marker are reported only;
// "faulty" files must merely not crash.
func TestIETFSuite(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	// "real": real-world downloads (e.g. CC-licensed music) in
	// $BROWSERGO_AUDIO_VECTORS/flac-real, which must match their MD5 too.
	for _, sub := range []string{"subset", "uncommon", "faulty", "real"} {
		files, _ := filepath.Glob(filepath.Join(dir, "flac-ietf", sub, "*.flac"))
		if sub == "real" {
			files, _ = filepath.Glob(filepath.Join(dir, "flac-real", "*.flac"))
		}
		for _, f := range files {
			name := sub + "/" + strings.TrimSuffix(filepath.Base(f), ".flac")
			t.Run(name, func(t *testing.T) {
				data, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				ok, msg := md5Check(data)
				t.Logf("%s: %s", name, msg)
				if !ok && (sub == "subset" || sub == "real") {
					t.Error(msg)
				}
			})
		}
	}
}

func md5Check(data []byte) (ok bool, msg string) {
	dmx, err := flacc.Open(memSource(data))
	if err != nil {
		return false, "open: " + err.Error()
	}
	tr := dmx.Tracks()[0]
	dec := flac.NewDecoder()
	if err := dec.Configure(tr.Config, tr.SampleRate, tr.Channels); err != nil {
		return false, "configure: " + err.Error()
	}
	si := dec.StreamInfo()
	var all []int32
	frames := 0
	for {
		s, err := dmx.ReadSample()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, "read: " + err.Error()
		}
		f, err := dec.DecodeFrame(s.Data)
		if err != nil {
			return false, fmt.Sprintf("decode frame %d: %v", frames, err)
		}
		frames++
		sh := uint(32 - f.BitsPerSample)
		for i := range f.Samples[0] {
			for c := range f.Samples {
				all = append(all, int32(uint32(f.Samples[c][i])<<sh))
			}
		}
	}
	sum := md5Of(all, si.BitsPerSample)
	if si.MD5 == ([16]byte{}) {
		return true, fmt.Sprintf("%d frames, no MD5 in STREAMINFO", frames)
	}
	if sum != si.MD5 {
		return false, fmt.Sprintf("%d frames, %d samples: MD5 mismatch", frames, len(all))
	}
	return true, fmt.Sprintf("%d frames, %d samples, %d ch %d bits: MD5 ok", frames, len(all), si.Channels, si.BitsPerSample)
}
