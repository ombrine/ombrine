//go:build linux

package pipewire

import (
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// Live test against a PipeWire daemon. It never touches the session's
// daemon: it runs only when BROWSER_PIPEWIRE_TEST_SOCKET names the socket
// of a private daemon (see platform/TODO.md "Capture" for the config
// with a videotestsrc node), and consumes the video source named by
// BROWSER_PIPEWIRE_TEST_NODE (default "test-video"). With
// BROWSER_PIPEWIRE_RECORD=file it also records the exchange for the
// replay test (strings that could identify the host are redacted).

func dialTestSocket(t *testing.T, path string) int {
	t.Helper()
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.File()
	c.Close()
	if err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Dup(int(f.Fd()))
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	return fd
}

func TestLiveDaemon(t *testing.T) {
	path := os.Getenv("BROWSER_PIPEWIRE_TEST_SOCKET")
	if path == "" {
		t.Skip("BROWSER_PIPEWIRE_TEST_SOCKET not set")
	}
	name := os.Getenv("BROWSER_PIPEWIRE_TEST_NODE")
	if name == "" {
		name = "test-video"
	}
	src, err := ListVideoSources(dialTestSocket(t, path))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("video sources: %+v", src)
	node := uint32(AnyNode)
	for _, s := range src {
		if s.Name == name {
			node = s.ID
		}
	}
	if node == AnyNode {
		t.Fatalf("no video source named %q", name)
	}
	var rec *recorder
	if p := os.Getenv("BROWSER_PIPEWIRE_RECORD"); p != "" {
		rec = newRecorder()
		defer func() {
			if err := os.WriteFile(p, rec.bytes(), 0o644); err != nil {
				t.Error(err)
			}
		}()
	}
	want := ptypes.VideoFormat{Width: 320, Height: 240, FPS: 30}
	if p := os.Getenv("BROWSER_PIPEWIRE_TEST_PIX"); p != "" {
		for i := ptypes.PixI420; i <= ptypes.PixRGB24; i++ {
			if i.String() == p {
				want.Pix = i
			}
		}
	}
	o := Options{LinkFallback: 500 * time.Millisecond}
	if rec != nil {
		o.trace = rec.trace
	}
	start := time.Now()
	c, err := ConsumeWith(dialTestSocket(t, path), node, want, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("negotiated %v in %v", c.Format(), time.Since(start))
	frames := make(chan ptypes.RawFrame, 64)
	if err := c.Start(func(f *ptypes.RawFrame) {
		if err := f.Validate(); err != nil {
			t.Errorf("invalid frame: %v", err)
		}
		g := *f
		for i := range g.Planes {
			g.Planes[i] = append([]byte(nil), f.Planes[i]...)
		}
		select {
		case frames <- g:
		default:
		}
	}); err != nil {
		t.Fatal(err)
	}
	n := 0
	first := time.Time{}
	timeout := time.After(10 * time.Second)
	for n < 30 {
		select {
		case f := <-frames:
			if n == 0 {
				first = time.Now()
				t.Logf("first frame %v strides %v plane0 %d bytes, after %v", f.Format, f.Strides, len(f.Planes[0]), time.Since(start))
			}
			if f.Format.Width != c.Format().Width || f.Format.Height != c.Format().Height {
				t.Errorf("frame %v vs format %v", f.Format, c.Format())
			}
			n++
		case <-timeout:
			t.Fatalf("only %d frames in 10 s", n)
		case <-c.Done():
			t.Fatalf("capture ended: %v", c.Err())
		}
	}
	t.Logf("30 frames in %v (%.1f fps)", time.Since(first), 29/time.Since(first).Seconds())
	c.Close()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done not closed after Close")
	}
}

// recorder writes a text trace of an exchange: one line per message,
// "> id op hexpayload" (sent) or "< id op seq hexpayload fds" (received),
// where fds lists "mem:<size>" or "event" per fd.
type recorder struct {
	lines  []string
	redact []string
}

func newRecorder() *recorder {
	r := &recorder{}
	if h, err := os.Hostname(); err == nil && h != "" {
		r.redact = append(r.redact, h)
	}
	for _, k := range []string{"USER", "LOGNAME", "HOME"} {
		if v := os.Getenv(k); len(v) > 2 {
			r.redact = append(r.redact, v)
		}
	}
	return r
}

func (r *recorder) clean(v any) any {
	switch x := v.(type) {
	case string:
		for _, s := range r.redact {
			if strings.Contains(x, s) {
				return "redacted"
			}
		}
		if strings.Contains(x, "/home/") || strings.Contains(x, "/run/user/") || isMachineID(x) {
			return "redacted"
		}
		return x
	case Struct:
		out := make(Struct, len(x))
		for i, f := range x {
			out[i] = r.clean(f)
		}
		return out
	case Object:
		out := x
		out.Props = make([]Prop, len(x.Props))
		for i, p := range x.Props {
			out.Props[i] = Prop{Key: p.Key, Flags: p.Flags, Value: r.clean(p.Value)}
		}
		return out
	}
	return v
}

func (r *recorder) trace(out bool, m *message) {
	p := m.Payload
	if v, _, err := Decode(p); err == nil {
		if b, err := Encode(r.clean(v)); err == nil {
			p = b
		}
	}
	if out {
		r.lines = append(r.lines, fmt.Sprintf("> %d %d %x", m.ID, m.Opcode, p))
		return
	}
	var fds []string
	for _, fd := range m.Fds {
		var st syscall.Stat_t
		if fd >= 0 && syscall.Fstat(fd, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFREG {
			fds = append(fds, fmt.Sprintf("mem:%d", st.Size))
		} else {
			fds = append(fds, "event")
		}
	}
	r.lines = append(r.lines, fmt.Sprintf("< %d %d %d %x %s", m.ID, m.Opcode, m.Seq, p, strings.Join(fds, ",")))
}

func (r *recorder) bytes() []byte { return []byte(strings.Join(r.lines, "\n") + "\n") }

func isMachineID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
