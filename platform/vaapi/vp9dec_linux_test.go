//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
	"browser/media/container/webm"
)

func vp9DecodeAvailable() bool {
	for _, info := range Probe() {
		if len(vp9DeviceProfiles(&info)) > 0 {
			return true
		}
	}
	return false
}

type memSource []byte

func (b memSource) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off > int64(len(b)) {
		return 0, io.EOF
	}
	n := copy(p, b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (b memSource) Size() (int64, bool) { return int64(len(b)), true }

// readIVFSamples splits an IVF file into samples.
func readIVFSamples(data []byte) ([]media.Sample, error) {
	if len(data) < 32 || string(data[:4]) != "DKIF" {
		return nil, errors.New("not an IVF file")
	}
	hl := int(binary.LittleEndian.Uint16(data[6:]))
	if hl < 32 || hl > len(data) {
		return nil, errors.New("bad IVF header length")
	}
	var out []media.Sample
	p := hl
	for i := 0; p+12 <= len(data); i++ {
		n := int(binary.LittleEndian.Uint32(data[p:]))
		p += 12
		if n > len(data)-p {
			return out, errors.New("truncated IVF frame")
		}
		pts := time.Duration(i) * time.Second / 30
		out = append(out, media.Sample{PTS: pts, DTS: pts, Duration: time.Second / 30, Data: data[p : p+n]})
		p += n
	}
	return out, nil
}

// readVideoSamples returns the codec's samples of an .ivf or .webm file.
func readVideoSamples(path, codec string) ([]media.Sample, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(path, ".ivf") {
		return readIVFSamples(data)
	}
	d, err := webm.Open(memSource(data))
	if err != nil {
		return nil, err
	}
	track, found := 0, false
	for _, t := range d.Tracks() {
		if t.Codec == codec {
			track, found = t.ID, true
			break
		}
	}
	if !found {
		return nil, errors.New("no track")
	}
	var out []media.Sample
	for {
		s, err := d.ReadSample()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		if s.Track == track {
			out = append(out, s)
		}
	}
}

// yuvMD5 hashes a frame like libvpx/libaom test vectors: visible rows of
// Y, U, V; 16-bit samples little endian.
func yuvMD5(f *video.Frame) string {
	h := md5.New()
	cw, ch := f.ChromaSize()
	if f.BitDepth > 8 {
		buf := make([]byte, 2*f.Width)
		put := func(p []uint16, stride, w, hh int) {
			for y := 0; y < hh; y++ {
				for i, v := range p[y*stride : y*stride+w] {
					binary.LittleEndian.PutUint16(buf[2*i:], v)
				}
				h.Write(buf[:2*w])
			}
		}
		put(f.Y16, f.YStride, f.Width, f.Height)
		put(f.U16, f.UVStride, cw, ch)
		put(f.V16, f.UVStride, cw, ch)
	} else {
		put := func(p []uint8, stride, w, hh int) {
			for y := 0; y < hh; y++ {
				h.Write(p[y*stride : y*stride+w])
			}
		}
		put(f.Y, f.YStride, f.Width, f.Height)
		put(f.U, f.UVStride, cw, ch)
		put(f.V, f.UVStride, cw, ch)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func readMD5List(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) >= 1 && len(f[0]) == 32 {
			out = append(out, f[0])
		}
	}
	return out, nil
}

// vectorResult is the outcome of one conformance vector.
type vectorResult struct {
	frames      int
	unsupported bool
	err         error
}

// runHWVector decodes path through the hw wrapper (no Go fallback is
// installed in this package's tests, so every frame comes from VA-API)
// and compares the frames with want.
func runHWVector(path, codec string, want []string) vectorResult {
	samples, err := readVideoSamples(path, codec)
	if err != nil {
		return vectorResult{err: fmt.Errorf("demux: %v", err)}
	}
	d, err := hw.NewDecoder(codec, hw.DecoderOptions{})
	if err != nil {
		return vectorResult{unsupported: true, err: err}
	}
	defer d.Close()
	n := 0
	check := func(frames []*video.Frame, where string) error {
		for _, f := range frames {
			if n < len(want) {
				if got := yuvMD5(f); got != want[n] {
					f.Release()
					return fmt.Errorf("frame %d (%s, %dx%d): md5 %s want %s", n+1, where, f.Width, f.Height, got, want[n])
				}
			}
			n++
			f.Release()
		}
		return nil
	}
	for si, s := range samples {
		frames, err := d.Decode(s)
		if cerr := check(frames, fmt.Sprintf("sample %d", si)); cerr != nil {
			return vectorResult{frames: n, err: cerr}
		}
		if err != nil {
			return vectorResult{frames: n, unsupported: errors.Is(err, video.ErrUnsupported) || errors.Is(err, video.ErrTooLarge), err: fmt.Errorf("sample %d: %v", si, err)}
		}
	}
	if err := check(d.Flush(), "flush"); err != nil {
		return vectorResult{frames: n, err: err}
	}
	if n != len(want) {
		return vectorResult{frames: n, err: fmt.Errorf("decoded %d frames, want %d", n, len(want))}
	}
	return vectorResult{frames: n}
}

// runVectorDir runs every vector in dir (env var) matching the filter
// env var and the name prefix.
func runVectorDir(t *testing.T, dirEnv, filterEnv, codec string, prefixes []string) {
	dir := os.Getenv(dirEnv)
	if dir == "" {
		t.Skip(dirEnv + " not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.md5"))
	sort.Strings(files)
	filter := os.Getenv(filterEnv)
	pass, fail, unsup := 0, 0, 0
	for _, m := range files {
		path := strings.TrimSuffix(m, ".md5")
		name := filepath.Base(path)
		ok := false
		for _, p := range prefixes {
			ok = ok || strings.HasPrefix(name, p)
		}
		if !ok || (filter != "" && !strings.Contains(name, filter)) {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			continue
		}
		want, err := readMD5List(m)
		if err != nil || len(want) == 0 {
			continue
		}
		r := runHWVector(path, codec, want)
		switch {
		case r.err == nil:
			pass++
		case r.unsupported:
			unsup++
			t.Logf("UNSUPPORTED %s: %v", name, r.err)
		default:
			fail++
			t.Errorf("FAIL %s: %v", name, r.err)
		}
	}
	t.Logf("%s: %d pass, %d fail, %d unsupported", codec, pass, fail, unsup)
}

// TestVP9Vectors runs the libvpx test vectors in $VP9_VECTORS on the VA
// decoder ($VP9_FILTER restricts by substring): every frame must match
// libvpx's MD5 (the Go decoder is bit-exact with it).
func TestVP9Vectors(t *testing.T) {
	if !vp9DecodeAvailable() {
		t.Skip("no VA-API VP9 decode")
	}
	runVectorDir(t, "VP9_VECTORS", "VP9_FILTER", media.CodecVP9, []string{"vp90-", "vp91-", "vp92-", "vp93-"})
}
