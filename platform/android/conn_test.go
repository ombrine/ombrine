//go:build linux

package android

import (
	"fmt"
	"image"
	"image/color"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"browser/platform/internal/hostsvc"
	"browser/platform/internal/ptypes"
)

// fakeShell plays the Java shell's side of the protocol.
type fakeShell struct {
	t  *testing.T
	c  *net.UnixConn
	fr framer
}

func (s *fakeShell) send(typ uint32, p []byte) {
	if _, err := s.c.Write(encode(typ, 0, p)); err != nil {
		s.t.Fatal(err)
	}
}

// recv returns the next message of type typ, skipping LOG and others.
func (s *fakeShell) recv(typ uint32) msg {
	s.t.Helper()
	s.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64<<10)
	oob := make([]byte, syscall.CmsgSpace(4*MaxFDs))
	for {
		for {
			m, ok, err := s.fr.next()
			if err != nil {
				s.t.Fatal(err)
			}
			if !ok {
				break
			}
			if m.typ == typ {
				return m
			}
			closeFDs(m.fds)
		}
		n, oobn, _, _, err := s.c.ReadMsgUnix(buf, oob)
		if err != nil {
			s.t.Fatalf("waiting for message %d: %v", typ, err)
		}
		var fds []int
		if oobn > 0 {
			cms, _ := syscall.ParseSocketControlMessage(oob[:oobn])
			for i := range cms {
				f, _ := syscall.ParseUnixRights(&cms[i])
				fds = append(fds, f...)
			}
		}
		s.fr.feed(buf[:n], fds)
	}
}

func configMsg(w, h int) []byte {
	return new(enc).i32(w).i32(h).i32(320000).i32(1000).u32(0).i32(w).i32(h + 100).
		i32(0).i32(50).i32(0).i32(50).i32(0).i32(1).b
}

func nextEvent(t *testing.T, w *Window, match func(ptypes.Event) bool) ptypes.Event {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-w.Events():
			if !ok {
				t.Fatal("event channel closed")
			}
			if match(e) {
				return e
			}
		case <-timeout:
			t.Fatal("event not delivered")
		}
	}
}

func TestShellSession(t *testing.T) {
	exitAfterLoss = 0
	defer hostsvc.Set(nil)
	dir, err := os.MkdirTemp("", "omb")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s.sock")
	token := "00112233445566778899aabbccddeeff"
	pr, pw := io.Pipe()
	go fmt.Fprintln(pw, token)
	shc := make(chan *fakeShell, 1)
	go func() {
		for i := 0; i < 500; i++ {
			c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
			if err == nil {
				s := &fakeShell{t: t, c: c}
				s.send(sHello, new(enc).u32(ProtocolVersion).u32(37).str(token).b)
				s.recv(gHello)
				s.send(sConfig, configMsg(64, 32))
				shc <- s
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		shc <- nil
	}()
	w, err := openAt(path, pr)
	if err != nil {
		t.Fatal(err)
	}
	sh := <-shc
	if sh == nil {
		t.Fatal("fake shell could not connect")
	}
	if ww, hh := w.Size(); ww != 64 || hh != 32 || w.ScaleFactor() != 2 {
		t.Fatalf("size %dx%d scale %v", ww, hh, w.ScaleFactor())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("socket file left behind: %v", err)
	}

	// frames through the shared buffers
	bm := sh.recv(gBuffers)
	if len(bm.fds) != 1 {
		t.Fatalf("BUFFERS with %d fds", len(bm.fds))
	}
	d := newDec(bm.p)
	bw, bh, stride, gen, nbuf, size := d.i32(), d.i32(), d.i32(), d.u32(), d.u32(), d.i32()
	if bw != 64 || bh != 32 || stride != 256 || nbuf != numBuffers || size != numBuffers*32*256 {
		t.Fatalf("buffers %d %d %d %d %d", bw, bh, stride, nbuf, size)
	}
	mem, err := syscall.Mmap(bm.fds[0], 0, size, syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Munmap(mem)
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	img.Set(5, 7, color.RGBA{1, 2, 3, 255})
	if err := w.Present(img, img.Rect); err != nil {
		t.Fatal(err)
	}
	fm := sh.recv(gFrame)
	d = newDec(fm.p)
	if g := d.u32(); g != gen {
		t.Fatalf("frame gen %d, want %d", g, gen)
	}
	buf := int(d.u32())
	o := buf*32*256 + 7*256 + 5*4
	if mem[o] != 1 || mem[o+1] != 2 || mem[o+2] != 3 {
		t.Fatalf("pixel %v", mem[o:o+4])
	}
	sh.send(sAck, new(enc).u32(gen).u32(uint32(buf)).b)

	// clipboard request and reply
	got := make(chan string, 1)
	go func() { s, _ := w.ReadClipboard(); got <- s }()
	rq := sh.recv(gRequest)
	d = newDec(rq.p)
	id, kind := d.u32(), d.u32()
	if kind != reqClipboard {
		t.Fatalf("request kind %d", kind)
	}
	sh.send(sReply, new(enc).u32(id).u32(replyOK).u32(1).str("copied").b)
	if s := <-got; s != "copied" {
		t.Fatalf("clipboard %q", s)
	}

	// a tap becomes a left click
	sh.send(sTouch, touchMsg(actDown, 0, 100, [3]float32{10, 12, 0}))
	sh.send(sTouch, touchMsg(actUp, 0, 150, [3]float32{10, 12, 0}))
	e := nextEvent(t, w, func(e ptypes.Event) bool {
		m, ok := e.(ptypes.MouseEvent)
		return ok && m.Kind == ptypes.MouseDown
	}).(ptypes.MouseEvent)
	if e.X != 10 || e.Y != 12 || e.Button != ptypes.ButtonLeft {
		t.Fatalf("tap %+v", e)
	}

	// rotation: new buffers, Resize
	sh.send(sConfig, configMsg(32, 64))
	nextEvent(t, w, func(e ptypes.Event) bool { r, ok := e.(ptypes.ResizeEvent); return ok && r.W == 32 })
	bm2 := sh.recv(gBuffers)
	closeFDs(bm2.fds)

	// back, intents
	sh.send(sBack, nil)
	nextEvent(t, w, func(e ptypes.Event) bool { c, ok := e.(ptypes.CommandEvent); return ok && c.Name == ptypes.CommandBack })
	sh.send(sIntent, new(enc).u32(1).str("javascript:alert(1)").b)
	sh.send(sIntent, new(enc).u32(2).str("hello world").b)
	ou := nextEvent(t, w, func(e ptypes.Event) bool { _, ok := e.(ptypes.OpenURLEvent); return ok }).(ptypes.OpenURLEvent)
	if ou.Kind != ptypes.OpenSearch || ou.Text != "hello world" {
		t.Fatalf("intent %+v (the javascript: URL must be dropped)", ou)
	}

	// a malformed stream closes the connection: CloseEvent, then the
	// channel closes
	sh.c.Write(encode(sConfig, 0, nil)[:8])
	sh.c.Write([]byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0})
	sh.c.Close()
	nextEvent(t, w, func(e ptypes.Event) bool { _, ok := e.(ptypes.CloseEvent); return ok })
	for range w.Events() {
	}
	_ = w.Present(img, img.Rect) // must not hang once the shell is gone
}

func TestBadToken(t *testing.T) {
	dir, _ := os.MkdirTemp("", "omb")
	path := filepath.Join(dir, "s.sock")
	pr, pw := io.Pipe()
	go fmt.Fprintln(pw, "00112233445566778899aabbccddeeff")
	go func() {
		for i := 0; i < 500; i++ {
			c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
			if err == nil {
				c.Write(encode(sHello, 0, new(enc).u32(1).u32(37).str("ffffffffffffffffffffffffffffffff").b))
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if _, err := openAt(path, pr); err == nil {
		t.Fatal("wrong token accepted")
	}
}

func TestLifecycleStoppedThenResumedAndSecure(t *testing.T) {
	exitAfterLoss = 0
	defer hostsvc.Set(nil)
	dir, err := os.MkdirTemp("", "omb-lc")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s.sock")
	token := "00112233445566778899aabbccddeeff"
	pr, pw := io.Pipe()
	go fmt.Fprintln(pw, token)
	shc := make(chan *fakeShell, 1)
	go func() {
		for i := 0; i < 500; i++ {
			c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
			if err == nil {
				s := &fakeShell{t: t, c: c}
				s.send(sHello, new(enc).u32(ProtocolVersion).u32(37).str(token).b)
				s.recv(gHello)
				s.send(sConfig, configMsg(32, 32))
				shc <- s
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		shc <- nil
	}()
	w, err := openAt(path, pr)
	if err != nil {
		t.Fatal(err)
	}
	sh := <-shc
	defer sh.c.Close()
	bm := sh.recv(gBuffers)
	closeFDs(bm.fds)

	// Transition Stopped -> Resumed directly (no Started in between, as can
	// happen on reconnect replay): must emit ExposeEvent and allow Present.
	sh.send(sLifecycle, new(enc).u32(uint32(ptypes.LifecycleStopped)).b)
	nextEvent(t, w, func(e ptypes.Event) bool {
		lc, ok := e.(ptypes.LifecycleEvent)
		return ok && lc.State == ptypes.LifecycleStopped
	})
	sh.send(sLifecycle, new(enc).u32(uint32(ptypes.LifecycleResumed)).b)
	nextEvent(t, w, func(e ptypes.Event) bool {
		_, ok := e.(ptypes.ExposeEvent)
		return ok
	})
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	if err := w.Present(img, img.Rect); err != nil {
		t.Fatal(err)
	}
	fm := sh.recv(gFrame)
	d := newDec(fm.p)
	gen, buf := d.u32(), d.u32()
	sh.send(sAck, new(enc).u32(gen).u32(buf).b)

	// WindowSecurer (FLAG_SECURE): deduplicated toggle messages.
	w.SetSecure(true)
	w.SetSecure(true) // deduped
	sm := sh.recv(gSecure)
	if v, ok := parseU32(sm.p); !ok || v != 1 {
		t.Fatalf("expected gSecure=1, got %v %v", v, ok)
	}
	w.SetSecure(false)
	sm = sh.recv(gSecure)
	if v, ok := parseU32(sm.p); !ok || v != 0 {
		t.Fatalf("expected gSecure=0, got %v %v", v, ok)
	}
}
