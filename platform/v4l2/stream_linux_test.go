package v4l2

import (
	"fmt"
	"hash/crc32"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/platform/internal/mjpeg"
	"browser/platform/internal/ptypes"
)

// Streaming tests against one real camera. They never run by default:
// V4L2_STREAM_TEST=1 enables them and V4L2_STREAM_DEVICE names the only
// device they may open (a /dev/videoN path or a /dev/v4l/by-id link).
// Frames stay in memory; only statistics are logged.

// probeDev wraps a real device: counts dequeues, sequence gaps and MJPEG
// frames without DHT, and can simulate a stalled device.
type probeDev struct {
	device
	l *layout

	mu        sync.Mutex
	bufs      [][]byte
	dq        int
	lastSeq   int64
	gaps      int
	noDHT     int
	jpegs     int
	stall     int // next waits that report a timeout
	streamons int
}

func (p *probeDev) mmap(off int64, n int) ([]byte, error) {
	b, err := p.device.mmap(off, n)
	if err == nil {
		p.mu.Lock()
		p.bufs = append(p.bufs, b) // QUERYBUF/mmap run in index order
		p.mu.Unlock()
	}
	return b, err
}

func (p *probeDev) wait(t time.Duration) (waitResult, error) {
	p.mu.Lock()
	if p.stall > 0 {
		p.stall--
		p.mu.Unlock()
		return waitTimeout, nil
	}
	p.mu.Unlock()
	return p.device.wait(t)
}

func (p *probeDev) ioctl(req uintptr, arg []byte) error {
	err := p.device.ioctl(req, arg)
	if err != nil {
		return err
	}
	switch req {
	case p.l.req.streamon:
		p.mu.Lock()
		p.streamons++
		p.lastSeq = -1
		p.mu.Unlock()
	case p.l.req.dqbuf:
		b := p.l.decodeBuffer(arg)
		p.mu.Lock()
		p.dq++
		if p.lastSeq >= 0 && int64(b.Sequence) > p.lastSeq+1 {
			p.gaps += int(int64(b.Sequence) - p.lastSeq - 1)
		}
		p.lastSeq = int64(b.Sequence)
		if int(b.Index) < len(p.bufs) && int(b.BytesUsed) <= len(p.bufs[b.Index]) {
			data := p.bufs[b.Index][:b.BytesUsed]
			if len(data) > 2 && data[0] == 0xFF && data[1] == 0xD8 {
				p.jpegs++
				if in, err := mjpeg.Scan(data); err == nil && !in.HasDHT {
					p.noDHT++
				}
			}
		}
		p.mu.Unlock()
	}
	return nil
}

type streamRig struct {
	t     *testing.T
	e     *env
	id    string
	mu    sync.Mutex
	probe *probeDev
}

func newStreamRig(t *testing.T) *streamRig {
	if os.Getenv("V4L2_STREAM_TEST") != "1" {
		t.Skip("set V4L2_STREAM_TEST=1 and V4L2_STREAM_DEVICE to stream from a real camera")
	}
	want := os.Getenv("V4L2_STREAM_DEVICE")
	if want == "" {
		t.Skip("V4L2_STREAM_DEVICE not set")
	}
	base := sysEnv()
	if base == nil {
		t.Skip("no V4L2 layout")
	}
	real, err := filepath.EvalSymlinks(want)
	if err != nil || videoIndex(filepath.Base(real)) < 0 {
		t.Fatalf("V4L2_STREAM_DEVICE %q is not a video node (%v)", want, err)
	}
	all, err := base.nodes()
	if err != nil {
		t.Fatal(err)
	}
	r := &streamRig{t: t}
	var only []node
	for _, n := range all {
		if n.path == real {
			only = append(only, n)
			r.id = n.id
		}
	}
	if len(only) != 1 {
		t.Fatalf("device %s not listed", real)
	}
	r.e = &env{l: base.l, now: time.Now, pollTimeout: defaultPollTimeout, maxRestarts: defaultMaxRestarts,
		nodes: func() ([]node, error) { return only, nil },
		open: func(p string) (device, error) {
			if p != real {
				t.Errorf("refused to open %s", p)
				return nil, os.ErrPermission
			}
			d, err := openReal(p)
			if err != nil {
				return nil, err
			}
			pd := &probeDev{device: d, l: base.l, lastSeq: -1}
			r.mu.Lock()
			r.probe = pd
			r.mu.Unlock()
			return pd, nil
		}}
	return r
}

func (r *streamRig) lastProbe() *probeDev {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.probe
}

func meanLuma(f *ptypes.RawFrame) float64 {
	var sum, n uint64
	w, h := f.Format.Width, f.Format.Height
	p := f.Planes[0]
	for y := 0; y < h; y += 4 {
		row := p[y*f.Strides[0]:]
		for x := 0; x < w; x += 4 {
			switch f.Format.Pix {
			case ptypes.PixYUY2:
				sum += uint64(row[2*x])
			case ptypes.PixUYVY:
				sum += uint64(row[2*x+1])
			default:
				sum += uint64(row[x])
			}
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return float64(sum) / float64(n)
}

func pct(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[min(len(s)-1, int(p*float64(len(s))))]
}

// resources counts this process's open fds and video mappings.
func resources() (fds, maps int) {
	ents, _ := os.ReadDir("/proc/self/fd")
	b, _ := os.ReadFile("/proc/self/maps")
	return len(ents), strings.Count(string(b), "/dev/video")
}

type runStats struct {
	format            ptypes.VideoFormat
	openToFirst       time.Duration
	startToFirst      time.Duration
	frames            int
	fps               float64
	p50, p95, maxJit  time.Duration
	dq, gaps, corrupt int
	jpegs, noDHT      int
	luma              float64
	crc               uint32
}

// runFor opens want, streams for d and returns statistics.
func (r *streamRig) runFor(want ptypes.VideoFormat, d time.Duration) runStats {
	t := r.t
	t0 := time.Now()
	vc, err := r.e.openCapture(r.id, want)
	if err != nil {
		t.Fatalf("open %v: %v", want, err)
	}
	st := runStats{format: vc.Format()}
	var mu sync.Mutex
	var times []time.Time
	var luma float64
	var crc uint32
	t1 := time.Now()
	err = vc.Start(func(f *ptypes.RawFrame) {
		now := time.Now()
		mu.Lock()
		defer mu.Unlock()
		if len(times) == 0 {
			crc = crc32.ChecksumIEEE(f.Planes[0])
		}
		times = append(times, now)
		luma += meanLuma(f)
	})
	if err != nil {
		vc.Close()
		t.Fatalf("start %v: %v", want, err)
	}
	time.Sleep(d)
	vc.Close()
	select {
	case <-vc.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done not closed 5 s after Close")
	}
	mu.Lock()
	defer mu.Unlock()
	st.frames = len(times)
	if st.frames > 0 {
		st.openToFirst, st.startToFirst = times[0].Sub(t0), times[0].Sub(t1)
		st.luma = luma / float64(st.frames)
		st.crc = crc
	}
	if st.frames > 1 {
		var iv []time.Duration
		for i := 1; i < len(times); i++ {
			iv = append(iv, times[i].Sub(times[i-1]))
		}
		st.fps = float64(len(iv)) / times[len(times)-1].Sub(times[0]).Seconds()
		st.p50, st.p95, st.maxJit = pct(iv, 0.5), pct(iv, 0.95), pct(iv, 1)
	}
	p := r.lastProbe()
	p.mu.Lock()
	st.dq, st.gaps, st.jpegs, st.noDHT = p.dq, p.gaps, p.jpegs, p.noDHT
	p.mu.Unlock()
	st.corrupt = st.dq - st.frames
	return st
}

func (s runStats) String() string {
	return fmt.Sprintf("%v: open->first %v start->first %v frames %d fps %.2f interval p50 %v p95 %v max %v "+
		"dequeued %d seq-gaps %d dropped-corrupt %d jpeg %d noDHT %d mean-luma %.1f crc32(first) %08x",
		s.format, s.openToFirst.Round(time.Millisecond), s.startToFirst.Round(time.Millisecond), s.frames, s.fps,
		s.p50.Round(100*time.Microsecond), s.p95.Round(100*time.Microsecond), s.maxJit.Round(100*time.Microsecond),
		s.dq, s.gaps, s.corrupt, s.jpegs, s.noDHT, s.luma, s.crc)
}

func vfmt(w, h int, fps float64, p ptypes.PixelFormat) ptypes.VideoFormat {
	return ptypes.VideoFormat{Width: w, Height: h, FPS: fps, Pix: p}
}

func TestRealStreamFormats(t *testing.T) {
	r := newStreamRig(t)
	for _, want := range []ptypes.VideoFormat{
		vfmt(640, 480, 30, ptypes.PixMJPEG), vfmt(1280, 720, 30, ptypes.PixMJPEG), vfmt(1920, 1080, 30, ptypes.PixMJPEG),
		vfmt(640, 480, 30, ptypes.PixYUY2), vfmt(320, 240, 30, ptypes.PixYUY2), vfmt(1280, 720, 10, ptypes.PixYUY2),
	} {
		s := r.runFor(want, 5*time.Second)
		t.Logf("want %v -> %v", want, s)
		if s.frames == 0 {
			t.Errorf("%v: no frames", want)
		}
		if s.format.Width != want.Width || s.format.Height != want.Height {
			t.Errorf("%v: negotiated %v", want, s.format)
		}
	}
}

func TestRealFormatSwitch(t *testing.T) {
	r := newStreamRig(t)
	runtime.GC()
	g0 := runtime.NumGoroutine()
	fd0, m0 := resources()
	seq := []ptypes.VideoFormat{
		vfmt(640, 480, 30, ptypes.PixMJPEG), vfmt(640, 480, 30, ptypes.PixYUY2), vfmt(1280, 720, 30, ptypes.PixMJPEG),
		vfmt(320, 240, 30, ptypes.PixYUY2), vfmt(1920, 1080, 30, ptypes.PixMJPEG), vfmt(640, 480, 30, ptypes.PixMJPEG),
	}
	for round := 0; round < 2; round++ {
		for _, want := range seq {
			s := r.runFor(want, 700*time.Millisecond)
			t.Logf("switch %d %v: frames %d open->first %v", round, s.format, s.frames, s.openToFirst.Round(time.Millisecond))
			if s.frames == 0 {
				t.Errorf("%v: no frames after switch", want)
			}
		}
	}
	runtime.GC()
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > g0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond) // waiting for exited goroutines to be reaped
	}
	fd1, m1 := resources()
	t.Logf("goroutines %d -> %d, fds %d -> %d, video mappings %d -> %d", g0, runtime.NumGoroutine(), fd0, fd1, m0, m1)
	if runtime.NumGoroutine() > g0 || fd1 > fd0 || m1 > m0 {
		t.Error("leak after format switching")
	}
}

func TestRealStalls(t *testing.T) {
	r := newStreamRig(t)
	vc, err := r.e.openCapture(r.id, vfmt(640, 480, 30, ptypes.PixMJPEG))
	if err != nil {
		t.Fatal(err)
	}
	var n atomic.Int64
	block := make(chan struct{})
	var blockOnce sync.Once
	var after atomic.Int64
	err = vc.Start(func(f *ptypes.RawFrame) {
		if n.Add(1) == 30 {
			// Stalled consumer: block 1.5 s inside deliver.
			select {
			case <-block:
			case <-time.After(1500 * time.Millisecond):
			}
			blockOnce.Do(func() {})
			return
		}
		if n.Load() > 30 {
			after.Add(1)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	consumerAfter := after.Load()
	p := r.lastProbe()
	p.mu.Lock()
	ons0 := p.streamons
	p.stall = 2 // stalled device: two poll timeouts -> two restarts
	p.mu.Unlock()
	before := n.Load()
	time.Sleep(3 * time.Second)
	p.mu.Lock()
	ons1 := p.streamons
	p.mu.Unlock()
	recovered := n.Load() - before
	vc.Close()
	<-vc.Done()
	t.Logf("frames after a 1.5 s blocked deliver: %d in ~1.5 s; restarts on simulated stall %d; frames after restart %d in ~3 s; err %v",
		consumerAfter, ons1-ons0, recovered, vc.Err())
	if consumerAfter == 0 {
		t.Error("no frames after the consumer stall")
	}
	if ons1-ons0 != 2 || recovered == 0 {
		t.Error("stall restart did not recover")
	}
	if vc.Err() != ptypes.ErrCaptureClosed {
		t.Errorf("Err = %v", vc.Err())
	}
}

func TestRealClosePaths(t *testing.T) {
	r := newStreamRig(t)
	// Close from inside deliver.
	vc, err := r.e.openCapture(r.id, vfmt(640, 480, 30, ptypes.PixYUY2))
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	t0 := time.Now()
	vc.Start(func(*ptypes.RawFrame) { calls.Add(1); vc.Close() })
	select {
	case <-vc.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("close inside deliver: Done not closed")
	}
	t.Logf("close inside deliver: deliver calls %d, done after %v", calls.Load(), time.Since(t0).Round(time.Millisecond))
	if calls.Load() != 1 {
		t.Errorf("deliver called %d times", calls.Load())
	}
	// Close while deliver is blocked.
	vc, err = r.e.openCapture(r.id, vfmt(640, 480, 30, ptypes.PixMJPEG))
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	vc.Start(func(*ptypes.RawFrame) {
		once.Do(func() { close(entered) })
		<-release
	})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no frame")
	}
	c0 := time.Now()
	vc.Close()
	closeTook := time.Since(c0)
	select {
	case <-vc.Done():
		t.Error("Done closed while deliver still blocked")
	default:
	}
	close(release)
	select {
	case <-vc.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done not closed after deliver returned")
	}
	t.Logf("close while deliver blocked: Close returned in %v, Done after release in %v", closeTook, time.Since(c0).Round(time.Millisecond))
	if closeTook > 100*time.Millisecond {
		t.Errorf("Close took %v", closeTook)
	}
}

// toImage converts a delivered frame (I420 or YUY2) for visual checks.
func toImage(f *ptypes.RawFrame) image.Image {
	w, h := f.Format.Width, f.Format.Height
	switch f.Format.Pix {
	case ptypes.PixI420:
		m := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
		for y := 0; y < h; y++ {
			copy(m.Y[y*m.YStride:y*m.YStride+w], f.Planes[0][y*f.Strides[0]:])
		}
		cw := (w + 1) / 2
		for y := 0; y < (h+1)/2; y++ {
			copy(m.Cb[y*m.CStride:y*m.CStride+cw], f.Planes[1][y*f.Strides[1]:])
			copy(m.Cr[y*m.CStride:y*m.CStride+cw], f.Planes[2][y*f.Strides[2]:])
		}
		return m
	case ptypes.PixYUY2:
		m := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio422)
		for y := 0; y < h; y++ {
			row := f.Planes[0][y*f.Strides[0]:]
			for x := 0; x+1 < w; x += 2 {
				o := 2 * x
				m.Y[y*m.YStride+x], m.Y[y*m.YStride+x+1] = row[o], row[o+2]
				m.Cb[y*m.CStride+x/2], m.Cr[y*m.CStride+x/2] = row[o+1], row[o+3]
			}
		}
		return m
	}
	return nil
}

// TestRealSaveFrames saves one frame per format as PNG for a visual
// check of decoding (colours, stride, orientation), at most 4 files and
// only into V4L2_STREAM_SAVE_DIR (absolute path). Never runs by default.
func TestRealSaveFrames(t *testing.T) {
	dir := os.Getenv("V4L2_STREAM_SAVE_DIR")
	if dir == "" || !filepath.IsAbs(dir) {
		t.Skip("set V4L2_STREAM_SAVE_DIR (absolute) to save up to 4 frames")
	}
	r := newStreamRig(t)
	saved := 0
	for _, want := range []ptypes.VideoFormat{
		vfmt(640, 480, 30, ptypes.PixMJPEG), vfmt(640, 480, 30, ptypes.PixYUY2), vfmt(1280, 720, 30, ptypes.PixMJPEG),
	} {
		if saved >= 4 {
			break
		}
		vc, err := r.e.openCapture(r.id, want)
		if err != nil {
			t.Fatalf("open %v: %v", want, err)
		}
		imgs := make(chan image.Image, 1)
		n := 0
		vc.Start(func(f *ptypes.RawFrame) {
			// Skip the first frames: auto exposure settles.
			if n++; n == 20 {
				imgs <- toImage(f)
			}
		})
		var m image.Image
		select {
		case m = <-imgs:
		case <-time.After(10 * time.Second):
		}
		vc.Close()
		<-vc.Done()
		if m == nil {
			t.Errorf("%v: no frame", want)
			continue
		}
		name := filepath.Join(dir, fmt.Sprintf("v4l2-%dx%d-%s.png", want.Width, want.Height, want.Pix))
		fh, err := os.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		err = png.Encode(fh, m)
		fh.Close()
		if err != nil {
			t.Fatal(err)
		}
		saved++
		t.Logf("saved %s", name)
	}
}
