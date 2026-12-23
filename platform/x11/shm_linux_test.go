//go:build linux

package x11

import (
	"image"
	"image/color"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/ptypes"
)

// Fake-server tests of the MIT-SHM path: the server end of a unix
// socketpair receives the client's file descriptors (SCM_RIGHTS) and
// misbehaves in various ways. Every misbehaviour must end in PutImage (or
// a returned error), never a crash or a hang.

const fakeShmMajor = 140

// fdServer reads requests and the file descriptors sent with them.
type fdServer struct {
	uc  *net.UnixConn
	buf []byte
	fds []int
	seq int
}

func (s *fdServer) fill(n int) error {
	for len(s.buf) < n {
		b := make([]byte, 64<<10)
		oob := make([]byte, 256)
		k, oobn, _, _, err := s.uc.ReadMsgUnix(b, oob)
		if oobn > 0 {
			if msgs, e := syscall.ParseSocketControlMessage(oob[:oobn]); e == nil {
				for _, m := range msgs {
					if fds, e := syscall.ParseUnixRights(&m); e == nil {
						s.fds = append(s.fds, fds...)
					}
				}
			}
		}
		if k > 0 {
			s.buf = append(s.buf, b[:k]...)
		}
		if err != nil || k <= 0 {
			if err == nil {
				err = io.EOF
			}
			return err
		}
	}
	return nil
}

// next returns the next request (big requests unwrapped) and counts its
// sequence number.
func (s *fdServer) next() ([]byte, error) {
	if err := s.fill(4); err != nil {
		return nil, err
	}
	n := int(le.Uint16(s.buf[2:])) * 4
	hdr := 4
	if n == 0 {
		if err := s.fill(8); err != nil {
			return nil, err
		}
		n = int(le.Uint32(s.buf[4:])) * 4
		hdr = 8
	}
	if n < hdr {
		return nil, io.ErrUnexpectedEOF
	}
	if err := s.fill(n); err != nil {
		return nil, err
	}
	r := append([]byte{s.buf[0], s.buf[1], 0, 0}, s.buf[hdr:n]...)
	s.buf = s.buf[n:]
	s.seq++
	return r, nil
}

func (s *fdServer) reply(body []byte) {
	r := make([]byte, 32)
	r[0] = 1
	le.PutUint16(r[2:], uint16(s.seq))
	copy(r[8:], body)
	s.uc.Write(r)
}

func (s *fdServer) xerror(code byte, major byte, minor uint16) {
	r := make([]byte, 32)
	r[0], r[1] = 0, code
	le.PutUint16(r[2:], uint16(s.seq))
	le.PutUint16(r[8:], minor)
	r[10] = major
	s.uc.Write(r)
}

func (s *fdServer) takeFD() int {
	if len(s.fds) == 0 {
		return -1
	}
	fd := s.fds[0]
	s.fds = s.fds[1:]
	return fd
}

// fakeUnixServer is fakeServer over a unix socketpair.
func fakeUnixServer(t *testing.T, script func(s *fdServer)) (*conn, error) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Skip("socketpair:", err)
	}
	toConn := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "sock")
		defer f.Close()
		c, err := net.FileConn(f)
		if err != nil {
			t.Fatal(err)
		}
		return c.(*net.UnixConn)
	}
	cli, srv := toConn(fds[0]), toConn(fds[1])
	done := make(chan struct{})
	t.Cleanup(func() { srv.Close(); <-done })
	go func() {
		defer close(done)
		defer srv.Close()
		s := &fdServer{uc: srv}
		defer func() {
			for _, fd := range s.fds {
				syscall.Close(fd)
			}
		}()
		if err := s.fill(12); err != nil {
			return
		}
		n := int(le.Uint16(s.buf[6:])) + int(le.Uint16(s.buf[8:]))
		n += pad4(int(le.Uint16(s.buf[6:]))) + pad4(int(le.Uint16(s.buf[8:])))
		if err := s.fill(12 + n); err != nil {
			return
		}
		s.buf = s.buf[12+n:]
		body := buildSetup()
		for len(body)%4 != 0 {
			body = append(body, 0)
		}
		reply := []byte{1, 0, 11, 0, 0, 0, 0, 0}
		le.PutUint16(reply[6:], uint16(len(body)/4))
		srv.Write(append(reply, body...))
		script(s)
	}()
	c, err := newConn(cli, "", nil, 0)
	if c != nil {
		c.logf = t.Logf
	}
	return c, err
}

// shmBehaviour configures the fake MIT-SHM server.
type shmBehaviour struct {
	version     [2]uint16 // ShmQueryVersion reply
	shortQuery  bool      // ShmQueryVersion answered with an error
	refuseFD    bool      // BadAccess for ShmAttachFd
	refuseSysV  bool      // BadAccess for ShmAttach
	failPut     int       // BadValue for the n-th ShmPutImage (1-based; 0 never)
	stallAfter  int       // stop answering after the n-th ShmPutImage (0 never)
	hangupAfter int       // close the connection after the n-th ShmPutImage (0 never)
	truncate    bool      // try to shrink received memfds
}

type shmLog struct {
	mu         sync.Mutex
	puts       []image.Rectangle // ShmPutImage destination rectangles
	putImages  int               // core PutImage requests
	attachFD   int
	attachSysV int
	detach     int
	truncErr   []error
	pixels     []color.RGBA // first pixel of each ShmPutImage, read from the segment
}

func runShmServer(b shmBehaviour, lg *shmLog) func(s *fdServer) {
	return func(s *fdServer) {
		maps := map[uint32][]byte{}
		defer func() {
			for _, m := range maps {
				syscall.Munmap(m)
			}
		}()
		puts := 0
		stalled := false
		for {
			r, err := s.next()
			if err != nil {
				return
			}
			if stalled {
				continue
			}
			switch {
			case r[0] == opQueryExtension:
				name := string(r[8 : 8+int(le.Uint16(r[4:]))])
				if name == "MIT-SHM" {
					s.reply([]byte{1, fakeShmMajor, 0, 0})
				} else {
					s.reply(nil)
				}
			case r[0] == opGetInputFocus:
				s.reply(nil)
			case r[0] == opPutImage:
				lg.mu.Lock()
				lg.putImages++
				lg.mu.Unlock()
			case r[0] == fakeShmMajor && r[1] == shmQueryVersion:
				if b.shortQuery {
					s.xerror(17, fakeShmMajor, shmQueryVersion)
					continue
				}
				body := make([]byte, 8)
				le.PutUint16(body[0:], b.version[0])
				le.PutUint16(body[2:], b.version[1])
				s.reply(body)
			case r[0] == fakeShmMajor && r[1] == shmAttachFd:
				fd := s.takeFD()
				lg.mu.Lock()
				lg.attachFD++
				lg.mu.Unlock()
				if fd < 0 || b.refuseFD {
					if fd >= 0 {
						syscall.Close(fd)
					}
					s.xerror(10, fakeShmMajor, shmAttachFd)
					continue
				}
				if b.truncate {
					err := syscall.Ftruncate(fd, 0)
					lg.mu.Lock()
					lg.truncErr = append(lg.truncErr, err)
					lg.mu.Unlock()
				}
				var st syscall.Stat_t
				if syscall.Fstat(fd, &st) == nil && st.Size > 0 {
					if m, err := syscall.Mmap(fd, 0, int(st.Size), syscall.PROT_READ, syscall.MAP_SHARED); err == nil {
						maps[le.Uint32(r[4:])] = m
					}
				}
				syscall.Close(fd)
			case r[0] == fakeShmMajor && r[1] == shmAttach:
				lg.mu.Lock()
				lg.attachSysV++
				lg.mu.Unlock()
				if b.refuseSysV {
					s.xerror(10, fakeShmMajor, shmAttach)
				}
			case r[0] == fakeShmMajor && r[1] == shmDetach:
				lg.mu.Lock()
				lg.detach++
				lg.mu.Unlock()
			case r[0] == fakeShmMajor && r[1] == shmPutImage:
				puts++
				dst := image.Rectangle{Min: image.Pt(int(int16(le.Uint16(r[24:]))), int(int16(le.Uint16(r[26:]))))}
				dst.Max = dst.Min.Add(image.Pt(int(le.Uint16(r[20:])), int(le.Uint16(r[22:]))))
				lg.mu.Lock()
				lg.puts = append(lg.puts, dst)
				if m := maps[le.Uint32(r[32:])]; len(m) >= 4 {
					off := le.Uint32(r[36:])
					if int(off)+4 <= len(m) {
						lg.pixels = append(lg.pixels, color.RGBA{m[off+2], m[off+1], m[off], m[off+3]})
					}
				}
				lg.mu.Unlock()
				if puts == b.failPut {
					s.xerror(2, fakeShmMajor, shmPutImage)
				}
				if puts == b.hangupAfter {
					return
				}
				if puts == b.stallAfter {
					stalled = true
				}
			}
		}
	}
}

func shmTestWindow(t *testing.T, b shmBehaviour, lg *shmLog) *Window {
	t.Helper()
	c, err := fakeUnixServer(t, runShmServer(b, lg))
	if err != nil {
		t.Fatal(err)
	}
	pf := reviewPixfmt(t, 24, 32, 32)
	w := reviewWindow(c, pf)
	t.Cleanup(func() { w.Close() })
	return w
}

func solid(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

func TestShmFakeServer(t *testing.T) {
	lg := &shmLog{}
	w := shmTestWindow(t, shmBehaviour{version: [2]uint16{1, 2}, truncate: true}, lg)
	red := solid(100, 100, color.RGBA{200, 10, 20, 255})
	for i := 0; i < 5; i++ {
		if err := w.Present(red, image.Rect(10, 20, 60, 80)); err != nil {
			t.Fatal(err)
		}
	}
	if m := w.presentMode(); m != "shm-fd" {
		t.Fatalf("present mode %q", m)
	}
	if err := w.c.sync(); err != nil {
		t.Fatal(err)
	}
	lg.mu.Lock()
	defer lg.mu.Unlock()
	if len(lg.puts) != 5 || lg.putImages != 0 || lg.attachFD != 2 {
		t.Fatalf("puts %v, PutImage %d, attachFd %d", lg.puts, lg.putImages, lg.attachFD)
	}
	if lg.puts[0] != image.Rect(10, 20, 60, 80) {
		t.Errorf("ShmPutImage destination %v", lg.puts[0])
	}
	for _, e := range lg.truncErr {
		if e == nil {
			t.Error("the server could shrink the shared memory file (not sealed)")
		}
	}
	for _, p := range lg.pixels {
		if p != (color.RGBA{200, 10, 20, 255}) {
			t.Errorf("segment pixel %v", p)
		}
	}
}

// Refused attaches (fd and SysV) fall back to PutImage.
func TestShmFakeServerRefusesAttach(t *testing.T) {
	for _, b := range []shmBehaviour{
		{version: [2]uint16{1, 2}, refuseFD: true, refuseSysV: true},
		{version: [2]uint16{1, 1}, refuseSysV: true},
		{version: [2]uint16{0, 0}},
		{shortQuery: true},
	} {
		lg := &shmLog{}
		w := shmTestWindow(t, b, lg)
		img := solid(64, 64, color.RGBA{1, 2, 3, 255})
		for i := 0; i < 3; i++ {
			if err := w.Present(img, img.Rect); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.c.sync(); err != nil {
			t.Fatal(err)
		}
		if m := w.presentMode(); m != "putimage" {
			t.Errorf("%+v: present mode %q", b, m)
		}
		lg.mu.Lock()
		if lg.putImages != 3 || len(lg.puts) != 0 {
			t.Errorf("%+v: PutImage %d, ShmPutImage %d", b, lg.putImages, len(lg.puts))
		}
		lg.mu.Unlock()
	}
}

// An X error for a ShmPutImage turns shared memory off, the frame is
// reported for repaint and later frames use PutImage.
func TestShmFakeServerPutError(t *testing.T) {
	lg := &shmLog{}
	w := shmTestWindow(t, shmBehaviour{version: [2]uint16{1, 2}, failPut: 1}, lg)
	img := solid(64, 64, color.RGBA{1, 2, 3, 255})
	for i := 0; i < 4; i++ {
		if err := w.Present(img, image.Rect(0, 0, 32, 32)); err != nil {
			t.Fatal(err)
		}
	}
	if m := w.presentMode(); m != "putimage" {
		t.Errorf("present mode %q", m)
	}
	waitEvent(t, w, "expose of the failed frame", func(e ptypes.Event) bool {
		ex, ok := e.(ptypes.ExposeEvent)
		return ok && ex.Rect == image.Rect(0, 0, 32, 32)
	})
	if err := w.c.sync(); err != nil {
		t.Fatal(err)
	}
	lg.mu.Lock()
	defer lg.mu.Unlock()
	if lg.putImages < 2 || lg.detach == 0 {
		t.Errorf("PutImage %d, ShmPutImage %d, detach %d", lg.putImages, len(lg.puts), lg.detach)
	}
}

// A server that stops answering costs one reply timeout (then PutImage);
// one that hangs up makes Present fail at once. Neither hangs.
func TestShmFakeServerStallAndHangup(t *testing.T) {
	reviewTimeouts(t, 300*time.Millisecond)
	for _, b := range []shmBehaviour{
		{version: [2]uint16{1, 2}, stallAfter: 1},
		{version: [2]uint16{1, 2}, hangupAfter: 2},
	} {
		lg := &shmLog{}
		w := shmTestWindow(t, b, lg)
		img := solid(64, 64, color.RGBA{1, 2, 3, 255})
		start := time.Now()
		var err error
		for i := 0; i < 6 && err == nil; i++ {
			err = w.Present(img, img.Rect)
		}
		if b.hangupAfter > 0 && err == nil {
			t.Errorf("%+v: Present kept succeeding", b)
		}
		if b.stallAfter > 0 && w.presentMode() != "putimage" {
			t.Errorf("%+v: still using shared memory", b)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%+v: Present took %v", b, d)
		}
		w.Close()
		// After Close the segments are gone; Present must not touch them.
		if err := w.Present(img, img.Rect); err == nil {
			t.Errorf("%+v: Present after Close succeeded", b)
		}
	}
}

// Resizing grows (and shrinks) the segments; frames larger than the
// bound use PutImage.
func TestShmFakeServerResize(t *testing.T) {
	lg := &shmLog{}
	w := shmTestWindow(t, shmBehaviour{version: [2]uint16{1, 2}}, lg)
	for _, sz := range []int{16, 400, 1000, 50} {
		w.mu.Lock()
		w.w, w.h = sz, sz
		w.mu.Unlock()
		img := solid(sz, sz, color.RGBA{9, 8, 7, 255})
		for i := 0; i < 2; i++ {
			if err := w.Present(img, img.Rect); err != nil {
				t.Fatal(err)
			}
		}
		w.presentMu.Lock()
		for i, s := range w.shm.segs {
			if need := w.pf.stride(sz) * sz; len(s.data) < need || len(s.data) > 2*need+2*shmAllocQuantum {
				t.Errorf("size %d: segment %d has %d bytes", sz, i, len(s.data))
			}
		}
		w.presentMu.Unlock()
	}
	if err := w.c.sync(); err != nil {
		t.Fatal(err)
	}
	lg.mu.Lock()
	defer lg.mu.Unlock()
	if lg.putImages != 0 || len(lg.puts) != 8 || lg.detach < 4 {
		t.Errorf("PutImage %d, ShmPutImage %d, detach %d", lg.putImages, len(lg.puts), lg.detach)
	}
	for _, p := range lg.pixels {
		if p != (color.RGBA{9, 8, 7, 255}) {
			t.Errorf("segment pixel %v", p)
			break
		}
	}
}

// TestX11ShmModes checks pixels presented through each path on a real
// server (BROWSER_X11_TEST_DISPLAY): memfd segments, SysV segments and
// PutImage, with dirty rectangles and a resize.
func TestX11ShmModes(t *testing.T) {
	testDisplay(t)
	for _, mode := range []string{"shm-fd", "shm-sysv", "putimage"} {
		t.Run(mode, func(t *testing.T) {
			oldFD, oldShm := useShmFD, useMITSHM
			t.Cleanup(func() { useShmFD, useMITSHM = oldFD, oldShm })
			useShmFD, useMITSHM = mode == "shm-fd", mode != "putimage"
			win, el := openTest(t, 320, 200)
			waitExpose(t, win)
			img := pattern(320, 200)
			if err := win.Present(img, img.Rect); err != nil {
				t.Fatal(err)
			}
			if m := win.presentMode(); m != mode {
				t.Skipf("server gave %s, want %s", m, mode)
			}
			got, err := win.Capture(img.Rect)
			if err != nil {
				t.Fatal(err)
			}
			compare(t, got, img, img.Rect)
			// Several dirty rectangles in a row (both segments in turn).
			for i := 0; i < 5; i++ {
				r := image.Rect(10*i, 7*i, 10*i+33, 7*i+21)
				for y := r.Min.Y; y < r.Max.Y; y++ {
					for x := r.Min.X; x < r.Max.X; x++ {
						img.SetRGBA(x, y, color.RGBA{uint8(40 * i), 255, uint8(x), 255})
					}
				}
				if err := win.Present(img, r); err != nil {
					t.Fatal(err)
				}
			}
			got, err = win.Capture(img.Rect)
			if err != nil {
				t.Fatal(err)
			}
			compare(t, got, img, img.Rect)
			// Grow the window: the segments are reallocated.
			win.c.sendVoid(newReq(opConfigureWindow, 0, 12).u32(win.id).u16(0xc).zero(2).u32(500).u32(400))
			waitEvent(t, win, "resize", func(e ptypes.Event) bool {
				r, ok := e.(ptypes.ResizeEvent)
				return ok && r.W == 500 && r.H == 400
			})
			big := pattern(500, 400)
			if err := win.Present(big, big.Rect); err != nil {
				t.Fatal(err)
			}
			got, err = win.Capture(big.Rect)
			if err != nil {
				t.Fatal(err)
			}
			compare(t, got, big, big.Rect)
			if m := win.presentMode(); m != mode {
				t.Errorf("mode changed to %s", m)
			}
			if msgs := el.get(); len(msgs) > 0 {
				t.Errorf("X errors: %v", msgs)
			}
		})
	}
}

// FuzzShmServer answers the client's requests from the fuzz input: each
// request consumes a byte choosing a well-formed reply, an X error, a
// reply with random contents and length, silence, or a hangup. The client
// presents frames of changing sizes through MIT-SHM throughout.
func FuzzShmServer(f *testing.F) {
	old := replyTimeout
	replyTimeout = 200 * time.Millisecond
	f.Cleanup(func() { replyTimeout = old })
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{0, 0, 1, 2, 0, 0, 1, 0, 0, 1})
	f.Add([]byte{0, 0, 2, 0xff, 0xff, 3, 0, 4})
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 5})
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			var mu sync.Mutex // the server goroutine and the client both consume data
			pos := 0
			next := func() byte {
				mu.Lock()
				defer mu.Unlock()
				if pos >= len(data) {
					return 0
				}
				pos++
				return data[pos-1]
			}
			c, err := fakeUnixServer(t, func(s *fdServer) {
				for {
					r, err := s.next()
					if err != nil {
						return
					}
					for _, fd := range s.fds {
						syscall.Close(fd)
					}
					s.fds = nil
					switch next() % 6 {
					case 0: // well-formed
						switch {
						case r[0] == opQueryExtension:
							s.reply([]byte{1, fakeShmMajor, 0, 0})
						case r[0] == fakeShmMajor && r[1] == shmQueryVersion:
							s.reply([]byte{1, 0, 2, 0})
						case r[0] == opGetInputFocus:
							s.reply(nil)
						}
					case 1:
						s.xerror(next(), r[0], uint16(r[1]))
					case 2: // reply with random length and body
						n := int(next()) % 8
						rep := make([]byte, 32+4*n)
						rep[0] = 1
						le.PutUint16(rep[2:], uint16(s.seq))
						le.PutUint32(rep[4:], uint32(n))
						for i := 8; i < len(rep); i++ {
							rep[i] = next()
						}
						s.uc.Write(rep)
					case 3: // silence
					case 4: // reply to a stale sequence number
						rep := make([]byte, 32)
						rep[0] = 1
						le.PutUint16(rep[2:], uint16(s.seq-int(next())))
						s.uc.Write(rep)
					case 5:
						return
					}
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			c.logf = func(string, ...any) {}
			w := reviewWindow(c, reviewPixfmt(t, 24, 32, 32))
			go func() {
				for range w.Events() {
				}
			}()
			for i := 0; i < 6; i++ {
				sz := 1 + int(next())%300
				w.mu.Lock()
				w.w, w.h = sz, sz
				w.mu.Unlock()
				img := image.NewRGBA(image.Rect(0, 0, sz, sz))
				if w.Present(img, img.Rect) != nil {
					break
				}
			}
			w.Close()
		}, data)
	})
}
