//go:build linux

package android

import (
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// AND-SR-04: ACTION_POINTER_UP with 1 pointer after pinching must not panic,
// and parseTouch must reject POINTER_DOWN/POINTER_UP with fewer than 2 pointers.
func TestSecGesturePointerUpSinglePointerNoPanic(t *testing.T) {
	// 1. parseTouch must reject actPointerDown / actPointerUp with n < 2.
	if _, ok := parseTouch(touchMsg(actPointerUp, 0, 10, [3]float32{10, 20, 0})); ok {
		t.Errorf("parseTouch accepted actPointerUp with 1 pointer")
	}
	if _, ok := parseTouch(touchMsg(actPointerDown, 0, 10, [3]float32{10, 20, 0})); ok {
		t.Errorf("parseTouch accepted actPointerDown with 1 pointer")
	}

	// 2. Direct call to gestures.handle must also never panic on a 1-pointer actPointerUp.
	g := newGestures(func(ptypes.Event) {}, nil)
	defer g.stop()
	g.handle(touch{action: actDown, ptrs: []touchPointer{{id: 0, x: 10, y: 10, tool: toolFinger}}})
	g.handle(touch{action: actPointerDown, index: 1, ptrs: []touchPointer{
		{id: 0, x: 10, y: 10, tool: toolFinger},
		{id: 1, x: 50, y: 50, tool: toolFinger},
	}})
	// Malformed 1-pointer actPointerUp while pinching.
	g.handle(touch{action: actPointerUp, index: 0, ptrs: []touchPointer{{id: 0, x: 10, y: 10, tool: toolFinger}}})
}

// AND-SR-03: webURL must use WHATWG URL rules (ID-02) and reject empty hosts
// with ports, out-of-range ports, backslashes in authority, control chars, and credentials.
func TestSecWebURLStrict(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"https://example.com/a?b=1#c", true},
		{"http://[::1]:8080/test", true},
		{"http://:80/foo", false},
		{"https://:443/", false},
		{"http://example.com:99999/", false},
		{"http://user:pass@example.com/", false},
		{"http://user@example.com/", false},
		{"http://@example.com/", false},
		{"http://evil.com\\@bank.com/", false},
		{"http://example.com/a\x00b", false},
		{"http://example.com/a\x0bb", false},
		{"http:example.com", false},
		{"javascript:alert(1)", false},
		{"file:///etc/passwd", false},
	}
	for _, tc := range cases {
		if got, ok := webURL(tc.in); ok != tc.want {
			t.Errorf("webURL(%q) = (%q, %v), want %v", tc.in, got, ok, tc.want)
		}
	}
}

// AND-SR-05: opener.OpenFile must refuse Android installer/executable extensions
// and must not block on FIFOs (O_NONBLOCK).
func TestSecOpenFileRefusesInstallersAndFIFO(t *testing.T) {
	dir := t.TempDir()
	// Use a Window with nil conn: refused paths must fail before touching the socket.
	o := opener{w: &Window{}}
	for _, name := range []string{"app.apk", "APP.APK", "bundle.aab", "pack.xapk", "split.apks", "classes.dex"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("PK\x03\x04"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := o.OpenFile(p); err == nil {
			t.Errorf("OpenFile(%q) unexpectedly succeeded", name)
		}
	}

	// A FIFO must fail promptly without blocking.
	fifo := filepath.Join(dir, "pipe.txt")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- o.OpenFile(fifo) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("OpenFile(fifo) succeeded, want error")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("OpenFile(fifo) blocked instead of failing immediately (missing O_NONBLOCK)")
	}

	pub := publisher{w: &Window{}}
	done2 := make(chan error, 1)
	go func() { done2 <- pub.PublishDownload(fifo, "pipe.txt", "text/plain") }()
	select {
	case err := <-done2:
		if err == nil {
			t.Fatal("PublishDownload(fifo) succeeded, want error")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("PublishDownload(fifo) blocked instead of failing immediately (missing O_NONBLOCK)")
	}
}

// AND-SR-06: listenShell must bound the stdin token read so a peer sending
// unbounded data without a newline cannot exhaust memory.
type countingReader struct {
	n   int
	max int
}

func (r *countingReader) Read(p []byte) (int, error) {
	if r.n >= r.max {
		return 0, io.EOF
	}
	k := len(p)
	if r.n+k > r.max {
		k = r.max - r.n
	}
	for i := 0; i < k; i++ {
		p[i] = 'a'
	}
	r.n += k
	return k, nil
}

func TestSecListenShellBoundedTokenRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tok.sock")
	cr := &countingReader{max: 1 << 20} // 1 MiB without newline
	_, _, err := listenShell(path, cr)
	if err == nil {
		t.Fatal("listenShell accepted invalid token")
	}
	if cr.n > 1024 {
		t.Fatalf("listenShell read %d bytes from unbounded stdin, want <= 1024", cr.n)
	}
}

// AND-SR-08: enc.str must never push payload length past MaxPayload when
// called multiple times.
func TestSecEncMultiStringBounded(t *testing.T) {
	big := strings.Repeat("a", MaxPayload)
	e := new(enc).str(big).str("second").str("third")
	if len(e.b) > MaxPayload {
		t.Fatalf("encoded payload length = %d, exceeds MaxPayload (%d)", len(e.b), MaxPayload)
	}
}

// AND-SR-09: memfdCreate must seal the memfd against shrinking so the shell's
// mmap cannot be hit by SIGBUS.
func TestSecMemfdSealedAgainstShrink(t *testing.T) {
	fd, err := memfdCreate("ombrine-seal-test", 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := syscall.Ftruncate(fd, 0); err == nil {
		t.Fatal("Ftruncate(0) succeeded on memfd: missing F_SEAL_SHRINK")
	}
}

// AND-SR-10: describedText must never panic on extreme int32 offsets or
// unexpected negative TextStart.
func TestSecDescribedTextBounds(t *testing.T) {
	w := &Window{
		edState: ptypes.TextInputState{Kind: ptypes.TextInputText, Text: "hello", TextStart: -1},
		edText:  true,
	}
	for _, pair := range [][2]int{
		{math.MinInt32, math.MaxInt32},
		{math.MaxInt32, math.MaxInt32},
		{-100, -50},
		{0, 1000000},
	} {
		_, _ = w.describedText(pair[0], pair[1])
	}
}

// AND-SR-06: deliverReply must serialize channel send with forget() under c.mu
// so concurrent request timeouts cannot leak reply fds.
func TestSecConnDeliverReplyTimeoutNoFDLeak(t *testing.T) {
	c := &conn{pending: map[uint32]chan replyFDs{}, done: make(chan struct{})}
	for i := 0; i < 64; i++ {
		var p [2]int
		if err := syscall.Pipe(p[:]); err != nil {
			t.Fatal(err)
		}
		syscall.Close(p[1])
		id := uint32(i + 1)
		ch := make(chan replyFDs, 1)
		c.mu.Lock()
		c.pending[id] = ch
		c.mu.Unlock()

		done := make(chan struct{})
		go func() {
			c.deliverReply(msg{
				typ: sReply,
				p:   new(enc).u32(id).u32(replyOK).u32(0).b,
				fds: []int{p[0]},
			})
			close(done)
		}()
		c.forget(id)
		select {
		case rf := <-ch:
			closeFDs(rf.fds)
		default:
		}
		<-done
		if !closed(p[0]) {
			syscall.Close(p[0])
			t.Fatalf("iteration %d: fd %d leaked across deliverReply/forget race", i, p[0])
		}
	}
}

// Keep fmt imported if needed for debugging.
var _ = fmt.Sprintf
