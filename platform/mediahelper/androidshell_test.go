//go:build linux

package mediahelper

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"browser/internal/androidenv"
	"browser/media"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/remote"
)

// fakeShell plays the Android shell and its media service: each start
// makes a stream socket pair and a file-backed region, and serves the
// media helper protocol on the far end (as MediaService does) with a
// "mediacodec" backend that only probes.
type fakeShell struct {
	t        *testing.T
	starts   atomic.Int32
	stops    atomic.Int32
	err      error // returned by the next starts
	short    bool  // hand out a region smaller than asked
	mu       sync.Mutex
	shms     [][]byte
	serving  sync.WaitGroup
	peerConn []*os.File
}

func (f *fakeShell) start(size int, test bool, wait time.Duration) (*os.File, *os.File, error) {
	f.starts.Add(1)
	if f.err != nil {
		return nil, nil, f.err
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	sock := os.NewFile(uintptr(fds[0]), "sock")
	peer := os.NewFile(uintptr(fds[1]), "peer")
	shm, err := os.CreateTemp(f.t.TempDir(), "shm")
	if err != nil {
		return nil, nil, err
	}
	n := size
	if f.short {
		n = size / 2
	}
	if err := shm.Truncate(int64(n)); err != nil {
		return nil, nil, err
	}
	mem, err := syscall.Mmap(int(shm.Fd()), 0, n, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		return nil, nil, err
	}
	f.mu.Lock()
	f.shms = append(f.shms, mem)
	f.peerConn = append(f.peerConn, peer)
	f.mu.Unlock()
	f.serving.Add(1)
	go func() {
		defer f.serving.Done()
		remote.Serve(remote.StreamConn(peer), mem, remote.ServeOptions{
			AllowTest: test,
			Crash:     func() { peer.Close() },
			Probe: func() []remote.BackendCaps {
				return []remote.BackendCaps{{Name: AndroidBackend, Caps: []hw.Capability{
					{Codec: media.CodecH264, Accel: hw.AccelHardware, Profiles: []int{66, 77, 100}, MaxWidth: 4096, MaxHeight: 4096},
				}}}
			},
		})
		peer.Close()
	}()
	return sock, shm, nil
}

func (f *fakeShell) stop() { f.stops.Add(1) }

func (f *fakeShell) close() {
	f.mu.Lock()
	for _, p := range f.peerConn {
		p.Close()
	}
	f.mu.Unlock()
	f.serving.Wait()
	f.mu.Lock()
	for _, m := range f.shms {
		syscall.Munmap(m)
	}
	f.mu.Unlock()
}

func withFakeShell(t *testing.T) *fakeShell {
	f := &fakeShell{t: t}
	oldStart, oldStop, oldTest := startMedia, stopMedia, androidTest
	startMedia, stopMedia, androidTest = f.start, f.stop, true
	t.Cleanup(func() {
		startMedia, stopMedia, androidTest = oldStart, oldStop, oldTest
		f.close()
	})
	return f
}

func androidClient(o remote.Options) *remote.Client {
	if o.Channels == 0 {
		o = androidOptions
	}
	o.Launch = launchAndroid
	o.IdleTimeout = -1
	if o.OpenTimeout == 0 {
		o.OpenTimeout = 2 * time.Second
	}
	return remote.NewClient(o)
}

// openFake triggers a helper start (the service has no real decoder, so
// the open itself fails with an unsupported error, not a crash).
func openFake(c *remote.Client) error {
	_, err := c.Backend(AndroidBackend).NewDecoder(hw.Capability{Codec: media.CodecH264, Accel: hw.AccelHardware},
		hw.DecoderConfig{Codec: media.CodecH264, Width: 64, Height: 64})
	return err
}

func TestAndroidLaunchAndProbe(t *testing.T) {
	f := withFakeShell(t)
	c := androidClient(remote.Options{})
	defer c.Shutdown()
	caps, err := c.Probe()
	if err != nil {
		t.Fatal(err)
	}
	if len(caps) != 1 || caps[0].Name != AndroidBackend || len(caps[0].Caps) != 1 {
		t.Fatalf("probe: %+v", caps)
	}
	if f.starts.Load() != 1 {
		t.Fatalf("%d starts", f.starts.Load())
	}
	// the region is the client's size: 3 channels of 16 MiB, no arena
	f.mu.Lock()
	n := len(f.shms[0])
	f.mu.Unlock()
	if n != 3*16<<20 {
		t.Fatalf("region of %d bytes", n)
	}
}

// A crashed service (EOF on the socket) is a crash: the client restarts
// it at the next use, and three crashes in the window disable it; every
// lost service is stopped through the shell.
func TestAndroidCrashRestartDisable(t *testing.T) {
	f := withFakeShell(t)
	c := androidClient(remote.Options{})
	defer c.Shutdown()
	if _, err := c.Probe(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if i > 0 {
			time.Sleep(time.Duration(100<<(i-1)) * time.Millisecond) // the restart backoff
			if err := openFake(c); errors.Is(err, remote.ErrDisabled) {
				t.Fatalf("disabled after %d crashes", i)
			}
		}
		if err := c.Inject(remote.TestCrash); err != nil {
			t.Fatalf("inject %d: %v", i, err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for c.Crashes.Load() < int32(i+1) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if c.Crashes.Load() != int32(i+1) {
			t.Fatalf("crash %d not seen", i)
		}
	}
	if !c.Disabled() {
		t.Fatal("not disabled after 3 crashes")
	}
	if got := f.starts.Load(); got != 3 {
		t.Fatalf("%d starts, want 3", got)
	}
	if got := f.stops.Load(); got != 3 {
		t.Fatalf("%d stops, want 3", got)
	}
	if err := openFake(c); !errors.Is(err, remote.ErrDisabled) {
		t.Fatalf("open when disabled: %v", err)
	}
}

// A hung service misses the call deadline: the client kills it (closes
// the socket and asks the shell to stop it) and the next use restarts it.
func TestAndroidHangKills(t *testing.T) {
	f := withFakeShell(t)
	o := androidOptions
	o.OpenTimeout = 300 * time.Millisecond
	c := androidClient(o)
	defer c.Shutdown()
	if _, err := c.Probe(); err != nil {
		t.Fatal(err)
	}
	if err := c.Inject(remote.TestHang); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := openFake(c); !errors.Is(err, remote.ErrLost) {
		t.Fatalf("open on a hung service: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("deadline took %v", d)
	}
	if f.stops.Load() != 1 || c.Crashes.Load() != 1 {
		t.Fatalf("stops %d, crashes %d", f.stops.Load(), c.Crashes.Load())
	}
	time.Sleep(150 * time.Millisecond) // backoff
	openFake(c)
	if f.starts.Load() != 2 {
		t.Fatalf("%d starts after the hang", f.starts.Load())
	}
}

// A shell without the service (or no shell connection) turns the helper
// off without counting a crash; other start errors are crashes.
func TestAndroidUnavailable(t *testing.T) {
	f := withFakeShell(t)
	f.err = fmt.Errorf("%w: test", androidenv.ErrMediaUnavailable)
	c := androidClient(remote.Options{})
	if _, err := c.Probe(); err == nil {
		t.Fatal("probe succeeded")
	}
	if !c.Disabled() || c.Crashes.Load() != 0 {
		t.Fatalf("disabled %v, crashes %d", c.Disabled(), c.Crashes.Load())
	}

	f2 := withFakeShell(t)
	f2.err = errors.New("android: shell request timed out")
	c2 := androidClient(remote.Options{})
	c2.Probe()
	if c2.Disabled() || c2.Crashes.Load() != 1 {
		t.Fatalf("timeout: disabled %v, crashes %d", c2.Disabled(), c2.Crashes.Load())
	}
}

// A region smaller than asked is refused before it is mapped.
func TestAndroidShortRegion(t *testing.T) {
	f := withFakeShell(t)
	f.short = true
	if _, err := launchAndroid(3 * 16 << 20); err == nil {
		t.Fatal("short region accepted")
	}
	if f.stops.Load() != 1 {
		t.Fatalf("%d stops", f.stops.Load())
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	if _, err := mapShm(pr, 1<<20); err == nil {
		t.Fatal("a pipe mapped as shared memory")
	}
}

// TestAndroidWatchConnWriteDeadline verifies that Android's watchConn forwards
// SetWriteDeadline to its underlying StreamConn under backpressure.
func TestAndroidWatchConnWriteDeadline(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	wc := &watchConn{Conn: remote.StreamConn(a), dead: func() {}}
	if err := wc.SetWriteDeadline(time.Now().Add(25 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	err := wc.Send([]byte("blocked"))
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("Send err = %v, want os.ErrDeadlineExceeded", err)
	}
}
