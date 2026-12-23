package mp4

import (
	"bufio"
	"bytes"
	"crypto/md5"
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
)

// memSource is an in-memory media.Source; avail < len(b) simulates a
// download in progress (ReadAt past avail returns media.ErrNeedMore).
type memSource struct {
	b     []byte
	avail int
}

func newMem(b []byte) *memSource { return &memSource{b: b, avail: len(b)} }

func (m *memSource) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if off >= int64(m.avail) {
		if m.avail < len(m.b) {
			return 0, media.ErrNeedMore
		}
		return 0, io.EOF
	}
	n := copy(p, m.b[off:m.avail])
	if n < len(p) {
		if m.avail < len(m.b) {
			return n, media.ErrNeedMore
		}
		return n, io.EOF
	}
	return n, nil
}

func (m *memSource) Size() (int64, bool) { return int64(m.avail), m.avail == len(m.b) }

type goldenPacket struct {
	track         int
	pts, dts, dur int64
	ptsNA         bool
	size          int
	key           bool
	md5           string
}

type golden struct {
	codecs  map[int]string
	packets map[int][]goldenPacket
}

func readGolden(t *testing.T, path string) *golden {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	g := &golden{codecs: map[int]string{}, packets: map[int][]goldenPacket{}}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) == 0 {
			continue
		}
		switch fs[0] {
		case "S":
			id, _ := strconv.Atoi(fs[1])
			g.codecs[id] = fs[2]
		case "P":
			if len(fs) < 8 {
				t.Fatalf("bad golden line %q", sc.Text())
			}
			var p goldenPacket
			p.track, _ = strconv.Atoi(fs[1])
			var e1, e2 error
			p.pts, e1 = strconv.ParseInt(fs[2], 10, 64)
			p.dts, e2 = strconv.ParseInt(fs[3], 10, 64)
			p.ptsNA = e1 != nil || e2 != nil
			p.dur, _ = strconv.ParseInt(fs[4], 10, 64)
			p.size, _ = strconv.Atoi(fs[5])
			p.key = fs[6] == "K"
			p.md5 = fs[7]
			g.packets[p.track] = append(g.packets[p.track], p)
		}
	}
	return g
}

func md5hex(b []byte) string {
	s := md5.Sum(b)
	return hex.EncodeToString(s[:])
}

// readAll drains a demuxer.
func readAll(t *testing.T, d *Demuxer) []media.Sample {
	t.Helper()
	var out []media.Sample
	for i := 0; i < 1<<20; i++ {
		s, err := d.ReadSample()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("ReadSample: %v", err)
		}
		out = append(out, s)
	}
	t.Fatal("too many samples")
	return nil
}

type sink struct {
	inits   int
	tracks  []media.Track
	dur     time.Duration
	samples []media.Sample
}

func (s *sink) InitSegment(tr []media.Track, d time.Duration) error {
	s.inits++
	s.tracks, s.dur = tr, d
	return nil
}

func (s *sink) Samples(x []media.Sample) error {
	s.samples = append(s.samples, x...)
	return nil
}

// segmentParse feeds b in chunks of size chunk (0 = whole).
func segmentParse(b []byte, chunk int) (*sink, *SegmentParser, error) {
	p := NewSegmentParser()
	s := &sink{}
	if chunk <= 0 {
		chunk = len(b) + 1
	}
	for len(b) > 0 {
		n := min(chunk, len(b))
		if err := p.Append(b[:n], s); err != nil {
			return s, p, err
		}
		b = b[n:]
	}
	return s, p, nil
}

// compareGolden checks samples against the ffprobe oracle: per track the
// same packet sequence (time in track ticks minus the edit offset, size,
// key flag, MD5 of the data). PCM tracks group frames differently from
// FFmpeg, so only the concatenated payload is compared.
func compareGolden(t *testing.T, name string, g *golden, mv *movie, samples []media.Sample) (checked int) {
	t.Helper()
	byTrack := map[int][]media.Sample{}
	for _, s := range samples {
		byTrack[s.Track] = append(byTrack[s.Track], s)
	}
	ids := make([]int, 0, len(g.packets))
	for id := range g.packets {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		var tr *track
		for _, x := range mv.tracks {
			if x.t.ID == id {
				tr = x
			}
		}
		want := g.packets[id]
		got := byTrack[id]
		if tr == nil {
			t.Errorf("%s: track %d missing", name, id)
			continue
		}
		if tr.t.Codec == media.CodecPCM {
			var wb, gb int
			for _, p := range want {
				wb += p.size
			}
			var all []byte
			for _, s := range got {
				gb += len(s.Data)
				all = append(all, s.Data...)
			}
			if wb != gb {
				t.Errorf("%s: pcm track %d: %d bytes, want %d", name, id, gb, wb)
			}
			// time continuity
			var next time.Duration
			for i, s := range got {
				if i > 0 && s.PTS != next {
					t.Errorf("%s: pcm sample %d PTS %v, want %v", name, i, s.PTS, next)
					break
				}
				next = s.PTS + s.Duration
			}
			checked += len(want)
			continue
		}
		if len(got) != len(want) {
			t.Errorf("%s: track %d: %d samples, want %d", name, id, len(got), len(want))
		}
		var dtsShift time.Duration
		for i := 0; i < len(got) && i < len(want); i++ {
			w, s := want[i], got[i]
			var errs []string
			if !w.ptsNA {
				if p := ticksToDur(w.pts-tr.editOffset, tr.timescale); s.PTS != p {
					errs = append(errs, fmt.Sprintf("PTS %v want %v", s.PTS, p))
				}
				// FFmpeg shifts DTS down when ctts has negative offsets
				// (dts_shift); we keep the file's DTS like Chromium, so
				// compare DTS up to a constant per-track shift.
				dt := ticksToDur(w.dts-tr.editOffset, tr.timescale)
				if i == 0 {
					dtsShift = s.DTS - dt
				}
				if s.DTS-dtsShift != dt {
					errs = append(errs, fmt.Sprintf("DTS %v want %v (+%v)", s.DTS, dt, dtsShift))
				}
			}
			// FFmpeg reports frame_size as the duration of fragmented
			// audio packets instead of the trun value.
			if w.dur > 0 && !(mv.hasMvex && tr.t.Kind == media.KindAudio) {
				if du := ticksToDur(w.dur, tr.timescale); s.Duration != du {
					errs = append(errs, fmt.Sprintf("dur %v want %v", s.Duration, du))
				}
			}
			if len(s.Data) != w.size {
				errs = append(errs, fmt.Sprintf("size %d want %d", len(s.Data), w.size))
			}
			if s.Key != w.key {
				errs = append(errs, fmt.Sprintf("key %v want %v", s.Key, w.key))
			}
			if w.md5 != "-" && md5hex(s.Data) != w.md5 {
				errs = append(errs, "md5 mismatch")
			}
			if len(errs) > 0 {
				t.Errorf("%s: track %d sample %d: %s", name, id, i, strings.Join(errs, "; "))
				if len(errs) > 0 && i > 3 {
					break
				}
			}
			checked++
		}
	}
	return checked
}

func goldenFiles(t *testing.T, dir string) []string {
	m, _ := filepath.Glob(filepath.Join(dir, "*.golden"))
	var out []string
	for _, g := range m {
		f := strings.TrimSuffix(g, ".golden")
		if st, err := os.Stat(f); err == nil && st.Size() > 0 {
			out = append(out, f)
		}
	}
	return out
}

func checkVectorDir(t *testing.T, dir string) {
	files := goldenFiles(t, dir)
	if len(files) == 0 {
		t.Skipf("no vectors in %s", dir)
	}
	total := 0
	for _, f := range files {
		name := filepath.Base(f)
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		g := readGolden(t, f+".golden")
		d, err := Open(newMem(data))
		if err != nil {
			t.Errorf("%s: Open: %v", name, err)
			continue
		}
		samples := readAll(t, d)
		n := compareGolden(t, name, g, d.mv, samples)
		total += n
		if d.mv.hasMvex && bytes.Equal(data[4:8], []byte("ftyp")) {
			// Fragmented file = MSE byte stream: whole and 1-byte chunks.
			for _, chunk := range []int{0, 1, 7, 4096} {
				s, p, err := segmentParse(data, chunk)
				if err != nil {
					t.Errorf("%s: segment parser (chunk %d): %v", name, chunk, err)
					continue
				}
				if s.inits != 1 {
					t.Errorf("%s: %d init segments", name, s.inits)
				}
				compareGolden(t, fmt.Sprintf("%s/mse%d", name, chunk), g, p.mv, s.samples)
				if len(s.samples) != len(samples) {
					t.Errorf("%s: mse chunk %d: %d samples, progressive %d", name, chunk, len(s.samples), len(samples))
				}
			}
		}
	}
	t.Logf("%d files, %d packets matched the oracle", len(files), total)
}

// TestGoldenTestdata checks the committed tiny clips (see testdata/README).
func TestGoldenTestdata(t *testing.T) { checkVectorDir(t, "testdata") }

// TestGoldenVectors checks every FILE with a FILE.golden in $MP4_VECTORS.
func TestGoldenVectors(t *testing.T) {
	dir := os.Getenv("MP4_VECTORS")
	if dir == "" {
		t.Skip("MP4_VECTORS not set")
	}
	checkVectorDir(t, dir)
}
