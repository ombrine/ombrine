package av1

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// AV1 conformance: the libaom test vectors (https://storage.googleapis.com/
// aom-test-data/<name> and <name>.md5, list in libaom test/test_vectors.cc).
//
//	AV1_VECTORS=/dir/with/vectors go test -run TestVideoConformance ./imagecodec/internal/avif/av1/
//
// AV1_VECTOR=substring restricts the run to matching file names. The
// .md5 files hold one line per output frame, "md5  name-WxH-NNNN.i420",
// computed as libaom's test/md5_helper.h does: for each of the 3 planes,
// each row of the visible plane ((d_w+ss)>>ss by (d_h+ss)>>ss samples),
// 1 byte per sample at 8 bits, 2 bytes little-endian above. Monochrome
// streams are hashed with chroma planes of 4:2:0 size filled with the
// mid value (libaom's output for 4:0:0). Film grain vectors are hashed
// with the grain applied.
//
// AV1_YUV=/dir (optional) holds <name>.yuv files written by the oracle
// script (libdav1d rawvideo, frames concatenated); when present the first
// mismatching plane and sample are reported.
//
// The .mkv vectors are checked by media/codec/video/av1 (it can use the
// WebM demuxer).

// readIVF splits an IVF file into its frame payloads (temporal units).
func readIVF(data []byte) ([][]byte, error) {
	if len(data) < 32 || string(data[:4]) != "DKIF" {
		return nil, errors.New("not an IVF file")
	}
	hdr := int(binary.LittleEndian.Uint16(data[6:8]))
	if hdr < 32 || hdr > len(data) {
		return nil, errors.New("bad IVF header size")
	}
	var out [][]byte
	pos := hdr
	for pos+12 <= len(data) {
		n := int(binary.LittleEndian.Uint32(data[pos : pos+4]))
		pos += 12
		if n < 0 || n > len(data)-pos {
			return out, errors.New("truncated IVF frame")
		}
		out = append(out, data[pos:pos+n])
		pos += n
	}
	return out, nil
}

type md5Line struct {
	sum  string
	w, h int
}

// readMD5File parses a libaom .md5 file.
func readMD5File(path string) ([]md5Line, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []md5Line
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 1 {
			continue
		}
		l := md5Line{sum: f[0]}
		if len(f) > 1 {
			// name-WxH-NNNN.i420
			parts := strings.Split(f[1], "-")
			if len(parts) >= 2 {
				fmt.Sscanf(parts[len(parts)-2], "%dx%d", &l.w, &l.h)
			}
		}
		out = append(out, l)
	}
	return out, sc.Err()
}

// frameMD5 hashes fr as libaom's MD5 helper does.
func frameMD5(fr *Frame) string {
	h := md5.New()
	bps := 1
	if fr.BitDepth > 8 {
		bps = 2
	}
	var row []byte
	for p := 0; p < 3; p++ {
		w, hh := fr.PlaneWidth(p), fr.PlaneHeight(p)
		if fr.Mono && p > 0 {
			w, hh = (fr.Width+1)>>1, (fr.Height+1)>>1
		}
		if cap(row) < w*bps {
			row = make([]byte, w*bps)
		}
		row = row[:w*bps]
		mid := uint16(1) << uint(fr.BitDepth-1)
		for y := 0; y < hh; y++ {
			for x := 0; x < w; x++ {
				v := mid
				if !fr.Mono || p == 0 {
					v = fr.Planes[p][y*fr.Stride[p]+x]
				}
				if bps == 1 {
					row[x] = byte(v)
				} else {
					row[2*x] = byte(v)
					row[2*x+1] = byte(v >> 8)
				}
			}
			h.Write(row)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// yuvRef reads consecutive frames of a raw reference file.
type yuvRef struct {
	data []byte
	pos  int
}

// compare returns a description of the first difference between fr and
// the next reference frame (and advances).
func (r *yuvRef) compare(fr *Frame) string {
	bps := 1
	if fr.BitDepth > 8 {
		bps = 2
	}
	np := 3
	if fr.Mono {
		np = 1
	}
	msg := ""
	for p := 0; p < np; p++ {
		w, h := fr.PlaneWidth(p), fr.PlaneHeight(p)
		n := w * h * bps
		if r.pos+n > len(r.data) {
			return msg + "reference too short"
		}
		ref := r.data[r.pos : r.pos+n]
		r.pos += n
		if msg != "" {
			continue
		}
		for y := 0; y < h && msg == ""; y++ {
			for x := 0; x < w; x++ {
				var want int
				if bps == 1 {
					want = int(ref[y*w+x])
				} else {
					want = int(binary.LittleEndian.Uint16(ref[2*(y*w+x):]))
				}
				got := int(fr.Planes[p][y*fr.Stride[p]+x])
				if got != want {
					msg = fmt.Sprintf("plane %d first diff at (%d,%d): got %d want %d", p, x, y, got, want)
					break
				}
			}
		}
	}
	return msg
}

type vectorResult struct {
	name      string
	frames    int
	ok        bool
	firstBad  int
	detail    string
	decodeErr error
}

// runVideoVector decodes one IVF vector and compares it with its .md5.
func runVideoVector(t testing.TB, dir, name string, opt VideoOptions) vectorResult {
	res := vectorResult{name: name, firstBad: -1}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		res.detail = err.Error()
		return res
	}
	want, err := readMD5File(filepath.Join(dir, name+".md5"))
	if err != nil {
		res.detail = "no md5: " + err.Error()
		return res
	}
	tus, err := readIVF(data)
	if err != nil && len(tus) == 0 {
		res.detail = err.Error()
		return res
	}
	var ref *yuvRef
	if yd := os.Getenv("AV1_YUV"); yd != "" {
		if b, err := os.ReadFile(filepath.Join(yd, name+".yuv")); err == nil {
			ref = &yuvRef{data: b}
		}
	}
	v := NewVideoDecoder(opt)
	defer v.Close()
	n := 0
	for i, tu := range tus {
		frs, err := v.Decode(tu)
		if err != nil && res.decodeErr == nil {
			res.decodeErr = fmt.Errorf("TU %d: %w", i, err)
		}
		for _, fr := range frs {
			if n < len(want) && res.firstBad < 0 {
				w := want[n]
				got := frameMD5(fr)
				if got != w.sum || (w.w != 0 && (w.w != fr.Width || w.h != fr.Height)) {
					res.firstBad = n
					res.detail = fmt.Sprintf("frame %d (TU %d): md5 %s want %s, size %dx%d want %dx%d",
						n, i, got, w.sum, fr.Width, fr.Height, w.w, w.h)
					if ref != nil {
						res.detail += "; " + ref.compare(fr)
					}
				} else if ref != nil {
					ref.compare(fr)
				}
			}
			fr.Release()
			n++
		}
	}
	res.frames = n
	if res.firstBad < 0 && n != len(want) {
		res.firstBad = min(n, len(want))
		res.detail = fmt.Sprintf("decoded %d frames, want %d", n, len(want))
	}
	res.ok = res.firstBad < 0
	if !res.ok && res.decodeErr != nil {
		res.detail += fmt.Sprintf(" [first error: %v]", res.decodeErr)
	}
	return res
}

func videoVectorNames(t testing.TB, dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	filter := os.Getenv("AV1_VECTOR")
	var names []string
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".ivf") || !strings.HasPrefix(n, "av1-") {
			continue
		}
		if filter != "" && !strings.Contains(n, filter) {
			continue
		}
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// TestVideoConformance decodes every av1-*.ivf in $AV1_VECTORS and
// compares each output frame with the libaom-style .md5 next to it
// (AV1_VECTOR filters by substring, AV1_THREADS sets the worker count).
func TestVideoConformance(t *testing.T) {
	dir := os.Getenv("AV1_VECTORS")
	if dir == "" {
		t.Skip("AV1_VECTORS not set")
	}
	names := videoVectorNames(t, dir)
	if len(names) == 0 {
		t.Skip("no vectors")
	}
	threads := 1
	if s := os.Getenv("AV1_THREADS"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			threads = n
		}
	}
	pass := 0
	var failed []string
	for _, name := range names {
		r := runVideoVector(t, dir, name, VideoOptions{Threads: threads})
		if r.ok {
			pass++
			t.Logf("PASS %s (%d frames)", name, r.frames)
		} else {
			failed = append(failed, name)
			t.Logf("FAIL %s: %s", name, r.detail)
		}
	}
	t.Logf("conformance: %d/%d vectors bit-exact", pass, len(names))
	if len(failed) > 0 {
		t.Errorf("%d vectors not bit-exact: %s", len(failed), strings.Join(failed, " "))
	}
}

// TestVideoConformanceThreads re-runs a few vectors with worker threads;
// results must not depend on the thread count.
func TestVideoConformanceThreads(t *testing.T) {
	dir := os.Getenv("AV1_VECTORS")
	if dir == "" {
		t.Skip("AV1_VECTORS not set")
	}
	for _, name := range videoVectorNames(t, dir) {
		if !strings.Contains(name, "quantizer-0") && !strings.Contains(name, "-mfmv") &&
			!strings.Contains(name, "-cdfupdate") && !strings.Contains(name, "film_grain") {
			continue
		}
		r := runVideoVector(t, dir, name, VideoOptions{Threads: 4})
		if !r.ok {
			t.Errorf("%s with 4 threads: %s", name, r.detail)
		}
	}
}
