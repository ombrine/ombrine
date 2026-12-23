//go:build linux

package pipewire

import (
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"browser/platform/internal/ptypes"
)

// Consume connects to the PipeWire remote on fd (the fd from the portal's
// OpenPipeWireRemote, or a connected socket to pipewire-0), creates a
// video input stream linked to node nodeID (AnyNode: the session
// manager's default video source) and waits until a format is
// negotiated. Consume takes ownership of fd: it is closed when the
// capture ends, and on error.
//
// want guides the negotiation: its pixel format is offered first, its
// size and rate are the defaults, and frames arriving faster than
// want.FPS are dropped. Frames are delivered as PixBGRA, PixRGBA,
// PixNV12, PixI420, PixYUY2, PixUYVY or PixRGB24 with the producer's
// stride/offset/size (and its VideoCrop region). A node that goes away
// ends the capture with ErrDeviceLost.
func Consume(fd int, nodeID uint32, want ptypes.VideoFormat) (ptypes.VideoCapture, error) {
	return ConsumeWith(fd, nodeID, want, Options{})
}

// Options tune ConsumeWith. Zero values give the defaults.
type Options struct {
	// NegotiateTimeout bounds the wait for a format (default 10 s).
	NegotiateTimeout time.Duration
	// LinkFallback is how long to wait for a session manager to link the
	// stream before linking it ourselves with the link factory (default
	// 2 s; negative: never).
	LinkFallback time.Duration
	// Props are extra client-node properties (media.role, node.name...).
	Props map[string]string
	// trace, when set, sees every message (tests and the recorder).
	trace func(out bool, m *message)
}

const (
	defaultNegotiate = 10 * time.Second
	defaultFallback  = 2 * time.Second
	maxEpollEvents   = 8
)

// ConsumeWith is Consume with options.
func ConsumeWith(fd int, nodeID uint32, want ptypes.VideoFormat, o Options) (ptypes.VideoCapture, error) {
	if fd < 0 {
		return nil, ptypes.ErrNoCapture
	}
	if o.NegotiateTimeout <= 0 {
		o.NegotiateTimeout = defaultNegotiate
	}
	if o.LinkFallback == 0 {
		o.LinkFallback = defaultFallback
	}
	l, err := newLoop(fd, o)
	if err != nil {
		return nil, err
	}
	cap := &capture{wakeFd: l.wake, done: make(chan struct{}), ready: make(chan error, 1)}
	if want.FPS > 0 && want.FPS <= ptypes.MaxVideoFPS {
		cap.minGap = time.Duration(float64(time.Second) / want.FPS * 0.85)
	}
	l.c = newClient(l, nodeID, want, o.Props)
	l.cap = cap
	go l.run(o)
	select {
	case err := <-cap.ready:
		if err != nil {
			cap.Close()
			<-cap.done
			return nil, err
		}
	case <-time.After(o.NegotiateTimeout + time.Second):
		cap.Close()
		<-cap.done
		return nil, ptypes.ErrNoCapture
	}
	return cap, nil
}

// ListVideoSources connects to the remote on fd, lists its video source
// nodes (cameras on the camera portal's remote) and closes fd.
func ListVideoSources(fd int) ([]Source, error) {
	if fd < 0 {
		return nil, ptypes.ErrNoCapture
	}
	l, err := newLoop(fd, Options{})
	if err != nil {
		return nil, err
	}
	defer l.cleanup()
	l.c = newClient(l, AnyNode, ptypes.VideoFormat{}, nil)
	l.c.list = true
	l.c.start()
	deadline := time.Now().Add(5 * time.Second)
	for !l.c.synced && l.c.err == nil {
		left := time.Until(deadline)
		if left <= 0 {
			return nil, ptypes.ErrNoCapture
		}
		if err := l.poll(left); err != nil {
			return nil, err
		}
	}
	if l.c.err != nil {
		return nil, l.c.err
	}
	return l.c.sources(), nil
}

// loop owns the connection: one goroutine runs the protocol and the
// data path, so no state is shared with other goroutines except through
// capture's mutex.
type loop struct {
	*linuxSys
	ep     int
	wake   int
	rfd    int // the readfd registered with epoll (-1: none)
	f      framer
	buf    []byte
	oob    []byte
	c      *client
	cap    *capture
	fb     frameBuilder
	trace  func(out bool, m *message)
	events [maxEpollEvents]syscall.EpollEvent
}

func newLoop(fd int, o Options) (*loop, error) {
	s, err := newLinuxSys(fd)
	if err != nil {
		syscall.Close(fd)
		return nil, ptypes.ErrNoCapture
	}
	l := &loop{linuxSys: s, rfd: -1, wake: -1, trace: o.trace,
		buf: make([]byte, 64<<10), oob: make([]byte, syscall.CmsgSpace(4*maxMsgFds))}
	if l.ep, err = syscall.EpollCreate1(syscall.EPOLL_CLOEXEC); err != nil {
		s.close()
		return nil, ptypes.ErrNoCapture
	}
	if l.wake, err = eventfd(); err != nil {
		syscall.Close(l.ep)
		s.close()
		return nil, ptypes.ErrNoCapture
	}
	for _, x := range []int{fd, l.wake} {
		ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(x)}
		if err := syscall.EpollCtl(l.ep, syscall.EPOLL_CTL_ADD, x, &ev); err != nil {
			l.cleanup()
			return nil, ptypes.ErrNoCapture
		}
	}
	return l, nil
}

func (l *loop) send(id, opcode uint32, payload []byte, fds []int) error {
	if l.trace != nil {
		l.trace(true, &message{ID: id, Opcode: opcode, Payload: payload})
	}
	return l.linuxSys.send(id, opcode, payload, fds)
}

func (l *loop) cleanup() {
	if l.c != nil {
		l.c.close()
	}
	for _, fd := range l.f.pending() {
		syscall.Close(fd)
	}
	if l.wake >= 0 {
		if l.cap != nil {
			l.cap.mu.Lock()
			l.cap.wakeFd = -1
			l.cap.mu.Unlock()
		}
		syscall.Close(l.wake)
		l.wake = -1
	}
	syscall.Close(l.ep)
	l.linuxSys.close()
}

// syncReadFd keeps epoll watching the client's current readfd.
func (l *loop) syncReadFd() {
	if l.c.readFd == l.rfd {
		return
	}
	if l.rfd >= 0 {
		syscall.EpollCtl(l.ep, syscall.EPOLL_CTL_DEL, l.rfd, nil)
	}
	l.rfd = l.c.readFd
	if l.rfd >= 0 {
		syscall.SetNonblock(l.rfd, true)
		ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(l.rfd)}
		if err := syscall.EpollCtl(l.ep, syscall.EPOLL_CTL_ADD, l.rfd, &ev); err != nil {
			l.c.fail(ptypes.ErrDeviceLost, "epoll: "+err.Error())
		}
	}
}

// poll waits up to d for events and handles them.
func (l *loop) poll(d time.Duration) error {
	ms := int(d / time.Millisecond)
	if ms < 1 {
		ms = 1
	}
	n, err := syscall.EpollWait(l.ep, l.events[:], ms)
	if err == syscall.EINTR {
		return nil
	}
	if err != nil {
		return ptypes.ErrDeviceLost
	}
	for i := 0; i < n; i++ {
		ev := l.events[i]
		switch int(ev.Fd) {
		case l.wake:
			drainEventfd(l.wake)
			return errWoken
		case l.sock:
			eof, err := l.recv(&l.f, l.buf, l.oob)
			if err != nil {
				l.c.fail(ptypes.ErrDeviceLost, "receive: "+err.Error())
			}
			for l.c.err == nil {
				m, err := l.f.next()
				if err != nil {
					l.c.fail(ptypes.ErrDeviceLost, err.Error())
					break
				}
				if m == nil {
					break
				}
				if l.trace != nil {
					l.trace(false, m)
				}
				l.c.handle(m)
				l.syncReadFd()
			}
			if eof || ev.Events&(syscall.EPOLLHUP|syscall.EPOLLERR) != 0 {
				l.c.fail(ptypes.ErrDeviceLost, "connection closed by the server")
			}
		case l.rfd:
			if drainEventfd(l.rfd) > 0 {
				l.process()
			}
		}
	}
	return nil
}

var errWoken = errors.New("woken")

// process runs one graph cycle, delivering at most one frame.
func (l *loop) process() {
	l.c.process(func(b *buffer) {
		cap := l.cap
		if cap == nil || !cap.wantsFrame() {
			return
		}
		f := l.fb.build(b, l.c.format)
		if f == nil {
			return
		}
		f.Captured = time.Now()
		cap.deliverFrame(f)
	})
}

func (l *loop) run(o Options) {
	cap := l.cap
	defer close(cap.done)
	defer l.cleanup()
	// Shared memory can be truncated by a hostile server: turn the fault
	// into a panic we recover from instead of a crash.
	debug.SetPanicOnFault(true)
	defer func() {
		if r := recover(); r != nil {
			cap.end(ptypes.ErrDeviceLost, fmt.Sprint("pipewire: fault: ", r))
		}
	}()
	l.c.start()
	start := time.Now()
	negotiated := false
	gen := -1
	for {
		if l.c.err != nil {
			if !negotiated {
				cap.ready <- l.c.err
			}
			cap.end(l.c.err, l.c.errMsg)
			return
		}
		if cap.isClosed() {
			return
		}
		if l.c.format != nil && l.c.gen != gen {
			gen = l.c.gen
			cap.setFormat(l.c.format.ptypesFormat())
			if !negotiated {
				negotiated = true
				cap.ready <- nil
			}
		}
		wait := 500 * time.Millisecond
		if !negotiated {
			el := time.Since(start)
			if el >= o.NegotiateTimeout {
				l.c.fail(ptypes.ErrNoCapture, "no format negotiated")
				continue
			}
			wait = min(wait, o.NegotiateTimeout-el)
			if o.LinkFallback > 0 && !l.c.linkSent && l.c.synced && l.c.boundID != idInvalid {
				if el >= o.LinkFallback {
					l.c.requestLink()
				} else {
					wait = min(wait, o.LinkFallback-el)
				}
			}
		}
		if err := l.poll(wait); err != nil {
			if err == errWoken {
				continue
			}
			l.c.fail(err, "poll")
		}
	}
}

// capture is the VideoCapture returned by Consume.
type capture struct {
	done   chan struct{}
	ready  chan error
	minGap time.Duration

	mu      sync.Mutex
	wakeFd  int // the loop's wake eventfd, -1 once the loop closed it
	format  ptypes.VideoFormat
	deliver func(*ptypes.RawFrame)
	started bool
	closed  bool
	err     error
	errMsg  string
	last    time.Time
	onEnd   func()
}

func (c *capture) setFormat(f ptypes.VideoFormat) {
	c.mu.Lock()
	c.format = f
	c.mu.Unlock()
}

func (c *capture) Format() ptypes.VideoFormat {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.format
}

func (c *capture) Done() <-chan struct{} { return c.done }

func (c *capture) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *capture) Start(deliver func(*ptypes.RawFrame)) error {
	if deliver == nil {
		return ptypes.ErrCaptureFormat
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		if c.err != nil {
			return c.err
		}
		return ptypes.ErrCaptureClosed
	}
	if c.started {
		return ptypes.ErrCaptureStarted
	}
	c.started, c.deliver = true, deliver
	return nil
}

func (c *capture) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// wantsFrame reports whether a frame would be delivered now (started,
// open, not faster than the wanted rate).
func (c *capture) wantsFrame() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.started || c.closed {
		return false
	}
	return c.minGap <= 0 || c.last.IsZero() || time.Since(c.last) >= c.minGap
}

// deliverFrame calls deliver unless Close came first: a Close that
// returns before this check prevents the call.
func (c *capture) deliverFrame(f *ptypes.RawFrame) {
	c.mu.Lock()
	if !c.started || c.closed {
		c.mu.Unlock()
		return
	}
	d := c.deliver
	c.last = time.Now()
	c.mu.Unlock()
	d(f)
}

// end records why the capture stopped (first reason wins).
func (c *capture) end(err error, msg string) {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		c.err, c.errMsg = err, msg
	}
	fn := c.onEnd
	c.onEnd = nil
	c.mu.Unlock()
	if fn != nil {
		go fn()
	}
}

// Close stops the capture; it returns at once (Done closes when the
// loop has released everything).
func (c *capture) Close() error {
	c.mu.Lock()
	already := c.closed
	if !c.closed {
		c.closed = true
		c.err = ptypes.ErrCaptureClosed
	}
	if !already && c.wakeFd >= 0 {
		var one [8]byte
		le.PutUint64(one[:], 1)
		syscall.Write(c.wakeFd, one[:])
	}
	fn := c.onEnd
	c.onEnd = nil
	c.mu.Unlock()
	if fn != nil {
		go fn()
	}
	return nil
}

// setOnEnd registers fn to run once when the capture ends or is closed
// (the portal session is closed with it). It runs at once if the
// capture already ended.
func (c *capture) setOnEnd(fn func()) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		go fn()
		return
	}
	c.onEnd = fn
	c.mu.Unlock()
}
