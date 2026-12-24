package x11

import (
	"errors"
	"image"
	"net"
	"os"
	"runtime/debug"
)

// MIT-SHM presentation.
//
// When the server is on the same machine (unix socket) and offers MIT-SHM,
// Present converts the dirty rectangle straight into a shared-memory
// segment and sends a 40-byte ShmPutImage instead of streaming the pixels
// through the socket. Segments are a sealed memfd passed with ShmAttachFd
// (MIT-SHM 1.2), or SysV shm (shmget/shmat) on older servers. Two
// segments alternate; before one is written again, its previous
// ShmPutImage has been processed (each is sent checked: a GetInputFocus
// follows it, see conn.sendChecked), which also limits the server to one
// frame in flight.
//
// Hostile or broken servers: the segment is never read by the client
// (only written), so its contents cannot affect us; a memfd is sealed
// against shrinking (and refused when sealing fails) so the server cannot
// make our writes fault, and writes run with debug.SetPanicOnFault as a
// second line of defense. Any failure (the extension missing, the attach
// refused, an X error for a ShmPutImage, a fault) turns shared memory off
// for the window and Present continues with PutImage; a frame whose
// ShmPutImage failed is reported as an ExposeEvent so it gets repainted.

// maxShmBytes bounds one shared segment; larger frames use PutImage.
const maxShmBytes = 256 << 20

// shmAllocQuantum rounds segment sizes (fewer reallocations while a
// window is resized).
const shmAllocQuantum = 256 << 10

// useMITSHM can be cleared by tests to force PutImage; $BROWSER_X11_NOSHM
// does the same at run time.
var useMITSHM = true

// useShmFD can be cleared by tests to exercise the SysV segment path.
var useShmFD = true

// MIT-SHM minor opcodes.
const (
	shmQueryVersion = 0
	shmAttach       = 1
	shmDetach       = 2
	shmPutImage     = 3
	shmAttachFd     = 6
)

var errNoShm = errors.New("x11: shared memory unavailable")

// shmSeg is one shared segment.
type shmSeg struct {
	xid  uint32 // ShmSeg id (0: none)
	data []byte // our mapping (written, never read)
	sysv bool
	put  *cookie         // checked ShmPutImage not yet confirmed
	rect image.Rectangle // window rectangle of that put
}

// shmState is the window's MIT-SHM state (guarded by Window.presentMu).
type shmState struct {
	probed   bool
	ok       bool // in use
	major    byte
	useFD    bool // ShmAttachFd (MIT-SHM 1.2 + memfd)
	useSysV  bool // ShmAttach with SysV segments
	segs     [2]shmSeg
	next     int
	released bool // Close unmapped everything
}

// presentMode names the presentation path in use (for logs and tests).
func (w *Window) presentMode() string {
	w.presentMu.Lock()
	defer w.presentMu.Unlock()
	switch {
	case !w.shm.ok:
		return "putimage"
	case w.shm.useFD:
		return "shm-fd"
	default:
		return "shm-sysv"
	}
}

// shmProbe decides whether MIT-SHM can be used (called once, with
// presentMu).
func (w *Window) shmProbe() {
	s := &w.shm
	s.probed = true
	if !useMITSHM || os.Getenv("BROWSER_X11_NOSHM") != "" || (!haveMemfd && !haveSysV) {
		return
	}
	c := w.c
	if _, ok := c.nc.(*net.UnixConn); !ok {
		return // remote or TCP: the server cannot see our memory
	}
	e, err := c.queryExtension("MIT-SHM")
	if err != nil || !e.present {
		return
	}
	data, err := c.roundTrip(newReq(e.major, shmQueryVersion, 0))
	if err != nil || len(data) < 12 {
		return
	}
	major, minor := le.Uint16(data[8:]), le.Uint16(data[10:])
	if major < 1 {
		return
	}
	s.major = e.major
	s.useFD = haveMemfd && useShmFD && (major > 1 || minor >= 2)
	s.useSysV = haveSysV
	s.ok = s.useFD || s.useSysV
}

// shmPresent presents r of img through shared memory. handled is false
// when the caller must use PutImage instead.
func (w *Window) shmPresent(img *image.RGBA, r image.Rectangle) (handled bool, err error) {
	s := &w.shm
	if !s.probed {
		w.shmProbe()
	}
	if !s.ok || s.released {
		return false, nil
	}
	stride := w.pf.stride(r.Dx())
	need64 := int64(stride) * int64(r.Dy())
	if need64 <= 0 || need64 > maxShmBytes {
		return false, nil
	}
	need := int(need64)
	seg := &s.segs[s.next]
	if seg.put != nil {
		e := checkedResult(w.c.wait(seg.put))
		seg.put = nil
		if e != nil {
			lost := seg.rect
			w.shmDisable("ShmPutImage failed: %v", e)
			w.emitExpose(lost)
			if _, xerr := e.(*Error); !xerr {
				return true, e // connection closed or server not answering
			}
			return false, nil
		}
	}
	w.mu.Lock()
	full64 := int64(w.pf.stride(w.w)) * int64(w.h)
	w.mu.Unlock()
	full := need
	if full64 > 0 && full64 <= maxShmBytes {
		full = int(full64)
	}
	if len(seg.data) < need || len(seg.data) > 2*max(need, full)+2*shmAllocQuantum {
		w.shmFree(seg, true)
		if err := w.shmAlloc(seg, max(need, full)); err != nil {
			w.shmDisable("cannot allocate shared memory: %v", err)
			if w.c.isClosed() {
				return true, err
			}
			return false, nil
		}
	}
	if !w.shmWrite(seg.data[:need], stride, img, r) {
		w.shmDisable("fault writing shared memory")
		return false, nil
	}
	put := newReq(s.major, shmPutImage, 36).u32(w.id).u32(w.gc).
		u16(uint16(r.Dx())).u16(uint16(r.Dy())).               // total size of the image in the segment
		u16(0).u16(0).u16(uint16(r.Dx())).u16(uint16(r.Dy())). // source rectangle
		i16(int16(r.Min.X)).i16(int16(r.Min.Y)).
		u8(w.depth).u8(2 /* ZPixmap */).u8(0 /* no ShmCompletion */).u8(0).
		u32(seg.xid).u32(0 /* offset */)
	ck, err := w.c.sendChecked(put, nil)
	if err != nil {
		return true, err
	}
	seg.put, seg.rect = ck, r
	s.next ^= 1
	return true, nil
}

// shmWrite encodes r of img into the segment, reporting false on a
// memory fault (or any panic) instead of crashing.
func (w *Window) shmWrite(dst []byte, stride int, img *image.RGBA, r image.Rectangle) (ok bool) {
	old := debug.SetPanicOnFault(true)
	defer func() {
		debug.SetPanicOnFault(old)
		if recover() != nil {
			ok = false
		}
	}()
	w.pf.encodeInto(dst, stride, img, r)
	return true
}

// shmAlloc creates and attaches a segment of at least size bytes.
func (w *Window) shmAlloc(seg *shmSeg, size int) error {
	s := &w.shm
	c := w.c
	size = (size + shmAllocQuantum - 1) / shmAllocQuantum * shmAllocQuantum
	if size <= 0 || size > maxShmBytes {
		return errNoShm
	}
	if s.useFD {
		fd, data, err := shmCreateFD(size)
		if err == nil {
			xid, err := c.newID()
			if err != nil {
				shmCloseFD(fd)
				shmUnmap(data)
				return err
			}
			ck, err := c.sendChecked(newReq(s.major, shmAttachFd, 8).u32(xid).u8(1 /* read-only */).zero(3), unixRights(fd))
			shmCloseFD(fd) // the server has its own copy now
			if err == nil {
				err = checkedResult(c.wait(ck))
			}
			if err == nil {
				*seg = shmSeg{xid: xid, data: data}
				return nil
			}
			shmUnmap(data)
			if _, xerr := err.(*Error); !xerr {
				return err
			}
			c.logf("x11: MIT-SHM ShmAttachFd refused (%v), trying SysV segments", err)
		}
		s.useFD = false
	}
	if !s.useSysV {
		return errNoShm
	}
	id, data, err := sysvCreate(size)
	if err != nil {
		s.useSysV = false
		return err
	}
	xid, err := c.newID()
	if err != nil {
		sysvRemove(id)
		sysvDetach(data)
		return err
	}
	ck, err := c.sendChecked(newReq(s.major, shmAttach, 12).u32(xid).u32(uint32(id)).u8(1 /* read-only */).zero(3), nil)
	if err == nil {
		err = checkedResult(c.wait(ck))
	}
	// Mark the segment for removal now: it disappears once both sides
	// have detached (also if we crash).
	sysvRemove(id)
	if err != nil {
		sysvDetach(data)
		s.useSysV = false
		return err
	}
	*seg = shmSeg{xid: xid, data: data, sysv: true}
	return nil
}

// shmFree detaches and unmaps a segment whose last put has completed (or
// that the server will no longer use). detach sends ShmDetach.
func (w *Window) shmFree(seg *shmSeg, detach bool) {
	if seg.xid != 0 && detach {
		w.c.sendVoid(newReq(w.shm.major, shmDetach, 4).u32(seg.xid))
	}
	if seg.data != nil {
		if seg.sysv {
			sysvDetach(seg.data)
		} else {
			shmUnmap(seg.data)
		}
	}
	*seg = shmSeg{}
}

// shmDisable turns MIT-SHM off for the window (PutImage from now on).
func (w *Window) shmDisable(format string, args ...any) {
	s := &w.shm
	if !s.ok {
		return
	}
	w.c.logf("x11: MIT-SHM disabled: "+format, args...)
	s.ok = false
	for i := range s.segs {
		w.shmFree(&s.segs[i], !w.c.isClosed())
	}
}

// shmRelease unmaps the segments after the connection is closed (Close).
func (w *Window) shmRelease() {
	w.presentMu.Lock()
	defer w.presentMu.Unlock()
	s := &w.shm
	for i := range s.segs {
		w.shmFree(&s.segs[i], false)
	}
	s.ok, s.released = false, true
}

// emitExpose asks the ui to repaint r. Present runs on the goroutine that
// reads the events (and the channel closes with the connection), so the
// request goes through the event loop as a synthetic Expose event.
func (w *Window) emitExpose(r image.Rectangle) {
	r = r.Intersect(image.Rect(0, 0, 32767, 32767))
	if r.Empty() {
		return
	}
	var ev [32]byte
	ev[0] = evExpose
	le.PutUint32(ev[4:], w.id)
	le.PutUint16(ev[8:], uint16(r.Min.X))
	le.PutUint16(ev[10:], uint16(r.Min.Y))
	le.PutUint16(ev[12:], uint16(r.Dx()))
	le.PutUint16(ev[14:], uint16(r.Dy()))
	w.c.pushEvent(ev)
}
