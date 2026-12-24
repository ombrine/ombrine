//go:build linux && !android && !nogpu

package client

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"browser/platform/gpu/helper"
	"browser/platform/gpu/helper/fakeserver"
	_ "browser/platform/gpu/helper/glesbackend" // real backend for the measurement tests
	"browser/platform/gpu/proto"
	"browser/platform/gpu/sandbox"
	phelper "browser/platform/helper"
)

// The test binary is /proc/self/exe for the client: it dispatches the
// helper role (with the fake GPU backend) like cmd/browser does, so these
// tests exercise the real re-exec, namespaces, Landlock and seccomp.
func TestMain(m *testing.M) {
	if helper.IsHelperInvocation() {
		helper.MainWithFake(fakeserver.New)
	}
	if os.Getenv("GPU_CLIENT_TEST_BROWSER") == "1" {
		fakeBrowser()
	}
	os.Exit(m.Run())
}

// fakeBrowser is a browser stand-in for the parent-death test: it starts a
// helper, prints its PID and waits to be killed.
func fakeBrowser() {
	setupSup(nil)
	c, err := Open(OpenOptions{Version: 2, Width: 1, Height: 1})
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
	fmt.Printf("HELPER %d\n", c.(*ctxConn).h.proc.Pid)
	time.Sleep(time.Minute)
	os.Exit(0)
}

// setupSup installs a fresh supervisor in test mode with the fake
// backend and small shared memory.
func setupSup(t *testing.T) *supervisor {
	s := newSupervisor()
	home, _ := os.UserHomeDir()
	s.test = testKnobs{enabled: true, backend: "fake", noDevice: true, upload: 1 << 20, download: 1 << 20,
		home: home, browserPID: os.Getpid(), readyTimeout: 10 * time.Second}
	s.idleGrace = time.Hour
	s.test.trap = os.Getenv("GPU_CLIENT_TEST_TRAP") == "1" // seccomp denials kill with SIGSYS (discovery)
	if os.Getenv("GPU_CLIENT_TEST_STDERR") != "1" {
		// The crash tests make the helper print Go panics.
		if f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0); err == nil {
			s.test.stderr = f
		}
	}
	old := sup
	sup = s
	if t != nil {
		t.Cleanup(func() {
			Shutdown()
			sup = old
		})
	}
	return s
}

func needSandbox(t *testing.T) {
	t.Helper()
	if ok, why := phelper.UsernsAvailable(); !ok {
		t.Skip("user namespaces unavailable:", why)
	}
	if phelper.LandlockABI() < 1 || !phelper.SeccompAvailable() {
		t.Skip("Landlock or seccomp unavailable")
	}
}

func mustOpen(t *testing.T, site string) *ctxConn {
	t.Helper()
	c, err := Open(OpenOptions{Version: 2, Width: 64, Height: 64, Site: site})
	if err != nil {
		t.Fatalf("Open: %v (last spawn: %v, exit %s)", err, sup.lastSpawn.err, exitString(sup.lastSpawn.exit))
	}
	return c.(*ctxConn)
}

func TestReadyAndPing(t *testing.T) {
	needSandbox(t)
	setupSup(t)
	c := mustOpen(t, "a.example")
	defer c.Close()
	r := sup.lastSpawn.ready
	for _, w := range []string{"userns", "mountns", "pidns", "netns", "landlock", "nnp", "nocaps", "seccomp"} {
		if !strings.Contains(r.Sandbox, w) {
			t.Errorf("sandbox %q lacks %s", r.Sandbox, w)
		}
	}
	if r.PID != 1 {
		t.Errorf("helper PID in its namespace = %d, want 1", r.PID)
	}
	t.Logf("sandbox %s; start-up %v; timing %v", r.Sandbox, sup.lastSpawn.dur, r.Timing)
	for i := 0; i < 100; i++ {
		c.Enc().Op(proto.OpPing)
		rep, err := c.Sync(time.Second)
		if err != nil || rep.Status != proto.StatusOK {
			t.Fatalf("ping %d: %v %+v", i, err, rep)
		}
	}
	if ok, why := Available(); !ok {
		t.Errorf("Available: %s", why)
	}
}

func fnv(b []byte) uint32 {
	h := uint32(2166136261)
	for _, c := range b {
		h = (h ^ uint32(c)) * 16777619
	}
	return h
}

// TestUploadRingAndDownloads pushes several times the ring's size through
// it (with and without explicit syncs) and checks every byte through the
// fake's hashes, then checks downloads.
func TestUploadRingAndDownloads(t *testing.T) {
	needSandbox(t)
	setupSup(t)
	c := mustOpen(t, "")
	defer c.Close()
	var want []uint32
	check := func() {
		t.Helper()
		rep, err := c.Sync(2 * time.Second)
		if err != nil || rep.Status != proto.StatusOK {
			t.Fatalf("sync: %v %+v", err, rep)
		}
		if len(rep.Results) != len(want) {
			t.Fatalf("%d results, want %d", len(rep.Results), len(want))
		}
		for i := range want {
			if rep.Results[i] != want[i] {
				t.Fatalf("result %d = %#x, want %#x", i, rep.Results[i], want[i])
			}
		}
		want = want[:0]
	}
	sizes := []int{1, 63, 64, 65, 4096, 100000, 300000, 1 << 20}
	total := 0
	for i := 0; i < 120; i++ {
		n := sizes[i%len(sizes)]
		ref, buf, err := c.Upload(n)
		if err != nil {
			t.Fatalf("upload %d of %d: %v", i, n, err)
		}
		for j := range buf {
			buf[j] = byte(i*31 + j*7)
		}
		c.Enc().Op(proto.OpBufferData, 0x8892, uint32(n), 0x88E4, ref.Off, ref.Len)
		want = append(want, fnv(buf))
		total += n
		if i%7 == 6 {
			if err := c.Flush(); err != nil {
				t.Fatal(err)
			}
		}
		if len(want) >= 40 {
			check()
		}
	}
	check()
	t.Logf("uploaded %d MiB through a %d KiB ring", total>>20, sup.test.upload>>10)

	var refs []proto.Ref
	for i := 0; i < 5; i++ {
		r, err := c.Download(1000 * (i + 1))
		if err != nil {
			t.Fatal(err)
		}
		c.Enc().Op(proto.OpGetBufferSubData, 0x8892, 0, r.Off, r.Len)
		refs = append(refs, r)
	}
	if _, err := c.Sync(time.Second); err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		b := c.Downloaded(r)
		if len(b) != int(r.Len) {
			t.Fatalf("download view %d bytes, want %d", len(b), r.Len)
		}
		for i, x := range b {
			if x != byte(uint32(i)+7*c.id) {
				t.Fatalf("download byte %d = %d", i, x)
			}
		}
	}
	if c.Downloaded(proto.Ref{Off: 0, Len: 10}) != nil {
		t.Error("Downloaded exposed the upload ring")
	}
	if _, err := c.Sync(time.Second); err != nil {
		t.Fatal(err)
	}
	if c.Downloaded(refs[0]) != nil {
		t.Error("download still exposed after the next Sync")
	}
	if _, err := c.Download(int(sup.test.download) + 1); err == nil {
		t.Error("oversized download accepted")
	}
	if _, _, err := c.Upload(int(sup.test.upload) + 1); err == nil {
		t.Error("oversized upload accepted")
	}
}

// TestManyContexts interleaves contexts on one helper.
func TestManyContexts(t *testing.T) {
	needSandbox(t)
	setupSup(t)
	var cs []*ctxConn
	for i := 0; i < 8; i++ {
		cs = append(cs, mustOpen(t, "m.example"))
	}
	for round := 0; round < 20; round++ {
		for i, c := range cs {
			c.Enc().Op(proto.OpQueryResult, uint32(i*100+round))
			if (round+i)%3 == 0 {
				if err := c.Flush(); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	for i, c := range cs {
		rep, err := c.Sync(time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Results) != 40 {
			t.Fatalf("ctx %d: %d results, want 40", i, len(rep.Results))
		}
		for round := 0; round < 20; round++ {
			if rep.Results[2*round+1] != uint32(i*100+round) {
				t.Fatalf("ctx %d result %d = %d", i, round, rep.Results[2*round+1])
			}
		}
	}
	h := cs[0].h
	for _, c := range cs {
		c.Close()
	}
	if h.connCount() != 0 {
		t.Error("contexts left after Close")
	}
}

func TestEscapeProbes(t *testing.T) {
	needSandbox(t)
	for _, mode := range []string{"full", "landlock"} {
		t.Run(mode, func(t *testing.T) {
			s := setupSup(t)
			if mode == "landlock" {
				if phelper.LandlockABI() < phelper.MinLandlockABI(phelper.ModeLandlockOnly) {
					t.Skip("Landlock ABI too old for the reduced sandbox")
				}
				s.test.landlockOnly = true
			}
			c := mustOpen(t, "")
			defer c.Close()
			c.Enc().Op(proto.OpTestProbe)
			rep, err := c.Sync(5 * time.Second)
			if err != nil || rep.Status != proto.StatusOK {
				t.Fatalf("probe: %v %+v", err, rep)
			}
			for i, p := range sandbox.Probes {
				if i < len(rep.Results) {
					t.Logf("%-40s %s", p.Name, errnoName(rep.Results[i]))
				}
			}
			if bad := sandbox.CheckProbes(rep.Results); len(bad) != 0 {
				t.Errorf("sandbox escapes: %v", bad)
			}
		})
	}
}

func errnoName(r uint32) string {
	switch r {
	case 0:
		return "ALLOWED"
	case sandbox.ProbeSkipped:
		return "skipped"
	}
	return "denied: " + syscall.Errno(r).Error()
}

// TestForbiddenCalls: execve, unshare and ptrace after seccomp kill the
// helper with SIGSYS (each in its own helper process).
func TestForbiddenCalls(t *testing.T) {
	needSandbox(t)
	for _, call := range []string{"exec", "unshare", "ptrace"} {
		t.Run(call, func(t *testing.T) {
			s := setupSup(t)
			s.test.forbid = call
			_, err := Open(OpenOptions{Version: 2, Width: 1, Height: 1})
			if err == nil {
				t.Fatal("helper survived")
			}
			st := s.lastSpawn.exit
			if st == nil {
				t.Fatalf("no exit status (%v)", err)
			}
			ws, _ := st.Sys().(syscall.WaitStatus)
			if !ws.Signaled() || ws.Signal() != syscall.SIGSYS {
				t.Fatalf("helper exit %v, want killed by SIGSYS (%v)", st, err)
			}
		})
	}
}

func waitLost(t *testing.T, ch chan struct{}, d time.Duration) time.Duration {
	t.Helper()
	t0 := time.Now()
	select {
	case <-ch:
		return time.Since(t0)
	case <-time.After(d):
		t.Fatal("OnLost not called")
	}
	return 0
}

func TestKill9(t *testing.T) {
	needSandbox(t)
	setupSup(t)
	c := mustOpen(t, "k.example")
	lost := make(chan struct{})
	c.SetOnLost(func() { close(lost) })
	h := c.h
	t0 := time.Now()
	syscall.Kill(h.proc.Pid, syscall.SIGKILL)
	waitLost(t, lost, 2*time.Second)
	detect := time.Since(t0)
	if !c.Lost() {
		t.Fatal("not lost")
	}
	if _, guilty := c.LossCause(); guilty {
		t.Error("kill -9 blamed the context")
	}
	if _, err := c.Sync(time.Second); !errors.Is(err, ErrLost) {
		t.Errorf("Sync after loss: %v", err)
	}
	c.Close()
	t1 := time.Now()
	c2 := mustOpen(t, "k.example")
	defer c2.Close()
	t.Logf("kill -9 detected in %v; restarted in %v (backoff included)", detect, time.Since(t1))
	if c2.h == h {
		t.Fatal("reused the dead helper")
	}
}

func TestHangDeadline(t *testing.T) {
	needSandbox(t)
	setupSup(t)
	bad := mustOpen(t, "hang.example")
	other := mustOpen(t, "innocent.example")
	lostOther := make(chan struct{})
	other.SetOnLost(func() { close(lostOther) })
	bad.Enc().Op(proto.OpTestHang, 0)
	t0 := time.Now()
	_, err := bad.Sync(300 * time.Millisecond)
	if !errors.Is(err, ErrLost) {
		t.Fatalf("hang: %v", err)
	}
	if d := time.Since(t0); d < 300*time.Millisecond || d > 2*time.Second {
		t.Errorf("deadline fired after %v", d)
	}
	waitLost(t, lostOther, 2*time.Second)
	if _, g := bad.LossCause(); !g {
		t.Error("hanging context not guilty")
	}
	if _, g := other.LossCause(); g {
		t.Error("innocent context guilty")
	}
	bad.Close()
	other.Close()
	select {
	case <-bad.h.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("hung helper not reaped")
	}
	if _, err := Open(OpenOptions{Version: 2, Width: 1, Height: 1, Site: "hang.example"}); !errors.Is(err, ErrBlocked) {
		t.Errorf("guilty site not blocked: %v", err)
	}
	t1 := time.Now()
	c := mustOpen(t, "innocent.example")
	defer c.Close()
	t.Logf("hang recovered: new helper in %v", time.Since(t1))
}

func TestCrash(t *testing.T) {
	needSandbox(t)
	setupSup(t)
	c := mustOpen(t, "c.example")
	defer c.Close()
	c.Enc().Op(proto.OpTestHang, 1)
	t0 := time.Now()
	_, err := c.Sync(3 * time.Second)
	if !errors.Is(err, ErrLost) {
		t.Fatalf("crash: %v", err)
	}
	d := time.Since(t0)
	if d > time.Second {
		t.Errorf("crash detected after %v (deadline, not EOF?)", d)
	}
	if _, g := c.LossCause(); g {
		t.Error("crash blamed the context")
	}
	t.Logf("crash detected in %v", d)
}

func TestRepeatedLossesDisable(t *testing.T) {
	needSandbox(t)
	setupSup(t)
	for i := 0; i < maxLosses; i++ {
		c := mustOpen(t, "")
		c.Enc().Op(proto.OpTestHang, 1)
		c.Sync(3 * time.Second)
		c.Close()
	}
	if ok, why := Available(); ok {
		t.Fatal("still available after repeated losses")
	} else {
		t.Log("disabled:", why)
	}
	if _, err := Open(OpenOptions{Version: 2}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Open: %v", err)
	}
}

func TestIdleShutdownAndShutdown(t *testing.T) {
	needSandbox(t)
	s := setupSup(t)
	s.idleGrace = 200 * time.Millisecond
	c := mustOpen(t, "")
	h := c.h
	c.Close()
	select {
	case <-h.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("idle helper not stopped")
	}
	if ok, _ := Available(); !ok {
		t.Fatal("idle stop counted as a loss")
	}
	a, b := mustOpen(t, ""), mustOpen(t, "")
	la, lb := make(chan struct{}), make(chan struct{})
	a.SetOnLost(func() { close(la) })
	b.SetOnLost(func() { close(lb) })
	Shutdown()
	waitLost(t, la, time.Second)
	waitLost(t, lb, time.Second)
	if _, g := a.LossCause(); g {
		t.Error("Shutdown blamed a context")
	}
	a.Close()
	b.Close()
	c = mustOpen(t, "")
	c.Close()
	if s.pol.backoff() != 0 {
		t.Error("Shutdown counted as a loss")
	}
}

// TestParentDeath: the helper dies with the browser (Pdeathsig and EOF).
func TestParentDeath(t *testing.T) {
	needSandbox(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	p, err := os.StartProcess(exe, []string{exe, "-test.run=^$"}, &os.ProcAttr{
		Env:   append(os.Environ(), "GPU_CLIENT_TEST_BROWSER=1"),
		Files: []*os.File{nil, w, os.Stderr},
	})
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Kill()
	buf := make([]byte, 256)
	r.SetReadDeadline(time.Now().Add(15 * time.Second))
	n, _ := r.Read(buf)
	line := strings.TrimSpace(string(buf[:n]))
	if !strings.HasPrefix(line, "HELPER ") {
		t.Fatalf("fake browser said %q", line)
	}
	pid, _ := strconv.Atoi(strings.TrimPrefix(line, "HELPER "))
	if syscall.Kill(pid, 0) != nil {
		t.Fatal("helper not running")
	}
	p.Kill()
	p.Wait()
	t0 := time.Now()
	for syscall.Kill(pid, 0) == nil {
		if time.Since(t0) > 5*time.Second {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("helper survived the browser")
		}
		// The helper is the fake browser's child: once killed it is
		// reaped by init; until then it is a zombie.
		if st, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
			if f := strings.Fields(string(st)); len(f) > 2 && f[2] == "Z" {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Logf("helper died %v after the browser", time.Since(t0))
}

// newTestHelper builds a helperProc over an in-process socketpair for
// token-handling tests: peer is the "helper" end.
func newTestHelper(t *testing.T) (*helperProc, int) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fds[0]), "test-sock")
	nc, err := net.FileConn(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	shm, err := syscall.Mmap(-1, 0, 2<<16, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED|syscall.MAP_ANON)
	if err != nil {
		t.Fatal(err)
	}
	s := newSupervisor()
	h := &helperProc{sup: s, sock: nc.(*net.UnixConn), shm: shm, up: 1 << 16, down: 1 << 16, ring: newRing(1 << 16),
		dl: dlAlloc{size: 1 << 16}, conns: map[uint32]*ctxConn{}, pending: map[uint32]*waiter{},
		deadCh: make(chan struct{}), doneCh: make(chan struct{}), exited: make(chan struct{}), ringCh: make(chan struct{})}
	s.h = h
	go h.reader()
	t.Cleanup(func() { syscall.Close(fds[1]) })
	return h, fds[1]
}

func TestReplyTokens(t *testing.T) {
	h, peer := newTestHelper(t)
	c, err := h.newConn(OpenOptions{Version: 2})
	if err != nil {
		t.Fatal(err)
	}
	// The peer answers the OpReply it receives, preceded by a reply with
	// a forged token that must be dropped.
	go func() {
		buf := make([]byte, proto.MaxMessage)
		n, err := syscall.Read(peer, buf)
		if err != nil {
			return
		}
		w := buf[:n]
		tok := binary.LittleEndian.Uint32(w[len(w)-4:])
		syscall.Write(peer, proto.AppendReply(nil, &proto.Reply{Token: tok + 1000, Results: []uint32{666}}))
		syscall.Write(peer, proto.AppendReply(nil, &proto.Reply{Token: tok, Results: []uint32{42}}))
	}()
	c.Enc().Op(proto.OpPing)
	rep, err := c.Sync(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Results) != 1 || rep.Results[0] != 42 {
		t.Fatalf("results %v", rep.Results)
	}
	if h.stats().dropped != 1 {
		t.Errorf("dropped %d forged replies, want 1", h.stats().dropped)
	}
	// A malformed reply is a protocol violation: the helper is killed and
	// the context lost.
	lost := make(chan struct{})
	c.SetOnLost(func() { close(lost) })
	syscall.Write(peer, []byte{1, 2, 3})
	waitLost(t, lost, time.Second)
	if d, _ := c.LossCause(); !strings.Contains(d, "protocol") {
		t.Errorf("loss cause %q", d)
	}
}

// TestMeasure prints start-up, round-trip and recovery numbers
// (BROWSER_GPU_MEASURE=1; BROWSER_GPU_MEASURE_REAL=1 uses the real GPU
// backend once it is wired in).
func TestMeasure(t *testing.T) {
	if os.Getenv("BROWSER_GPU_MEASURE") != "1" {
		t.Skip("set BROWSER_GPU_MEASURE=1")
	}
	needSandbox(t)
	s := setupSup(t)
	s.test.upload, s.test.download = proto.DefaultUploadSize, proto.DefaultDownloadSize
	if os.Getenv("BROWSER_GPU_MEASURE_REAL") == "1" {
		s.test.backend, s.test.noDevice = "", false
	}
	pct := func(d []time.Duration, p float64) time.Duration {
		x := append([]time.Duration(nil), d...)
		sort.Slice(x, func(i, j int) bool { return x[i] < x[j] })
		return x[int(p*float64(len(x)-1))]
	}
	var starts []time.Duration
	for i := 0; i < 10; i++ {
		t0 := time.Now()
		c := mustOpen(t, "")
		starts = append(starts, time.Since(t0))
		c.Close()
		Shutdown()
	}
	t.Logf("helper start-up incl. context creation: p50 %v (min %v, max %v); phases %v",
		pct(starts, .5), pct(starts, 0), pct(starts, 1), s.lastSpawn.ready.Timing)
	c := mustOpen(t, "")
	var rtt []time.Duration
	for i := 0; i < 20000; i++ {
		t0 := time.Now()
		if _, err := c.Sync(time.Second); err != nil {
			t.Fatal(err)
		}
		rtt = append(rtt, time.Since(t0))
	}
	t.Logf("round trip (empty Sync): p50 %v p99 %v p99.9 %v", pct(rtt, .5), pct(rtt, .99), pct(rtt, .999))
	if s.test.backend == "" {
		c.Enc().Op(proto.OpTestProbe)
		rep, err := c.Sync(5 * time.Second)
		if err != nil || rep.Status != proto.StatusOK {
			t.Fatalf("probe: %v %+v", err, rep)
		}
		if bad := sandbox.CheckProbes(rep.Results); len(bad) != 0 {
			t.Errorf("sandbox escapes with the driver loaded: %v", bad)
		} else {
			t.Logf("escape probes with the driver loaded: all %d denied", len(sandbox.Probes))
		}
		t.Logf("renderer: %s / %s; libraries mapped into the helper: %s",
			s.lastSpawn.ready.GLVendor, s.lastSpawn.ready.GLRenderer, mappedLibs(c.h.proc.Pid))
	}
	lost := make(chan struct{})
	c.SetOnLost(func() { close(lost) })
	c.Enc().Op(proto.OpTestHang, 1)
	t0 := time.Now()
	c.Flush()
	<-lost
	t.Logf("crash detection: %v", time.Since(t0))
	c.Close()
	t0 = time.Now()
	c = mustOpen(t, "")
	t.Logf("restart after a crash (100 ms backoff + start-up): %v", time.Since(t0))
	lost = make(chan struct{})
	c.SetOnLost(func() { close(lost) })
	t0 = time.Now()
	syscall.Kill(c.h.proc.Pid, syscall.SIGKILL)
	<-lost
	t.Logf("kill -9 detection: %v", time.Since(t0))
	c.Close()
	t0 = time.Now()
	c = mustOpen(t, "")
	t.Logf("restart after kill -9 (200 ms backoff + start-up): %v", time.Since(t0))
	c.Close()
	s.pol = newPolicy(time.Now) // forget the losses so far
	c = mustOpen(t, "")
	c.Enc().Op(proto.OpTestHang, 0)
	t0 = time.Now()
	if _, err := c.Sync(300 * time.Millisecond); !errors.Is(err, ErrLost) {
		t.Fatalf("hang: %v", err)
	}
	t.Logf("CPU-side hang: lost after %v (300 ms deadline)", time.Since(t0))
	c.Close()
	t0 = time.Now()
	c = mustOpen(t, "")
	t.Logf("restart after the hang: %v", time.Since(t0))
	if s.test.backend == "" && os.Getenv("BROWSER_GPU_STALL") == "1" {
		measureInfiniteShader(t, c)
		c.Close()
		s.pol = newPolicy(time.Now)
		t0 = time.Now()
		c = mustOpen(t, "")
		t.Logf("restart after the GPU reset: %v", time.Since(t0))
	}
	c.Close()
}

// measureInfiniteShader draws with a fragment shader that never ends
// (real GPU, under the lab's GPU stall lock) and reports how the outage
// ends: a driver reset reported by the helper, or the Sync deadline.
func measureInfiniteShader(t *testing.T, c *ctxConn) {
	vs := []byte("#version 300 es\nuniform highp uvec4 _u[1];\nvoid main(){vec2 p=vec2(float((gl_VertexID<<1)&2),float(gl_VertexID&2));gl_Position=vec4(p*2.0-1.0,0.0,1.0);}\n")
	fs := []byte("#version 300 es\nprecision highp float;\nuniform highp uvec4 _u[1];\nout vec4 o;\nvoid main(){float x=0.0;while(_u[0].x>0u){x+=1.0;if(x<-1.0)break;}o=vec4(x);}\n")
	vr, vb, err := c.Upload(len(vs))
	if err != nil {
		t.Fatal(err)
	}
	copy(vb, vs)
	fr, fb, err := c.Upload(len(fs))
	if err != nil {
		t.Fatal(err)
	}
	copy(fb, fs)
	e := c.Enc()
	e.Op(proto.OpGen, uint32(proto.KindProgram), 1)
	e.Op(proto.OpProgram, 1, vr.Off, vr.Len, fr.Off, fr.Len, 0, 0, 0, 0, 0)
	e.Op(proto.OpUseProgram, 1)
	e.Op(proto.OpUniformWords, 0, 1, 1, 0, 0, 0)
	e.Op(proto.OpDrawArrays, 4 /* GL_TRIANGLES */, 0, 3, 1)
	e.Op(proto.OpFinish)
	lost := make(chan struct{})
	c.SetOnLost(func() { close(lost) })
	t0 := time.Now()
	rep, err := c.Sync(proto.DefaultFlushDeadline)
	d := time.Since(t0)
	why, guilty := c.LossCause()
	if rep != nil {
		t.Logf("infinite shader: Sync after %v: err %v, status %v, reset %#x; loss %q guilty %v", d, err, rep.Status, rep.Reset, why, guilty)
	} else {
		t.Logf("infinite shader: Sync after %v: err %v; loss %q guilty %v", d, err, why, guilty)
	}
	select {
	case <-lost:
	case <-time.After(10 * time.Second):
		t.Error("context not lost after the infinite shader")
	}
	select {
	case <-c.h.exited:
		t.Logf("helper gone %v after the draw", time.Since(t0))
	case <-time.After(10 * time.Second):
		t.Error("helper still running after the reset")
	}
}

// mappedLibs lists the shared objects mapped into process pid.
func mappedLibs(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/maps", pid))
	if err != nil {
		return err.Error()
	}
	seen := map[string]bool{}
	var libs []string
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 6 || !strings.Contains(f[5], ".so") || seen[f[5]] {
			continue
		}
		seen[f[5]] = true
		libs = append(libs, f[5][strings.LastIndexByte(f[5], '/')+1:])
	}
	sort.Strings(libs)
	return fmt.Sprintf("%d: %s", len(libs), strings.Join(libs, " "))
}
