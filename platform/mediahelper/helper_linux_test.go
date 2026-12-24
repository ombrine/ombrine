//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package mediahelper

// These tests start real media helpers: the test binary re-executes
// itself (platform/helper) and this package's init dispatches the role.
// They skip where the sandbox is unavailable.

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
	"sync"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/hwtest"
	"browser/media/codec/video/hw/remote"
	"browser/media/container/webm"
	"browser/platform/helper"
)

// fake is served by helpers started with arg=fake (no device needed).
var fake = &hwtest.Backend{ID: "fake", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingParsed)}

func init() {
	hw.Register(fake)
	testCaps = func() []remote.BackendCaps {
		return []remote.BackendCaps{{Name: "fake", Caps: fake.Caps}}
	}
}

func TestMain(m *testing.M) {
	Dispatch()
	os.Exit(m.Run())
}

func needSandbox(t *testing.T) helper.Mode {
	t.Helper()
	m, why := helper.Available(allowNoUserns())
	if why != "" {
		t.Skip("sandbox unavailable: " + why)
	}
	return m
}

// fakeEnv is a client whose helpers serve the fake backend in test mode.
type fakeEnv struct {
	c     *remote.Client
	name  string
	mu    sync.Mutex
	procs []*process
}

var envSeq int

func newFakeEnv(t *testing.T, o remote.Options) *fakeEnv {
	m := needSandbox(t)
	envSeq++
	e := &fakeEnv{name: fmt.Sprintf("fake-proxy-%d", envSeq)}
	o.Launch = func(size int) (remote.Process, error) {
		p, err := spawn(helper.SpawnOptions{Role: Role, Mode: m, ShmSize: int64(size), Arg: "fake",
			Test: &helper.TestOptions{Home: os.Getenv("HOME"), BrowserPID: os.Getpid()}})
		if err != nil {
			return nil, err
		}
		e.mu.Lock()
		e.procs = append(e.procs, p)
		e.mu.Unlock()
		return p, nil
	}
	if o.ArenaSize == 0 {
		o.ArenaSize = 16 << 20
	}
	if o.ChannelSize == 0 {
		o.ChannelSize = 4 << 20
	}
	if o.IdleTimeout == 0 {
		o.IdleTimeout = -1
	}
	o.Logf = t.Logf
	e.c = remote.NewClient(o)
	hw.Replace(e.c.BackendAs(e.name, "fake"))
	// Probe now: hw waits only ProbeTimeout for a backend's first probe.
	if list, err := e.c.Probe(); err != nil {
		t.Fatal(err)
	} else {
		t.Logf("helper backends: %+v", list)
	}
	if caps, err := e.c.BackendAs("x", "fake").Probe(); err != nil || len(caps) == 0 {
		t.Fatalf("fake caps %v %v", caps, err)
	}
	t.Cleanup(func() {
		e.c.Shutdown()
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, p := range e.procs {
			p.Kill()
			select {
			case <-p.Done():
			case <-time.After(2 * time.Second):
				t.Errorf("helper %d not reaped", p.p.Pid)
			}
		}
	})
	return e
}

func (e *fakeEnv) last(t *testing.T) *process {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.procs) == 0 {
		t.Fatal("no helper started")
	}
	return e.procs[len(e.procs)-1]
}

// pcm encodes n I_PCM frames (lossless: any decoder must reproduce them).
func pcm(t *testing.T, w, h, n, key int) ([]media.Sample, []*video.Frame) {
	enc := hwtest.NewEncoder()
	if err := enc.Configure(video.EncoderConfig{Width: w, Height: h, FPS: 30}); err != nil {
		t.Fatal(err)
	}
	var ss []media.Sample
	var fs []*video.Frame
	for i := 0; i < n; i++ {
		f := &video.Frame{Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1, Y: make([]byte, w*h),
			U: make([]byte, w*h/4), V: make([]byte, w*h/4), YStride: w, UVStride: w / 2, PTS: time.Duration(i) * time.Millisecond}
		for j := range f.Y {
			f.Y[j] = byte(j*3 + i)
		}
		for j := range f.U {
			f.U[j], f.V[j] = byte(j+i*7), byte(j*5-i)
		}
		ef, err := enc.Encode(f, key > 0 && i%key == 0)
		if err != nil {
			t.Fatal(err)
		}
		ss = append(ss, media.Sample{PTS: f.PTS, DTS: f.PTS, Key: ef.Key, Data: append([]byte(nil), ef.Data...)})
		fs = append(fs, f)
	}
	return ss, fs
}

func same(a, b *video.Frame) bool {
	return a.Width == b.Width && a.Height == b.Height && bytes.Equal(a.Y[:a.Width*a.Height], b.Y) &&
		bytes.Equal(a.U[:len(b.U)], b.U) && bytes.Equal(a.V[:len(b.V)], b.V)
}

func (e *fakeEnv) decoder(t *testing.T) video.Decoder {
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{Backend: e.name, LowLatency: true})
	if err != nil {
		t.Fatal(err)
	}
	d.Configure(nil, 0, 0)
	return d
}

// TestEscapeProbes: a media helper in test mode runs the escape probes
// after lock-down (no network, no profile or home reads, no exec/fork, no
// signals to the browser, no KMS node) and reports them in its ready
// message. Real devices are granted when the machine has them.
func TestEscapeProbes(t *testing.T) {
	m := needSandbox(t)
	arg := "fake"
	if hasCodecNodes() {
		arg = "" // the production policy, devices included
	}
	if arg == "" {
		// A real-device helper reports its own capabilities.
		testCaps = func() []remote.BackendCaps { return remote.LocalCaps(10 * time.Second) }
		defer func() {
			testCaps = func() []remote.BackendCaps { return []remote.BackendCaps{{Name: "fake", Caps: fake.Caps}} }
		}()
	}
	p, err := spawn(helper.SpawnOptions{Role: Role, Mode: m, ShmSize: 1 << 20, Arg: arg,
		Test: &helper.TestOptions{Home: os.Getenv("HOME"), BrowserPID: os.Getpid()}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { p.Kill(); <-p.Done(); p.Release() }()
	t.Logf("sandbox %s, backends %v, timing %v", p.ready.Sandbox, p.payload.Backends, p.ready.Timing)
	if !strings.Contains(p.ready.Sandbox, "seccomp") || !strings.Contains(p.ready.Sandbox, "landlock") {
		t.Errorf("sandbox %q lacks seccomp or Landlock", p.ready.Sandbox)
	}
	if bad := helper.CheckProbes(p.payload.Probes); len(bad) != 0 {
		t.Fatalf("escape probes: %v", bad)
	}
	for _, f := range []string{"exec", "unshare", "ptrace"} {
		_, err := spawn(helper.SpawnOptions{Role: Role, Mode: m, ShmSize: 1 << 20, Arg: "fake", Test: &helper.TestOptions{Forbid: f}})
		if err == nil {
			t.Errorf("forbidden %s: helper survived", f)
		}
	}
}

func TestFakeDecodeThroughRealHelper(t *testing.T) {
	e := newFakeEnv(t, remote.Options{})
	ss, want := pcm(t, 64, 48, 10, 0)
	d := e.decoder(t)
	defer d.Close()
	n := 0
	for _, s := range ss {
		fr, err := d.Decode(s)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fr {
			if !same(f, want[n]) {
				t.Fatalf("frame %d differs", n)
			}
			n++
			f.Release()
		}
	}
	if n != len(want) {
		t.Fatalf("%d frames", n)
	}
}

// TestCrashAndHangInjection: a helper that dies (exit) or stops answering
// (deadline) is replaced; the stream fails cleanly until the next key
// frame and decodes again after it; calls never block past the deadline;
// repeated losses disable the helper.
func TestCrashAndHangInjection(t *testing.T) {
	e := newFakeEnv(t, remote.Options{CallTimeout: 300 * time.Millisecond, MaxCrashes: 3})
	ss, want := pcm(t, 32, 32, 12, 4)
	d := e.decoder(t)
	defer d.Close()
	dec := func(i int) error {
		start := time.Now()
		fr, err := d.Decode(ss[i])
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("sample %d: decode blocked %v", i, el)
		}
		for _, f := range fr {
			if !same(f, want[i]) {
				t.Fatalf("sample %d: wrong pixels", i)
			}
			f.Release()
		}
		return err
	}
	if err := dec(0); err != nil {
		t.Fatal(err)
	}
	// Crash: the helper exits.
	inject(t, e, remote.TestCrash)
	select {
	case <-e.last(t).Done():
	case <-time.After(2 * time.Second):
		t.Fatal("crashed helper did not exit")
	}
	if err := dec(1); err == nil {
		t.Fatal("decode after crash succeeded")
	}
	time.Sleep(200 * time.Millisecond)
	if err := dec(4); err != nil {
		t.Fatalf("key frame after crash: %v", err)
	}
	// Hang: the helper stops answering; the call deadline kills it.
	inject(t, e, remote.TestHang)
	if err := dec(5); err == nil {
		t.Fatal("decode on a hung helper succeeded")
	}
	select {
	case <-e.last(t).Done():
	case <-time.After(2 * time.Second):
		t.Fatal("hung helper was not killed")
	}
	time.Sleep(500 * time.Millisecond)
	if err := dec(8); err != nil {
		t.Fatalf("key frame after hang: %v", err)
	}
	inject(t, e, remote.TestCrash)
	<-e.last(t).Done()
	time.Sleep(100 * time.Millisecond)
	if !e.c.Disabled() {
		t.Fatalf("not disabled after 3 losses (crashes %d)", e.c.Crashes.Load())
	}
	if err := dec(8); err == nil {
		t.Fatal("decode with the helper disabled succeeded")
	}
}

// inject sends a crash/hang test op (only test-mode helpers obey).
func inject(t *testing.T, e *fakeEnv, kind uint32) {
	t.Helper()
	if err := e.c.Inject(kind); err != nil {
		t.Fatal(err)
	}
}

// TestVAAPIThroughHelper decodes through the production helper (real
// devices): VP9 libvpx vectors ($VP9_VECTORS) bit-exact and the JVT H.264
// conformance streams ($BROWSERGO_JVT_DIR), with the numbers of the
// in-process runs as the reference.
func TestVAAPIThroughHelper(t *testing.T) {
	needSandbox(t)
	if !hasCodecNodes() {
		t.Skip("no codec device")
	}
	caps := hw.ProbeResults(20 * time.Second)
	var vaCaps []hw.Capability
	for _, r := range caps {
		if r.Name == "vaapi" {
			vaCaps = r.Caps
			t.Logf("vaapi via helper: err=%v caps=%d", r.Err, len(r.Caps))
		}
	}
	if len(vaCaps) == 0 {
		t.Skip("no VA-API capabilities through the helper")
	}
	if dir := os.Getenv("VP9_VECTORS"); dir != "" {
		vectorDir(t, dir, media.CodecVP9, os.Getenv("VP9_FILTER"))
	}
	if dir := os.Getenv("AV1_HW_VECTORS"); dir != "" {
		vectorDir(t, dir, media.CodecAV1, os.Getenv("AV1_FILTER"))
	}
	if dir := os.Getenv("BROWSERGO_JVT_DIR"); dir != "" {
		only := os.Getenv("BROWSERGO_JVT_ONLY")
		res := hwtest.Conformance(dir, func(n string) bool { return only == "" || strings.Contains(n, only) }, nil)
		pass, fail, unsup := 0, 0, 0
		for _, r := range res {
			switch {
			case r.Passed():
				pass++
			case r.Skipped != "" || r.Err != nil && (errors.Is(r.Err, video.ErrUnsupported) || errors.Is(r.Err, video.ErrTooLarge)):
				unsup++
			default:
				fail++
				t.Errorf("FAIL %s", r)
			}
		}
		t.Logf("JVT through the helper: %d pass, %d fail, %d skipped or unsupported", pass, fail, unsup)
	}
}

func vectorDir(t *testing.T, dir, codec, filter string) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.md5"))
	sort.Strings(files)
	pass, fail, unsup := 0, 0, 0
	for _, m := range files {
		path := strings.TrimSuffix(m, ".md5")
		if filter != "" && !strings.Contains(filepath.Base(path), filter) {
			continue
		}
		if codec == media.CodecVP9 && strings.HasPrefix(filepath.Base(path), "vp80") {
			continue // libvpx's directory also holds the VP8 vectors
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		want := readMD5(m)
		var ss []media.Sample
		switch {
		case strings.HasSuffix(path, ".ivf"):
			ss = ivfSamples(data)
		case strings.HasSuffix(path, ".webm"):
			ss = webmSamples(data, codec)
		}
		if len(want) == 0 || len(ss) == 0 {
			continue
		}
		d, err := hw.NewDecoder(codec, hw.DecoderOptions{Backend: "vaapi"})
		if err != nil {
			unsup++
			continue
		}
		n, bad := 0, ""
		check := func(fr []*video.Frame) {
			for _, f := range fr {
				if bad == "" && n < len(want) && yuvMD5(f) != want[n] {
					bad = "frame md5 differs"
				}
				n++
				f.Release()
			}
		}
		var derr error
		for _, s := range ss {
			fr, err := d.Decode(s)
			check(fr)
			if err != nil {
				derr = err
				break
			}
		}
		check(d.Flush())
		d.Close()
		switch {
		case derr != nil && (errors.Is(derr, video.ErrUnsupported) || errors.Is(derr, video.ErrTooLarge)):
			unsup++
		case derr != nil || bad != "" || n != len(want):
			fail++
			t.Errorf("FAIL %s: err=%v %s frames %d/%d", filepath.Base(path), derr, bad, n, len(want))
		default:
			pass++
		}
	}
	t.Logf("%s vectors through the helper: %d pass, %d fail, %d unsupported", codec, pass, fail, unsup)
}

func ivfSamples(data []byte) []media.Sample {
	if len(data) < 32 || string(data[:4]) != "DKIF" {
		return nil
	}
	hl := int(binary.LittleEndian.Uint16(data[6:]))
	if hl < 32 || hl > len(data) {
		return nil
	}
	var out []media.Sample
	for p, i := hl, 0; p+12 <= len(data); i++ {
		n := int(binary.LittleEndian.Uint32(data[p:]))
		p += 12
		if n > len(data)-p {
			break
		}
		pts := time.Duration(i) * time.Second / 30
		out = append(out, media.Sample{PTS: pts, DTS: pts, Duration: time.Second / 30, Data: data[p : p+n]})
		p += n
	}
	return out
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

func webmSamples(data []byte, codec string) []media.Sample {
	d, err := webm.Open(memSource(data))
	if err != nil {
		return nil
	}
	track := -1
	for _, t := range d.Tracks() {
		if t.Codec == codec {
			track = t.ID
			break
		}
	}
	var out []media.Sample
	for track >= 0 {
		s, err := d.ReadSample()
		if err != nil {
			break
		}
		if s.Track == track {
			out = append(out, s)
		}
	}
	return out
}

func readMD5(path string) []string {
	data, _ := os.ReadFile(path)
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) >= 1 && len(f[0]) == 32 {
			out = append(out, f[0])
		}
	}
	return out
}

// yuvMD5 hashes visible rows like libvpx/libaom vectors (16-bit samples
// little endian).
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
		for _, pl := range []struct {
			p         []byte
			stride, w int
			h         int
		}{{f.Y, f.YStride, f.Width, f.Height}, {f.U, f.UVStride, cw, ch}, {f.V, f.UVStride, cw, ch}} {
			for y := 0; y < pl.h; y++ {
				h.Write(pl.p[y*pl.stride : y*pl.stride+pl.w])
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
