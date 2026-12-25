package remote

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/h264"
	"browser/media/codec/video/hw"
)

// Options configure a Client.
type Options struct {
	Launch      Launcher
	Channels    int           // shared memory channels (concurrent calls); default 4
	ChannelSize int           // bytes per channel; default 32 MiB (one 4K 10-bit frame fits)
	ArenaSize   int           // shared frame arena (zero-copy frames); default 256 MiB, < 0: none
	CallTimeout time.Duration // per decode/encode call; then the helper is killed. Default 2 s
	OpenTimeout time.Duration // start + hello, probe, opening a codec. Default 10 s
	IdleTimeout time.Duration // the helper exits after this long without a session (default 30 s; < 0: never)
	MaxCrashes  int           // this many crashes within CrashWindow disable the helper (default 3)
	CrashWindow time.Duration // default 2 minutes
	Logf        func(format string, args ...any)
}

// Errors.
var (
	// ErrDisabled: the helper crashed repeatedly; hardware and OS codecs
	// stay off for the rest of the session.
	ErrDisabled = fmt.Errorf("%w: media helper disabled after repeated crashes", video.ErrUnsupported)
	// ErrBackoff: the helper is waiting before the next restart.
	ErrBackoff error = transient{video.ErrUnsupported, "media helper restarting"}
	// ErrLost: the helper exited (crash, deadline) during or before the
	// call; the stream continues from the next key frame.
	ErrLost error = transient{video.ErrCorrupt, "media helper exited"}
	// errBusy: no shared-memory channel came free in time.
	errBusy error = transient{video.ErrUnsupported, "media helper busy"}
	// ErrNoHelper is returned by a Launcher when the helper cannot run on
	// this machine at all (no codec device, sandbox unavailable): the
	// client then stays off without counting a crash.
	ErrNoHelper = errors.New("remote: media helper not available")
)

// Client is the browser side of the media helper: it starts the helper
// on demand, supervises it (per-call deadlines, crash detection, restart
// with backoff, disabling after repeated crashes, exit when idle) and
// exposes its backends as hw.Backend proxies.
type Client struct {
	o Options

	spawnMu   sync.Mutex // serialises starts
	mu        sync.Mutex
	cur       *link
	crashes   []time.Time
	backoff   time.Duration
	notBefore time.Time
	disabled  bool
	nextSess  uint32

	probeMu  sync.Mutex
	probed   bool
	caps     []BackendCaps
	probeErr error

	Spawns  atomic.Int32 // helpers started (tests, about pages)
	Crashes atomic.Int32 // helper losses that were not idle exits
}

// NewClient returns a client; nothing starts until a backend is probed or
// opened.
func NewClient(o Options) *Client {
	if o.Channels <= 0 {
		o.Channels = 4
	}
	o.Channels = min(o.Channels, maxChannels)
	if o.ChannelSize <= 0 {
		o.ChannelSize = 32 << 20
	}
	o.ChannelSize = min(max(o.ChannelSize, minChannel), maxChannel)
	for o.Channels > 1 && o.Channels*o.ChannelSize > maxShm/2 {
		o.Channels--
	}
	switch {
	case o.ArenaSize == 0:
		o.ArenaSize = 256 << 20
	case o.ArenaSize < 0:
		o.ArenaSize = 0
	}
	o.ArenaSize = min(o.ArenaSize, maxArena, maxShm-o.Channels*o.ChannelSize) &^ (arenaAlign - 1)
	if o.CallTimeout <= 0 {
		o.CallTimeout = 2 * time.Second
	}
	if o.OpenTimeout <= 0 {
		o.OpenTimeout = 10 * time.Second
	}
	if o.IdleTimeout == 0 {
		o.IdleTimeout = 30 * time.Second
	}
	if o.MaxCrashes <= 0 {
		o.MaxCrashes = 3
	}
	if o.CrashWindow <= 0 {
		o.CrashWindow = 2 * time.Minute
	}
	return &Client{o: o}
}

func (c *Client) logf(format string, args ...any) {
	if c.o.Logf != nil {
		c.o.Logf(format, args...)
	}
}

// Disabled reports whether repeated crashes turned the helper off.
func (c *Client) Disabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.disabled
}

// Shutdown stops the helper (it restarts on the next use).
func (c *Client) Shutdown() {
	c.mu.Lock()
	l := c.cur
	c.mu.Unlock()
	if l != nil {
		l.intentional.Store(true)
		l.fail("shutdown")
	}
}

// link is one running helper.
type link struct {
	c      *Client
	p      Process
	shm    []byte
	chans  chan int
	arena  []byte // zero-copy frames (read-only for the browser)
	sendMu sync.Mutex
	users  atomic.Int32 // goroutines holding a channel or about to
	live   atomic.Int32 // open sessions
	used   atomic.Int64 // UnixNano when a session closed or a call ended last (idle exit)

	mu      sync.Mutex
	pending map[uint32]chan []byte
	tok     uint32

	// Released zero-copy frames not yet reported to the helper: they go
	// out in one message before the next call, or after releaseDelay,
	// which saves the helper a wake-up per frame.
	relMu    sync.Mutex
	rel      []int
	relTimer *time.Timer

	dead        chan struct{}
	once        sync.Once
	released    atomic.Bool
	intentional atomic.Bool
	reason      atomic.Value // string
}

// releaseDelay bounds how long the helper waits to learn that a
// zero-copy frame is free when no call follows.
const releaseDelay = 10 * time.Millisecond

// queueRelease reports the arena frame at off free (batched).
func (l *link) queueRelease(off int) {
	if l.isDead() {
		return
	}
	l.relMu.Lock()
	l.rel = append(l.rel, off)
	n := len(l.rel)
	if n == 1 {
		if l.relTimer == nil {
			l.relTimer = time.AfterFunc(releaseDelay, l.flushReleases)
		} else {
			l.relTimer.Reset(releaseDelay)
		}
	}
	l.relMu.Unlock()
	if n >= maxRelease {
		go l.flushReleases()
	}
}

// flushReleases sends the queued releases under a bounded watchdog and write
// deadline so a non-reading helper cannot stall the timer or GC cleanup.
func (l *link) flushReleases() {
	if l.isDead() {
		return
	}
	offs := l.takeReleases()
	if len(offs) == 0 {
		return
	}
	timeout := l.sendTimeout()
	deadline := time.Now().Add(timeout)
	watchdog := time.AfterFunc(timeout, func() {
		if l.fail("deadline") && l.c != nil {
			l.c.logf("mediahelper: %s send missed its %v deadline; killing the helper", OpRelease, timeout)
		}
	})
	defer watchdog.Stop()
	if err := l.sendReleasesUntil(offs, deadline); err != nil {
		l.failSend(OpRelease, timeout, err)
	}
}

func (l *link) takeReleases() []int {
	l.relMu.Lock()
	offs := l.rel
	l.rel = nil
	if l.relTimer != nil {
		l.relTimer.Stop()
	}
	l.relMu.Unlock()
	return offs
}

// flushReleasesUntil sends any queued releases within the caller's deadline
// (the caller's watchdog already covers this call).
func (l *link) flushReleasesUntil(deadline time.Time) error {
	offs := l.takeReleases()
	if len(offs) == 0 {
		return nil
	}
	return l.sendReleasesUntil(offs, deadline)
}

func (l *link) sendReleasesUntil(offs []int, deadline time.Time) error {
	for len(offs) > 0 && !l.isDead() {
		k := min(len(offs), maxRelease)
		w := newMessage(Header{Op: OpRelease, Channel: noChannel})
		w.u32(uint32(k))
		for _, o := range offs[:k] {
			w.int(o)
		}
		if err := l.sendUntil(w.b, deadline); err != nil {
			return err
		}
		offs = offs[k:]
	}
	if l.isDead() {
		return ErrClosed
	}
	return nil
}

func (l *link) isDead() bool {
	select {
	case <-l.dead:
		return true
	default:
		return false
	}
}

// fail marks the helper dead, kills it, closes the transport to interrupt any
// blocked I/O, and tells the client. It reports whether this call made the
// transition.
func (l *link) fail(reason string) bool {
	won := false
	l.once.Do(func() {
		won = true
		l.reason.Store(reason)
		// Kill before closing the transport so synchronous Windows pipes fail
		// immediately instead of waiting on CloseHandle; also close Conn in
		// case a custom Process.Kill does not close it.
		l.p.Kill()
		if c := l.p.Conn(); c != nil {
			_ = c.Close()
		}
		if l.c != nil {
			l.c.lost(l, reason)
		}
		close(l.dead)
		l.maybeRelease()
	})
	return won
}

func (l *link) failSend(op Op, timeout time.Duration, err error) {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		if l.fail("deadline") && l.c != nil {
			l.c.logf("mediahelper: %s send missed its %v deadline; killing the helper", op, timeout)
		}
		return
	}
	l.fail("send failed")
}

func (l *link) sendTimeout() time.Duration {
	if l.c != nil && l.c.o.CallTimeout > 0 {
		return l.c.o.CallTimeout
	}
	return 2 * time.Second
}

// maybeRelease unmaps shared memory once the helper is dead and no
// goroutine can still read it.
func (l *link) maybeRelease() {
	if l.isDead() && l.users.Load() == 0 && l.released.CompareAndSwap(false, true) {
		if r, ok := l.p.(interface{ Release() }); ok {
			r.Release()
		}
	}
}

func (l *link) readLoop() {
	buf := make([]byte, MaxMessage)
	go func() {
		select {
		case <-l.p.Done():
			l.fail("exited")
		case <-l.dead:
		}
	}()
	for {
		n, err := l.p.Conn().Recv(buf)
		if err != nil {
			l.fail("connection closed")
			return
		}
		h, _, err := parseHeader(buf[:n])
		if err != nil || h.Op != OpReply {
			l.fail("protocol violation")
			return
		}
		l.mu.Lock()
		ch := l.pending[h.Token]
		delete(l.pending, h.Token)
		l.mu.Unlock()
		if ch != nil { // replies to tokens we did not issue are dropped
			ch <- append([]byte(nil), buf[:n]...)
		}
	}
}

// call sends one request and waits for its reply, at most timeout; a
// missed deadline kills the helper. The reader is positioned after the
// reply head; the status error is returned too.
func (l *link) call(h Header, w *writer, timeout time.Duration) (*reader, error) {
	_, r, err := l.callHeader(h, w, timeout)
	return r, err
}

func (l *link) callHeader(h Header, w *writer, timeout time.Duration) (Header, *reader, error) {
	if l.isDead() {
		return Header{}, nil, ErrLost
	}
	if timeout <= 0 {
		timeout = l.sendTimeout()
	}
	deadline := time.Now().Add(timeout)
	// Start an independent watchdog before queueing, locking, flushing or
	// sending so a non-reading helper cannot block the call past timeout.
	watchdog := time.AfterFunc(timeout, func() {
		if l.fail("deadline") && l.c != nil {
			l.c.logf("mediahelper: %s call missed its %v deadline; killing the helper", h.Op, timeout)
		}
	})
	defer watchdog.Stop()

	ch := make(chan []byte, 1)
	l.mu.Lock()
	l.tok++
	if l.tok == 0 {
		l.tok = 1
	}
	h.Token = l.tok
	l.pending[h.Token] = ch
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.pending, h.Token)
		l.mu.Unlock()
	}()
	msg := w.b
	// Patch the header (the writer was created before the token existed).
	nw := newMessage(h)
	msg = append(nw.b, msg[headerSize:]...)
	if err := l.flushReleasesUntil(deadline); err != nil {
		l.failSend(OpRelease, timeout, err)
		return Header{}, nil, ErrLost
	}
	if err := l.sendUntil(msg, deadline); err != nil {
		l.failSend(h.Op, timeout, err)
		return Header{}, nil, ErrLost
	}
	select {
	case m := <-ch:
		watchdog.Stop()
		rh, r, err := parseHeader(m)
		if err != nil {
			l.fail("protocol violation")
			return Header{}, nil, ErrLost
		}
		head := readReplyHead(r)
		if r.err != nil {
			l.fail("protocol violation")
			return Header{}, nil, ErrLost
		}
		return rh, r, errFor(head.Status, head.Msg)
	case <-l.dead:
		return Header{}, nil, ErrLost
	}
}

// sendPresent sends a one-way OpPresent for a hardware Surface frame.
func (l *link) sendPresent(session uint32, frameID uint64, render bool, delay time.Duration) {
	if l.isDead() {
		return
	}
	if delay < 0 {
		delay = 0
	}
	if delay > time.Second {
		delay = time.Second
	}
	w := newMessage(Header{Op: OpPresent, Session: session, Channel: noChannel})
	writePresent(w, presentMsg{FrameID: frameID, Render: render, Delay: delay})
	_ = l.sendOneWay(OpPresent, w.b)
}

type surfaceFrameState struct {
	l    *link
	sess uint32
	fid  uint64
	done atomic.Bool
}

func (s *surfaceFrameState) present(render bool, delay time.Duration) {
	if s.done.CompareAndSwap(false, true) {
		s.l.sendPresent(s.sess, s.fid, render, delay)
	}
}

func (l *link) wrapSurfaceFrame(sess uint32, f surfaceFrameDesc) *video.Frame {
	st := &surfaceFrameState{l: l, sess: sess, fid: f.FrameID}
	vf := &video.Frame{
		Width: f.Width, Height: f.Height, BitDepth: 8,
		DisplayWidth: f.DispW, DisplayHeight: f.DispH,
		PTS: f.PTS, Duration: f.Dur,
		SurfaceFrame: f.FrameID,
	}
	vf.SetPresenter(st.present)
	vf.SetRelease(func() { st.present(false, 0) })
	runtime.AddCleanup(vf, func(s *surfaceFrameState) { go s.present(false, 0) }, st)
	return vf
}

type writeDeadliner interface {
	SetWriteDeadline(time.Time) error
}

// sendOneWay sends a message with no reply under an independent watchdog and
// write deadline; on stall or error the helper is killed.
func (l *link) sendOneWay(op Op, msg []byte) error {
	if l.isDead() {
		return ErrLost
	}
	timeout := l.sendTimeout()
	deadline := time.Now().Add(timeout)
	watchdog := time.AfterFunc(timeout, func() {
		if l.fail("deadline") && l.c != nil {
			l.c.logf("mediahelper: %s send missed its %v deadline; killing the helper", op, timeout)
		}
	})
	defer watchdog.Stop()
	if err := l.sendUntil(msg, deadline); err != nil {
		l.failSend(op, timeout, err)
		return ErrLost
	}
	return nil
}

// sendUntil writes one message before deadline (requests and one-way messages
// come from several goroutines). Callers must run an independent watchdog in
// addition to this write deadline so transports without write deadlines and
// sendMu contention are also bounded.
func (l *link) sendUntil(msg []byte, deadline time.Time) error {
	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	if l.isDead() {
		return ErrClosed
	}
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		return os.ErrDeadlineExceeded
	}
	conn := l.p.Conn()
	if wd, ok := conn.(writeDeadliner); ok {
		if err := wd.SetWriteDeadline(deadline); err != nil {
			return err
		}
		defer wd.SetWriteDeadline(time.Time{})
	}
	return conn.Send(msg)
}

// sharedFrame is the state a zero-copy frame's release needs (kept apart
// from the frame for its GC cleanup).
type sharedFrame struct {
	l      *link
	off    int
	refund func()
	once   sync.Once
}

func (s *sharedFrame) release() {
	s.once.Do(func() {
		s.refund()
		s.l.queueRelease(s.off)
		s.l.users.Add(-1)
		s.l.touch()
		s.l.maybeRelease()
	})
}

// wrapFrame makes a frame whose planes alias the helper's frame arena
// (readFrame checked the bounds and alignment). The arena stays mapped
// while such a frame lives; the helper reuses the memory after OpRelease.
// A compromised helper can change the pixels under us, never a size.
func (l *link) wrapFrame(f frameDesc) (*video.Frame, error) {
	n, _ := frameBytes(f.Width, f.Height, f.Depth)
	refund, err := hw.Charge(int64(n))
	if err != nil {
		return nil, err
	}
	l.users.Add(1)
	if l.isDead() {
		refund()
		l.users.Add(-1)
		l.touch()
		l.maybeRelease()
		return nil, ErrLost
	}
	b := l.arena[f.Offset : f.Offset+n : f.Offset+n]
	w, h := f.Width, f.Height
	cw, chh := (w+1)/2, (h+1)/2
	ys, cs := w*h, cw*chh
	vf := &video.Frame{Width: w, Height: h, BitDepth: f.Depth, ChromaShiftX: 1, ChromaShiftY: 1,
		YStride: w, UVStride: cw, PTS: f.PTS, Duration: f.Dur, DisplayWidth: f.DispW, DisplayHeight: f.DispH, Color: f.Color}
	if f.Depth == 8 {
		vf.Y, vf.U, vf.V = b[:ys:ys], b[ys:ys+cs:ys+cs], b[ys+cs:ys+2*cs:ys+2*cs]
	} else {
		b16 := u16View(b)
		if b16 == nil {
			// Do not queueRelease here: frames() releases fr.Frames[i:] on error.
			refund()
			l.users.Add(-1)
			l.touch()
			l.maybeRelease()
			return nil, fmt.Errorf("%w: misaligned frame", video.ErrCorrupt)
		}
		vf.Y16, vf.U16, vf.V16 = b16[:ys:ys], b16[ys:ys+cs:ys+cs], b16[ys+cs:ys+2*cs:ys+2*cs]
	}
	sf := &sharedFrame{l: l, off: f.Offset, refund: refund}
	vf.SetRelease(sf.release)
	runtime.AddCleanup(vf, func(s *sharedFrame) { s.release() }, sf)
	return vf, nil
}

// acquire takes a shared memory channel (released with release).
func (l *link) acquire(timeout time.Duration) (int, []byte, error) {
	l.users.Add(1)
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case i := <-l.chans:
		if l.isDead() {
			l.release(i)
			return 0, nil, ErrLost
		}
		off := i * l.c.o.ChannelSize
		return i, l.shm[off : off+l.c.o.ChannelSize : off+l.c.o.ChannelSize], nil
	case <-l.dead:
		l.users.Add(-1)
		l.touch()
		l.maybeRelease()
		return 0, nil, ErrLost
	case <-t.C:
		l.users.Add(-1)
		l.touch()
		l.maybeRelease()
		return 0, nil, errBusy
	}
}

func (l *link) release(i int) {
	l.chans <- i
	l.users.Add(-1)
	l.touch()
	l.maybeRelease()
}

// lost records a helper loss.
func (c *Client) lost(l *link, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur == l {
		c.cur = nil
	}
	if l.intentional.Load() {
		return
	}
	c.crashLocked(reason)
}

func (c *Client) crashLocked(reason string) {
	c.Crashes.Add(1)
	now := time.Now()
	recent := c.crashes[:0]
	for _, t := range c.crashes {
		if now.Sub(t) < c.o.CrashWindow {
			recent = append(recent, t)
		}
	}
	c.crashes = append(recent, now)
	if c.backoff == 0 {
		c.backoff = 100 * time.Millisecond
	} else {
		c.backoff = min(2*c.backoff, 10*time.Second)
	}
	c.notBefore = now.Add(c.backoff)
	if len(c.crashes) >= c.o.MaxCrashes && !c.disabled {
		c.disabled = true
		c.logf("mediahelper: %d helper failures within %v (last: %s); hardware and OS video codecs are off for this session",
			len(c.crashes), c.o.CrashWindow, reason)
		return
	}
	c.logf("mediahelper: helper lost (%s); restart allowed in %v", reason, c.backoff)
}

// maxBackoffWait: ensure sleeps through a remaining restart backoff up to
// this long.
const maxBackoffWait = 500 * time.Millisecond

// ensure returns the running helper, starting one if needed.
func (c *Client) ensure() (*link, error) {
	c.spawnMu.Lock()
	defer c.spawnMu.Unlock()
	c.mu.Lock()
	switch {
	case c.disabled:
		c.mu.Unlock()
		return nil, ErrDisabled
	case c.cur != nil:
		l := c.cur
		c.mu.Unlock()
		return l, nil
	case time.Now().Before(c.notBefore):
		// A short remaining backoff is waited out (the caller is a decode
		// or encode goroutine, never the UI); a long one fails fast.
		wait := time.Until(c.notBefore)
		c.mu.Unlock()
		if wait > maxBackoffWait {
			return nil, ErrBackoff
		}
		time.Sleep(wait)
	default:
		c.mu.Unlock()
	}
	if c.o.Launch == nil {
		return nil, fmt.Errorf("%w: no media helper launcher", video.ErrUnsupported)
	}
	chSize := c.o.Channels * c.o.ChannelSize
	size := chSize + c.o.ArenaSize
	p, err := c.o.Launch(size)
	if err != nil {
		c.mu.Lock()
		if errors.Is(err, ErrNoHelper) {
			// Nothing to run (no codec device, no sandbox): not a crash.
			c.disabled = true
			c.logf("mediahelper: not started: %v", err)
		} else {
			c.crashLocked("start: " + err.Error())
		}
		c.mu.Unlock()
		return nil, fmt.Errorf("%w: media helper: %v", video.ErrUnsupported, err)
	}
	c.Spawns.Add(1)
	if len(p.Shm()) < size {
		p.Kill()
		c.mu.Lock()
		c.crashLocked("short shared memory")
		c.mu.Unlock()
		return nil, fmt.Errorf("%w: media helper shared memory", video.ErrUnsupported)
	}
	l := &link{c: c, p: p, shm: p.Shm()[:chSize:chSize], arena: p.Shm()[chSize:size:size], chans: make(chan int, c.o.Channels),
		pending: map[uint32]chan []byte{}, dead: make(chan struct{})}
	for i := 0; i < c.o.Channels; i++ {
		l.chans <- i
	}
	go l.readLoop()
	w := newMessage(Header{Op: OpHello, Channel: noChannel})
	w.u32(Version)
	w.u32(uint32(c.o.Channels))
	w.u64(uint64(c.o.ChannelSize))
	w.u64(uint64(c.o.ArenaSize))
	r, err := l.call(Header{Op: OpHello, Channel: noChannel}, w, c.o.OpenTimeout)
	if err == nil && r.done() != nil {
		err = ErrProtocol
	}
	if err != nil {
		l.fail("hello: " + err.Error())
		return nil, fmt.Errorf("%w: media helper did not start: %v", video.ErrUnsupported, err)
	}
	c.mu.Lock()
	c.cur = l
	c.mu.Unlock()
	c.armIdle(l)
	return l, nil
}

// touch records that a session closed or a call ended (armIdle counts
// idleness from the last one).
func (l *link) touch() { l.used.Store(time.Now().UnixNano()) }

// armIdle stops l once it has had no session and no call for IdleTimeout,
// counted from the last session close or call end, not from the timer's
// start (a session that just closed is not cut short at a tick).
func (c *Client) armIdle(l *link) {
	if c.o.IdleTimeout < 0 {
		return
	}
	c.armIdleAfter(l, c.o.IdleTimeout)
}

func (c *Client) armIdleAfter(l *link, d time.Duration) {
	time.AfterFunc(d, func() {
		if l.isDead() {
			return
		}
		if l.live.Load() > 0 || l.users.Load() > 0 {
			c.armIdleAfter(l, c.o.IdleTimeout)
			return
		}
		if idle := time.Duration(time.Now().UnixNano() - l.used.Load()); l.used.Load() != 0 && idle < c.o.IdleTimeout {
			c.armIdleAfter(l, c.o.IdleTimeout-idle)
			return
		}
		l.intentional.Store(true)
		l.fail("idle")
	})
}

// Inject sends a crash or hang test op (TestCrash, TestHang, TestPanic)
// to the running helper without waiting for an answer; only helpers
// started in test mode obey.
func (c *Client) Inject(kind uint32) error {
	c.mu.Lock()
	l := c.cur
	c.mu.Unlock()
	if l == nil {
		return ErrLost
	}
	w := newMessage(Header{Op: OpTest, Token: 0, Channel: noChannel})
	w.u32(kind)
	return l.sendOneWay(OpTest, w.b)
}

// Probe asks the helper what its backends can do (once per session; the
// result is cached).
func (c *Client) Probe() ([]BackendCaps, error) {
	c.probeMu.Lock()
	defer c.probeMu.Unlock()
	if c.probed {
		return c.caps, c.probeErr
	}
	c.probed = true
	l, err := c.ensure()
	if err == nil {
		var r *reader
		h := Header{Op: OpProbe, Channel: noChannel}
		r, err = l.call(h, newMessage(h), c.o.OpenTimeout)
		if err == nil {
			c.caps = readProbe(r)
			if r.done() != nil {
				c.caps = nil
				err = ErrProtocol
				l.fail("bad probe reply")
			}
		}
	}
	c.probeErr = err
	if err != nil {
		c.logf("mediahelper: probe failed: %v", err)
	}
	return c.caps, err
}

func (c *Client) newSession() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextSess++
	if c.nextSess == 0 {
		c.nextSess = 1
	}
	return c.nextSess
}

// Backend returns the proxy for the helper's backend called name.
func (c *Client) Backend(name string) hw.Backend { return &proxy{c: c, name: name, local: name} }

// BackendAs is a proxy registered locally as local for the helper's
// backend name (tests and benchmarks that run both sides in one process
// and one registry).
func (c *Client) BackendAs(local, name string) hw.Backend {
	return &proxy{c: c, name: name, local: local}
}

type proxy struct {
	c     *Client
	name  string // the helper's backend
	local string // Name() in this process
}

func (p *proxy) Name() string { return p.local }

// probeWait bounds how long a codec open waits for the helper's first
// capability probe (process start, sandbox, driver initialisation).
const probeWait = 3 * time.Second

// ProbeWait implements hw.ProbeWaiter.
func (p *proxy) ProbeWait() time.Duration { return min(probeWait, p.c.o.OpenTimeout) }

// ErrUnavailable: the helper has no such backend.
var ErrUnavailable = errors.New("remote: backend unavailable in the media helper")

func (p *proxy) Probe() ([]hw.Capability, error) {
	list, err := p.c.Probe()
	if err != nil {
		return nil, err
	}
	for _, b := range list {
		if b.Name != p.name {
			continue
		}
		if b.Err != "" {
			return nil, fmt.Errorf("%w: %s", ErrUnavailable, b.Err)
		}
		out := make([]hw.Capability, 0, len(b.Caps))
		for _, c := range b.Caps {
			if !c.Encode {
				// The helper re-runs hw's validating wrapper: H.264 goes
				// over as Annex B built from the wrapper's AVCC units and
				// out-of-band parameter sets; the helper reorders.
				switch c.Codec {
				case media.CodecH264:
					c.Framing = hw.FramingAVCC
				default:
					c.Framing = hw.FramingAnnexB
				}
				c.DecodeOrder = false
			}
			out = append(out, c)
		}
		if len(out) == 0 {
			return nil, ErrUnavailable
		}
		return out, nil
	}
	return nil, ErrUnavailable
}

// Decoders.

type remoteDecoder struct {
	c      *Client
	l      *link
	id     uint32
	open   openDecoder
	params [][]byte // H.264: latest parameter sets, re-sent at the first key frame after (re)opening
	resend bool
	buf    []byte
}

func (p *proxy) NewDecoder(cap hw.Capability, cfg hw.DecoderConfig) (hw.Decoder, error) {
	depth := cfg.BitDepth
	if depth < 8 {
		depth = 8
	}
	if n, ok := frameBytes(max(cfg.Width, 1), max(cfg.Height, 1), min(depth, 12)); !ok || n > p.c.o.ChannelSize {
		return nil, fmt.Errorf("%w: %dx%d frames do not fit the media helper's shared memory", video.ErrUnsupported, cfg.Width, cfg.Height)
	}
	d := &remoteDecoder{c: p.c, open: openDecoder{Backend: p.name, Accel: cap.Accel, Codec: cfg.Codec,
		Profile: max(cfg.Profile, -1), Level: max(cfg.Level, -1), Depth: min(max(cfg.BitDepth, 0), 16),
		Width: cfg.Width, Height: cfg.Height, Low: cfg.LowLatency, Opts: cfg.Options, SurfaceID: cfg.Options.SurfaceLayer}}
	if cfg.Codec != media.CodecH264 && cfg.Codec != media.CodecHEVC && len(cfg.Config) <= maxConfig {
		d.open.Config = append([]byte(nil), cfg.Config...)
	}
	d.setParams(cfg.ParamSets)
	if err := d.reopen(); err != nil {
		if !errors.Is(err, video.ErrUnsupported) || errors.Is(err, errFault) {
			p.c.logf("mediahelper: %s %s decoder %dx%d not opened: %v", p.name, cfg.Codec, cfg.Width, cfg.Height, err)
		}
		return nil, err
	}
	return d, nil
}

func (d *remoteDecoder) setParams(ps [][]byte) {
	if len(ps) == 0 {
		return
	}
	d.params = d.params[:0]
	for _, p := range ps {
		d.params = append(d.params, append([]byte(nil), p...))
	}
}

func (d *remoteDecoder) reopen() error {
	l, err := d.c.ensure()
	if err != nil {
		return err
	}
	id := d.c.newSession()
	var flags uint16
	if d.open.SurfaceID != 0 {
		flags |= flagSurface
	}
	h := Header{Op: OpOpenDecoder, Flags: flags, Session: id, Channel: noChannel}
	w := newMessage(h)
	writeOpenDecoder(w, d.open)
	if len(w.b) > MaxMessage {
		return fmt.Errorf("%w: codec configuration too large", video.ErrUnsupported)
	}
	r, err := l.call(h, w, d.c.o.OpenTimeout)
	if err == nil && r.done() != nil {
		err = ErrProtocol
		l.fail("bad open reply")
	}
	if err != nil {
		return err
	}
	d.l, d.id, d.resend = l, id, true
	l.live.Add(1)
	return nil
}

// sample builds the bytes the helper's validating wrapper parses.
func (d *remoteDecoder) sample(au *hw.AccessUnit) []byte {
	if d.open.Codec != media.CodecH264 || au.H264 == nil {
		return au.Data
	}
	if len(au.ParamSets) > 0 {
		d.setParams(au.ParamSets)
	}
	inBand := false
	for _, n := range au.H264.NALs {
		inBand = inBand || n.Type == h264.NALSPS || n.Type == h264.NALPPS
	}
	// In-band parameter sets stay where they are: a stream may redefine a
	// PPS id between the fields or slices of one access unit. The stored
	// sets go in front only when the helper has not seen them: after a
	// (re)open, or when they came out of band (avcC, no in-band copy).
	var params [][]byte
	if (d.resend && au.Key) || (len(au.ParamSets) > 0 && !inBand) {
		params = d.params
	}
	if au.Key {
		d.resend = false
	}
	d.buf = d.buf[:0]
	for _, p := range params {
		d.buf = h264.AppendAnnexB(d.buf, p)
	}
	for _, n := range au.H264.NALs {
		d.buf = h264.AppendAnnexB(d.buf, n.Data)
	}
	return d.buf
}

func (d *remoteDecoder) alive() bool {
	if d.l != nil && d.l.isDead() {
		d.drop()
	}
	return d.l != nil
}

func (d *remoteDecoder) drop() {
	if d.l != nil {
		d.l.live.Add(-1)
		d.l.touch()
		d.l = nil
	}
}

func (d *remoteDecoder) Decode(au *hw.AccessUnit) ([]*video.Frame, error) {
	if !d.alive() {
		if !au.Key {
			return nil, ErrLost
		}
		if err := d.reopen(); err != nil {
			return nil, err
		}
	}
	data := d.sample(au)
	if len(data) == 0 {
		return nil, nil
	}
	if len(data) > d.c.o.ChannelSize || len(data) > media.MaxSampleSize {
		return nil, fmt.Errorf("%w: access unit of %d bytes", video.ErrTooLarge, len(data))
	}
	l := d.l
	ci, ch, err := l.acquire(d.c.o.CallTimeout)
	if err != nil {
		d.alive()
		return nil, err
	}
	defer l.release(ci)
	copy(ch, data)
	h := Header{Op: OpDecode, Session: d.id, Channel: uint32(ci)}
	w := newMessage(h)
	writeSample(w, sampleMsg{PTS: au.PTS, Dur: au.Dur, Key: au.Key, Len: len(data)})
	return d.frames(l, h, w, ch)
}

// frames runs a call that answers with frames, following More, and copies
// every frame out of shared memory (or wraps metadata-only Surface frames).
func (d *remoteDecoder) frames(l *link, h Header, w *writer, ch []byte) ([]*video.Frame, error) {
	maxW, maxH, maxPix := d.open.Opts.Limits()
	dimsOK := func(fw, fh, dw, dh int) bool {
		return fw >= 1 && fh >= 1 && fw <= maxW && fh <= maxH &&
			int64(fw)*int64(fh) <= int64(maxPix) &&
			dw >= 0 && dh >= 0 && dw <= 4*maxW && dh <= 4*maxH
	}
	var out []*video.Frame
	for round := 0; ; round++ {
		rh, r, err := l.callHeader(h, w, d.c.o.CallTimeout)
		if err != nil {
			d.alive()
			return out, err
		}
		var more bool
		if rh.Flags&flagSurfaceFrames != 0 {
			// Planeless frames only for a session in Surface mode (the
			// desktop helpers never send them; a frame without planes
			// must not reach a consumer that converts it).
			sfr := readSurfaceFrames(r)
			if d.open.SurfaceID == 0 {
				r.fail()
			}
			for _, f := range sfr.Frames {
				if !dimsOK(f.Width, f.Height, f.DispW, f.DispH) {
					r.fail()
				}
			}
			if r.done() != nil {
				l.fail("bad surface frames reply")
				d.alive()
				for _, o := range out {
					o.Release()
				}
				return nil, ErrLost
			}
			for _, f := range sfr.Frames {
				out = append(out, l.wrapSurfaceFrame(d.id, f))
			}
			more = sfr.More
		} else {
			fr := readFrames(r, len(ch), len(l.arena))
			for _, f := range fr.Frames {
				if !dimsOK(f.Width, f.Height, f.DispW, f.DispH) {
					r.fail()
				}
			}
			if r.done() != nil {
				l.fail("bad frames reply")
				d.alive()
				for _, o := range out {
					o.Release()
				}
				return nil, ErrLost
			}
			for i, f := range fr.Frames {
				var vf *video.Frame
				if f.Shared {
					vf, err = l.wrapFrame(f)
				} else {
					vf, err = copyFrame(ch, f)
				}
				if err != nil {
					for _, rem := range fr.Frames[i:] {
						if rem.Shared {
							l.queueRelease(rem.Offset)
						}
					}
					for _, o := range out {
						o.Release()
					}
					return nil, err
				}
				out = append(out, vf)
			}
			more = fr.More
		}
		if !more {
			return out, nil
		}
		if round >= 64 || len(out) > 4*MaxFrames {
			l.fail("too many frames")
			d.alive()
			for _, o := range out {
				o.Release()
			}
			return nil, ErrLost
		}
		h.Op = OpMore
		w = newMessage(h)
	}
}

// copyFrame builds a frame from a validated descriptor (readFrame checked
// that the planes lie inside the channel). The helper may rewrite shared
// memory at any time: only pixel values can change under us, never a size.
func copyFrame(ch []byte, f frameDesc) (*video.Frame, error) {
	n, _ := frameBytes(f.Width, f.Height, f.Depth)
	src := ch[f.Offset : f.Offset+n]
	w, h := f.Width, f.Height
	cw, chh := (w+1)/2, (h+1)/2
	ys, cs := w*h, cw*chh
	var vf *video.Frame
	var err error
	if f.Depth == 8 {
		vf, err = hw.NewFrame(w, h, f.PTS)
		if err != nil {
			return nil, err
		}
		copy(vf.Y[:ys], src[:ys])
		copy(vf.U[:cs], src[ys:ys+cs])
		copy(vf.V[:cs], src[ys+cs:ys+2*cs])
	} else {
		vf, err = hw.NewFrame16(w, h, f.Depth, f.PTS)
		if err != nil {
			return nil, err
		}
		s16 := u16View(src)
		if s16 == nil {
			vf.Release()
			return nil, fmt.Errorf("%w: misaligned frame", video.ErrCorrupt)
		}
		copy(vf.Y16[:ys], s16[:ys])
		copy(vf.U16[:cs], s16[ys:ys+cs])
		copy(vf.V16[:cs], s16[ys+cs:ys+2*cs])
	}
	vf.DisplayWidth, vf.DisplayHeight = f.DispW, f.DispH
	vf.Duration = f.Dur
	vf.Color = f.Color
	return vf, nil
}

func (d *remoteDecoder) Drain() []*video.Frame {
	if !d.alive() {
		return nil
	}
	l := d.l
	ci, ch, err := l.acquire(d.c.o.CallTimeout)
	if err != nil {
		return nil
	}
	defer l.release(ci)
	h := Header{Op: OpFlush, Session: d.id, Channel: uint32(ci)}
	w := newMessage(h)
	w.bool(false)
	out, _ := d.frames(l, h, w, ch)
	d.resend = true
	return out
}

func (d *remoteDecoder) Reset() {
	d.resend = true
	if !d.alive() {
		return
	}
	h := Header{Op: OpFlush, Session: d.id, Channel: noChannel}
	w := newMessage(h)
	w.bool(true)
	if _, err := d.l.call(h, w, d.c.o.CallTimeout); err != nil {
		d.alive()
	}
}

// SetSurfaceLayer implements hw.SurfaceLayerSetter: switches the remote
// decoder between hardware Surface mode (layerID > 0) and ByteBuffer mode (0).
func (d *remoteDecoder) SetSurfaceLayer(layerID uint32) error {
	old := d.open.SurfaceID
	if old == layerID {
		return nil
	}
	d.open.SurfaceID = layerID
	d.resend = true
	if !d.alive() {
		return nil
	}
	h := Header{Op: OpSetSurface, Session: d.id, Channel: noChannel}
	w := newMessage(h)
	w.u32(layerID)
	r, err := d.l.call(h, w, d.c.o.OpenTimeout)
	if err == nil && r.done() != nil {
		d.l.fail("bad set-surface reply")
		err = ErrLost
	}
	if err != nil {
		// a reopen opens in the mode the caller still assumes
		d.open.SurfaceID = old
		d.alive()
		return err
	}
	return nil
}

func (d *remoteDecoder) Close() {
	if !d.alive() {
		return
	}
	l := d.l
	d.drop()
	h := Header{Op: OpClose, Session: d.id, Channel: noChannel}
	l.call(h, newMessage(h), d.c.o.CallTimeout)
}

// Encoders.

type remoteEncoder struct {
	c      *Client
	p      *proxy
	accel  hw.Accel
	codec  string
	l      *link
	id     uint32
	cfg    video.EncoderConfig
	hasCfg bool
	rate   int
	fps    float64
	speed  int
	out    video.EncodedFrame
	buf    []byte
}

func (p *proxy) NewEncoder(cap hw.Capability) (video.Encoder, error) {
	e := &remoteEncoder{c: p.c, p: p, accel: cap.Accel, codec: cap.Codec, speed: hw.SpeedAuto}
	if err := e.reopen(); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *remoteEncoder) reopen() error {
	l, err := e.c.ensure()
	if err != nil {
		return err
	}
	id := e.c.newSession()
	h := Header{Op: OpOpenEncoder, Session: id, Channel: noChannel}
	w := newMessage(h)
	writeOpenEncoder(w, openEncoder{Backend: e.p.name, Accel: e.accel, Codec: e.codec})
	r, err := l.call(h, w, e.c.o.OpenTimeout)
	if err == nil && r.done() != nil {
		err = ErrProtocol
		l.fail("bad open reply")
	}
	if err != nil {
		return err
	}
	e.l, e.id = l, id
	l.live.Add(1)
	if e.hasCfg {
		if err := e.configure(); err != nil {
			return err
		}
		if e.rate > 0 {
			e.SetRates(e.rate, e.fps)
		}
		if e.speed != hw.SpeedAuto {
			e.SetSpeed(e.speed)
		}
	}
	return nil
}

func (e *remoteEncoder) alive() bool {
	if e.l != nil && e.l.isDead() {
		e.l.live.Add(-1)
		e.l.touch()
		e.l = nil
	}
	return e.l != nil
}

// simple sends a request without shared memory and checks the status.
func (e *remoteEncoder) simple(h Header, w *writer, timeout time.Duration) error {
	r, err := e.l.call(h, w, timeout)
	if err == nil && r.done() != nil {
		e.l.fail("bad reply")
		err = ErrLost
	}
	if err != nil {
		e.alive()
	}
	return err
}

func (e *remoteEncoder) configure() error {
	h := Header{Op: OpEncConfigure, Session: e.id, Channel: noChannel}
	w := newMessage(h)
	writeEncoderConfig(w, e.cfg)
	if len(w.b) > MaxMessage {
		return fmt.Errorf("%w: encoder parameters too large", video.ErrUnsupported)
	}
	return e.simple(h, w, e.c.o.OpenTimeout)
}

func (e *remoteEncoder) Configure(c video.EncoderConfig) error {
	if n, ok := frameBytes(c.Width, c.Height, 8); !ok || n > e.c.o.ChannelSize {
		return fmt.Errorf("%w: encode size %dx%d", video.ErrUnsupported, c.Width, c.Height)
	}
	e.cfg, e.hasCfg = c, true
	var err error
	if !e.alive() {
		err = e.reopen()
	} else {
		err = e.configure()
	}
	if err != nil && (!errors.Is(err, video.ErrUnsupported) || errors.Is(err, errFault)) {
		e.c.logf("mediahelper: %s %s encoder %dx%d not configured: %v", e.p.name, e.codec, c.Width, c.Height, err)
	}
	return err
}

func (e *remoteEncoder) Encode(f *video.Frame, forceKey bool) (*video.EncodedFrame, error) {
	if !e.hasCfg {
		return nil, errors.New("remote: encoder not configured")
	}
	if err := video.CheckI420(f, e.cfg.Width, e.cfg.Height); err != nil {
		return nil, err
	}
	if !e.alive() {
		if err := e.reopen(); err != nil {
			return nil, err
		}
		forceKey = true
	}
	l := e.l
	ci, ch, err := l.acquire(e.c.o.CallTimeout)
	if err != nil {
		e.alive()
		return nil, err
	}
	defer l.release(ci)
	w, h := f.Width, f.Height
	cw, chh := (w+1)/2, (h+1)/2
	o := copyPlane(ch, f.Y, f.YStride, w, h)
	o += copyPlane(ch[o:], f.U, f.UVStride, cw, chh)
	copyPlane(ch[o:], f.V, f.UVStride, cw, chh)
	hd := Header{Op: OpEncode, Session: e.id, Channel: uint32(ci)}
	wr := newMessage(hd)
	writeEncodeReq(wr, encodeReq{Width: w, Height: h, PTS: f.PTS, Dur: f.Duration, ForceKey: forceKey})
	r, err := l.call(hd, wr, e.c.o.CallTimeout)
	if err != nil {
		e.alive()
		return nil, err
	}
	rep := readEncodeReply(r, len(ch))
	if r.done() != nil || (rep.Has && rep.Len == 0) {
		l.fail("bad encode reply")
		e.alive()
		return nil, ErrLost
	}
	if !rep.Has {
		return nil, nil
	}
	// The data is copied out; the hw wrapper validates it (H.264 syntax,
	// sizes) before anything else sees it.
	e.buf = append(e.buf[:0], ch[:rep.Len]...)
	e.out = video.EncodedFrame{Data: e.buf, Key: rep.Key, PTS: rep.PTS, Width: rep.Width, Height: rep.Height,
		TemporalID: rep.TemporalID, LayerSync: rep.LayerSync, Droppable: rep.Droppable, QP: rep.QP}
	return &e.out, nil
}

func (e *remoteEncoder) SetRates(bitrate int, fps float64) {
	if bitrate < 0 || bitrate > maxBitrate || !(fps >= 0 && fps <= 240) {
		return
	}
	e.rate, e.fps = bitrate, fps
	if !e.alive() {
		return
	}
	h := Header{Op: OpEncRates, Session: e.id, Channel: noChannel}
	w := newMessage(h)
	w.int(bitrate)
	w.f64(fps)
	e.simple(h, w, e.c.o.CallTimeout)
}

// RequestRecovery implements hw.RecoveryRequester.
func (e *remoteEncoder) RequestRecovery() {
	if !e.alive() {
		return
	}
	h := Header{Op: OpEncRecovery, Session: e.id, Channel: noChannel}
	e.simple(h, newMessage(h), e.c.o.CallTimeout)
}

// SetSpeed implements hw.SpeedSetter.
func (e *remoteEncoder) SetSpeed(speed int) {
	e.speed = min(max(speed, -1), 16)
	if !e.alive() {
		return
	}
	h := Header{Op: OpEncSpeed, Session: e.id, Channel: noChannel}
	w := newMessage(h)
	w.int(e.speed)
	e.simple(h, w, e.c.o.CallTimeout)
}

func (e *remoteEncoder) Close() {
	if !e.alive() {
		return
	}
	l := e.l
	l.live.Add(-1)
	l.touch()
	e.l = nil
	h := Header{Op: OpClose, Session: e.id, Channel: noChannel}
	l.call(h, newMessage(h), e.c.o.CallTimeout)
}
