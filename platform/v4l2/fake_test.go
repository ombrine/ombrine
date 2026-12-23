package v4l2

import (
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"browser/platform/internal/ptypes"
)

// fakeFmt is one pixel format of a fake camera.
type fakeFmt struct {
	fcc   uint32
	sizes [][2]uint32
	rates []uint32 // discrete fps for every size
	step  *frmSize // stepwise range instead of sizes
}

// fakeEvent is what the "hardware" does next.
type fakeEvent struct {
	kind      int // evFrame, evStall, evErrno, evErrorFlag
	data      []byte
	bytesused int // -1: len(data)
	errno     syscall.Errno
}

const (
	evFrame = iota
	evStall
	evErrno
	evErrorFlag
)

// fakeCam is a scripted V4L2 device: it decodes the ioctl structures
// with the layout under test and answers like a UVC driver.
type fakeCam struct {
	l     *layout
	card  string
	bus   string
	caps  uint32
	fmts  []fakeFmt
	extra int // bytes added to every buffer length

	openErr  error
	sfmtBPL  uint32 // bytesperline S_FMT reports (0 = minimum)
	reqCount uint32 // count REQBUFS returns (0 = asked)
	endless  bool   // ENUM_* never fails (hostile driver)

	script chan fakeEvent
	wakeCh chan struct{}

	mu         sync.Mutex
	cur        pixFormat
	nbufs      int
	bufLen     int
	mapped     map[int64][]byte
	queued     []int
	streaming  bool
	streamons  int
	streamoffs int
	pending    *fakeEvent
	opens      int
	closes     int
	unmaps     int
	ioctls     int
	seq        uint32
	inDeliver  atomic.Bool
	badUnmap   atomic.Bool // munmap while a deliver ran
	sFmtCalls  int
	owner      *fakeDev // file that owns the buffers (vb2 queue owner)
	streamonEr syscall.Errno
}

func newFakeCam(l *layout, fmts ...fakeFmt) *fakeCam {
	return &fakeCam{l: l, card: "Fake UVC Camera", bus: "usb-0000:00:14.0-2",
		caps: capVideoCapture | capStreaming | capDeviceCaps, fmts: fmts,
		script: make(chan fakeEvent, 64), wakeCh: make(chan struct{}, 1), mapped: map[int64][]byte{}}
}

func (c *fakeCam) push(ev ...fakeEvent) {
	for _, e := range ev {
		c.script <- e
	}
}

func frame(data []byte) fakeEvent { return fakeEvent{kind: evFrame, data: data, bytesused: -1} }

// fakeDev is one open file of a fakeCam.
type fakeDev struct{ c *fakeCam }

func (c *fakeCam) open(string) (device, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.openErr != nil {
		return nil, c.openErr
	}
	c.opens++
	return &fakeDev{c}, nil
}

func (d *fakeDev) close() error {
	c := d.c
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closes++
	if c.owner == d {
		c.owner = nil
		c.streaming = false
		c.queued = nil
		c.nbufs = 0
	}
	return nil
}

func (d *fakeDev) monotonic() time.Duration { return 100 * time.Second }

func (d *fakeDev) wake() {
	select {
	case d.c.wakeCh <- struct{}{}:
	default:
	}
}

func (d *fakeDev) wait(time.Duration) (waitResult, error) {
	c := d.c
	c.mu.Lock()
	p := c.pending
	c.mu.Unlock()
	if p != nil {
		return waitReady, nil
	}
	select {
	case <-c.wakeCh:
		return waitWoken, nil
	case ev := <-c.script:
		if ev.kind == evStall {
			return waitTimeout, nil
		}
		c.mu.Lock()
		c.pending = &ev
		c.mu.Unlock()
		return waitReady, nil
	}
}

func (d *fakeDev) mmap(offset int64, length int) ([]byte, error) {
	c := d.c
	c.mu.Lock()
	defer c.mu.Unlock()
	b := make([]byte, length)
	c.mapped[offset] = b
	return b, nil
}

func (d *fakeDev) munmap(b []byte) error {
	c := d.c
	if c.inDeliver.Load() {
		c.badUnmap.Store(true)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unmaps++
	return nil
}

func (c *fakeCam) findFmt(fcc uint32) *fakeFmt {
	for i := range c.fmts {
		if c.fmts[i].fcc == fcc {
			return &c.fmts[i]
		}
	}
	return nil
}

func (d *fakeDev) ioctl(req uintptr, b []byte) error {
	c := d.c
	l := c.l
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ioctls++
	switch req {
	case l.req.querybuf, l.req.qbuf, l.req.dqbuf, l.req.streamon, l.req.streamoff:
		if c.owner != d {
			return syscall.EBUSY
		}
	}
	switch req {
	case l.req.querycap:
		if len(b) != capabilitySize {
			return syscall.EFAULT
		}
		copy(b, l.encodeCapability(capability{Driver: "uvcvideo", Card: c.card, BusInfo: c.bus, Version: 0x60100,
			Caps: c.caps | capDeviceCaps, DevCaps: c.caps &^ capDeviceCaps}))
	case l.req.enumFmt:
		fd := l.decodeFmtdesc(b)
		if c.endless {
			copy(b, l.encodeFmtdesc(fmtdesc{Index: fd.Index, Type: 1, PixelFormat: fccYUYV}))
			return nil
		}
		if fd.Type != bufTypeVideoCapture || int(fd.Index) >= len(c.fmts) {
			return syscall.EINVAL
		}
		copy(b, l.encodeFmtdesc(fmtdesc{Index: fd.Index, Type: fd.Type, Description: "fmt", PixelFormat: c.fmts[fd.Index].fcc}))
	case l.req.enumFrameSizes:
		fs := l.decodeFrmSize(b)
		if c.endless {
			copy(b, l.encodeFrmSize(frmSize{Index: fs.Index, PixelFormat: fs.PixelFormat, Type: frmsizeDiscrete, MinW: 640 + fs.Index, MinH: 480}))
			return nil
		}
		f := c.findFmt(fs.PixelFormat)
		if f == nil {
			return syscall.EINVAL
		}
		if f.step != nil {
			if fs.Index != 0 {
				return syscall.EINVAL
			}
			s := *f.step
			s.PixelFormat = f.fcc
			copy(b, l.encodeFrmSize(s))
			return nil
		}
		if int(fs.Index) >= len(f.sizes) {
			return syscall.EINVAL
		}
		sz := f.sizes[fs.Index]
		copy(b, l.encodeFrmSize(frmSize{Index: fs.Index, PixelFormat: f.fcc, Type: frmsizeDiscrete, MinW: sz[0], MinH: sz[1]}))
	case l.req.enumFrameIntervals:
		fi := l.decodeFrmIval(b)
		if c.endless {
			copy(b, l.encodeFrmIval(frmIval{Index: fi.Index, PixelFormat: fi.PixelFormat, Width: fi.Width, Height: fi.Height, Type: frmivalDiscrete, MinNum: 1, MinDen: 30 + fi.Index}))
			return nil
		}
		f := c.findFmt(fi.PixelFormat)
		if f == nil || int(fi.Index) >= len(f.rates) {
			return syscall.EINVAL
		}
		copy(b, l.encodeFrmIval(frmIval{Index: fi.Index, PixelFormat: f.fcc, Width: fi.Width, Height: fi.Height, Type: frmivalDiscrete, MinNum: 1, MinDen: f.rates[fi.Index]}))
	case l.req.gFmt:
		copy(b, l.encodeFormat(bufTypeVideoCapture, c.cur))
	case l.req.sFmt:
		c.sFmtCalls++
		typ, p := l.decodeFormat(b)
		if typ != bufTypeVideoCapture {
			return syscall.EINVAL
		}
		if c.owner != nil {
			return syscall.EBUSY // buffers allocated (by this or another file)
		}
		f := c.findFmt(p.PixelFormat)
		if f == nil {
			f = &c.fmts[0]
		}
		p.PixelFormat = f.fcc
		pix := fourccPix(f.fcc)
		p.BytesPerLine, p.SizeImage = 0, 0
		if pix != ptypes.PixMJPEG {
			p.BytesPerLine = uint32(pix.MinStride(0, int(p.Width)))
			if c.sfmtBPL != 0 {
				p.BytesPerLine = c.sfmtBPL
			}
			p.SizeImage = p.BytesPerLine * p.Height
			if pix.Planes() > 1 {
				p.SizeImage = p.SizeImage * 3 / 2
			}
		} else {
			p.SizeImage = p.Width * p.Height * 2
		}
		p.Field = 1
		c.cur = p
		copy(b, l.encodeFormat(typ, p))
	case l.req.sParm, l.req.gParm:
		sp := l.decodeStreamParm(b)
		if sp.Num == 0 {
			sp.Num, sp.Den = 1, 30
		}
		sp.Capability = capTimePerFrame
		copy(b, l.encodeStreamParm(sp))
	case l.req.reqbufs:
		r := l.decodeReqbufs(b)
		if r.Memory != memoryMMAP || r.Type != bufTypeVideoCapture {
			return syscall.EINVAL
		}
		if c.owner != nil && c.owner != d {
			return syscall.EBUSY
		}
		c.owner = d
		if c.reqCount != 0 {
			r.Count = c.reqCount
		}
		c.nbufs = int(r.Count)
		c.bufLen = int(c.cur.SizeImage) + c.extra
		copy(b, l.encodeReqbufs(r))
	case l.req.querybuf:
		bi := l.decodeBuffer(b)
		if int(bi.Index) >= c.nbufs {
			return syscall.EINVAL
		}
		bi.Offset = bi.Index * 4096 * 1024
		bi.Length = uint32(c.bufLen)
		copy(b, l.encodeBuffer(bi))
	case l.req.qbuf:
		bi := l.decodeBuffer(b)
		if int(bi.Index) >= c.nbufs {
			return syscall.EINVAL
		}
		for _, q := range c.queued {
			if q == int(bi.Index) {
				return syscall.EINVAL
			}
		}
		c.queued = append(c.queued, int(bi.Index))
	case l.req.dqbuf:
		ev := c.pending
		if ev == nil || !c.streaming {
			return syscall.EAGAIN
		}
		c.pending = nil
		switch ev.kind {
		case evErrno:
			return ev.errno
		}
		if len(c.queued) == 0 {
			return syscall.EAGAIN
		}
		idx := c.queued[0]
		c.queued = c.queued[1:]
		buf := c.mapped[int64(idx)*4096*1024]
		n := copy(buf, ev.data)
		used := uint32(n)
		if ev.bytesused >= 0 {
			used = uint32(ev.bytesused)
		}
		c.seq++
		out := buffer{Index: uint32(idx), Type: bufTypeVideoCapture, BytesUsed: used, Memory: memoryMMAP,
			Flags: bufFlagTimestampMono, Sec: 99, Usec: 990000, Sequence: c.seq}
		if ev.kind == evErrorFlag {
			out.Flags |= bufFlagError
		}
		copy(b, l.encodeBuffer(out))
	case l.req.streamon:
		if c.streamonEr != 0 {
			return c.streamonEr
		}
		c.streaming = true
		c.streamons++
	case l.req.streamoff:
		c.streaming = false
		c.streamoffs++
		c.queued = nil
	default:
		return syscall.ENOTTY
	}
	return nil
}

// fakeEnv builds an env over fake cameras (node i is /dev/video<i>).
func fakeEnv(l *layout, cams ...*fakeCam) *env {
	byPath := map[string]*fakeCam{}
	var nodes []node
	for i, c := range cams {
		p := "/dev/video" + string(rune('0'+i))
		byPath[p] = c
		nodes = append(nodes, node{id: "v4l2:" + p, path: p, group: "/devices/usb1/1-" + string(rune('1'+i))})
	}
	return &env{l: l,
		nodes: func() ([]node, error) { return nodes, nil },
		open: func(p string) (device, error) {
			c := byPath[p]
			if c == nil {
				return nil, syscall.ENOENT
			}
			return c.open(p)
		},
		now:         func() time.Time { return time.Unix(1000, 0) },
		pollTimeout: time.Millisecond,
		maxRestarts: 3,
		coalesce:    time.Millisecond,
		after:       func(d time.Duration, f func()) { time.AfterFunc(d, f) },
	}
}
