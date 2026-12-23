package x11

import (
	"bytes"
	"errors"
	"image"
	"math/rand"
	"net"
	"strings"
	"testing"
	"time"

	"browser/platform/headless"
	"browser/platform/internal/ptypes"
)

func TestParseCapID(t *testing.T) {
	for _, tc := range []struct {
		id   string
		want capSource
		bad  bool
	}{
		{id: "", want: capSource{kind: ptypes.DisplayMonitor, monitor: -1}},
		{id: "x11:monitor:0", want: capSource{kind: ptypes.DisplayMonitor}},
		{id: "x11:monitor:3", want: capSource{kind: ptypes.DisplayMonitor, monitor: 3}},
		{id: "x11:window:0x1e00007", want: capSource{kind: ptypes.DisplayWindow, win: 0x1e00007}},
		{id: "x11:window:42", want: capSource{kind: ptypes.DisplayWindow, win: 42}},
		{id: "x11:monitor:-1", bad: true},
		{id: "x11:monitor:01", bad: true},
		{id: "x11:monitor:99999999999", bad: true},
		{id: "x11:window:0", bad: true},
		{id: "x11:window:0x100000000", bad: true},
		{id: "x11:window:zz", bad: true},
		{id: "v4l2:/dev/video0", bad: true},
		{id: "fake-screen-0", bad: true},
	} {
		got, err := parseCapID(tc.id)
		if tc.bad {
			if !errors.Is(err, ptypes.ErrDeviceNotFound) {
				t.Errorf("%q: err %v", tc.id, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%q: %+v %v", tc.id, got, err)
		}
	}
	if id := capWindowID(0x1e00007); id != "x11:window:0x1e00007" {
		t.Errorf("capWindowID %q", id)
	}
}

// addrConn is a net.Conn with a chosen peer address.
type addrConn struct {
	net.Conn
	addr net.Addr
}

func (a addrConn) RemoteAddr() net.Addr { return a.addr }

func TestWindowDisplay(t *testing.T) {
	t.Setenv("DISPLAY", ":7")
	for _, tc := range []struct {
		addr   net.Addr
		screen int
		want   string
	}{
		{&net.UnixAddr{Name: "/tmp/.X11-unix/X91", Net: "unix"}, 0, ":91.0"},
		{&net.UnixAddr{Name: "@/tmp/.X11-unix/X3", Net: "unix"}, 1, ":3.1"},
		{&net.UnixAddr{Name: "/private/tmp/launch-x/org.xquartz:0", Net: "unix"}, 0, "/private/tmp/launch-x/org.xquartz:0.0"},
		{&net.UnixAddr{Name: "/tmp/.X11-unix/Xfoo", Net: "unix"}, 0, ":7"},
		{&net.TCPAddr{IP: net.IPv4(10, 0, 0, 2), Port: 6010}, 0, "tcp/10.0.0.2:10.0"},
		{&net.TCPAddr{IP: net.IPv6loopback, Port: 6001}, 0, "tcp/[::1]:1.0"},
		{&net.TCPAddr{IP: net.IPv4(10, 0, 0, 2), Port: 80}, 0, ":7"},
	} {
		w := &Window{c: &conn{nc: addrConn{addr: tc.addr}, screenNum: tc.screen}}
		got := windowDisplay(w)
		if got != tc.want {
			t.Errorf("%v: %q, want %q", tc.addr, got, tc.want)
		}
		if got != ":7" {
			if _, _, _, scr, err := parseDisplay(got); err != nil || scr != tc.screen {
				t.Errorf("%q does not parse back: %v", got, err)
			}
		}
	}
}

// TestToBGRA checks the frame conversion against pixfmt.decode for the
// visuals capture accepts.
func TestToBGRA(t *testing.T) {
	type vis struct {
		depth, bpp, pad byte
		msb             bool
		r, g, b         uint32
	}
	rng := rand.New(rand.NewSource(1))
	for _, v := range []vis{
		{24, 32, 32, false, 0xff0000, 0xff00, 0xff}, // BGRX (fast path 1)
		{24, 32, 32, true, 0xff0000, 0xff00, 0xff},  // XRGB (fast path 2)
		{32, 32, 32, false, 0xff0000, 0xff00, 0xff}, // ARGB
		{24, 32, 32, false, 0xff, 0xff00, 0xff0000}, // RGBX: generic
		{24, 24, 32, false, 0xff0000, 0xff00, 0xff}, // packed 24 bpp
		{24, 24, 8, true, 0xff0000, 0xff00, 0xff},   // packed 24 bpp MSB, byte pad
		{24, 32, 32, false, 0x3ff00000, 0xffc00, 0x3ff >> 2},
	} {
		pf, err := newPixfmt(v.depth, VisualType{Class: visualTrueColor, RedMask: v.r, GreenMask: v.g, BlueMask: v.b},
			[]Format{{Depth: v.depth, BitsPerPixel: v.bpp, ScanlinePad: v.pad}}, v.msb)
		if err != nil {
			t.Fatalf("%+v: %v", v, err)
		}
		for _, w := range []int{1, 2, 3, 17} {
			h := 3
			stride := pf.stride(w)
			src := make([]byte, stride*h)
			rng.Read(src)
			want, err := pf.decode(src, w, h)
			if err != nil {
				t.Fatal(err)
			}
			dst := make([]byte, 4*w*h)
			pf.toBGRA(dst, src, stride, w, h)
			for i := 0; i < w*h; i++ {
				g, e := dst[4*i:4*i+4], want.Pix[4*i:4*i+4]
				if g[0] != e[2] || g[1] != e[1] || g[2] != e[0] || g[3] != 0xff {
					t.Fatalf("%+v w=%d pixel %d: got %v want RGBA %v", v, w, i, g, e)
				}
			}
		}
	}
}

func TestCapPixfmtRejects(t *testing.T) {
	s, _ := parseSetup(fakeSetupBytes(fakeSetupOpts{}))
	ok := VisualType{Class: visualTrueColor, RedMask: 0xff0000, GreenMask: 0xff00, BlueMask: 0xff}
	if _, err := capPixfmt(s, 24, ok); err != nil {
		t.Fatal(err)
	}
	dc := ok
	dc.Class = visualDirectColor
	if _, err := capPixfmt(s, 24, dc); !errors.Is(err, errCapFormat) {
		t.Error("DirectColor accepted")
	}
	if _, err := capPixfmt(s, 16, ok); !errors.Is(err, errCapFormat) {
		t.Error("depth 16 accepted")
	}
	if _, err := capPixfmt(s, 8, VisualType{Class: 3}); !errors.Is(err, errCapFormat) {
		t.Error("PseudoColor accepted")
	}
}

func TestBlendCursorAndScale(t *testing.T) {
	w, h := 8, 6
	frame := bytes.Repeat([]byte{10, 20, 30, 255}, w*h)
	// 2x2 cursor: opaque red, transparent, half-transparent white, zero.
	cur := capCursor{w: 2, h: 2, pix: make([]byte, 16)}
	le.PutUint32(cur.pix[0:], 0xffff0000)
	le.PutUint32(cur.pix[4:], 0x00000000)
	le.PutUint32(cur.pix[8:], 0x80808080)
	blendCursor(frame, w, h, &cur, 7, 5) // only the top-left pixel lands
	if p := frame[4*(5*w+7):][:4]; !bytes.Equal(p, []byte{0, 0, 255, 255}) {
		t.Errorf("opaque cursor pixel %v", p)
	}
	blendCursor(frame, w, h, &cur, -1, -1) // only the bottom-right (zero) lands
	if p := frame[:4]; !bytes.Equal(p, []byte{10, 20, 30, 255}) {
		t.Errorf("transparent cursor pixel changed the frame: %v", p)
	}
	blendCursor(frame, w, h, &cur, 2, 1)
	if p := frame[4*(2*w+2):][:4]; p[0] != 128+5 || p[2] != 128+15 {
		t.Errorf("half-transparent cursor pixel %v", p)
	}
	blendCursor(frame, w, h, &capCursor{w: 4, h: 4, pix: make([]byte, 8)}, 0, 0) // short: ignored
	blendCursor(frame, w, h, &cur, 1<<30, -1<<30)                                // far away

	img := scaleBGRAToRGBA(bytes.Repeat([]byte{1, 2, 3, 255}, 100*50), 100, 50, image.Pt(20, 20))
	if img.Bounds() != image.Rect(0, 0, 20, 10) || img.Pix[0] != 3 || img.Pix[2] != 1 {
		t.Errorf("scaled %v %v", img.Bounds(), img.Pix[:4])
	}
	if img := scaleBGRAToRGBA(make([]byte, 4*10*10), 10, 10, image.Pt(100, 100)); img.Bounds().Dx() != 10 {
		t.Errorf("enlarged to %v", img.Bounds())
	}
	if img := scaleBGRAToRGBA(make([]byte, 4*10000), 10000, 1, image.Pt(50, 50)); img.Bounds() != image.Rect(0, 0, 50, 1) {
		t.Errorf("thin %v", img.Bounds())
	}
	scaleBGRAToRGBA(nil, 10, 10, image.Pt(5, 5))
}

// fakeWorld is a fake server with two monitors and three windows.
func fakeWorld(t *testing.T, o fakeSetupOpts) *capFake {
	f := newCapFake(t, o)
	f.monitors = []capMonitor{
		{name: f.atom("DP-1"), rect: image.Rect(0, 0, 640, 800)},
		{name: f.atom("HDMI-2"), primary: true, rect: image.Rect(640, 0, 1280, 800)},
	}
	a := f.addWin(0x400001, 100, 50, 200, 120, 11)
	a.props[f.atom("_NET_WM_NAME")] = fakeProp{f.atom("UTF8_STRING"), 8, []byte("Éditeur\x07 — doc")}
	b := f.addWin(0x400002, 1200, 700, 300, 200, 22) // partly off-screen
	b.props[atomWMName] = fakeProp{atomString, 8, []byte("caf\xe9")}
	c := f.addWin(0x400003, 10, 10, 50, 50, 33) // the browser
	c.props[atomWMName] = fakeProp{atomString, 8, []byte("browser")}
	// Another window of this process (excluded by _NET_WM_PID and
	// WM_CLIENT_MACHINE), and one with the same pid on another machine.
	d := f.addWin(0x400004, 400, 400, 20, 20, 44)
	d.props[f.atom("_NET_WM_PID")] = fakeProp{atomCardinal, 32, u32list(4242)}
	d.props[atomWMClientMachine] = fakeProp{atomString, 8, []byte("me")}
	e := f.addWin(0x400005, 420, 420, 20, 20, 55)
	e.props[f.atom("_NET_WM_PID")] = fakeProp{atomCardinal, 32, u32list(4242)}
	e.props[atomWMClientMachine] = fakeProp{atomString, 8, []byte("elsewhere")}
	e.props[atomWMName] = fakeProp{atomString, 8, []byte("remote")}
	f.rootProps[f.atom("_NET_CLIENT_LIST")] = fakeProp{atomWindow, 32, u32list(0x400001, 0x400002, 0x400003, 0x400001, 0x400004, 0x400005)}
	return f
}

func testCapturer(t *testing.T, f *capFake, exclude ...uint32) *screenCapturer {
	useFake(t, f)
	s := &screenCapturer{display: ":fake", exclude: map[uint32]bool{}, owner: &capOwner{pid: 4242, host: "me"}}
	for _, id := range exclude {
		s.exclude[id] = true
	}
	return s
}

func TestCaptureSourcesFake(t *testing.T) {
	f := fakeWorld(t, fakeSetupOpts{})
	s := testCapturer(t, f, 0x400003)
	srcs, err := s.Sources()
	if err != nil {
		t.Fatal(err)
	}
	want := []ptypes.DisplaySource{
		{ID: "x11:monitor:0", Kind: ptypes.DisplayMonitor, Title: "DP-1", Bounds: image.Rect(0, 0, 640, 800)},
		{ID: "x11:monitor:1", Kind: ptypes.DisplayMonitor, Title: "HDMI-2", Bounds: image.Rect(640, 0, 1280, 800)},
		{ID: "x11:window:0x400001", Kind: ptypes.DisplayWindow, Title: "Éditeur — doc", Bounds: image.Rect(100, 50, 300, 170)},
		{ID: "x11:window:0x400002", Kind: ptypes.DisplayWindow, Title: "café", Bounds: image.Rect(1200, 700, 1500, 900)},
		{ID: "x11:window:0x400005", Kind: ptypes.DisplayWindow, Title: "remote", Bounds: image.Rect(420, 420, 440, 440)},
	}
	if len(srcs) != len(want) {
		t.Fatalf("sources %+v", srcs)
	}
	for i := range want {
		if srcs[i] != want[i] {
			t.Errorf("source %d: %+v, want %+v", i, srcs[i], want[i])
		}
	}

	// No RandR, no _NET_CLIENT_LIST: the root window, and the viewable
	// named root children (no window manager); with WM_STATE on one,
	// only that one.
	f.randr = false
	s.ctl.close() // extensions are cached per connection
	delete(f.rootProps, f.atom("_NET_CLIENT_LIST"))
	f.wins[0x400002].mapped = false
	srcs, err = s.Sources()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, src := range srcs {
		ids = append(ids, src.ID+"="+src.Title)
	}
	if got := strings.Join(ids, " "); got != "x11:monitor:0=Screen x11:window:0x400001=Éditeur — doc x11:window:0x400005=remote" {
		t.Errorf("fallback sources: %s", got)
	}
	if srcs[0].Bounds != image.Rect(0, 0, 1280, 800) {
		t.Errorf("root source bounds %v", srcs[0].Bounds)
	}
	f.wins[0x400002].mapped = true
	f.wins[0x400002].props[f.atom("WM_STATE")] = fakeProp{f.atom("WM_STATE"), 32, u32list(1, 0)}
	srcs, _ = s.Sources()
	if len(srcs) != 2 || srcs[1].ID != "x11:window:0x400002" {
		t.Errorf("WM_STATE fallback: %+v", srcs)
	}
}

func TestCaptureSourcesBounded(t *testing.T) {
	f := newCapFake(t, fakeSetupOpts{})
	var list []uint32
	for i := 0; i < 2*ptypes.MaxDisplaySources; i++ {
		id := uint32(0x500000 + i)
		f.addWin(id, i, i, 10, 10, byte(i)).props[atomWMName] = fakeProp{atomString, 8, bytes.Repeat([]byte("x"), 2000)}
		list = append(list, id)
	}
	f.rootProps[f.atom("_NET_CLIENT_LIST")] = fakeProp{atomWindow, 32, u32list(list...)}
	s := testCapturer(t, f)
	srcs, err := s.Sources()
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != ptypes.MaxDisplaySources {
		t.Errorf("%d sources", len(srcs))
	}
	for _, src := range srcs {
		if len(src.Title) > ptypes.MaxDeviceLabel {
			t.Fatalf("title of %d bytes", len(src.Title))
		}
	}
}

// capFrames starts vc and returns a channel of frame copies.
type capFrame struct {
	w, h int
	pix  []byte
}

func capStart(t *testing.T, vc ptypes.VideoCapture) <-chan capFrame {
	t.Helper()
	ch := make(chan capFrame, 16)
	if err := vc.Start(func(f *ptypes.RawFrame) {
		if err := f.Validate(); err != nil || f.Format.Pix != ptypes.PixBGRA {
			t.Errorf("bad frame %v: %v", f.Format, err)
		}
		select {
		case ch <- capFrame{f.Format.Width, f.Format.Height, append([]byte(nil), f.Planes[0][:4*f.Format.Width*f.Format.Height]...)}:
		default:
		}
	}); err != nil {
		t.Fatal(err)
	}
	return ch
}

func nextFrame(t *testing.T, vc ptypes.VideoCapture, ch <-chan capFrame) capFrame {
	t.Helper()
	select {
	case f := <-ch:
		return f
	case <-vc.Done():
		t.Fatalf("capture ended: %v", vc.Err())
	case <-time.After(10 * time.Second):
		t.Fatal("no frame")
	}
	return capFrame{}
}

// checkFrame compares a frame with color(x, y).
func checkFrame(t *testing.T, fr capFrame, color func(x, y int) (r, g, b byte)) {
	t.Helper()
	bad := 0
	for y := 0; y < fr.h; y++ {
		for x := 0; x < fr.w; x++ {
			r, g, b := color(x, y)
			p := fr.pix[4*(y*fr.w+x):]
			if p[0] != b || p[1] != g || p[2] != r || p[3] != 0xff {
				if bad < 3 {
					t.Errorf("pixel (%d,%d): %v, want BGR %d,%d,%d", x, y, p[:4], b, g, r)
				}
				bad++
			}
		}
	}
	if bad > 0 {
		t.Errorf("%d pixels differ", bad)
	}
}

// tick lets the capture goroutine catch up with the clock, then moves
// the clock past the next frame time.
func tick(clk *headless.ManualClock) {
	clk.WaitSleepers(1, 5*time.Second)
	clk.Advance(50 * time.Millisecond)
}

// frameWhere ticks until a frame satisfying pred was delivered.
func frameWhere(t *testing.T, clk *headless.ManualClock, ch <-chan capFrame, pred func(capFrame) bool) capFrame {
	t.Helper()
	for i := 0; i < 40; i++ {
		clk.WaitSleepers(1, 5*time.Second) // idle: its frames are in ch
		for len(ch) > 0 {
			if fr := <-ch; pred(fr) {
				return fr
			}
		}
		clk.Advance(50 * time.Millisecond)
	}
	t.Fatal("no matching frame")
	return capFrame{}
}

func anyFrame(capFrame) bool { return true }

func manualClock(t *testing.T) *headless.ManualClock {
	clk := headless.NewManualClock(time.Unix(1000, 0))
	old := captureClock
	captureClock = clk
	t.Cleanup(func() { captureClock = old })
	return clk
}

func TestCaptureMonitorFake(t *testing.T) {
	for _, o := range []fakeSetupOpts{{}, {msb: true}, {bpp: 24}} {
		f := fakeWorld(t, o)
		s := testCapturer(t, f)
		clk := manualClock(t)
		old := maxCapGetImage
		maxCapGetImage = 64 << 10        // force chunking
		vc, err := s.Open("", 10, false) // primary: HDMI-2
		if err != nil {
			t.Fatal(err)
		}
		if vf := vc.Format(); vf != (ptypes.VideoFormat{Width: 640, Height: 800, FPS: 10, Pix: ptypes.PixBGRA}) {
			t.Errorf("Format %v", vf)
		}
		ch := capStart(t, vc)
		fr := nextFrame(t, vc, ch)
		maxCapGetImage = old
		checkFrame(t, fr, func(x, y int) (byte, byte, byte) { return f.rootColor(x+640, y) })
		f.mu.Lock()
		chunks := f.getImages
		f.mu.Unlock()
		if chunks < 10 {
			t.Errorf("%+v: %d GetImage requests, want chunks", o, chunks)
		}
		// Frame pacing: the next frame comes when the clock reaches it.
		clk.WaitSleepers(1, 5*time.Second)
		select {
		case <-ch:
			t.Error("frame before its time")
		default:
		}
		frameWhere(t, clk, ch, anyFrame)
		vc.Close()
		<-vc.Done()
		if !errors.Is(vc.Err(), ptypes.ErrCaptureClosed) {
			t.Errorf("Err after Close: %v", vc.Err())
		}
	}
}

func TestCaptureMonitorCursorFake(t *testing.T) {
	f := fakeWorld(t, fakeSetupOpts{})
	pix := make([]byte, 4*3*3)
	for i := 0; i < 9; i++ {
		le.PutUint32(pix[4*i:], 0xff00ff00) // opaque green
	}
	f.cursor = &capCursor{x: 650, y: 20, w: 3, h: 3, xhot: 1, yhot: 1, serial: 5, pix: pix}
	s := testCapturer(t, f)
	manualClock(t)
	vc, err := s.Open("x11:monitor:1", 30, true)
	if err != nil {
		t.Fatal(err)
	}
	defer vc.Close()
	fr := nextFrame(t, vc, capStart(t, vc))
	checkFrame(t, fr, func(x, y int) (byte, byte, byte) {
		if x >= 9 && x < 12 && y >= 19 && y < 22 {
			return 0, 255, 0
		}
		return f.rootColor(x+640, y)
	})
}

func TestCaptureWindowFake(t *testing.T) {
	for _, comp := range []bool{true, false} {
		f := fakeWorld(t, fakeSetupOpts{})
		f.composite = comp
		s := testCapturer(t, f)
		clk := manualClock(t)

		// Thumbnail first (control connection).
		th, err := s.Thumbnail("x11:window:0x400001", image.Pt(100, 100))
		if err != nil {
			t.Fatal(err)
		}
		if th.Bounds() != image.Rect(0, 0, 100, 60) {
			t.Errorf("thumbnail %v", th.Bounds())
		}
		s.withConn(func(c *conn) error { return c.sync() })
		f.mu.Lock()
		redirects := f.redirects
		f.mu.Unlock()
		if redirects != 0 {
			t.Errorf("thumbnail left %d redirections", redirects)
		}

		vc, err := s.Open("x11:window:0x400001", 30, false)
		if err != nil {
			t.Fatal(err)
		}
		ch := capStart(t, vc)
		fr := nextFrame(t, vc, ch)
		if fr.w != 200 || fr.h != 120 {
			t.Fatalf("frame %dx%d", fr.w, fr.h)
		}
		checkFrame(t, fr, func(x, y int) (byte, byte, byte) { return winColor(11, x, y) })

		// Resize: the next frame has the new size.
		f.resize(0x400001, 150, 90)
		fr = frameWhere(t, clk, ch, func(fr capFrame) bool { return fr.w == 150 && fr.h == 90 })
		checkFrame(t, fr, func(x, y int) (byte, byte, byte) { return winColor(11, x, y) })

		// Unmapped: no frames; mapped again: frames.
		f.setMapped(0x400001, false)
		f.mu.Lock()
		f.getImages = 0
		f.mu.Unlock()
		for i := 0; i < 3; i++ {
			tick(clk)
		}
		clk.WaitSleepers(1, 5*time.Second)
		for len(ch) > 0 {
			<-ch // frames grabbed before the unmap was seen
		}
		tick(clk)
		clk.WaitSleepers(1, 5*time.Second)
		if len(ch) > 0 {
			t.Error("frame of an unmapped window")
		}
		f.setMapped(0x400001, true)
		frameWhere(t, clk, ch, anyFrame)

		// Destroyed: ErrDeviceLost.
		f.destroy(0x400001)
		tick(clk)
		select {
		case <-vc.Done():
		case <-time.After(10 * time.Second):
			t.Fatal("capture did not end")
		}
		if !errors.Is(vc.Err(), ptypes.ErrDeviceLost) {
			t.Errorf("composite=%v: Err %v", comp, vc.Err())
		}
		vc.Close()
		if !errors.Is(vc.Err(), ptypes.ErrDeviceLost) {
			t.Errorf("Close changed Err to %v", vc.Err())
		}
		if _, err := s.Open("x11:window:0x400001", 30, false); !errors.Is(err, ptypes.ErrDeviceNotFound) {
			t.Errorf("Open of a destroyed window: %v", err)
		}
	}
}

// TestCaptureWindowOffscreenFake: without Composite only the on-screen
// part of a window can be read.
func TestCaptureWindowOffscreenFake(t *testing.T) {
	f := fakeWorld(t, fakeSetupOpts{})
	f.composite = false
	s := testCapturer(t, f)
	manualClock(t)
	vc, err := s.Open("x11:window:0x400002", 30, false)
	if err != nil {
		t.Fatal(err)
	}
	defer vc.Close()
	fr := nextFrame(t, vc, capStart(t, vc))
	if fr.w != 80 || fr.h != 100 {
		t.Fatalf("frame %dx%d, want the visible 80x100", fr.w, fr.h)
	}
	checkFrame(t, fr, func(x, y int) (byte, byte, byte) { return winColor(22, x, y) })

	// With Composite the whole window.
	f.composite = true
	vc2, err := s.Open("x11:window:0x400002", 30, false)
	if err != nil {
		t.Fatal(err)
	}
	defer vc2.Close()
	fr = nextFrame(t, vc2, capStart(t, vc2))
	if fr.w != 300 || fr.h != 200 {
		t.Fatalf("composite frame %dx%d", fr.w, fr.h)
	}
	checkFrame(t, fr, func(x, y int) (byte, byte, byte) { return winColor(22, x, y) })
}

func TestCaptureLifecycleFake(t *testing.T) {
	f := fakeWorld(t, fakeSetupOpts{})
	s := testCapturer(t, f)
	manualClock(t)

	// Close before Start.
	vc, err := s.Open("x11:monitor:0", 30, false)
	if err != nil {
		t.Fatal(err)
	}
	vc.Close()
	<-vc.Done()
	if err := vc.Start(func(*ptypes.RawFrame) {}); !errors.Is(err, ptypes.ErrCaptureClosed) {
		t.Errorf("Start after Close: %v", err)
	}

	// nil deliver, double Start, Close inside deliver.
	vc, err = s.Open("x11:monitor:0", 30, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := vc.Start(nil); !errors.Is(err, ptypes.ErrCaptureFormat) {
		t.Errorf("Start(nil): %v", err)
	}
	n := 0
	if err := vc.Start(func(*ptypes.RawFrame) { n++; vc.Close(); vc.Close() }); err != nil {
		t.Fatal(err)
	}
	if err := vc.Start(func(*ptypes.RawFrame) {}); !errors.Is(err, ptypes.ErrCaptureStarted) && !errors.Is(err, ptypes.ErrCaptureClosed) {
		t.Errorf("second Start: %v", err)
	}
	select {
	case <-vc.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("Done not closed after Close in deliver")
	}
	if n != 1 || !errors.Is(vc.Err(), ptypes.ErrCaptureClosed) {
		t.Errorf("deliveries %d, Err %v", n, vc.Err())
	}

	// Errors at Open.
	for id, want := range map[string]error{
		"x11:monitor:5":       ptypes.ErrDeviceNotFound,
		"x11:window:0x999999": ptypes.ErrDeviceNotFound,
		"bogus":               ptypes.ErrDeviceNotFound,
	} {
		if _, err := s.Open(id, 30, false); !errors.Is(err, want) {
			t.Errorf("Open(%q): %v, want %v", id, err, want)
		}
	}
	if _, err := s.Thumbnail("x11:window:0x999999", image.Pt(10, 10)); !errors.Is(err, ptypes.ErrDeviceNotFound) {
		t.Errorf("Thumbnail of a missing window: %v", err)
	}
}

func TestCaptureFormatRejectedFake(t *testing.T) {
	for _, o := range []fakeSetupOpts{{depth16: true}, {class: visualDirectColor}} {
		f := fakeWorld(t, o)
		s := testCapturer(t, f)
		for _, id := range []string{"x11:monitor:0", "x11:window:0x400001"} {
			if _, err := s.Open(id, 30, false); !errors.Is(err, ptypes.ErrCaptureFormat) {
				t.Errorf("%+v %s: %v, want ErrCaptureFormat", o, id, err)
			}
		}
	}
}

// TestCaptureConnectionLostFake: the server going away ends the capture
// with ErrDeviceLost; hostile replies do too, without panicking.
func TestCaptureConnectionLostFake(t *testing.T) {
	old := replyTimeout
	replyTimeout = 2 * time.Second
	t.Cleanup(func() { replyTimeout = old })
	for _, mode := range []string{"hangup", "short-image", "wrong-depth", "huge-cursor"} {
		t.Run(mode, func(t *testing.T) {
			f := fakeWorld(t, fakeSetupOpts{})
			f.cursor = &capCursor{w: 1, h: 1, pix: make([]byte, 4)}
			s := testCapturer(t, f)
			clk := manualClock(t)
			vc, err := s.Open("x11:monitor:0", 30, true)
			if err != nil {
				t.Fatal(err)
			}
			defer vc.Close()
			ch := capStart(t, vc)
			nextFrame(t, vc, ch)
			f.mu.Lock()
			f.override = func(req []byte, seq uint16) []byte {
				switch {
				case mode == "hangup" && req[0] == opGetImage:
					for _, cl := range f.clients {
						cl.srv.Close()
					}
					return nil
				case mode == "short-image" && req[0] == opGetImage:
					return rep(seq, 24, make([]byte, 100))
				case mode == "wrong-depth" && req[0] == opGetImage:
					return rep(seq, 8, make([]byte, 4*640*800+24))
				case mode == "huge-cursor" && req[0] == fakeXFixes:
					r := rep(seq, 0, make([]byte, 24))
					le.PutUint16(r[12:], 0xffff)
					le.PutUint16(r[14:], 0xffff)
					return r
				}
				return nil
			}
			f.mu.Unlock()
			if mode == "huge-cursor" {
				frameWhere(t, clk, ch, anyFrame) // the cursor is dropped, the frame delivered
				return
			}
			tick(clk)
			select {
			case <-vc.Done():
			case <-time.After(10 * time.Second):
				t.Fatal("capture did not end")
			}
			if !errors.Is(vc.Err(), ptypes.ErrDeviceLost) {
				t.Errorf("Err %v", vc.Err())
			}
		})
	}
}

func TestParseMonitorsHostile(t *testing.T) {
	// A count of 2^32-1 with one real monitor, then garbage.
	b := make([]byte, 32)
	le.PutUint32(b[12:], 0xffffffff)
	m := make([]byte, 24)
	le.PutUint16(m[6:], 0) // no outputs
	le.PutUint16(m[12:], 100)
	le.PutUint16(m[14:], 50)
	b = append(b, m...)
	b = append(b, 1, 2, 3)
	mons, err := parseMonitors(b)
	if err != nil || len(mons) != 1 || mons[0].rect != image.Rect(0, 0, 100, 50) {
		t.Errorf("%+v %v", mons, err)
	}
	// nOutput claims more than present.
	le.PutUint16(b[32+6:], 0xffff)
	if mons, err := parseMonitors(b); err == nil && len(mons) > 0 {
		t.Errorf("truncated monitor accepted: %+v", mons)
	}
	// Many zero-size monitors: bounded.
	many := make([]byte, 32+24*1000)
	le.PutUint32(many[12:], 1000)
	if mons, _ := parseMonitors(many); len(mons) != 0 {
		t.Errorf("%d empty monitors kept", len(mons))
	}
}
