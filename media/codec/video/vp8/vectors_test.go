package vp8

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
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/container/webm"
)

// bytesSource is a complete in-memory media.Source.
type bytesSource []byte

func (b bytesSource) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off > int64(len(b)) {
		return 0, io.EOF
	}
	n := copy(p, b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (b bytesSource) Size() (int64, bool) { return int64(len(b)), true }

// readIVF splits an IVF file into samples.
func readIVF(data []byte) ([]media.Sample, error) {
	if len(data) < 32 || string(data[:4]) != "DKIF" {
		return nil, errors.New("not an IVF file")
	}
	hl := int(binary.LittleEndian.Uint16(data[6:]))
	if hl < 32 || hl > len(data) {
		return nil, errors.New("bad IVF header length")
	}
	rate := binary.LittleEndian.Uint32(data[16:])
	scale := binary.LittleEndian.Uint32(data[20:])
	var out []media.Sample
	p := hl
	for p+12 <= len(data) {
		n := int(binary.LittleEndian.Uint32(data[p:]))
		ts := int64(binary.LittleEndian.Uint64(data[p+4:]))
		p += 12
		if n > len(data)-p {
			return out, errors.New("truncated IVF frame")
		}
		var pts time.Duration
		if rate != 0 {
			pts = time.Duration(ts * int64(scale) * int64(time.Second) / int64(rate))
		}
		out = append(out, media.Sample{PTS: pts, DTS: pts, Data: data[p : p+n]})
		p += n
	}
	return out, nil
}

// readSamples returns the VP8 samples of an .ivf or .webm file.
func readSamples(path string) ([]media.Sample, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(path, ".ivf") {
		return readIVF(data)
	}
	d, err := webm.Open(bytesSource(data))
	if err != nil {
		return nil, err
	}
	track, found := 0, false
	for _, t := range d.Tracks() {
		if t.Codec == media.CodecVP8 {
			track, found = t.ID, true
			break
		}
	}
	if !found {
		return nil, errors.New("no VP8 track")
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

// frameMD5 hashes a frame like vpxdec --md5 --i420: visible rows of Y,
// U, V.
func frameMD5(f *video.Frame) string {
	h := md5.New()
	cw, ch := f.ChromaSize()
	put := func(p []uint8, stride, w, hh int) {
		for y := 0; y < hh; y++ {
			h.Write(p[y*stride : y*stride+w])
		}
	}
	put(f.Y, f.YStride, f.Width, f.Height)
	put(f.U, f.UVStride, cw, ch)
	put(f.V, f.UVStride, cw, ch)
	return hex.EncodeToString(h.Sum(nil))
}

func readMD5File(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 1 && len(f[0]) == 32 {
			out = append(out, f[0])
		}
	}
	return out, nil
}

func envThreads() int {
	if v := os.Getenv("VP8_THREADS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return 1
}

// checkVector decodes path and compares every shown frame with the
// expected MD5 list.
func checkVector(path string, want []string, threads int) (int, error) {
	samples, err := readSamples(path)
	if err != nil {
		return 0, fmt.Errorf("demux: %v", err)
	}
	d := New(video.Options{Threads: threads})
	defer d.Close()
	n := 0
	for si, s := range samples {
		frames, err := d.Decode(s)
		for _, f := range frames {
			if n < len(want) {
				if got := frameMD5(f); got != want[n] {
					f.Release()
					return n, fmt.Errorf("frame %d (sample %d, %dx%d): md5 %s want %s", n+1, si, f.Width, f.Height, got, want[n])
				}
			}
			n++
			f.Release()
		}
		if err != nil {
			return n, fmt.Errorf("sample %d: %v", si, err)
		}
	}
	if n != len(want) {
		return n, fmt.Errorf("decoded %d frames, want %d", n, len(want))
	}
	return n, nil
}

// TestVectors runs the libvpx VP8 test vectors in $VP8_VECTORS (files
// vp80-*.ivf with .ivf.md5, plus any other <name>.{ivf,webm} with a
// <name>.{ivf,webm}.md5); $VP8_FILTER restricts to names containing the
// substring, $VP8_THREADS sets the thread count.
func TestVectors(t *testing.T) {
	dir := os.Getenv("VP8_VECTORS")
	if dir == "" {
		t.Skip("VP8_VECTORS not set")
	}
	md5s, _ := filepath.Glob(filepath.Join(dir, "*.md5"))
	sort.Strings(md5s)
	filter := os.Getenv("VP8_FILTER")
	if filter == "" {
		filter = "vp80-"
	}
	threads := envThreads()
	var pass, fail []string
	for _, m := range md5s {
		vec := strings.TrimSuffix(m, ".md5")
		name := filepath.Base(vec)
		if !strings.Contains(name, filter) {
			continue
		}
		if _, err := os.Stat(vec); err != nil {
			continue
		}
		want, err := readMD5File(m)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, err := checkVector(vec, want, threads); err != nil {
			t.Errorf("%s: %v", name, err)
			fail = append(fail, name)
			continue
		}
		pass = append(pass, name)
	}
	t.Logf("vectors: %d pass, %d fail (threads=%d)", len(pass), len(fail), threads)
	if len(fail) > 0 {
		t.Logf("failing: %s", strings.Join(fail, " "))
	}
}
