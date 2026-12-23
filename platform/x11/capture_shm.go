package x11

import (
	"net"
	"os"
	"runtime/debug"
)

// MIT-SHM for capture: ShmGetImage makes the server write the pixels
// into a segment we attached read-write, instead of streaming them
// through the socket (a 1080p frame is 8 MB). One segment per capture
// session, grown as needed; the same memfd (ShmAttachFd, MIT-SHM 1.2) /
// SysV choice as the presentation path in shm.go.
//
// Hostile or broken servers: the segment is shared with the server,
// which may change it at any time, so it is only ever copied out (with
// the reply's size checked against the segment and the frame) into our
// own buffer, never handed to consumers; a memfd is sealed against
// shrinking so the server cannot make our reads fault, and the copy runs
// with debug.SetPanicOnFault as a second line of defense. Any SHM
// failure turns shared memory off for the session (GetImage from then
// on).

// capShm is a capture session's shared segment.
type capShm struct {
	probed bool
	ok     bool
	major  byte
	useFD  bool
	sysv   bool // SysV allowed
	xid    uint32
	data   []byte
	isSysV bool // data is a SysV mapping
}

// probe decides whether MIT-SHM can be used on c.
func (s *capShm) probe(c *conn) {
	s.probed = true
	if !useMITSHM || os.Getenv("BROWSER_X11_NOSHM") != "" || (!haveMemfd && !haveSysV) {
		return
	}
	if _, ok := c.nc.(*net.UnixConn); !ok {
		return // remote: the server cannot see our memory
	}
	e, err := capQueryExtension(c, "MIT-SHM")
	if err != nil || !e.present {
		return
	}
	data, err := capRoundTrip(c, newReq(e.major, shmQueryVersion, 0))
	if err != nil || len(data) < 12 {
		return
	}
	major, minor := le.Uint16(data[8:]), le.Uint16(data[10:])
	if major < 1 {
		return
	}
	s.major = e.major
	s.useFD = haveMemfd && useShmFD && (major > 1 || minor >= 2)
	s.sysv = haveSysV
	s.ok = s.useFD || s.sysv
}

// ensure makes the segment at least size bytes; false turns SHM off.
func (s *capShm) ensure(c *conn, size int) bool {
	if !s.ok {
		return false
	}
	if len(s.data) >= size && len(s.data) <= 2*size+2*shmAllocQuantum {
		return true
	}
	s.free(c, true)
	size = (size + shmAllocQuantum - 1) / shmAllocQuantum * shmAllocQuantum
	if size <= 0 || size > maxCapShmBytes {
		s.disable(c)
		return false
	}
	if s.useFD {
		if fd, data, err := shmCreateFD(size); err == nil {
			xid, err := c.newID()
			if err != nil {
				shmCloseFD(fd)
				shmUnmap(data)
				s.disable(c)
				return false
			}
			ck, err := c.sendChecked(newReq(s.major, shmAttachFd, 8).u32(xid).u8(0 /* read-write */).zero(3), unixRights(fd))
			shmCloseFD(fd)
			if err == nil {
				err = checkedResult(capWait(c, ck))
			}
			if err == nil {
				s.xid, s.data, s.isSysV = xid, data, false
				return true
			}
			shmUnmap(data)
			if _, xerr := err.(*Error); !xerr {
				s.disable(c)
				return false
			}
		}
		s.useFD = false
	}
	if !s.sysv {
		s.disable(c)
		return false
	}
	id, data, err := sysvCreate(size)
	if err != nil {
		s.disable(c)
		return false
	}
	xid, err := c.newID()
	if err != nil {
		sysvRemove(id)
		sysvDetach(data)
		s.disable(c)
		return false
	}
	ck, err := c.sendChecked(newReq(s.major, shmAttach, 12).u32(xid).u32(uint32(id)).u8(0 /* read-write */).zero(3), nil)
	if err == nil {
		err = checkedResult(capWait(c, ck))
	}
	sysvRemove(id) // destroyed once both sides detached
	if err != nil {
		sysvDetach(data)
		s.disable(c)
		return false
	}
	s.xid, s.data, s.isSysV = xid, data, true
	return true
}

// free detaches (if detach and the connection is up) and unmaps the
// segment.
func (s *capShm) free(c *conn, detach bool) {
	if s.xid != 0 && detach && c != nil && !c.isClosed() {
		c.sendVoid(newReq(s.major, shmDetach, 4).u32(s.xid))
	}
	if s.data != nil {
		if s.isSysV {
			sysvDetach(s.data)
		} else {
			shmUnmap(s.data)
		}
	}
	s.xid, s.data, s.isSysV = 0, nil, false
}

func (s *capShm) disable(c *conn) {
	s.free(c, true)
	s.ok = false
}

// grab reads rect r of drawable d (depth/pf) into *buf as BGRA through
// the segment. handled is false when the caller should use GetImage
// (SHM unusable); err is an X error or connection error otherwise.
func (s *capShm) grab(c *conn, d uint32, depth byte, pf *pixfmt, buf *[]byte, x, y, w, h int) (handled bool, err error) {
	if !s.probed {
		s.probe(c)
	}
	stride := pf.stride(w)
	need := stride * h
	if !s.ok || need <= 0 || need > maxCapShmBytes || !s.ensure(c, need) {
		return false, nil
	}
	req := newReq(s.major, shmGetImage, 28).u32(d).i16(int16(x)).i16(int16(y)).u16(uint16(w)).u16(uint16(h)).
		u32(0xffffffff).u8(2 /* ZPixmap */).zero(3).u32(s.xid).u32(0)
	data, err := capRoundTrip(c, req)
	if err != nil {
		if isXErr(err, capErrMatch, capErrDrawable, capErrWindow, capErrPixmap) {
			return true, err // about the drawable, not about SHM
		}
		if _, xerr := err.(*Error); xerr {
			s.disable(c)
			return false, nil
		}
		return true, err
	}
	if len(data) < 16 || data[1] != depth {
		s.disable(c)
		return false, nil
	}
	if size := uint64(le.Uint32(data[12:])); size < uint64(need) || size > uint64(len(s.data)) {
		s.disable(c)
		return false, nil
	}
	if !s.copyOut(capBuf(buf, 4*w*h), pf, stride, w, h) {
		s.disable(c)
		return false, nil
	}
	return true, nil
}

// copyOut converts the segment into dst, reporting false on a memory
// fault (or any panic).
func (s *capShm) copyOut(dst []byte, pf *pixfmt, stride, w, h int) (ok bool) {
	old := debug.SetPanicOnFault(true)
	defer func() {
		debug.SetPanicOnFault(old)
		if recover() != nil {
			ok = false
		}
	}()
	pf.toBGRA(dst, s.data, stride, w, h)
	return true
}
