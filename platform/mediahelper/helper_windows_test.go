//go:build windows && !nogpu

package mediahelper

// These tests start real media helpers: the test binary re-executes
// itself (platform/helper) and this package's init dispatches the role.

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/hwtest"
	"browser/media/codec/video/hw/remote"
	"browser/media/container/mp4"
	"browser/platform/helper"
)

// fake is served by helpers started with arg=fake (no codec needed).
var fake = &hwtest.Backend{ID: "fake", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingParsed)}

func init() {
	// Only helper processes register the fake backend: in the browser
	// side of the tests the hwtest helpers must see Media Foundation
	// (the proxy, or the real backend with BROWSER_MEDIA_HELPER=0) alone.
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
	m, why := helper.Available(false)
	if why != "" {
		t.Skip("sandbox unavailable: " + why)
	}
	return m
}

// probeHome is a directory under the user's profile (inheriting its ACL)
// holding secret.txt: the helper must not list, read or write it.
func probeHome(t *testing.T) string {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// envFor is a client whose helpers serve backend (as proxy name) and are
// started with spawn options from opts.
type env struct {
	c     *remote.Client
	name  string
	mu    sync.Mutex
	procs []*process
}

var envSeq int

func newEnv(t *testing.T, o remote.Options, backend string, opts helper.SpawnOptions) *env {
	envSeq++
	e := &env{name: fmt.Sprintf("%s-proxy-%d", backend, envSeq)}
	o.Launch = func(size int) (remote.Process, error) {
		so := opts
		so.Role, so.ShmSize = Role, int64(size)
		p, err := spawn(so)
		if err != nil {
			return nil, err
		}
		e.mu.Lock()
		e.procs = append(e.procs, p)
		e.mu.Unlock()
		return p, nil
	}
	if o.ArenaSize == 0 {
		o.ArenaSize = 64 << 20
	}
	if o.ChannelSize == 0 {
		o.ChannelSize = 8 << 20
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
	t.Cleanup(func() { e.close(t) })
	return e
}

func (e *env) close(t *testing.T) {
	e.c.Shutdown()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, p := range e.procs {
		p.Kill()
		select {
		case <-p.Done():
		case <-time.After(5 * time.Second):
			t.Errorf("helper %d not reaped", p.p.Pid)
		}
	}
}

func newFakeEnv(t *testing.T, o remote.Options) *env {
	m := needSandbox(t)
	o.ArenaSize, o.ChannelSize = 16<<20, 4<<20
	e := newEnv(t, o, "fake", helper.SpawnOptions{Mode: m, Arg: "fake",
		Test: &helper.TestOptions{BrowserPID: os.Getpid()}})
	if caps, err := e.c.BackendAs("x", "fake").Probe(); err != nil || len(caps) == 0 {
		t.Fatalf("fake caps %v %v", caps, err)
	}
	return e
}

func (e *env) last(t *testing.T) *process {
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

func (e *env) decoder(t *testing.T) video.Decoder {
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{Backend: e.name, LowLatency: true})
	if err != nil {
		t.Fatal(err)
	}
	d.Configure(nil, 0, 0)
	return d
}

func logProbes(t *testing.T, res []uint32) {
	for i, r := range res {
		if i < len(helper.WinProbes) {
			t.Logf("  probe %-50s %d", helper.WinProbes[i].Name, r)
		}
	}
}

// TestEscapeProbes: a production media helper (Media Foundation, the
// mode's token, the job) in test mode runs the escape probes after
// lock-down and reports them in its ready message: no profile reads, no
// writes, no network (AppContainer), no processes, no UI, no access to
// the browser process.
func TestEscapeProbes(t *testing.T) {
	m := needSandbox(t)
	home := probeHome(t)
	testCaps = func() []remote.BackendCaps { return remote.LocalCaps(10 * time.Second) }
	defer func() {
		testCaps = func() []remote.BackendCaps { return []remote.BackendCaps{{Name: "fake", Caps: fake.Caps}} }
	}()
	full := []string{"untrustedil", "restricted", "job", "uilimits", "changenotifyonly", "imageload", "+win32k", "nodyncode", "signedonly", "stricthandle"}
	base := []string{"restricted", "job", "uilimits", "changenotifyonly", "imageload", "stricthandle"}
	for _, c := range []struct {
		mode    helper.Mode
		arg     string   // "dxva": the default (DXVA on, desktop access)
		want    []string // in the sandbox description
		notWant []string
	}{
		{m, "", full, nil},                       // BROWSER_MEDIA_HELPER_DXVA=0
		{helper.ModeLandlockOnly, "", full, nil}, // reduced mode, DXVA off
		{m, "dxva", base, nil},                   // the default; on the VM no hardware decoder: lockNoHardware
		{helper.ModeLandlockOnly, "dxva", base, nil},
		{m, "dxva,faild3d", append(base, "lowil"), []string{"untrustedil", "win32k", "nodyncode", "signedonly"}}, // hardware decoder advertised: lockHardware
	} {
		mode := c.mode
		what := fmt.Sprintf("mode %v arg %q", mode, c.arg)
		o := helper.SpawnOptions{Role: Role, Mode: mode, ShmSize: 1 << 20, Arg: c.arg, Desktop: strings.HasPrefix(c.arg, "dxva"),
			Test: &helper.TestOptions{Home: home, BrowserPID: os.Getpid()}}
		p, err := spawn(o)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		t.Logf("%s: token %s; helper reports %s, backends %v, timing %v", what, p.p.Sandbox, p.ready.Sandbox,
			p.payload.Backends, p.ready.Timing)
		logProbes(t, p.payload.Probes)
		for _, w := range c.want {
			if !strings.Contains(p.ready.Sandbox, w) {
				t.Errorf("%s: sandbox %q lacks %s", what, p.ready.Sandbox, w)
			}
		}
		for _, w := range c.notWant {
			if strings.Contains(p.ready.Sandbox, w) {
				t.Errorf("%s: sandbox %q has %s", what, p.ready.Sandbox, w)
			}
		}
		if mode == helper.ModeFull && !strings.Contains(p.ready.Sandbox, "appcontainer") {
			t.Errorf("sandbox %q is not an AppContainer", p.ready.Sandbox)
		}
		if bad := helper.CheckWinProbes(p.payload.Probes, mode != helper.ModeFull); len(bad) != 0 {
			t.Errorf("%s: escape probes: %v", what, bad)
		}
		p.Kill()
		<-p.Done()
		p.Release()
	}
	// A helper outside its job refuses to run.
	if _, err := spawn(helper.SpawnOptions{Role: Role, Mode: m, ShmSize: 1 << 20, Arg: "fake",
		Test: &helper.TestOptions{NoJob: true}}); err == nil {
		t.Error("helper ran outside its job")
	} else {
		t.Logf("outside the job: %v", err)
	}
}

// TestDXVAFallback: a helper whose Media Foundation advertises DXVA but
// cannot create the D3D11 device (test argument "faild3d") still decodes
// H.264: the hardware candidate fails at open and the decoder takes the
// software MFT through the same helper.
func TestDXVAFallback(t *testing.T) {
	m := needSandbox(t)
	ss, cfg := clip(t)
	e := newEnv(t, remote.Options{}, "mediafoundation", helper.SpawnOptions{Mode: m, Desktop: true, Arg: "dxva,faild3d",
		Test: &helper.TestOptions{}})
	list, err := e.c.Probe()
	if err != nil {
		t.Fatal(err)
	}
	hwCap := false
	for _, b := range list {
		for _, c := range b.Caps {
			if c.Codec == media.CodecH264 && !c.Encode && c.Accel == hw.AccelHardware {
				hwCap = true
			}
		}
	}
	if !hwCap {
		t.Fatalf("the helper advertises no hardware H.264 decoder: %+v", list)
	}
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{Backend: e.name})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Configure(cfg, 0, 0); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, s := range ss {
		fr, err := d.Decode(s)
		if err != nil {
			t.Fatalf("frame %d: %v", n, err)
		}
		for _, f := range fr {
			n++
			f.Release()
		}
	}
	for _, f := range d.Flush() {
		n++
		f.Release()
	}
	name, hard := d.(video.ImplementationReporter).Implementation()
	t.Logf("decoded %d/%d frames with %s (hardware %v); helper %s", n, len(ss), name, hard, e.last(t).ready.Sandbox)
	if n != len(ss) || name != e.name || hard {
		t.Errorf("decoded %d/%d frames with %s (hardware %v), want all through %s in software", n, len(ss), name, hard, e.name)
	}
	if sb := e.last(t).ready.Sandbox; !strings.Contains(sb, "lowil") || strings.Contains(sb, "nodyncode") {
		t.Errorf("helper sandbox %q: want the hardware lock-down (low integrity, no dynamic-code ban)", sb)
	}
}

// TestBadInvocation: a process started with the marker but without the
// expected handles exits with status 2 and never runs as the browser.
func TestBadInvocation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := helper.Flags{Role: Role, Stage: 1, Mode: helper.ModeFull, Shm: 1 << 20}
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	for _, envv := range [][]string{nil, {"BROWSER_HELPER_HANDLES=4,8,12"}, {"BROWSER_HELPER_HANDLES=x"}} {
		p, err := os.StartProcess(exe, append([]string{"x", helper.Marker}, f.Args()...), &os.ProcAttr{Env: envv,
			Files: []*os.File{devnull, devnull, devnull}})
		if err != nil {
			t.Fatal(err)
		}
		st, _ := p.Wait()
		if st.ExitCode() != 2 {
			t.Errorf("env %q: exit %d, want 2", envv, st.ExitCode())
		}
	}
}

// TestSandboxMatrix (BROWSERGO_MH_MATRIX=1) tries the token variants and
// optional lock-down steps with the real Media Foundation backend and
// reports which ones still probe and decode.
func TestSandboxMatrix(t *testing.T) {
	if os.Getenv("BROWSERGO_MH_MATRIX") == "" {
		t.Skip("BROWSERGO_MH_MATRIX not set")
	}
	needSandbox(t)
	home := probeHome(t)
	samples, cfg := clip(t)
	type cfgT struct {
		token string
		arg   string
		ui    uint32
	}
	var cfgs []cfgT
	for _, tok := range []string{"acr", "acrR", "acrd", "ac", "r", "rd", "lowil"} {
		cfgs = append(cfgs, cfgT{tok, "", 0})
	}
	for _, lock := range []string{"none", "untrusted", "nodyncode", "signedonly", "stricthandle", "win32k"} {
		cfgs = append(cfgs, cfgT{"acr", "lock=" + lock, 0})
	}
	cfgs = append(cfgs, cfgT{"acrd", "dxva", 0}, cfgT{"acrd", "dxva,faild3d", 0},
		cfgT{"acrd", "dxva,lock=untrusted.nodyncode.signedonly.stricthandle", 0}, cfgT{"acrd", "dxva,lock=win32k", 0})
	testCaps = func() []remote.BackendCaps { return remote.LocalCaps(10 * time.Second) }
	defer func() {
		testCaps = func() []remote.BackendCaps { return []remote.BackendCaps{{Name: "fake", Caps: fake.Caps}} }
	}()
	for _, c := range cfgs {
		c := c
		t.Run(c.token+"/"+c.arg, func(t *testing.T) {
			p, err := spawn(helper.SpawnOptions{Role: Role, Mode: helper.ModeFull, ShmSize: 1 << 20, Arg: c.arg,
				Test: &helper.TestOptions{Home: home, BrowserPID: os.Getpid(), Token: c.token, UILimits: c.ui}})
			if err != nil {
				t.Logf("RESULT %s %s: start failed: %v", c.token, c.arg, err)
				return
			}
			t.Logf("token %s; helper %s; backends %v; timing %v", p.p.Sandbox, p.ready.Sandbox, p.payload.Backends, p.ready.Timing)
			bad := helper.CheckWinProbes(p.payload.Probes, true)
			logProbes(t, p.payload.Probes)
			p.Kill()
			<-p.Done()
			p.Release()
			e := newEnv(t, remote.Options{}, "mediafoundation", helper.SpawnOptions{Mode: helper.ModeFull, Arg: c.arg,
				Test: &helper.TestOptions{Token: c.token, UILimits: c.ui}})
			n, err := decodeAll(e.name, samples, cfg, 1)
			e.close(t)
			t.Logf("RESULT %s %s: decoded %d/%d frames err=%v; probes %v", c.token, c.arg, n, len(samples), err, bad)
		})
	}
}

// clip reads the 720p60 H.264 test clip ($BROWSERGO_MH_CLIP or the media
// pipeline's testdata).
func clip(t *testing.T) ([]media.Sample, []byte) {
	path := os.Getenv("BROWSERGO_MH_CLIP")
	if path == "" {
		path = "../../media/pipeline/testdata/clips/h264-720p60.mp4"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skip(err)
	}
	dm, err := mp4.Open(memSource(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := dm.Tracks()[0]
	var ss []media.Sample
	for {
		s, err := dm.ReadSample()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if s.Track == tr.ID {
			ss = append(ss, s)
		}
	}
	return ss, tr.Config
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

// decodeAll decodes the samples rounds times with backend and returns
// the number of frames of the last round.
func decodeAll(backend string, ss []media.Sample, cfg []byte, rounds int) (int, error) {
	return decodeTimed(backend, ss, cfg, rounds, nil)
}

func decodeTimed(backend string, ss []media.Sample, cfg []byte, rounds int, lat *[]time.Duration) (int, error) {
	n := 0
	for r := 0; r < rounds; r++ {
		d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{Backend: backend})
		if err != nil {
			return 0, err
		}
		if err := d.Configure(cfg, 0, 0); err != nil {
			d.Close()
			return 0, err
		}
		n = 0
		for _, s := range ss {
			t0 := time.Now()
			fr, err := d.Decode(s)
			if lat != nil {
				*lat = append(*lat, time.Since(t0))
			}
			if err != nil {
				d.Close()
				return n, err
			}
			for _, f := range fr {
				n++
				f.Release()
			}
		}
		for _, f := range d.Flush() {
			n++
			f.Release()
		}
		d.Close()
	}
	return n, nil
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

// inject sends a crash/hang test op (only test-mode helpers obey).
func inject(t *testing.T, e *env, kind uint32) {
	t.Helper()
	if err := e.c.Inject(kind); err != nil {
		t.Fatal(err)
	}
}

// The Media Foundation tests of package mf, through the production
// proxies this package installed at init (compare with the in-process
// results: go test ./media/codec/video/hw/mf, or this package with
// BROWSER_MEDIA_HELPER=0).
func TestMFPCMDecodeIsExact(t *testing.T) { hwtest.PCMDecodeIsExact(t) }

func TestMFDecodeMP4(t *testing.T) {
	p := os.Getenv("BROWSERGO_MH_HIGHMP4")
	if p == "" {
		p = "../../media/codec/video/h264/testdata/high.mp4"
	}
	hwtest.DecodeMP4(t, p, media.CodecH264, 100, 60)
}

func TestMFEncodeDecodeRoundTrip(t *testing.T) { hwtest.EncodeDecodeRoundTrip(t) }

func TestMFConformance(t *testing.T) { hwtest.RunConformance(t) }

func TestMFStatus(t *testing.T) { t.Logf("status: %s", Status()) }

// TestDecodeTiming (BROWSERGO_MH_BENCH=rounds) decodes the 720p60 clip
// through a helper and in process, and reports per-frame latency and CPU
// time (browser plus helper).
func TestDecodeTiming(t *testing.T) {
	rounds := 0
	fmt.Sscanf(os.Getenv("BROWSERGO_MH_BENCH"), "%d", &rounds)
	if rounds <= 0 {
		t.Skip("BROWSERGO_MH_BENCH not set")
	}
	m := needSandbox(t)
	ss, cfg := clip(t)
	report := func(what string, lat []time.Duration, frames int, self, helperCPU time.Duration, wall time.Duration) {
		sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
		var sum time.Duration
		for _, l := range lat {
			sum += l
		}
		n := len(lat)
		t.Logf("%s: %d frames/round, %d decode calls; per call mean %v p50 %v p95 %v max %v; wall %v; CPU browser %v + helper %v = %v (%.2f ms/frame)",
			what, frames, n, sum/time.Duration(n), lat[n/2], lat[n*95/100], lat[n-1], wall, self, helperCPU, self+helperCPU,
			float64(self+helperCPU)/float64(time.Millisecond)/float64(n))
	}
	// In process: the real backend, when this binary runs with
	// BROWSER_MEDIA_HELPER=0 (otherwise "mediafoundation" is the proxy).
	if optOut() {
		decodeAll("mediafoundation", ss, cfg, 1) // warm-up
		var lat []time.Duration
		c0 := cpu(t)
		w0 := time.Now()
		n, err := decodeTimed("mediafoundation", ss, cfg, rounds, &lat)
		if err != nil {
			t.Fatal(err)
		}
		report("in-process", lat, n, cpu(t)-c0, 0, time.Since(w0))
		return
	}
	_ = m
	o, err := launchOptions(0) // as in production (BROWSER_MEDIA_HELPER_DXVA)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, remote.Options{}, "mediafoundation", o)
	decodeAll(e.name, ss, cfg, 1) // warm-up (starts the helper)
	hp := e.last(t)
	h0 := procCPU(t, hp)
	var lat []time.Duration
	c0 := cpu(t)
	w0 := time.Now()
	n, err := decodeTimed(e.name, ss, cfg, rounds, &lat)
	if err != nil {
		t.Fatal(err)
	}
	wall := time.Since(w0)
	self := cpu(t) - c0
	h1 := procCPU(t, hp)
	report("helper ("+hp.ready.Sandbox+")", lat, n, self, h1-h0, wall)
}

func filetime(f syscall.Filetime) time.Duration { return time.Duration(f.Nanoseconds()) }

// cpu is this process's user plus kernel time.
func cpu(t *testing.T) time.Duration {
	h, _ := syscall.GetCurrentProcess()
	var c, x, k, u syscall.Filetime
	if err := syscall.GetProcessTimes(h, &c, &x, &k, &u); err != nil {
		t.Fatal(err)
	}
	return filetime(k) + filetime(u)
}

// procCPU is a helper's user plus kernel time.
func procCPU(t *testing.T, p *process) time.Duration {
	h, err := syscall.OpenProcess(0x1000 /* PROCESS_QUERY_LIMITED_INFORMATION */, false, uint32(p.p.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(h)
	var c, x, k, u syscall.Filetime
	if err := syscall.GetProcessTimes(h, &c, &x, &k, &u); err != nil {
		t.Fatal(err)
	}
	return filetime(k) + filetime(u)
}
