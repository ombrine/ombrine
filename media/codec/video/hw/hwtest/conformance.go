package hwtest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/h264"
	"browser/media/codec/video/h264syntax"
	"browser/media/codec/video/hw"
)

// ConformanceResult is the outcome of one JVT conformance bitstream.
type ConformanceResult struct {
	Name          string
	Width, Height int
	Frames        int      // decoded
	RefFrames     int      // in the reference YUV
	Exact         int      // frames identical to the reference
	OutOfOrder    int      // frames returned before an earlier-displayed one
	Mismatch      []string // first differing frames ("i" or "i=refj" when it equals a nearby reference frame)
	Skipped       string
	Err           error
	Elapsed       time.Duration
}

func (r ConformanceResult) String() string {
	switch {
	case r.Skipped != "":
		return fmt.Sprintf("%-28s SKIP %s", r.Name, r.Skipped)
	case r.Err != nil && r.Frames == 0:
		return fmt.Sprintf("%-28s FAIL %v", r.Name, r.Err)
	}
	st := "PASS"
	if r.Exact != r.RefFrames || r.Frames != r.RefFrames {
		st = "DIFF"
	}
	s := fmt.Sprintf("%-28s %s %dx%d frames %d/%d exact %d (%v)", r.Name, st, r.Width, r.Height, r.Frames, r.RefFrames, r.Exact, r.Elapsed.Round(time.Millisecond))
	if len(r.Mismatch) > 0 {
		s += fmt.Sprintf(" differ %v", r.Mismatch)
	}
	if r.OutOfOrder > 0 {
		s += fmt.Sprintf(" out-of-order %d", r.OutOfOrder)
	}
	if r.Err != nil {
		s += " err: " + r.Err.Error()
	}
	return s
}

// Passed reports a bit-exact decode of every reference frame.
func (r ConformanceResult) Passed() bool {
	return r.Skipped == "" && r.Frames == r.RefFrames && r.Exact == r.RefFrames && r.RefFrames > 0
}

var streamExt = map[string]bool{".264": true, ".26l": true, ".jsv": true, ".avc": true, ".h264": true, ".jvt": true, ".bit": true, ".bin": true}

// findStream returns the bitstream and reference YUV of one unpacked
// conformance zip directory.
func findStream(dir string) (stream string, refs []string) {
	var yuvs []string
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		if streamExt[ext] && stream == "" {
			stream = p
		}
		if ext == ".yuv" {
			yuvs = append(yuvs, p)
		}
		return nil
	})
	sort.Slice(yuvs, func(i, j int) bool {
		score := func(s string) int {
			l := strings.ToLower(filepath.Base(s))
			switch {
			case strings.Contains(l, "rec"), strings.Contains(l, "dec"):
				return 0
			}
			return 1
		}
		return score(yuvs[i]) < score(yuvs[j])
	})
	return stream, yuvs
}

// Conformance decodes every conformance stream under dir (one
// sub-directory per unpacked zip) through hw.NewDecoder and compares the
// output with the reference YUV frame by frame. match selects streams by
// directory name (nil = all).
func Conformance(dir string, match func(string) bool, logf func(string, ...any)) []ConformanceResult {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return []ConformanceResult{{Name: dir, Err: err}}
	}
	var res []ConformanceResult
	for _, e := range ents {
		if !e.IsDir() || (match != nil && !match(e.Name())) {
			continue
		}
		r := conformOne(filepath.Join(dir, e.Name()))
		r.Name = e.Name()
		if logf != nil {
			logf("%s", r)
		}
		res = append(res, r)
	}
	return res
}

func conformOne(dir string) (r ConformanceResult) {
	stream, refs := findStream(dir)
	if stream == "" || len(refs) == 0 {
		r.Skipped = "no bitstream or reference YUV"
		return
	}
	data, err := readCapped(stream, 64<<20)
	if err != nil {
		r.Err = err
		return
	}
	aus := h264.SplitAccessUnits(data, 100000)
	if os.Getenv("BROWSERGO_JVT_PAIR_FIELDS") != "" {
		aus = pairFields(data, aus)
	}
	pts := displayTimes(aus)
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	if err != nil {
		r.Err = err
		return
	}
	defer d.Close()
	start := time.Now()
	var frames []*video.Frame
	var firstErr error
	for i, au := range aus {
		fr, err := d.Decode(media.Sample{Data: au, PTS: pts[i], Key: i == 0})
		frames = append(frames, fr...)
		if err != nil && firstErr == nil && !errors.Is(err, video.ErrNeedKeyFrame) {
			firstErr = fmt.Errorf("AU %d: %w", i, err)
			if errors.Is(err, video.ErrUnsupported) && len(frames) == 0 {
				r.Skipped = err.Error()
				return
			}
		}
	}
	frames = append(frames, d.Flush()...)
	r.Elapsed = time.Since(start)
	r.Err = firstErr
	r.Frames = len(frames)
	if len(frames) == 0 {
		if r.Err == nil {
			r.Err = errors.New("no frames")
		}
		return
	}
	// Raw streams carry no timestamps: the display times come from the
	// picture order count. Frames out of display order are counted.
	for i := 1; i < len(frames); i++ {
		if frames[i].PTS < frames[i-1].PTS {
			r.OutOfOrder++
		}
	}
	sort.SliceStable(frames, func(i, j int) bool { return frames[i].PTS < frames[j].PTS })
	r.Width, r.Height = frames[0].Width, frames[0].Height
	// Some zips hold several YUV files (cropped and uncropped): use the
	// first whose size is a whole number of decoded frames.
	var refData []byte
	for _, ref := range refs {
		b, err := readCapped(ref, 1<<30)
		if err != nil {
			continue
		}
		fs := r.Width*r.Height + 2*((r.Width+1)/2)*((r.Height+1)/2)
		if refData == nil || (len(b)%fs == 0 && len(refData)%fs != 0) {
			refData = b
		}
	}
	if refData == nil {
		r.Err = errors.New("unreadable reference YUV")
		return
	}
	// The reference YUV is the frames back to back, each at its own size
	// (cropping may change between sequences).
	fsize := func(f *video.Frame) int {
		return f.Width*f.Height + 2*((f.Width+1)/2)*((f.Height+1)/2)
	}
	fs0 := fsize(frames[0])
	r.RefFrames = len(refData) / fs0
	sizeChanges := false
	off := 0
	for i, f := range frames {
		fs := fsize(f)
		if f.Width != r.Width || f.Height != r.Height {
			sizeChanges = true
		}
		if off+fs > len(refData) {
			break
		}
		if frameEquals(f, refData[off:off+fs]) {
			r.Exact++
		} else if len(r.Mismatch) < 8 {
			m := fmt.Sprint(i)
			if fs == fs0 && !sizeChanges {
				for j := max(0, i-4); j < min(r.RefFrames, i+5); j++ {
					if j != i && frameEquals(f, refData[j*fs:(j+1)*fs]) {
						m += fmt.Sprintf("=ref%d", j)
					}
				}
			}
			r.Mismatch = append(r.Mismatch, m)
		}
		off += fs
	}
	if sizeChanges {
		// Count reference frames by walking with the decoded sizes.
		r.RefFrames = len(frames)
		if off < len(refData) {
			r.RefFrames += (len(refData) - off) / fs0
		}
	}
	if dir := os.Getenv("BROWSERGO_CONF_DUMP"); dir != "" && r.Exact < len(frames) {
		// Debugging aid: the decoded frames as raw I420.
		var b []byte
		for _, f := range frames {
			cw, ch := (f.Width+1)/2, (f.Height+1)/2
			for y := 0; y < f.Height; y++ {
				b = append(b, f.Y[y*f.YStride:y*f.YStride+f.Width]...)
			}
			for y := 0; y < ch; y++ {
				b = append(b, f.U[y*f.UVStride:y*f.UVStride+cw]...)
			}
			for y := 0; y < ch; y++ {
				b = append(b, f.V[y*f.UVStride:y*f.UVStride+cw]...)
			}
		}
		os.WriteFile(filepath.Join(dir, filepath.Base(dir0(stream))+".yuv"), b, 0o644)
	}
	for _, f := range frames {
		f.Release()
	}
	return
}

func dir0(p string) string { return filepath.Dir(p) }

// pairFields merges complementary field pictures into one access unit,
// as MP4 and Matroska samples carry them.
func pairFields(data []byte, aus [][]byte) [][]byte {
	v := h264.NewValidator(h264.Limits{AllowInterlaced: true, AllowFMO: true, MaxBitDepth: 14, AllowedChroma: 0xf})
	type info struct {
		field, bottom bool
		frameNum      int
	}
	infos := make([]info, len(aus))
	for i, au := range aus {
		if a, err := v.Parse(au, h264.AnnexB); err == nil && a.HasPicture() {
			h := a.Slices[0]
			infos[i] = info{h.FieldPic, h.BottomField, int(h.FrameNum)}
		}
	}
	base := func(b []byte) int { return cap(data) - cap(b) }
	var out [][]byte
	for i := 0; i < len(aus); i++ {
		a := infos[i]
		if a.field && i+1 < len(aus) {
			b := infos[i+1]
			if b.field && b.bottom != a.bottom && b.frameNum == a.frameNum && base(aus[i])+len(aus[i]) == base(aus[i+1]) {
				s := base(aus[i])
				out = append(out, data[s:base(aus[i+1])+len(aus[i+1])])
				i++
				continue
			}
		}
		out = append(out, aus[i])
	}
	return out
}

// displayTimes gives each access unit a timestamp in display order, from
// the output order of the h264syntax DPB model (2 ms per output frame; a
// lone second field 1 ms after its first field; access units without a
// picture 1 us after the previous one).
func displayTimes(aus [][]byte) []time.Duration {
	sess := h264syntax.NewSession(h264syntax.Limits{})
	owner := make([]int, len(aus)) // picture ID each AU decodes into, -1 none
	second := make([]bool, len(aus))
	rank := make(map[int]int)
	handle := func(evs []h264syntax.Event, cur int) {
		for _, e := range evs {
			switch e.Kind {
			case h264syntax.EventPictureStart:
				if cur < 0 || owner[cur] == e.Pic.ID {
					break // second field in the same access unit
				}
				owner[cur] = e.Pic.ID
				second[cur] = e.Pic.SecondField
			case h264syntax.EventOutput:
				if _, ok := rank[e.ID]; !ok {
					rank[e.ID] = len(rank)
				}
			}
		}
	}
	for i, au := range aus {
		owner[i] = -1
		cur := i
		sess.AllocID = func(*h264syntax.Picture) int { return cur }
		evs, _ := sess.PushAccessUnit(au, true)
		handle(evs, i)
	}
	evs, _ := sess.Flush()
	handle(evs, -1)
	out := make([]time.Duration, len(aus))
	var last time.Duration
	for i := range aus {
		r, ok := rank[owner[i]]
		if owner[i] < 0 || !ok {
			last += time.Microsecond
			out[i] = last
			continue
		}
		out[i] = time.Duration(2*r) * time.Millisecond
		if second[i] {
			out[i] += time.Millisecond
		}
		last = out[i]
	}
	return out
}

func frameEquals(f *video.Frame, ref []byte) bool {
	w, h := f.Width, f.Height
	cw, ch := (w+1)/2, (h+1)/2
	for y := 0; y < h; y++ {
		if string(f.Y[y*f.YStride:y*f.YStride+w]) != string(ref[y*w:y*w+w]) {
			return false
		}
	}
	u, v := ref[w*h:w*h+cw*ch], ref[w*h+cw*ch:]
	for y := 0; y < ch; y++ {
		if string(f.U[y*f.UVStride:y*f.UVStride+cw]) != string(u[y*cw:y*cw+cw]) ||
			string(f.V[y*f.UVStride:y*f.UVStride+cw]) != string(v[y*cw:y*cw+cw]) {
			return false
		}
	}
	return true
}

func readCapped(p string, max int64) ([]byte, error) {
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if st.Size() > max {
		return nil, fmt.Errorf("%s: %d bytes exceeds %d", p, st.Size(), max)
	}
	return os.ReadFile(p)
}
