package x11

import (
	"errors"
	"image"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// Capture integration tests: they run against BROWSER_X11_TEST_DISPLAY
// (a private Xvfb, no window manager), e.g.
//
//	Xvfb :93 -screen 0 1920x1080x24 -nolisten tcp &
//	BROWSER_X11_TEST_DISPLAY=:93 go test -run Capture ./platform/x11/

// capPattern is a deterministic test image.
func capPattern(w, h int, seed byte) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o := img.PixOffset(x, y)
			img.Pix[o] = byte(x*3) + seed
			img.Pix[o+1] = byte(y * 5)
			img.Pix[o+2] = byte(x ^ y)
			img.Pix[o+3] = 0xff
		}
	}
	return img
}

// capCompare checks that frame (BGRA, stride) at (fx, fy) equals img
// exactly over img's bounds and returns the number of mismatches
// (reported on t unless t is nil).
func capCompare(t *testing.T, frame []byte, stride, fx, fy int, img *image.RGBA) int {
	if t != nil {
		t.Helper()
	}
	bad := 0
	b := img.Bounds()
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			o := img.PixOffset(x, y)
			p := frame[(fy+y)*stride+4*(fx+x):]
			if p[0] != img.Pix[o+2] || p[1] != img.Pix[o+1] || p[2] != img.Pix[o] {
				if bad < 5 && t != nil {
					t.Errorf("pixel (%d,%d): got BGR %d,%d,%d want %d,%d,%d", x, y, p[0], p[1], p[2], img.Pix[o+2], img.Pix[o+1], img.Pix[o])
				}
				bad++
			}
		}
	}
	return bad
}

func capConfigure(t *testing.T, win *Window, x, y, w, h int) {
	t.Helper()
	var mask uint16
	var vals []uint32
	if x >= 0 {
		mask |= 1 | 2
		vals = append(vals, uint32(x), uint32(y))
	}
	if w > 0 {
		mask |= 4 | 8
		vals = append(vals, uint32(w), uint32(h))
	}
	r := newReq(opConfigureWindow, 0, 8+4*len(vals)).u32(win.id).u16(mask).zero(2)
	for _, v := range vals {
		r.u32(v)
	}
	if err := win.c.sendVoid(r); err != nil {
		t.Fatal(err)
	}
	if err := win.c.sync(); err != nil {
		t.Fatal(err)
	}
}

func capRaise(t *testing.T, win *Window) {
	t.Helper()
	win.c.sendVoid(newReq(opConfigureWindow, 0, 12).u32(win.id).u16(64).zero(2).u32(0 /* Above */))
	if err := win.c.sync(); err != nil {
		t.Fatal(err)
	}
}

// capShow opens a window at (x, y) showing img and drains its events.
func capShow(t *testing.T, title string, x, y int, img *image.RGBA) *Window {
	t.Helper()
	b := img.Bounds()
	win, err := OpenDisplay(testDisplay(t), title, b.Dx(), b.Dy())
	if err != nil {
		t.Fatal(err)
	}
	win.c.logf = func(string, ...any) {}
	t.Cleanup(func() { win.Close() })
	waitExpose(t, win)
	cur := &atomic.Pointer[image.RGBA]{}
	capImages.Store(win, cur)
	go func() {
		// Repaint on Expose, as real clients do (background None).
		for e := range win.Events() {
			if ex, ok := e.(ptypes.ExposeEvent); ok {
				if img := cur.Load(); img != nil {
					win.Present(img, ex.Rect)
				}
			}
		}
	}()
	capConfigure(t, win, x, y, 0, 0)
	capPresent(t, win, img)
	return win
}

// capImages holds the current image of each capShow window.
var capImages sync.Map // *Window -> *atomic.Pointer[image.RGBA]

func capPresent(t *testing.T, win *Window, img *image.RGBA) {
	t.Helper()
	if v, ok := capImages.Load(win); ok {
		v.(*atomic.Pointer[image.RGBA]).Store(img)
	}
	if err := win.Present(img, img.Bounds()); err != nil {
		t.Fatal(err)
	}
	// Wait for the pending ShmPutImage requests, then for the server to
	// have processed everything.
	win.presentMu.Lock()
	for i := range win.shm.segs {
		if ck := win.shm.segs[i].put; ck != nil {
			win.c.wait(ck)
			win.shm.segs[i].put = nil
		}
	}
	win.presentMu.Unlock()
	if err := win.c.sync(); err != nil {
		t.Fatal(err)
	}
}

// capOneFrame opens id and returns a copy of the first frame.
func capOneFrame(t *testing.T, sc ptypes.ScreenCapturer, id string, cursor bool) (ptypes.VideoFormat, []byte) {
	t.Helper()
	vc, err := sc.Open(id, 60, cursor)
	if err != nil {
		t.Fatalf("Open(%q): %v", id, err)
	}
	defer vc.Close()
	type res struct {
		f   ptypes.VideoFormat
		pix []byte
		st  int
	}
	ch := make(chan res, 1)
	if err := vc.Start(func(f *ptypes.RawFrame) {
		if err := f.Validate(); err != nil {
			t.Errorf("frame: %v", err)
		}
		select {
		case ch <- res{f.Format, append([]byte(nil), f.Planes[0]...), f.Strides[0]}:
		default:
		}
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-ch:
		if r.st != 4*r.f.Width || r.f.Pix != ptypes.PixBGRA {
			t.Fatalf("format %v stride %d", r.f, r.st)
		}
		return r.f, r.pix
	case <-vc.Done():
		t.Fatalf("capture of %q ended: %v", id, vc.Err())
	case <-time.After(10 * time.Second):
		t.Fatalf("no frame from %q", id)
	}
	return ptypes.VideoFormat{}, nil
}

func TestCaptureX11Integration(t *testing.T) {
	testDisplay(t)
	const tx, ty, tw, th = 100, 60, 320, 200
	pat := capPattern(tw, th, 0)
	browser := capShow(t, "browser-go capture host", 700, 500, capPattern(200, 100, 77))
	target := capShow(t, "capture target ✓", tx, ty, pat)
	// Another window of this process is not listed (_NET_WM_PID); the
	// target pretends to belong to another process.
	other := capShow(t, "browser-go second window", 900, 100, capPattern(50, 50, 1))
	target.c.changeProperty(propModeReplace, target.id, target.atoms.netWMPid, atomCardinal, 32, u32list(uint32(os.Getpid()+1)))
	target.c.sync()

	scI, err := NewScreenCapturer(browser)
	if err != nil {
		t.Fatal(err)
	}
	sc := scI.(*screenCapturer)
	if sc.SystemPicker() {
		t.Error("SystemPicker")
	}
	srcs, err := sc.Sources()
	if err != nil {
		t.Fatal(err)
	}
	var mon *ptypes.DisplaySource
	foundTarget := false
	for i, s := range srcs {
		t.Logf("source %q %v %q %v", s.ID, s.Kind, s.Title, s.Bounds)
		switch {
		case s.ID == capWindowID(browser.id), s.ID == capWindowID(other.id):
			t.Errorf("a window of the browser is listed: %+v", s)
		case s.ID == capWindowID(target.id):
			foundTarget = true
			if s.Title != "capture target ✓" || s.Bounds != image.Rect(tx, ty, tx+tw, ty+th) {
				t.Errorf("target source %+v", s)
			}
		case s.Kind == ptypes.DisplayMonitor && mon == nil:
			mon = &srcs[i]
		}
	}
	if mon == nil || !foundTarget {
		t.Fatalf("monitor %v, target listed %v", mon, foundTarget)
	}

	// Thumbnail of the target, downscaled.
	th1, err := sc.Thumbnail(capWindowID(target.id), image.Pt(160, 160))
	if err != nil {
		t.Fatal(err)
	}
	if th1.Bounds() != image.Rect(0, 0, 160, 100) {
		t.Errorf("thumbnail bounds %v", th1.Bounds())
	}
	if _, err := sc.Thumbnail(mon.ID, image.Pt(320, 180)); err != nil {
		t.Errorf("monitor thumbnail: %v", err)
	}

	checkWindow := func(t *testing.T, name string) {
		t.Helper()
		f, pix := capOneFrame(t, sc, capWindowID(target.id), false)
		if f.Width != tw || f.Height != th {
			t.Fatalf("%s: window frame %v", name, f)
		}
		if bad := capCompare(t, pix, 4*tw, 0, 0, pat); bad > 0 {
			t.Errorf("%s: window capture: %d pixels differ", name, bad)
		}
	}
	checkMonitor := func(t *testing.T, name string) {
		t.Helper()
		f, pix := capOneFrame(t, sc, mon.ID, false)
		if f.Width != mon.Bounds.Dx() || f.Height != mon.Bounds.Dy() {
			t.Fatalf("%s: monitor frame %v", name, f)
		}
		if bad := capCompare(t, pix, 4*f.Width, tx-mon.Bounds.Min.X, ty-mon.Bounds.Min.Y, pat); bad > 0 {
			t.Errorf("%s: monitor capture: %d pixels differ", name, bad)
		}
	}
	t.Run("shm-fd", func(t *testing.T) { checkWindow(t, "shm-fd"); checkMonitor(t, "shm-fd") })
	t.Run("shm-sysv", func(t *testing.T) {
		old := useShmFD
		useShmFD = false
		defer func() { useShmFD = old }()
		checkWindow(t, "sysv")
		checkMonitor(t, "sysv")
	})
	t.Run("getimage", func(t *testing.T) {
		old := useMITSHM
		useMITSHM = false
		defer func() { useMITSHM = old }()
		checkWindow(t, "getimage")
		checkMonitor(t, "getimage")
	})

	// Covered by another window: the composite pixmap still has it.
	t.Run("covered", func(t *testing.T) {
		if e, err := target.c.queryExtension("Composite"); err != nil || !e.present {
			t.Skip("no Composite extension")
		}
		capConfigure(t, browser, tx+20, ty+20, 0, 0)
		capRaise(t, browser)
		// Background None: the newly exposed part keeps old pixels until
		// the client repaints.
		capPresent(t, browser, capPattern(200, 100, 77))
		defer func() {
			capConfigure(t, browser, 700, 500, 0, 0)
			capPresent(t, browser, capPattern(200, 100, 77))
		}()
		// The screen shows the covering window there...
		f, pix := capOneFrame(t, sc, mon.ID, false)
		if bad := capCompare(t, pix, 4*f.Width, tx+20-mon.Bounds.Min.X, ty+20-mon.Bounds.Min.Y, capPattern(200, 100, 77)); bad > 0 {
			t.Fatalf("covering window not on screen (%d pixels differ)", bad)
		}
		// ...the window capture does not (once the window repainted the
		// part it had lost when it was redirected).
		vc, err := sc.Open(capWindowID(target.id), 60, false)
		if err != nil {
			t.Fatal(err)
		}
		defer vc.Close()
		frames := make(chan []byte, 1)
		if err := vc.Start(func(f *ptypes.RawFrame) {
			select {
			case frames <- append([]byte(nil), f.Planes[0]...):
			default:
			}
		}); err != nil {
			t.Fatal(err)
		}
		deadline := time.After(5 * time.Second)
		for {
			select {
			case pix := <-frames:
				if len(pix) == 4*tw*th && capCompare(nil, pix, 4*tw, 0, 0, pat) == 0 {
					return
				}
			case <-deadline:
				checkWindow(t, "covered") // reports the differences
				return
			}
		}
	})

	// Cursor: the frames with and without it differ only near the pointer.
	t.Run("cursor", func(t *testing.T) {
		if e, err := target.c.queryExtension("XFIXES"); err != nil || !e.present {
			t.Skip("no XFIXES extension")
		}
		px, py := mon.Bounds.Min.X+600, mon.Bounds.Min.Y+400
		if err := target.c.xtestFakeInput(xtestMotion, 0, int16(px), int16(py)); err != nil {
			t.Skip("XTEST:", err)
		}
		target.c.sync()
		f, plain := capOneFrame(t, sc, mon.ID, false)
		_, withCur := capOneFrame(t, sc, mon.ID, true)
		box := image.Rect(px-mon.Bounds.Min.X-64, py-mon.Bounds.Min.Y-64, px-mon.Bounds.Min.X+64, py-mon.Bounds.Min.Y+64)
		in, out := 0, 0
		for y := 0; y < f.Height; y++ {
			for x := 0; x < f.Width; x++ {
				o := 4 * (y*f.Width + x)
				if plain[o] != withCur[o] || plain[o+1] != withCur[o+1] || plain[o+2] != withCur[o+2] {
					if image.Pt(x, y).In(box) {
						in++
					} else {
						out++
					}
				}
			}
		}
		t.Logf("cursor pixels: %d near the pointer, %d elsewhere", in, out)
		if in == 0 || out != 0 {
			t.Errorf("cursor compositing: %d pixels near the pointer, %d elsewhere", in, out)
		}
	})

	// Resize: the capture follows the new size.
	t.Run("resize", func(t *testing.T) {
		vc, err := sc.Open(capWindowID(target.id), 60, false)
		if err != nil {
			t.Fatal(err)
		}
		defer vc.Close()
		sizes := make(chan image.Point, 64)
		if err := vc.Start(func(f *ptypes.RawFrame) {
			select {
			case sizes <- image.Pt(f.Format.Width, f.Format.Height):
			default:
			}
		}); err != nil {
			t.Fatal(err)
		}
		if p := <-sizes; p != image.Pt(tw, th) {
			t.Fatalf("first frame %v", p)
		}
		capConfigure(t, target, -1, 0, 400, 300)
		capPresent(t, target, capPattern(400, 300, 9))
		deadline := time.After(10 * time.Second)
		for {
			select {
			case p := <-sizes:
				if p == image.Pt(400, 300) {
					if vc.Format().Width != 400 {
						t.Errorf("Format after resize %v", vc.Format())
					}
					capConfigure(t, target, -1, 0, tw, th)
					capPresent(t, target, pat)
					return
				}
			case <-deadline:
				t.Fatal("capture did not follow the resize")
			}
		}
	})

	// Close from inside deliver.
	t.Run("close-in-deliver", func(t *testing.T) {
		vc, err := sc.Open(mon.ID, 60, true)
		if err != nil {
			t.Fatal(err)
		}
		var n atomic.Int32
		if err := vc.Start(func(*ptypes.RawFrame) {
			n.Add(1)
			vc.Close()
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-vc.Done():
		case <-time.After(10 * time.Second):
			t.Fatal("Done not closed")
		}
		if n.Load() != 1 || !errors.Is(vc.Err(), ptypes.ErrCaptureClosed) {
			t.Errorf("deliveries %d, err %v", n.Load(), vc.Err())
		}
		if err := vc.Start(func(*ptypes.RawFrame) {}); !errors.Is(err, ptypes.ErrCaptureClosed) {
			t.Errorf("Start after Close: %v", err)
		}
	})

	// Window closed -> ErrDeviceLost.
	t.Run("window-closed", func(t *testing.T) {
		vc, err := sc.Open(capWindowID(target.id), 60, false)
		if err != nil {
			t.Fatal(err)
		}
		defer vc.Close()
		first := make(chan struct{}, 1)
		if err := vc.Start(func(*ptypes.RawFrame) {
			select {
			case first <- struct{}{}:
			default:
			}
		}); err != nil {
			t.Fatal(err)
		}
		<-first
		target.Close()
		select {
		case <-vc.Done():
		case <-time.After(10 * time.Second):
			t.Fatal("capture did not end after the window closed")
		}
		if !errors.Is(vc.Err(), ptypes.ErrDeviceLost) {
			t.Errorf("Err %v, want ErrDeviceLost", vc.Err())
		}
		if _, err := sc.Open(capWindowID(target.id), 30, false); !errors.Is(err, ptypes.ErrDeviceNotFound) {
			t.Errorf("Open of a closed window: %v", err)
		}
	})
}

// TestCaptureX11Timings logs ms per frame for 1280x720 and 1920x1080
// regions of the root window with MIT-SHM (memfd and SysV) and GetImage.
// It needs a screen of at least 1920x1080 and BROWSER_X11_CAPTURE_TIMING=1.
func TestCaptureX11Timings(t *testing.T) {
	d := testDisplay(t)
	if os.Getenv("BROWSER_X11_CAPTURE_TIMING") == "" {
		t.Skip("BROWSER_X11_CAPTURE_TIMING not set")
	}
	for _, mode := range []string{"shm-fd", "shm-sysv", "getimage"} {
		for _, sz := range []image.Point{{1280, 720}, {1920, 1080}} {
			func() {
				oldFD, oldShm := useShmFD, useMITSHM
				defer func() { useShmFD, useMITSHM = oldFD, oldShm }()
				useShmFD = mode == "shm-fd"
				useMITSHM = mode != "getimage"
				c, err := captureDial(d)
				if err != nil {
					t.Fatal(err)
				}
				defer c.close()
				ss, err := newCapSession(c, capSource{kind: ptypes.DisplayMonitor, monitor: -1}, true, false)
				if err != nil {
					t.Fatal(err)
				}
				defer ss.release()
				if ss.mon.Dx() < sz.X || ss.mon.Dy() < sz.Y {
					t.Skipf("screen %v smaller than %v", ss.mon, sz)
				}
				ss.mon = image.Rectangle{Min: ss.mon.Min, Max: ss.mon.Min.Add(sz)}
				if _, err := ss.grab(); err != nil { // warm up (segment allocation)
					t.Fatal(err)
				}
				const n = 40
				start := time.Now()
				for i := 0; i < n; i++ {
					if ok, err := ss.grab(); !ok || err != nil {
						t.Fatal(ok, err)
					}
				}
				per := time.Since(start) / n
				t.Logf("%-8s %4dx%-4d %6.2f ms/frame (shm in use: %v)", mode, sz.X, sz.Y, float64(per.Microseconds())/1000, ss.shm.ok)
			}()
		}
	}
}
