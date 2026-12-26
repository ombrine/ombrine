//go:build linux

package ui

import (
	"encoding/binary"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"browser/platform/android"
	"browser/profile/vault"
)

// loginShell is the iOS shell's text input (BrowserView, KeyboardGuard) at
// the other end of the real transport: text names the field that is
// current when it is sent, not the one the picker was opened for. It gets
// no sign that a picker covers the app.
type loginShell struct {
	c             net.Conn
	mu            sync.Mutex // the main thread
	title         string
	seq           uint32 // of the current LOGIN_HINT
	origin        string
	open          bool
	changing      bool   // between LOGIN_HINT and TEXT_INPUT
	between       string // typed at the next LOGIN_HINT, before its TEXT_INPUT
	betweenPasses bool   // the probe's check: as if the shell took that text
	typed         bool   // between was used
}

func be32(v ...uint32) (b []byte) {
	for _, x := range v {
		b = binary.BigEndian.AppendUint32(b, x)
	}
	return b
}

func (s *loginShell) send(typ uint32, p []byte) {
	s.c.Write(append(be32(typ, 0, uint32(len(p))), p...))
}

func (s *loginShell) insertText(text string) {
	if !s.open || s.changing && !s.betweenPasses {
		return
	}
	if s.seq != 0 {
		s.send(24, append(be32(s.seq, uint32(len(text))), text...))
	} else {
		s.send(5, append(be32(1, uint32(len(text))), text...))
	}
}

func (s *loginShell) tap(x, y float32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for a := range uint32(2) {
		s.send(3, be32(a, 0, uint32(time.Now().UnixMilli()), a+1, 0, 1, 0, math.Float32bits(x), math.Float32bits(y),
			math.Float32bits(1-float32(a)), math.Float32bits(10), 1))
	}
}

func (s *loginShell) read() {
	h := make([]byte, 12)
	for {
		if _, err := io.ReadFull(s.c, h); err != nil {
			return
		}
		p := make([]byte, binary.BigEndian.Uint32(h[8:]))
		if _, err := io.ReadFull(s.c, p); err != nil {
			return
		}
		u := func(i int) uint32 { return binary.BigEndian.Uint32(p[4*i:]) }
		s.mu.Lock()
		switch binary.BigEndian.Uint32(h) {
		case 103: // FRAME: release the buffer
			s.send(12, be32(u(0), u(1)))
		case 104:
			s.title = string(p[4:])
		case 105: // TEXT_INPUT
			s.changing = false
			if u(0) == 0 {
				s.open = false
			} else if u(2)&1 != 0 {
				s.open = true
			}
		case 107: // REQUEST: refused
			s.send(17, be32(u(0), 1, 0))
		case 119: // LOGIN_HINT
			s.changing = s.changing || s.seq != 0 && u(2) != s.seq
			s.seq, s.origin = u(2), string(p[16:])
			if s.between != "" {
				s.insertText(s.between)
				s.between, s.typed = "", true
			}
		}
		s.mu.Unlock()
	}
}

func (s *loginShell) is(f func() bool) func() bool {
	return func() bool { s.mu.Lock(); defer s.mu.Unlock(); return f() }
}

// loginShellRun taps the password field of one site, which goes to another
// site after the given time (0: stays), and types a login afterwards, or
// between the two messages about the new field. It returns the title: who
// got the login.
func loginShellRun(t *testing.T, after time.Duration, between, passes bool) string {
	t.Helper()
	useVault(t, vault.OpenMemory(vault.Options{}))
	serve := func(title, attr, script string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<title>`+title+`</title><meta name=viewport content="width=device-width"><body style="margin:0"><form><input id=p type=password autocomplete=current-password `+attr+
				` style="display:block;width:100%;height:200px"><input id=u autocomplete=username style="display:block;width:100%;height:80px"></form><script>p.oninput=()=>{document.title='`+title+` GOT '+p.value};`+script+`</script>`)
		}))
	}
	other := serve("OTHER", "autofocus", "")
	defer other.Close()
	script := ""
	if after > 0 {
		script = `p.onfocus=()=>setTimeout(()=>{location.href='` + other.URL + `/'},` + strconv.Itoa(int(after.Milliseconds())) + `)`
	}
	good := serve("GOOD", "", script)
	defer good.Close()

	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fds[0]), "shell")
	c, err := net.FileConn(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := &loginShell{c: c, betweenPasses: passes}
	s.send(1, be32(android.ProtocolVersion, 0, 0))
	s.send(2, be32(400, 700, 160000, 1000, 0, 400, 700, 0, 0, 0, 0, 0, 1))
	go s.read()
	w, err := android.OpenFD(fds[1], android.OpenOptions{InProcess: true, CacheDir: t.TempDir(), InitialScale: 1})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- Run(Config{Window: w, Home: strings.Replace(good.URL, "127.0.0.1", "localhost", 1) + "/", Scripting: true, Quiet: true})
	}()
	defer func() {
		c.Close()
		w.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}()
	waitUntil(t, "the first site", s.is(func() bool { return strings.HasPrefix(s.title, "GOOD") }))
	time.Sleep(300 * time.Millisecond)
	s.tap(200, 200)
	waitUntil(t, "its keyboard", s.is(func() bool {
		if !s.open || s.changing || !strings.Contains(s.origin, "localhost") {
			return false
		}
		if between {
			s.between = "s3cret"
		}
		return true
	}))
	if after > 0 {
		waitUntil(t, "the other site's field", s.is(func() bool {
			return strings.HasPrefix(s.title, "OTHER") && strings.Contains(s.origin, "127.0.0.1") && !s.changing
		}))
	}
	s.mu.Lock()
	if !between {
		s.insertText("s3cret")
	} else if !s.typed {
		t.Error("nothing was typed between the messages")
	}
	s.mu.Unlock()
	time.Sleep(700 * time.Millisecond)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.title
}

// A login picked for one site and typed when the page has changed to
// another reaches neither.
func TestLoginShellPageChanged(t *testing.T) {
	for _, c := range []struct {
		name            string
		after           time.Duration
		between, passes bool
		want            string
	}{
		{"stays", 0, false, false, "GOOD GOT s3cret"},
		{"redirect", 1500 * time.Millisecond, false, false, "OTHER"},
		{"redirect right after the tap", 200 * time.Millisecond, false, false, "OTHER"},
		{"between the messages", 1500 * time.Millisecond, true, false, "OTHER"},
		{"between the messages, taken", 1500 * time.Millisecond, true, true, "OTHER GOT s3cret"}, // the probe works
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := loginShellRun(t, c.after, c.between, c.passes); !strings.HasPrefix(got, c.want) || strings.Contains(got, "GOT") != strings.Contains(c.want, "GOT") {
				t.Errorf("title %q, want %q", got, c.want)
			}
		})
	}
}
