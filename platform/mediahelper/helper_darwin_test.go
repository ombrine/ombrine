//go:build darwin && !ios && !nogpu

package mediahelper

// These tests start real media helpers: the test binary re-executes
// itself (platform/helper) and this package's init dispatches the role.
// BROWSER_MEDIA_HELPER=0 runs the VideoToolbox tests in process instead
// (the reference numbers).

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/h264"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/hwtest"
	"browser/media/codec/video/hw/remote"
	"browser/platform/helper"
)

// fake is served by helpers started with arg=fake (no codec needed).
var fake = &hwtest.Backend{ID: "fake", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingParsed)}

func init() {
	// Only helper processes serve the fake backend: in the test process it
	// would compete with the VideoToolbox proxy in the shared OS codec
	// tests.
	if helper.IsInvocation() {
		hw.Register(fake)
	}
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
	if optOut() {
		t.Skip("BROWSER_MEDIA_HELPER=0")
	}
	m, why := helper.Available(false)
	if why != "" {
		t.Skip("sandbox unavailable: " + why)
	}
	return m
}

func testSpawn(t *testing.T, arg string, extra *helper.TestOptions) (*process, error) {
	m := needSandbox(t)
	to := &helper.TestOptions{Home: os.Getenv("HOME"), BrowserPID: os.Getpid()}
	if extra != nil {
		to = extra
	}
	return spawn(helper.SpawnOptions{Role: Role, Mode: m, ShmSize: 1 << 20, Arg: arg, Test: to})
}

// TestEscapeProbes: a media helper in test mode runs the escape probes
// after LockDown (no network, no home or profile reads, no file writes,
// no fork/exec, no signals to the browser, no UI, clipboard, keychain or
// preferences services) and reports them in its ready message, with the
// production profile and VideoToolbox loaded.
func TestEscapeProbes(t *testing.T) {
	start := time.Now()
	p, err := testSpawn(t, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { p.Kill(); <-p.Done(); p.Release() }()
	t.Logf("start-up %v; sandbox %s, backends %v, timing %v", time.Since(start), p.ready.Sandbox, p.payload.Backends, p.ready.Timing)
	t.Logf("open descriptors after LockDown: %v", p.payload.Files)
	if !strings.Contains(p.ready.Sandbox, "seatbelt") {
		t.Errorf("sandbox %q lacks Seatbelt", p.ready.Sandbox)
	}
	for i, r := range p.payload.Probes {
		if i < len(helper.DarwinProbes) {
			t.Logf("probe %-55s -> %d", helper.DarwinProbes[i].Name, r)
		}
	}
	if bad := helper.CheckDarwinProbes(p.payload.Probes); len(bad) != 0 {
		t.Fatalf("escape probes: %v", bad)
	}
	for _, f := range []string{"exec", "unshare", "ptrace"} {
		_, err := testSpawn(t, "fake", &helper.TestOptions{Forbid: f})
		switch {
		case err == nil:
			t.Errorf("forbidden %s: helper became ready", f)
		case !strings.Contains(err.Error(), "denied"):
			t.Errorf("forbidden %s: %v", f, err)
		default:
			t.Logf("forbidden %s: %v", f, err)
		}
	}
}

// TestInvocationStrict: a helper invocation without the expected
// descriptors exits with status 2 and never runs as the browser.
func TestInvocationStrict(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := helper.Flags{Role: Role, Stage: 2, Mode: helper.ModeFull, Shm: 1 << 20}
	p, err := os.StartProcess(exe, append([]string{"x", helper.Marker}, f.Args()...), &os.ProcAttr{Files: []*os.File{nil, nil, nil}})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := p.Wait()
	if st.ExitCode() != 2 {
		t.Fatalf("malformed invocation: %v", st)
	}
}

// fakeEnv is a client whose helpers serve the fake backend in test mode.
type fakeEnv struct {
	c     *remote.Client
	name  string
	mu    sync.Mutex
	procs []*process
}

var envSeq int

func newEnv(t *testing.T, o remote.Options, arg, backend string) *fakeEnv {
	m := needSandbox(t)
	envSeq++
	e := &fakeEnv{name: fmt.Sprintf("%s-proxy-%d", backend, envSeq)}
	o.Launch = func(size int) (remote.Process, error) {
		so := helper.SpawnOptions{Role: Role, Mode: m, ShmSize: int64(size), Arg: arg}
		if arg == "fake" {
			so.Test = &helper.TestOptions{Home: os.Getenv("HOME"), BrowserPID: os.Getpid()}
		}
		p, err := spawn(so)
		if err != nil {
			return nil, err
		}
		e.mu.Lock()
		e.procs = append(e.procs, p)
		e.mu.Unlock()
		return p, nil
	}
	if o.IdleTimeout == 0 {
		o.IdleTimeout = -1
	}
	o.Logf = t.Logf
	e.c = remote.NewClient(o)
	hw.Replace(e.c.BackendAs(e.name, backend))
	if list, err := e.c.Probe(); err != nil {
		t.Fatal(err)
	} else {
		t.Logf("helper backends: %+v", list)
	}
	if caps, err := e.c.BackendAs("x", backend).Probe(); err != nil || len(caps) == 0 {
		t.Fatalf("%s caps %v %v", backend, caps, err)
	}
	t.Cleanup(func() {
		hw.Replace(goneBackend(e.name)) // keep later tests off this proxy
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

func newFakeEnv(t *testing.T, o remote.Options) *fakeEnv {
	if o.ArenaSize == 0 {
		o.ArenaSize = 16 << 20
	}
	if o.ChannelSize == 0 {
		o.ChannelSize = 4 << 20
	}
	return newEnv(t, o, "fake", "fake")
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

func inject(t *testing.T, e *fakeEnv, kind uint32) {
	t.Helper()
	if err := e.c.Inject(kind); err != nil {
		t.Fatal(err)
	}
}

// TestParentDeath: a helper whose browser dies exits by itself (kqueue
// NOTE_EXIT on the parent). The test re-executes itself as a "browser"
// that starts a helper, prints its PID and dies.
func TestParentDeath(t *testing.T) {
	if os.Getenv("MH_PARENT_DEATH_CHILD") == "1" {
		p, err := spawn(helper.SpawnOptions{Role: Role, Mode: helper.ModeFull, ShmSize: 1 << 20, Arg: "fake",
			Test: &helper.TestOptions{}})
		if err != nil {
			fmt.Println("ERR", err)
			os.Exit(1)
		}
		fmt.Println("HELPER", p.p.Pid)
		os.Exit(0) // no Kill: the helper must notice on its own
	}
	needSandbox(t)
	exe, _ := os.Executable()
	r, w, _ := os.Pipe()
	proc, err := os.StartProcess(exe, []string{exe, "-test.run=^TestParentDeath$"}, &os.ProcAttr{
		Env: append(os.Environ(), "MH_PARENT_DEATH_CHILD=1"), Files: []*os.File{nil, w, os.Stderr}})
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	proc.Wait()
	buf := make([]byte, 256)
	n, _ := r.Read(buf)
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(buf[:n])), "HELPER %d", &pid); err != nil {
		t.Fatalf("child said %q", buf[:n])
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("helper %d outlived its browser", pid)
}

// --- VideoToolbox through the helper (or in process with
// BROWSER_MEDIA_HELPER=0): the shared OS codec tests, which use whatever
// "videotoolbox" backend is registered.

func vtMode(t *testing.T) {
	if optOut() {
		t.Log("VideoToolbox in process (BROWSER_MEDIA_HELPER=0)")
	} else {
		needSandbox(t)
		t.Log("VideoToolbox through the media helper")
	}
}

func TestVTPCMDecodeIsExact(t *testing.T) { vtMode(t); hwtest.PCMDecodeIsExact(t) }

func TestVTDecodeMP4(t *testing.T) {
	vtMode(t)
	hwtest.DecodeMP4(t, "../../media/codec/video/h264/testdata/high.mp4", media.CodecH264, 100, 60)
}

func TestVTDecodeHEVCMP4(t *testing.T) {
	vtMode(t)
	hwtest.DecodeMP4(t, "../../media/codec/video/hevc/testdata/hevc8.mp4", media.CodecHEVC, 96, 64)
}

func TestVTEncodeDecodeRoundTrip(t *testing.T) { vtMode(t); hwtest.EncodeDecodeRoundTrip(t) }

func TestVTConformance(t *testing.T) { vtMode(t); hwtest.RunConformance(t) }

// TestVTPerf decodes an Annex B H.264 stream ($MH_PERF_STREAM, the first
// $MH_PERF_FRAMES access units if set) with the
// hardware decoder (MH_PERF_ACCEL=software: the software one) and reports
// the per-frame latency and the CPU time of the browser process and of
// the helper (reaped child) per frame.
func TestVTPerf(t *testing.T) {
	path := os.Getenv("MH_PERF_STREAM")
	if path == "" {
		t.Skip("MH_PERF_STREAM not set")
	}
	vtMode(t)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	aus := h264.SplitAccessUnits(data, 100000)
	if n, err := strconv.Atoi(os.Getenv("MH_PERF_FRAMES")); err == nil && n > 0 && n < len(aus) {
		aus = aus[:n]
	}
	accel := hw.AccelHardware
	if os.Getenv("MH_PERF_ACCEL") == "software" {
		accel = hw.AccelSoftware
	}
	var self0, self1, kids0, kids1 syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &self0)
	syscall.Getrusage(syscall.RUSAGE_CHILDREN, &kids0)
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{Backend: "videotoolbox", Accel: accel, LowLatency: true})
	if err != nil {
		t.Fatal(err)
	}
	var lat []time.Duration
	frames := 0
	start := time.Now()
	for i, au := range aus {
		t0 := time.Now()
		fr, err := d.Decode(media.Sample{Data: au, PTS: time.Duration(i) * 33 * time.Millisecond, DTS: time.Duration(i) * 33 * time.Millisecond, Key: i == 0})
		lat = append(lat, time.Since(t0))
		if err != nil {
			t.Fatalf("au %d: %v", i, err)
		}
		for _, f := range fr {
			frames++
			f.Release()
		}
	}
	for _, f := range d.Flush() {
		frames++
		f.Release()
	}
	wall := time.Since(start)
	d.Close()
	syscall.Getrusage(syscall.RUSAGE_SELF, &self1)
	if !optOut() {
		Shutdown()
		// The helper exits once its socket closes; wait until it is reaped.
		for i := 0; i < 100; i++ {
			syscall.Getrusage(syscall.RUSAGE_CHILDREN, &kids1)
			if kids1 != kids0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	cpu := func(a, b syscall.Rusage) time.Duration {
		return time.Duration(syscall.TimevalToNsec(b.Utime)-syscall.TimevalToNsec(a.Utime)) +
			time.Duration(syscall.TimevalToNsec(b.Stime)-syscall.TimevalToNsec(a.Stime))
	}
	sortDur(lat)
	pct := func(p float64) time.Duration { return lat[int(p*float64(len(lat)-1))] }
	n := max(frames, 1)
	t.Logf("%s %s: %d AUs, %d frames, wall %v (%.2f ms/frame); decode latency p50 %v p90 %v p99 %v max %v; CPU browser %.2f ms/frame, helper %.2f ms/frame (helper total incl. start-up %v)",
		map[bool]string{true: "in-process", false: "helper"}[optOut()], accel, len(aus), frames, wall,
		float64(wall.Microseconds())/1000/float64(n), pct(.5), pct(.9), pct(.99), lat[len(lat)-1],
		float64(cpu(self0, self1).Microseconds())/1000/float64(n), float64(cpu(kids0, kids1).Microseconds())/1000/float64(n), cpu(kids0, kids1))
	if frames < len(aus)*9/10 {
		t.Fatalf("only %d frames from %d access units", frames, len(aus))
	}
}

func sortDur(a []time.Duration) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// goneBackend replaces a test proxy in the registry once its test ends.
type goneBackend string

var errGone = errors.New("test backend gone")

func (g goneBackend) Name() string                    { return string(g) }
func (g goneBackend) Probe() ([]hw.Capability, error) { return nil, errGone }
func (g goneBackend) NewDecoder(hw.Capability, hw.DecoderConfig) (hw.Decoder, error) {
	return nil, errGone
}
func (g goneBackend) NewEncoder(hw.Capability) (video.Encoder, error) { return nil, errGone }
