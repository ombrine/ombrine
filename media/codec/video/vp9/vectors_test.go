package vp9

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

// readSamples returns the VP9 samples of an .ivf or .webm file.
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
		if t.Codec == media.CodecVP9 {
			track, found = t.ID, true
			break
		}
	}
	if !found {
		return nil, errors.New("no VP9 track")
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

// frameMD5 hashes a frame like libvpx's test_vector_test / vpxdec --md5
// --i420: visible rows of Y, U, V; 16-bit samples little endian.
func frameMD5(f *video.Frame) string {
	h := md5.New()
	cw := (f.Width + f.ChromaShiftX) >> uint(f.ChromaShiftX)
	ch := (f.Height + f.ChromaShiftY) >> uint(f.ChromaShiftY)
	if f.BitDepth > 8 {
		buf := make([]byte, 2*f.Width)
		put := func(p []uint16, stride, w, hh int) {
			for y := 0; y < hh; y++ {
				row := p[y*stride : y*stride+w]
				for i, v := range row {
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
	if v := os.Getenv("VP9_THREADS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return 1
}

// checkVector decodes path and compares every shown frame with the
// expected MD5 list; it returns a description of the first mismatch.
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

// TestVectors runs the libvpx VP9 test vectors in $VP9_VECTORS (files
// <name>.{webm,ivf} with <name>.{webm,ivf}.md5); $VP9_FILTER restricts
// to names containing the given substring.
func TestVectors(t *testing.T) {
	dir := os.Getenv("VP9_VECTORS")
	if dir == "" {
		t.Skip("VP9_VECTORS not set")
	}
	md5s, _ := filepath.Glob(filepath.Join(dir, "*.md5"))
	sort.Strings(md5s)
	filter := os.Getenv("VP9_FILTER")
	threads := envThreads()
	var pass, fail []string
	for _, m := range md5s {
		vec := strings.TrimSuffix(m, ".md5")
		name := filepath.Base(vec)
		if filter != "" && !strings.Contains(name, filter) {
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
		n, err := checkVector(vec, want, threads)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			fail = append(fail, name)
			continue
		}
		_ = n
		pass = append(pass, name)
	}
	t.Logf("vectors: %d pass, %d fail", len(pass), len(fail))
	if len(fail) > 0 {
		t.Logf("failing: %s", strings.Join(fail, " "))
	}
}

// TestCompareYUV decodes $VP9_CMP_IN and compares it with the raw planar
// output of a reference decoder in $VP9_CMP_YUV (8-bit or 16-bit LE
// samples, visible area, frames back to back), reporting the first
// differing sample. $VP9_NOLF=1 disables the loop filter (compare with
// ffmpeg -skip_loop_filter all).
func TestCompareYUV(t *testing.T) {
	in, ref := os.Getenv("VP9_CMP_IN"), os.Getenv("VP9_CMP_YUV")
	if in == "" || ref == "" {
		t.Skip("VP9_CMP_IN / VP9_CMP_YUV not set")
	}
	samples, err := readSamples(in)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(ref)
	if err != nil {
		t.Fatal(err)
	}
	d := New(video.Options{Threads: envThreads()})
	d.noLF = os.Getenv("VP9_NOLF") == "1"
	defer d.Close()
	pos := 0
	n := 0
	for si, s := range samples {
		frames, err := d.Decode(s)
		if err != nil {
			t.Fatalf("sample %d: %v", si, err)
		}
		for _, f := range frames {
			cw, ch := f.ChromaSize()
			bps := 1
			if f.BitDepth > 8 {
				bps = 2
			}
			for p := 0; p < 3; p++ {
				w, h, stride := f.Width, f.Height, f.YStride
				if p > 0 {
					w, h, stride = cw, ch, f.UVStride
				}
				for y := 0; y < h; y++ {
					for x := 0; x < w; x++ {
						var got, exp int
						if pos+bps > len(want) {
							t.Fatalf("reference too short at frame %d", n)
						}
						if bps == 1 {
							exp = int(want[pos])
							got = int([][]byte{f.Y, f.U, f.V}[p][y*stride+x])
						} else {
							exp = int(binary.LittleEndian.Uint16(want[pos:]))
							got = int([][]uint16{f.Y16, f.U16, f.V16}[p][y*stride+x])
						}
						pos += bps
						if got != exp {
							// Print the neighbourhood (got/want) for 8-bit frames.
							if bps == 1 {
								base := pos - bps - (y*w+x)*bps
								pl := [][]byte{f.Y, f.U, f.V}[p]
								for yy := max(0, y-4); yy < min(h, y+5); yy++ {
									line := ""
									for xx := max(0, x-6); xx < min(w, x+7); xx++ {
										line += fmt.Sprintf(" %3d/%3d", pl[yy*stride+xx], want[base+yy*w+xx])
									}
									t.Logf("y=%3d x0=%d:%s", yy, max(0, x-6), line)
								}
							}
							t.Fatalf("frame %d (sample %d) plane %d: first diff at (%d,%d): got %d want %d", n, si, p, x, y, got, exp)
						}
					}
				}
			}
			n++
			f.Release()
		}
	}
	t.Logf("%d frames identical", n)
}
