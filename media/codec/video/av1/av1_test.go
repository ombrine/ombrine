package av1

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
	"strings"
	"testing"
	"time"

	"browser/imagecodec/av1video"
	"browser/media"
	"browser/media/codec/video"
	"browser/media/container/webm"
)

// strictFrames is how many leading frames of each clip must match the
// reference md5 (later mismatches are only logged): every frame.
const strictFrames = 1 << 30

func readIVF(t testing.TB, data []byte) [][]byte {
	t.Helper()
	if len(data) < 32 || string(data[:4]) != "DKIF" {
		t.Fatal("not IVF")
	}
	pos := int(binary.LittleEndian.Uint16(data[6:8]))
	var out [][]byte
	for pos+12 <= len(data) {
		n := int(binary.LittleEndian.Uint32(data[pos:]))
		pos += 12
		if n > len(data)-pos {
			t.Fatal("truncated IVF")
		}
		out = append(out, data[pos:pos+n])
		pos += n
	}
	return out
}

func readMD5s(t testing.TB, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) > 0 {
			out = append(out, sc.Text())
		}
	}
	return out
}

// frameMD5 hashes a video.Frame as libaom's test/md5_helper.h (visible
// rows of each plane, 16-bit samples little-endian; mono with mid-grey
// 4:2:0 chroma).
func frameMD5(f *video.Frame) string {
	h := md5.New()
	cw := (f.Width + (1 << f.ChromaShiftX) - 1) >> f.ChromaShiftX
	ch := (f.Height + (1 << f.ChromaShiftY) - 1) >> f.ChromaShiftY
	mono := f.U == nil && f.U16 == nil
	if mono {
		cw, ch = (f.Width+1)>>1, (f.Height+1)>>1
	}
	plane := func(b []byte, w16 []uint16, stride, w, hh int) {
		row := make([]byte, 0, 2*w)
		for y := 0; y < hh; y++ {
			row = row[:0]
			for x := 0; x < w; x++ {
				switch {
				case b != nil:
					row = append(row, b[y*stride+x])
				case w16 != nil:
					v := w16[y*stride+x]
					row = append(row, byte(v), byte(v>>8))
				case f.BitDepth == 8:
					row = append(row, 128)
				default:
					v := uint16(1) << (f.BitDepth - 1)
					row = append(row, byte(v), byte(v>>8))
				}
			}
			h.Write(row)
		}
	}
	plane(f.Y, f.Y16, f.YStride, f.Width, f.Height)
	plane(f.U, f.U16, f.UVStride, cw, ch)
	plane(f.V, f.V16, f.UVStride, cw, ch)
	return hex.EncodeToString(h.Sum(nil))
}

// sizeFromMD5Line extracts W and H from "md5  name-WxH-NNNN.i420".
func sizeFromMD5Line(l string) (w, h int) {
	f := strings.Fields(l)
	if len(f) < 2 {
		return 0, 0
	}
	parts := strings.Split(f[1], "-")
	if len(parts) >= 2 {
		fmt.Sscanf(parts[len(parts)-2], "%dx%d", &w, &h)
	}
	return w, h
}

// checkFrames compares decoded frames with reference md5 lines; frames
// beyond strict are only logged. Returns the number of matching frames.
func checkFrames(t *testing.T, name string, frames []*video.Frame, want []string, strict int) int {
	t.Helper()
	ok := 0
	for i, f := range frames {
		if i >= len(want) {
			t.Errorf("%s: extra frame %d", name, i)
			break
		}
		got := frameMD5(f)
		ww, wh := sizeFromMD5Line(want[i])
		if got == strings.Fields(want[i])[0] && (ww == 0 || (ww == f.Width && wh == f.Height)) {
			ok++
			continue
		}
		msg := fmt.Sprintf("%s: frame %d md5 %s %dx%d, want %s", name, i, got, f.Width, f.Height, want[i])
		if i < strict {
			t.Error(msg)
		} else {
			t.Log(msg)
		}
	}
	if len(frames) < min(strict, len(want)) {
		t.Errorf("%s: %d frames, want at least %d", name, len(frames), min(strict, len(want)))
	}
	return ok
}

func decodeIVF(t *testing.T, d *Decoder, path string, release bool) ([]*video.Frame, []error) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var frames []*video.Frame
	var errs []error
	for i, tu := range readIVF(t, data) {
		s := media.Sample{PTS: time.Duration(i) * 100 * time.Millisecond, Duration: 100 * time.Millisecond, Key: i == 0, Data: tu}
		out, err := d.Decode(s)
		if err != nil {
			errs = append(errs, fmt.Errorf("TU %d: %w", i, err))
		}
		for _, f := range out {
			if f.PTS != s.PTS || f.Duration != s.Duration {
				t.Errorf("frame PTS/Duration %v/%v, want %v/%v", f.PTS, f.Duration, s.PTS, s.Duration)
			}
		}
		frames = append(frames, out...)
	}
	if release {
		for _, f := range frames {
			f.Release()
		}
	}
	return frames, errs
}

func TestClips(t *testing.T) {
	for _, tc := range []struct {
		name                string
		w, h, depth, sx, sy int
	}{
		{"testsrc-64x64-8bit.ivf", 64, 64, 8, 1, 1},
		{"testsrc-64x64-444.ivf", 64, 64, 8, 0, 0},
		{"testsrc2-64x48-10bit.ivf", 64, 48, 10, 1, 1},
	} {
		for _, threads := range []int{1, 3} {
			t.Run(fmt.Sprintf("%s/t%d", tc.name, threads), func(t *testing.T) {
				d := New(video.Options{Threads: threads})
				defer d.Close()
				frames, errs := decodeIVF(t, d, filepath.Join("testdata", tc.name), false)
				defer func() {
					for _, f := range frames {
						f.Release()
						f.Release() // idempotent
					}
				}()
				if len(frames) == 0 {
					t.Fatalf("no frames; errors %v", errs)
				}
				f := frames[0]
				if f.Width != tc.w || f.Height != tc.h || f.BitDepth != tc.depth || f.ChromaShiftX != tc.sx || f.ChromaShiftY != tc.sy {
					t.Fatalf("frame %dx%d depth %d shift %d,%d", f.Width, f.Height, f.BitDepth, f.ChromaShiftX, f.ChromaShiftY)
				}
				if tc.depth == 8 && (f.Y == nil || f.U == nil || f.Y16 != nil) {
					t.Fatal("8-bit frame must use byte planes")
				}
				if tc.depth > 8 && (f.Y16 == nil || f.V16 == nil || f.Y != nil) {
					t.Fatal("high bit depth frame must use uint16 planes")
				}
				n := checkFrames(t, tc.name, frames, readMD5s(t, filepath.Join("testdata", tc.name+".md5")), strictFrames)
				t.Logf("%d/%d frames bit-exact; decode errors: %v", n, len(frames), errs)
			})
		}
	}
}

func TestColor(t *testing.T) {
	// testsrc-64x64-8bit.ivf signals matrix BT.709, limited range, and
	// leaves primaries and transfer unspecified (2).
	for _, container := range []*media.ColorInfo{nil, {Matrix: media.MatrixBT601, Primaries: 6, Transfer: 6}} {
		d := New(video.Options{Threads: 1})
		want := media.ColorInfo{Matrix: media.MatrixBT709, Primaries: 2, Transfer: 2}
		if container != nil {
			d.SetContainerColor(*container)
			want.Primaries, want.Transfer = 6, 6 // only the unspecified fields fall back
		}
		frames, _ := decodeIVF(t, d, "testdata/testsrc-64x64-8bit.ivf", false)
		if len(frames) == 0 {
			t.Fatal("no frames")
		}
		if c := frames[0].Color; c != want {
			t.Errorf("container %v: colour %+v, want %+v", container, c, want)
		}
		for _, f := range frames {
			f.Release()
		}
		d.Close()
	}
}

// av1C builds an AV1CodecConfigurationRecord around the sequence header
// OBU of the clip's first temporal unit.
func av1C(t *testing.T, tu []byte, flags byte) []byte {
	t.Helper()
	for p := 0; p < len(tu); {
		hdr := tu[p]
		typ := (hdr >> 3) & 15
		q := p + 1
		if hdr&4 != 0 {
			q++
		}
		if hdr&2 == 0 {
			t.Fatal("OBU without size")
		}
		size, n := 0, 0
		for i := 0; i < 8; i++ {
			b := tu[q+i]
			size |= int(b&0x7f) << (7 * i)
			n++
			if b&0x80 == 0 {
				break
			}
		}
		end := q + n + size
		if typ == 1 {
			return append([]byte{0x81, 0x08, flags, 0}, tu[p:end]...)
		}
		p = end
	}
	t.Fatal("no sequence header")
	return nil
}

func TestConfigure(t *testing.T) {
	data, err := os.ReadFile("testdata/testsrc2-64x48-10bit.ivf")
	if err != nil {
		t.Fatal(err)
	}
	tus := readIVF(t, data)
	cfg := av1C(t, tus[0], 0x4c) // high_bitdepth, 4:2:0
	rec, err := av1video.ParseConfigRecord(cfg)
	if err != nil || rec.BitDepth != 10 || rec.SubX != 1 || rec.SubY != 1 || rec.Mono || len(rec.ConfigOBUs) == 0 {
		t.Fatalf("ParseConfigRecord: %+v %v", rec, err)
	}
	d := New(video.Options{Threads: 1})
	defer d.Close()
	for _, c := range [][]byte{nil, {}, cfg} {
		if err := d.Configure(c, 64, 48); err != nil {
			t.Fatalf("Configure(%x): %v", c, err)
		}
	}
	if si := d.dec.SequenceInfo(); si == nil || si.BitDepth != 10 || si.MaxFrameWidth != 64 {
		t.Fatalf("sequence info after Configure: %+v", si)
	}
	for _, bad := range [][]byte{{0x01, 0, 0, 0}, {0x81}, {0x82, 0, 0, 0}} {
		if err := d.Configure(bad, 64, 48); !errors.Is(err, video.ErrCorrupt) {
			t.Errorf("Configure(%x) = %v, want ErrCorrupt", bad, err)
		}
	}
	if err := d.Configure([]byte{0x81, 0x60, 0, 0}, 64, 48); !errors.Is(err, video.ErrUnsupported) {
		t.Errorf("profile 3: %v, want ErrUnsupported", err)
	}
}

func TestErrors(t *testing.T) {
	data, err := os.ReadFile("testdata/testsrc-64x64-8bit.ivf")
	if err != nil {
		t.Fatal(err)
	}
	tus := readIVF(t, data)

	// Inter frame first: ErrNeedKeyFrame.
	d := New(video.Options{Threads: 1})
	defer d.Close()
	if _, err := d.Decode(media.Sample{Data: tus[0]}); err != nil {
		t.Fatal(err)
	}
	d.Flush()
	if out, err := d.Decode(media.Sample{Data: tus[1]}); !errors.Is(err, video.ErrNeedKeyFrame) || len(out) != 0 {
		t.Errorf("inter after Flush: %d frames, %v; want ErrNeedKeyFrame", len(out), err)
	}
	// Recovers at the key frame.
	out, err := d.Decode(media.Sample{Data: tus[0]})
	if err != nil || len(out) != 1 {
		t.Fatalf("key frame after Flush: %d frames, %v", len(out), err)
	}
	out[0].Release()

	// Limits: ErrTooLarge.
	small := New(video.Options{Threads: 1, MaxWidth: 32, MaxHeight: 32})
	defer small.Close()
	if _, err := small.Decode(media.Sample{Data: tus[0]}); !errors.Is(err, video.ErrTooLarge) {
		t.Errorf("over limit: %v, want ErrTooLarge", err)
	}

	// Garbage: ErrCorrupt, decoder still usable.
	g := New(video.Options{Threads: 2})
	defer g.Close()
	for i := 0; i < 64; i++ {
		b := append([]byte(nil), tus[0]...)
		b[(i*37)%len(b)] ^= byte(1 + i)
		out, _ := g.Decode(media.Sample{Data: b})
		for _, f := range out {
			f.Release()
		}
	}
	if _, err := g.Decode(media.Sample{Data: []byte{0xff, 0xff, 0xff}}); !errors.Is(err, video.ErrCorrupt) {
		t.Errorf("garbage: %v, want ErrCorrupt", err)
	}
	g.Flush()
	out, err = g.Decode(media.Sample{Data: tus[0]})
	if err != nil || len(out) != 1 {
		t.Fatalf("key frame after garbage: %d frames, %v", len(out), err)
	}
	out[0].Release()
}

func TestRegistered(t *testing.T) {
	var _ video.Tunable = (*Decoder)(nil)
	if d, ok := video.New(media.CodecAV1).(*Decoder); !ok || d == nil {
		t.Error("AV1 decoder not registered")
	}
	for s, want := range map[string]bool{
		"av01.0.08M.08": true, "av01.0.08M.10": true, "av01.2.08M.12": true, "av01.1.08M.10": true,
	} {
		if got := video.SupportsCodecString(s); got != want {
			t.Errorf("SupportsCodecString(%q) = %v", s, got)
		}
	}
}

// bytesSource is a complete in-memory media.Source.
type bytesSource []byte

func (b bytesSource) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(b)) {
		return 0, io.EOF
	}
	n := copy(p, b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (b bytesSource) Size() (int64, bool) { return int64(len(b)), true }

// TestMKVVectors checks the Matroska AV1 conformance vectors
// (av1-1-b8-03-sizeup.mkv, av1-1-b8-03-sizedown.mkv) from $AV1_VECTORS
// through the WebM demuxer; AV1_VECTOR filters by substring.
func TestMKVVectors(t *testing.T) {
	dir := os.Getenv("AV1_VECTORS")
	if dir == "" {
		t.Skip("AV1_VECTORS not set")
	}
	names, _ := filepath.Glob(filepath.Join(dir, "av1-*.mkv"))
	filter := os.Getenv("AV1_VECTOR")
	pass, total := 0, 0
	for _, path := range names {
		name := filepath.Base(path)
		if filter != "" && !strings.Contains(name, filter) {
			continue
		}
		total++
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		dm, err := webm.Open(bytesSource(data))
		if err != nil {
			t.Errorf("%s: open: %v", name, err)
			continue
		}
		var tr *media.Track
		for _, x := range dm.Tracks() {
			if x.Codec == media.CodecAV1 {
				tr = &x
				break
			}
		}
		if tr == nil {
			t.Errorf("%s: no AV1 track", name)
			continue
		}
		d := New(video.Options{Threads: 2})
		if err := d.Configure(tr.Config, tr.Width, tr.Height); err != nil {
			t.Errorf("%s: Configure: %v", name, err)
		}
		var frames []*video.Frame
		var firstErr error
		for i := 0; i < 100000; i++ {
			s, err := dm.ReadSample()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					t.Errorf("%s: ReadSample: %v", name, err)
				}
				break
			}
			if s.Track != tr.ID {
				continue
			}
			out, err := d.Decode(s)
			if err != nil && firstErr == nil {
				firstErr = fmt.Errorf("sample %d: %w", i, err)
			}
			frames = append(frames, out...)
		}
		want := readMD5s(t, path+".md5")
		n := checkFrames(t, name, frames, want, strictFrames)
		if n == len(want) && len(frames) == len(want) {
			pass++
			t.Logf("PASS %s (%d frames)", name, n)
		} else {
			t.Logf("FAIL %s: %d/%d frames bit-exact (decoded %d), first error: %v", name, n, len(want), len(frames), firstErr)
		}
		for _, f := range frames {
			f.Release()
		}
		d.Close()
	}
	t.Logf("conformance (mkv): %d/%d vectors bit-exact", pass, total)
}
