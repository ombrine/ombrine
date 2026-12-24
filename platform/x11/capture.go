package x11

// X11 screen and window capture (getDisplayMedia on X11).
//
// A ScreenCapturer talks to the X server over its own connections, never
// the browser window's: capture requests (a 1080p GetImage is 8 MB) must
// not stall the UI's event loop. Sources and Thumbnail share a control
// connection that is closed after a few idle seconds; every Open dials a
// dedicated connection that lives as long as the capture.
//
//   - Monitors: RandR 1.5 GetMonitors (else the whole root window), ids
//     "x11:monitor:<index>", captured as a region of the root window.
//   - Windows: _NET_CLIENT_LIST (else viewable root children with
//     WM_STATE, or with a name when no window manager runs), ids
//     "x11:window:0x<xid>", titles from _NET_WM_NAME or WM_NAME. With
//     XComposite a window is redirected (automatic mode, so nothing
//     changes on screen) and its backing pixmap captured, which works
//     when it is covered or partly off-screen; the pixmap is named again
//     after every resize or map. Without Composite the window itself is
//     read with GetImage (visible parts only).
//   - Pixels: MIT-SHM ShmGetImage into a shared segment on local servers
//     (capture_shm.go), else GetImage in chunks of at most 8 MB. Depth 24
//     and 32 TrueColor visuals in either image byte order are converted
//     to opaque BGRA; other visuals are ErrCaptureFormat.
//   - Cursor: XFixes GetCursorImage composited over the frame when asked.
//   - Pacing: one frame per 1/fps on the capture goroutine (late frames
//     are skipped, never queued).
//
// Hostile servers: every reply is length-checked by the parsers in
// capture_proto.go, frame sizes are bounded by MaxVideoDimension,
// cursors by maxCapCursorSide, lists by MaxDisplaySources and the
// limits there, and every wait has the connection's reply timeout.

import (
	"errors"
	"fmt"
	"image"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/internal/i18n"
	"browser/platform/internal/ptypes"
)

// Source id prefixes.
const (
	capMonitorPrefix = "x11:monitor:"
	capWindowPrefix  = "x11:window:"
)

// Hooks for tests.
var (
	// captureDial opens a capture connection.
	captureDial = func(display string) (*conn, error) {
		c, err := dial(display)
		if err == nil && os.Getenv("BROWSER_X11_CAPTURE_DEBUG") == "" {
			// Errors for requests on windows that vanish are expected
			// (the capture notices on its own).
			c.logf = func(string, ...any) {}
		}
		return c, err
	}
	// captureClock paces frames.
	captureClock ptypes.CaptureClock = ptypes.RealClock{}
	// captureIdle is how long the control connection stays open unused.
	captureIdle = 5 * time.Second
)

// NewScreenCapturer returns a screen capturer for the X display of win
// (an *x11.Window; any other window, or nil, means $DISPLAY). It fails
// with ptypes.ErrNoCapture when there is no reachable display.
func NewScreenCapturer(win ptypes.Window) (ptypes.ScreenCapturer, error) {
	s := &screenCapturer{exclude: map[uint32]bool{}}
	if w, ok := win.(*Window); ok && w != nil {
		s.display = windowDisplay(w)
		s.exclude[w.id] = true
		// The browser's other windows too (same process, same machine).
		if host, err := os.Hostname(); err == nil && len(host) < 256 {
			s.owner = &capOwner{pid: uint32(os.Getpid()), host: host}
		}
	} else {
		s.display = os.Getenv("DISPLAY")
	}
	if s.display == "" {
		return nil, ptypes.ErrNoCapture
	}
	if err := s.withConn(func(*conn) error { return nil }); err != nil {
		return nil, fmt.Errorf("%w: %v", ptypes.ErrNoCapture, err)
	}
	return s, nil
}

// windowDisplay reconstructs the display name of w's connection from the
// socket's peer address (the Window does not keep the name it was opened
// with), falling back to $DISPLAY.
func windowDisplay(w *Window) string {
	screen := strconv.Itoa(w.c.screenNum)
	switch a := w.c.nc.RemoteAddr().(type) {
	case *net.UnixAddr:
		name := strings.TrimPrefix(a.Name, "@")
		const dir = "/tmp/.X11-unix/X"
		if num, ok := strings.CutPrefix(name, dir); ok {
			if _, err := strconv.Atoi(num); err == nil {
				return ":" + num + "." + screen
			}
		}
		if strings.HasPrefix(name, "/") && strings.Contains(name, ":") {
			return name + "." + screen // launchd-style socket path
		}
	case *net.TCPAddr:
		if a.Port >= 6000 && a.Port < 6000+59536 {
			host := a.IP.String()
			if a.IP.To4() == nil {
				host = "[" + host + "]"
			}
			return "tcp/" + host + ":" + strconv.Itoa(a.Port-6000) + "." + screen
		}
	}
	return os.Getenv("DISPLAY")
}

type screenCapturer struct {
	display string
	exclude map[uint32]bool // the browser's own windows
	owner   *capOwner       // this process (when capturing for an x11 window)

	mu   sync.Mutex
	ctl  *conn
	idle *time.Timer
}

// withConn runs f with the control connection (dialled on demand).
func (s *screenCapturer) withConn(f func(c *conn) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	if s.ctl == nil || s.ctl.isClosed() {
		c, err := captureDial(s.display)
		if err != nil {
			return err
		}
		s.ctl = c
	}
	err := f(s.ctl)
	c := s.ctl
	s.idle = time.AfterFunc(captureIdle, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.ctl == c {
			c.close()
			s.ctl = nil
		}
	})
	return err
}

// SystemPicker implements ptypes.ScreenCapturer: the browser draws the
// picker on X11.
func (s *screenCapturer) SystemPicker() bool { return false }

// Sources lists the monitors, then the top-level windows (without the
// browser's own), at most ptypes.MaxDisplaySources in all.
func (s *screenCapturer) Sources() ([]ptypes.DisplaySource, error) {
	var out []ptypes.DisplaySource
	err := s.withConn(func(c *conn) error {
		var err error
		out, err = capSources(c, s.exclude, s.owner)
		return err
	})
	if err != nil {
		return nil, capMapErr(err)
	}
	return out, nil
}

// Thumbnail captures one frame of a source (without the cursor) scaled
// to fit max (default 320x180).
func (s *screenCapturer) Thumbnail(id string, max image.Point) (*image.RGBA, error) {
	src, err := parseCapID(id)
	if err != nil {
		return nil, err
	}
	if max.X <= 0 || max.Y <= 0 {
		max = image.Pt(320, 180)
	}
	var img *image.RGBA
	err = s.withConn(func(c *conn) error {
		ss, err := newCapSession(c, src, false, false)
		if err != nil {
			return err
		}
		defer ss.release()
		for attempt := 0; ; attempt++ {
			ok, err := ss.grab()
			if err != nil {
				return err
			}
			if ok {
				break
			}
			if attempt >= 1 {
				return ptypes.ErrDeviceNotFound // not viewable
			}
		}
		img = scaleBGRAToRGBA(ss.buf, ss.fw, ss.fh, max)
		return nil
	})
	if err != nil {
		return nil, capMapErr(err)
	}
	return img, nil
}

// Open starts capturing a source at fps frames per second (0: 30),
// compositing the cursor when cursor is set. id "" is the primary
// monitor.
func (s *screenCapturer) Open(id string, fps float64, cursor bool) (ptypes.VideoCapture, error) {
	src, err := parseCapID(id)
	if err != nil {
		return nil, err
	}
	if fps <= 0 || fps != fps {
		fps = 30
	}
	fps = min(max(fps, 1), ptypes.MaxVideoFPS)
	c, err := captureDial(s.display)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ptypes.ErrDeviceLost, err)
	}
	ss, err := newCapSession(c, src, true, cursor)
	if err != nil {
		c.close()
		return nil, capMapErr(err)
	}
	return newX11Capture(ss, fps), nil
}

// capSource is a parsed source id.
type capSource struct {
	kind    ptypes.DisplayKind
	monitor int    // index (DisplayMonitor); -1 is the primary monitor
	win     uint32 // DisplayWindow
}

func parseCapID(id string) (capSource, error) {
	if id == "" {
		return capSource{kind: ptypes.DisplayMonitor, monitor: -1}, nil
	}
	if s, ok := strings.CutPrefix(id, capMonitorPrefix); ok {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n >= capMaxMonitors || strconv.Itoa(n) != s {
			return capSource{}, ptypes.ErrDeviceNotFound
		}
		return capSource{kind: ptypes.DisplayMonitor, monitor: n}, nil
	}
	if s, ok := strings.CutPrefix(id, capWindowPrefix); ok && len(s) <= 12 {
		n, err := strconv.ParseUint(s, 0, 32)
		if err != nil || n == 0 {
			return capSource{}, ptypes.ErrDeviceNotFound
		}
		return capSource{kind: ptypes.DisplayWindow, win: uint32(n)}, nil
	}
	return capSource{}, ptypes.ErrDeviceNotFound
}

func capWindowID(xid uint32) string {
	return capWindowPrefix + "0x" + strconv.FormatUint(uint64(xid), 16)
}

// capMapErr maps internal failures to the ptypes capture errors.
func capMapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ptypes.ErrDeviceNotFound), errors.Is(err, ptypes.ErrDeviceLost),
		errors.Is(err, ptypes.ErrCaptureFormat), errors.Is(err, ptypes.ErrNoCapture),
		errors.Is(err, ptypes.ErrCaptureClosed):
		return err
	case errors.Is(err, errCapFormat), errors.Is(err, errCapDepth):
		return fmt.Errorf("%w: %v", ptypes.ErrCaptureFormat, err)
	case isXErr(err, capErrWindow, capErrDrawable, capErrPixmap, capErrMatch):
		return fmt.Errorf("%w: %v", ptypes.ErrDeviceNotFound, err)
	}
	return fmt.Errorf("%w: %v", ptypes.ErrDeviceLost, err)
}

// --- source enumeration ---

// capMonitors lists the RandR 1.5 monitors, or nil without RandR 1.5.
func capMonitors(c *conn) []capMonitor {
	e, err := capQueryExtension(c, "RANDR")
	if err != nil || !e.present {
		return nil
	}
	data, err := capRoundTrip(c, newReq(e.major, rrQueryVersion, 8).u32(1).u32(5))
	if err != nil || len(data) < 16 {
		return nil
	}
	if maj, min := le.Uint32(data[8:]), le.Uint32(data[12:]); maj < 1 || (maj == 1 && min < 5) {
		return nil
	}
	data, err = capRoundTrip(c, newReq(e.major, rrGetMonitors, 8).u32(c.screen.Root).u8(1).zero(3))
	if err != nil {
		return nil
	}
	mons, err := parseMonitors(data)
	if err != nil {
		return nil
	}
	return mons
}

// capRootRect is the root window's rectangle.
func capRootRect(c *conn) image.Rectangle {
	if data, err := capRoundTrip(c, newReq(opGetGeometry, 0, 4).u32(c.screen.Root)); err == nil {
		if g, err := parseGeometry(data); err == nil && g.w > 0 && g.h > 0 {
			return image.Rect(0, 0, g.w, g.h)
		}
	}
	return image.Rect(0, 0, int(c.screen.Width), int(c.screen.Height))
}

// capMonitorList returns the monitors with titles (one entry for the
// root window without RandR 1.5).
func capMonitorList(c *conn) ([]capMonitor, []string) {
	mons := capMonitors(c)
	if len(mons) == 0 {
		return []capMonitor{{primary: true, rect: capRootRect(c)}}, []string{"Screen"}
	}
	cks := make([]*cookie, len(mons))
	for i, m := range mons {
		if m.name != 0 {
			cks[i], _ = c.send(newReq(capOpGetAtomName, 0, 4).u32(m.name), nil, true)
		}
	}
	titles := make([]string, len(mons))
	for i := range mons {
		if cks[i] != nil {
			if data, err := capWait(c, cks[i]); err == nil {
				titles[i] = ptypes.TruncateLabel(parseAtomName(data))
			}
		}
		if titles[i] == "" {
			titles[i] = i18n.T("platform_capture.screen_n", "Screen {n}", "n", i+1)
		}
	}
	return mons, titles
}

// capAtoms are the atoms source listing needs (0 when the server never
// interned them).
type capAtoms struct{ clientList, netWMName, utf8, wmState, netWMPid uint32 }

func capInternAtoms(c *conn) capAtoms {
	a, err := c.internAtoms([]string{"_NET_CLIENT_LIST", "_NET_WM_NAME", "UTF8_STRING", "WM_STATE", "_NET_WM_PID"}, true)
	capCheck(c, err)
	if len(a) != 5 {
		return capAtoms{}
	}
	return capAtoms{a[0], a[1], a[2], a[3], a[4]}
}

// capOwner identifies this process's windows (_NET_WM_PID and
// WM_CLIENT_MACHINE, which every browser window sets).
type capOwner struct {
	pid  uint32
	host string
}

// capSources lists the sources; windows in exclude, and those of owner
// when it is not nil, are left out.
func capSources(c *conn, exclude map[uint32]bool, owner *capOwner) ([]ptypes.DisplaySource, error) {
	mons, titles := capMonitorList(c)
	out := make([]ptypes.DisplaySource, 0, len(mons))
	for i, m := range mons {
		out = append(out, ptypes.DisplaySource{ID: capMonitorPrefix + strconv.Itoa(i), Kind: ptypes.DisplayMonitor,
			Title: titles[i], Bounds: m.rect})
	}
	atoms := capInternAtoms(c)
	wins, err := capTopLevels(c, atoms)
	if err != nil {
		if c.isClosed() {
			return nil, err
		}
		wins = nil
	}
	var list []uint32
	seen := map[uint32]bool{}
	for _, w := range wins {
		if exclude[w] || seen[w] {
			continue
		}
		seen[w] = true
		list = append(list, w)
		if len(out)+len(list) >= ptypes.MaxDisplaySources {
			break
		}
	}
	// Titles and geometry, pipelined (4 requests per window).
	type pend struct{ name, wmName, geom, trans, pid, host *cookie }
	ps := make([]pend, len(list))
	root := c.screen.Root
	for i, w := range list {
		p := &ps[i]
		if atoms.netWMName != 0 {
			p.name, _ = c.send(newReq(opGetProperty, 0, 20).u32(w).u32(atoms.netWMName).u32(atoms.utf8).u32(0).u32(maxCapTitleLongs), nil, true)
		}
		p.wmName, _ = c.send(newReq(opGetProperty, 0, 20).u32(w).u32(atomWMName).u32(0).u32(0).u32(maxCapTitleLongs), nil, true)
		p.geom, _ = c.send(newReq(opGetGeometry, 0, 4).u32(w), nil, true)
		p.trans, _ = c.send(newReq(capOpTranslateCoordinates, 0, 12).u32(w).u32(root).u16(0).u16(0), nil, true)
		if owner != nil && atoms.netWMPid != 0 {
			p.pid, _ = c.send(newReq(opGetProperty, 0, 20).u32(w).u32(atoms.netWMPid).u32(atomCardinal).u32(0).u32(1), nil, true)
			p.host, _ = c.send(newReq(opGetProperty, 0, 20).u32(w).u32(atomWMClientMachine).u32(atomString).u32(0).u32(64), nil, true)
		}
	}
	wait := func(ck *cookie) []byte {
		if ck == nil {
			return nil
		}
		data, err := capWait(c, ck)
		if err != nil {
			return nil
		}
		return data
	}
	for i, w := range list {
		p := ps[i]
		title := capTitle(wait(p.name), wait(p.wmName), atoms.utf8)
		gd, td := wait(p.geom), wait(p.trans)
		if owner != nil && capIsOwn(wait(p.pid), wait(p.host), owner) {
			continue
		}
		g, err := parseGeometry(gd)
		if err != nil {
			continue // gone
		}
		pt, err := parseTranslate(td)
		if err != nil {
			continue
		}
		out = append(out, ptypes.DisplaySource{ID: capWindowID(w), Kind: ptypes.DisplayWindow, Title: title,
			Bounds: image.Rect(pt.X, pt.Y, pt.X+g.w, pt.Y+g.h)})
	}
	if c.isClosed() {
		return nil, c.closeError()
	}
	return out, nil
}

// capIsOwn reports whether _NET_WM_PID and WM_CLIENT_MACHINE replies
// name owner.
func capIsOwn(pid, host []byte, owner *capOwner) bool {
	_, pf, pv, err := parsePropertyReply(pid)
	if err != nil || pf != 32 || len(pv) < 4 || le.Uint32(pv) != owner.pid {
		return false
	}
	_, hf, hv, err := parsePropertyReply(host)
	return err == nil && hf == 8 && string(hv) == owner.host
}

// capTitle picks _NET_WM_NAME (UTF-8), else WM_NAME (Latin-1 STRING or
// anything else decoded as UTF-8), bounded by TruncateLabel.
func capTitle(netName, wmName []byte, utf8Atom uint32) string {
	if netName != nil {
		if typ, format, v, err := parsePropertyReply(netName); err == nil && format == 8 && len(v) > 0 && typ == utf8Atom {
			if t := ptypes.TruncateLabel(decodeSelText(0, v)); t != "" {
				return t
			}
		}
	}
	if wmName != nil {
		if typ, format, v, err := parsePropertyReply(wmName); err == nil && format == 8 && len(v) > 0 {
			return ptypes.TruncateLabel(decodeSelText(typ, v))
		}
	}
	return ""
}

// capTopLevels lists the managed top-level windows.
func capTopLevels(c *conn, atoms capAtoms) ([]uint32, error) {
	root := c.screen.Root
	if atoms.clientList != 0 {
		_, format, v, _, err := c.getProperty(root, atoms.clientList, false, atomWindow, 0, maxCapClientList)
		capCheck(c, err)
		if err != nil && c.isClosed() {
			return nil, err
		}
		if err == nil && format == 32 {
			return parseWindowList(format, v, maxCapClientList), nil
		}
	}
	// No EWMH window manager: viewable InputOutput root children that
	// carry WM_STATE (ICCCM-managed), or, when none does (no window
	// manager at all), those with a name.
	data, err := capRoundTrip(c, newReq(capOpQueryTree, 0, 4).u32(root))
	if err != nil {
		return nil, err
	}
	kids, err := parseQueryTree(data)
	if err != nil {
		return nil, err
	}
	type pend struct{ attr, state, name, netName *cookie }
	ps := make([]pend, len(kids))
	for i, w := range kids {
		ps[i].attr, _ = c.send(newReq(capOpGetWindowAttributes, 0, 4).u32(w), nil, true)
		if atoms.wmState != 0 {
			ps[i].state, _ = c.send(newReq(opGetProperty, 0, 20).u32(w).u32(atoms.wmState).u32(atoms.wmState).u32(0).u32(1), nil, true)
		}
		ps[i].name, _ = c.send(newReq(opGetProperty, 0, 20).u32(w).u32(atomWMName).u32(0).u32(0).u32(1), nil, true)
		if atoms.netWMName != 0 {
			ps[i].netName, _ = c.send(newReq(opGetProperty, 0, 20).u32(w).u32(atoms.netWMName).u32(0).u32(0).u32(1), nil, true)
		}
	}
	// nonEmpty reports a GetProperty reply for an existing, non-empty
	// property (a value or bytes-after).
	nonEmpty := func(ck *cookie) bool {
		if ck == nil {
			return false
		}
		data, err := capWait(c, ck)
		return err == nil && len(data) >= 32 && le.Uint32(data[8:]) != 0 && (le.Uint32(data[12:]) > 0 || le.Uint32(data[16:]) > 0)
	}
	var managed, named []uint32
	for i, w := range kids {
		var attr capWinAttrs
		var aerr error
		if ps[i].attr == nil {
			aerr = ErrClosed
		} else if data, err := capWait(c, ps[i].attr); err == nil {
			attr, aerr = parseWinAttrs(data)
		} else {
			aerr = err
		}
		hasState := false
		var hasName bool
		if ps[i].state != nil {
			if data, err := capWait(c, ps[i].state); err == nil {
				if typ, _, v, err := parsePropertyReply(data); err == nil && typ != 0 && len(v) > 0 {
					hasState = true
				}
			}
		}
		hasName = nonEmpty(ps[i].name)
		if nonEmpty(ps[i].netName) {
			hasName = true
		}
		if aerr != nil || attr.class != 1 || attr.mapState != 2 || attr.overrideRedirect {
			continue
		}
		if hasState {
			managed = append(managed, w)
		} else if hasName {
			named = append(named, w)
		}
	}
	if c.isClosed() {
		return nil, c.closeError()
	}
	if len(managed) > 0 {
		return managed, nil
	}
	return named, nil
}
