//go:build linux && !android && !nogpu

package client

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"browser/platform/gpu/helper"
	"browser/platform/gpu/proto"
	"browser/platform/gpu/sandbox"
	phelper "browser/platform/helper"
)

// Tunables.
const (
	idleGraceDefault  = 10 * time.Second // helper kept this long after the last context closes
	ackEvery          = 32               // messages between unsolicited ring acknowledgements
	maxDroppedReplies = 16               // unsolicited unknown-token replies before killing helper
)

// testKnobs are set only by this package's tests.
type testKnobs struct {
	enabled      bool   // pass test=1: test ops honoured
	backend      string // "fake"
	trap         bool
	allowSW      bool
	forbid       string
	home         string
	browserPID   int
	stderr       *os.File
	readyTimeout time.Duration
	upload       uint32
	download     uint32
	noDevice     bool // do not require a GPU device (fake backend)
	landlockOnly bool // use ModeLandlockOnly even where user namespaces work
}

// supervisor owns the helper process and the policy.
type supervisor struct {
	mu            sync.Mutex
	pol           policy
	h             *helperProc
	idle          *time.Timer
	idleGrace     time.Duration
	allowNoUserns bool
	test          testKnobs
	lastSpawn     spawnInfo // last start-up (tests, measurements)

	staticOnce sync.Once
	static     staticInfo
}

type staticInfo struct {
	ok          bool
	why         string
	userns      bool
	usernsWhy   string
	landlockABI int
}

// spawnInfo describes the last helper start-up.
type spawnInfo struct {
	dur   time.Duration
	err   error
	exit  *os.ProcessState // set when the helper died during start-up
	ready proto.Ready
}

var sup = newSupervisor()

func newSupervisor() *supervisor {
	return &supervisor{pol: newPolicy(time.Now), idleGrace: idleGraceDefault}
}

// SetAllowNoUserns lets the browser use the reduced Landlock+seccomp
// sandbox (no namespaces) where unprivileged user namespaces are
// unavailable. Off by default: GPU WebGL is then unavailable (software).
func SetAllowNoUserns(allow bool) {
	sup.mu.Lock()
	sup.allowNoUserns = allow
	sup.mu.Unlock()
}

// Available reports whether GPU WebGL can be used: Linux on amd64 or
// arm64, BROWSER_GPU is not "0", seccomp and Landlock are available, a
// supported GPU is present, unprivileged user namespaces work (or the
// reduced sandbox is allowed), and GPU was not disabled for the session
// (repeated losses, a driver without a required feature, a helper that
// cannot start).
func Available() (bool, string) { return sup.available() }

func (s *supervisor) available() (bool, string) {
	if os.Getenv("BROWSER_GPU") == "0" {
		return false, "disabled by BROWSER_GPU=0"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.staticInfoLocked()
	if !st.ok {
		return false, st.why
	}
	if s.pol.disabled != "" {
		return false, s.pol.disabled
	}
	if _, why := s.modeLocked(); why != "" {
		return false, why
	}
	return true, ""
}

func (s *supervisor) staticInfoLocked() staticInfo {
	s.staticOnce.Do(func() {
		st := &s.static
		switch {
		case phelper.ArchFor(runtime.GOARCH) == nil:
			st.why = "no seccomp filter for " + runtime.GOARCH
		case !phelper.SeccompAvailable():
			st.why = "seccomp filters unavailable"
		default:
			st.landlockABI = phelper.LandlockABI()
			if st.landlockABI < 1 {
				st.why = "Landlock unavailable"
				break
			}
			if !s.test.noDevice {
				if _, err := sandbox.Detect(""); err != nil {
					st.why = "no supported GPU found"
					break
				}
			}
			st.userns, st.usernsWhy = phelper.UsernsAvailable()
			st.ok = true
		}
	})
	return s.static
}

// modeLocked picks the sandbox mode, or explains why there is none.
func (s *supervisor) modeLocked() (phelper.Mode, string) {
	st := s.staticInfoLocked()
	if s.test.landlockOnly {
		if st.landlockABI < phelper.MinLandlockABI(phelper.ModeLandlockOnly) {
			return 0, "Landlock ABI too old"
		}
		return phelper.ModeLandlockOnly, ""
	}
	if st.userns {
		return phelper.ModeFull, ""
	}
	if !s.allowNoUserns {
		return 0, st.usernsWhy
	}
	if st.landlockABI < phelper.MinLandlockABI(phelper.ModeLandlockOnly) {
		return 0, fmt.Sprintf("%s, and Landlock ABI %d is too old for the reduced sandbox", st.usernsWhy, st.landlockABI)
	}
	return phelper.ModeLandlockOnly, ""
}

// Shutdown stops the helper now (the global setting went Off): every open
// Conn is lost, not guilty. A later Open starts a new helper.
func Shutdown() {
	sup.mu.Lock()
	h := sup.h
	sup.h = nil
	if sup.idle != nil {
		sup.idle.Stop()
		sup.idle = nil
	}
	sup.mu.Unlock()
	if h != nil {
		h.die(lossShutdown, "GPU process stopped (GPU disabled)", nil)
	}
}

// Open creates a GPU WebGL context, starting the helper if needed.
func Open(o OpenOptions) (proto.Conn, error) { return sup.open(o) }

func (s *supervisor) open(o OpenOptions) (proto.Conn, error) {
	if ok, why := s.available(); !ok {
		return nil, &reasonError{ErrUnavailable, why}
	}
	if (o.Version != 1 && o.Version != 2) || o.Width < 0 || o.Height < 0 || o.Width > proto.MaxDim || o.Height > proto.MaxDim {
		return nil, errors.New("gpu/client: bad OpenOptions")
	}
	s.mu.Lock()
	h, err := s.helperLocked(o.Site)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	c, err := h.newConn(o)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	// Create the GL context now so that a failure falls back to software
	// at creation time rather than mid-use.
	c.enc.Op(proto.OpCreateContext, c.id, uint32(o.Version), uint32(o.Flags), uint32(o.Width), uint32(o.Height))
	r, err := c.Sync(proto.DefaultFlushDeadline)
	if err == nil && r.Status != proto.StatusOK {
		err = fmt.Errorf("gpu/client: context creation failed: %v", r.Status)
	}
	if err == nil {
		h.mu.Lock()
		c.created = true
		h.mu.Unlock()
	}
	if errors.Is(err, ErrLost) {
		if why, _ := c.LossCause(); why != "" {
			err = &reasonError{ErrLost, "context creation: " + why}
		}
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// helperLocked returns a live helper, starting one (after the backoff) if
// needed. s.mu is held (and released while sleeping).
func (s *supervisor) helperLocked(site string) (*helperProc, error) {
	for tries := 0; ; tries++ {
		if ok, why := s.pol.allowed(site); !ok {
			if s.pol.disabled != "" {
				return nil, &reasonError{ErrUnavailable, why}
			}
			return nil, &reasonError{ErrBlocked, why}
		}
		if s.h != nil && !s.h.isDead() {
			return s.h, nil
		}
		s.h = nil
		d := s.pol.backoff()
		if d == 0 || tries > 0 {
			break
		}
		s.mu.Unlock()
		time.Sleep(d)
		s.mu.Lock()
	}
	mode, why := s.modeLocked()
	if why != "" {
		return nil, &reasonError{ErrUnavailable, why}
	}
	h, err := s.spawnLocked(mode)
	if err != nil {
		return nil, err
	}
	s.h = h
	return h, nil
}

// helperDied is called once per helper death (not holding h.mu).
func (s *supervisor) helperDied(h *helperProc, k lossKind, guiltySite string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.h == h {
		s.h = nil
	}
	s.pol.loss(k, guiltySite)
}

// connClosed starts the idle timer when h has no contexts left.
func (s *supervisor) connClosed(h *helperProc, left int) {
	if left > 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.h != h {
		return
	}
	if s.idle != nil {
		s.idle.Stop()
	}
	s.idle = time.AfterFunc(s.idleGrace, func() {
		s.mu.Lock()
		if s.h != h || h.connCount() > 0 {
			s.mu.Unlock()
			return
		}
		s.h, s.idle = nil, nil
		s.mu.Unlock()
		h.die(lossIdle, "GPU process stopped (idle)", nil)
	})
}

// ---------------------------------------------------------------------------
// Spawning.

// spawnLocked starts a helper and waits for its ready handshake.
func (s *supervisor) spawnLocked(mode phelper.Mode) (h *helperProc, err error) {
	t0 := time.Now()
	info := spawnInfo{}
	defer func() {
		info.dur, info.err = time.Since(t0), err
		s.lastSpawn = info
		if err != nil {
			// Deterministic start-up failures (no GPU, no robust context,
			// sandbox cannot be built) disable GPU for the session;
			// timeouts and crashes are losses (retried with backoff).
			var de *disableError
			if errors.As(err, &de) {
				s.pol.disable(de.reason)
			} else {
				s.pol.loss(lossSpawn, "")
			}
		}
	}()
	up, down := uint32(proto.DefaultUploadSize), uint32(proto.DefaultDownloadSize)
	if s.test.upload != 0 {
		up, down = s.test.upload, s.test.download
	}
	o := phelper.SpawnOptions{Role: helper.Role, Mode: mode, ShmSize: int64(up) + int64(down), Stderr: s.test.stderr}
	a := helper.Args{Upload: up, Download: down}
	if s.test.enabled {
		a.Fake, a.AllowSW = s.test.backend == "fake", s.test.allowSW
		o.Test = &phelper.TestOptions{Trap: s.test.trap, Forbid: s.test.forbid, Home: s.test.home, BrowserPID: s.test.browserPID}
	}
	o.Arg = a.String()
	p, err := phelper.Spawn(o)
	if err != nil {
		return nil, fmt.Errorf("gpu/client: %w", err)
	}
	h = &helperProc{sup: s, proc: p, sock: p.Conn, shm: p.Shm, up: up, down: down, ring: newRing(up),
		dl: dlAlloc{size: down}, conns: map[uint32]*ctxConn{}, pending: map[uint32]*waiter{},
		deadCh: make(chan struct{}), doneCh: make(chan struct{}), exited: make(chan struct{}),
		ringCh: make(chan struct{})}
	go func(h *helperProc) { // h: not the named result, which the returns below overwrite
		<-p.Done()
		h.exitState = p.ExitState()
		close(h.exited)
		h.die(lossCrash, "GPU process exited ("+exitString(h.exitState)+")", nil)
	}(h)
	exitNow := func(wait time.Duration) *os.ProcessState {
		select {
		case <-h.exited:
			return h.exitState
		case <-time.After(wait):
			return nil
		}
	}
	killFail := func(e error) (*helperProc, error) {
		h.markDead()
		p.Kill()
		h.sock.Close()
		info.exit = exitNow(time.Second)
		p.Unmap()
		return nil, e
	}
	timeout := proto.DefaultReadyTimeout
	if s.test.readyTimeout != 0 {
		timeout = s.test.readyTimeout
	}
	_, err = p.WaitReady(timeout, &h.ready)
	info.ready = h.ready
	if errors.Is(err, phelper.ErrStartup) {
		// Deterministic: no GPU, no robust context, sandbox cannot be built.
		why := h.ready.Err
		if why == "" { // reported through platform/helper's own ready message
			why = err.Error()
		}
		return killFail(&disableError{"GPU process failed to start: " + truncate(why, 300)})
	}
	if err != nil {
		return killFail(fmt.Errorf("gpu/client: %w", err))
	}
	r := &h.ready
	if !r.Robust {
		return killFail(&disableError{"GPU driver has no robust context"})
	}
	if softwareRenderer(r) && !(s.test.enabled && s.test.allowSW) {
		return killFail(&disableError{"software renderer refused"})
	}
	if ext := missingFeature(r); ext != "" && !(s.test.enabled && (s.test.allowSW || s.test.backend == "fake")) {
		return killFail(&disableError{"GPU driver lacks " + ext})
	}
	go h.reader()
	return h, nil
}

// disableError marks start-up failures that disable GPU for the session.
type disableError struct{ reason string }

func (e *disableError) Error() string { return "gpu/client: " + e.reason }
func (e *disableError) Unwrap() error { return ErrUnavailable }

func exitString(st *os.ProcessState) string {
	if st == nil {
		return "still running"
	}
	return st.String()
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// ---------------------------------------------------------------------------
// The helper process.

type waiter struct {
	ch  chan *proto.Reply // nil: an unsolicited ring acknowledgement
	seq uint64
	ctx *ctxConn
}

type helperProc struct {
	sup       *supervisor
	proc      *phelper.Process // nil for the tests' in-process helper
	sock      *net.UnixConn
	shm       []byte
	up, down  uint32
	ready     proto.Ready
	exited    chan struct{}
	exitState *os.ProcessState

	mu        sync.Mutex
	dead      bool
	deadCause string
	deadCh    chan struct{}
	doneCh    chan struct{} // closed once a death is fully processed (callbacks run, policy updated)
	unmapped  bool
	seq       uint64 // messages sent
	ackedSeq  uint64 // highest message seq acknowledged by a reply
	siteSeq   map[string]uint64
	tok       uint32
	pending   map[uint32]*waiter
	ring      ring
	ringCh    chan struct{} // closed and replaced when ring space is freed
	dl        dlAlloc
	// Download-area ownership tracking: when only one context has ever
	// written into the download area since it was clean (fresh memfd or
	// cleared up to dlHighWater), its slots cannot contain another
	// context's bytes, avoiding a full-frame memset on every present.
	dlSoleOwner uint32 // 0: untouched since start; else sole context id
	dlMulti     bool   // true: multiple contexts touched dl; always clear
	dlHighWater uint32 // highest byte offset allocated in dl
	sinceAck    int
	ackPending  bool
	conns       map[uint32]*ctxConn
	nextCtx     uint32
	dropped     int // replies with unknown tokens
	msgBuf      []byte
}

func (h *helperProc) isDead() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.dead
}

func (h *helperProc) connCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.conns)
}

// markDead marks a helper that never became ready.
func (h *helperProc) markDead() {
	h.mu.Lock()
	if !h.dead {
		h.dead = true
		h.unmapped = true
		close(h.deadCh)
	}
	h.mu.Unlock()
}

func (h *helperProc) newConn(o OpenOptions) (*ctxConn, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.dead {
		return nil, ErrLost
	}
	if len(h.conns) >= proto.MaxContexts {
		return nil, &reasonError{ErrUnavailable, "too many GPU contexts"}
	}
	h.nextCtx++
	if h.nextCtx == 0 {
		h.nextCtx = 1
	}
	c := &ctxConn{h: h, id: h.nextCtx, site: o.Site}
	h.conns[c.id] = c
	return c, nil
}

// die marks the helper dead, kills it, loses every context (guilty: the
// context found responsible for a hang or reset) and tells the
// supervisor. Idempotent.
func (h *helperProc) die(k lossKind, detail string, guilty *ctxConn) {
	h.mu.Lock()
	after := h.dieLocked(k, detail, guilty)
	h.mu.Unlock()
	if after != nil {
		after()
	}
}

// dieLocked does die's state changes under h.mu and returns the rest
// (signals, callbacks), to run after unlocking; nil if already dead.
func (h *helperProc) dieLocked(k lossKind, detail string, guilty *ctxConn) func() {
	if h.dead {
		return nil
	}
	h.dead = true
	h.deadCause = detail
	close(h.deadCh)
	var cbs []func()
	for _, c := range h.conns {
		if fn := c.loseLocked(detail, c == guilty); fn != nil {
			cbs = append(cbs, fn)
		}
	}
	h.maybeUnmapLocked()
	site := ""
	if guilty != nil {
		site = guilty.site
	}
	return func() {
		if h.proc != nil {
			h.proc.Kill() // reaped by platform/helper
		}
		if h.sock != nil {
			h.sock.Close()
		}
		for _, fn := range cbs {
			fn()
		}
		h.sup.helperDied(h, k, site)
		close(h.doneCh)
	}
}

// awaitDeath waits (bounded) until the helper's death is fully processed,
// so that a caller that saw ErrLost observes the updated policy.
func (h *helperProc) awaitDeath() {
	select {
	case <-h.doneCh:
	case <-time.After(time.Second):
	}
}

// maybeUnmapLocked unmaps shared memory once the helper is dead and no
// context can hand out views of it any more.
func (h *helperProc) maybeUnmapLocked() {
	if h.dead && !h.unmapped && len(h.conns) == 0 {
		h.unmapped = true
		if h.proc != nil {
			h.proc.Unmap()
		} else {
			syscall.Munmap(h.shm) // the tests' in-process helper
		}
	}
}

func (h *helperProc) nextTokenLocked() uint32 {
	h.tok++
	if h.tok == 0 {
		h.tok = 1
	}
	return h.tok
}

// sendLocked sends c's pending commands, prefixed by OpContext and split
// into messages at command boundaries, plus OpReply(w's token) when w is
// not nil. It returns a non-nil after-function if the helper died.
func (h *helperProc) sendLocked(c *ctxConn, tok uint32, w *waiter) (func(), error) {
	words := c.enc.Words()
	if len(words) == 0 && w == nil {
		return nil, nil
	}
	if h.siteSeq == nil {
		h.siteSeq = map[string]uint64{}
	}
	if w == nil && !h.ackPending && (h.sinceAck+1 >= ackEvery || h.ring.used > h.up/2) {
		tok = h.nextTokenLocked()
		w = &waiter{ctx: c}
	}
	const prefix = 2 // OpContext(ctx)
	maxWords := proto.MaxMessage / 4
	i := 0
	for first := true; first || i < len(words); first = false {
		start := i
		budget := maxWords - prefix - 2 // keep room for OpReply
		for i < len(words) {
			n := 1 + int(words[i]&0xFFFF)
			if i+n > len(words) {
				return nil, errors.New("gpu/client: truncated command in encoder")
			}
			if (i-start)+n > budget {
				break
			}
			i += n
		}
		if i == start && i < len(words) {
			c.enc.Reset()
			return nil, errors.New("gpu/client: command larger than a message")
		}
		last := i >= len(words)
		b := h.msgBuf[:0]
		if c.created {
			// (Before that, the commands start with OpCreateContext,
			// which makes the new context current.)
			b = binary.LittleEndian.AppendUint32(b, uint32(proto.OpContext)<<16|1)
			b = binary.LittleEndian.AppendUint32(b, c.id)
		}
		for _, x := range words[start:i] {
			b = binary.LittleEndian.AppendUint32(b, x)
		}
		if last && w != nil {
			b = binary.LittleEndian.AppendUint32(b, uint32(proto.OpReply)<<16|1)
			b = binary.LittleEndian.AppendUint32(b, tok)
			h.seq++
			w.seq = h.seq
			h.pending[tok] = w
			if w.ch == nil {
				h.ackPending = true
			}
			h.sinceAck = 0
		} else {
			h.seq++
			h.sinceAck++
		}
		h.msgBuf = b
		h.sock.SetWriteDeadline(time.Now().Add(proto.DefaultFlushDeadline))
		if _, err := h.sock.Write(b); err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return h.dieLocked(lossHang, "GPU process stopped reading commands", h.soleSiteLocked(c)), ErrLost
			}
			return h.dieLocked(lossCrash, "GPU process connection lost", nil), ErrLost
		}
		if c.site != "" {
			h.siteSeq[c.site] = h.seq
		}
		if last {
			break
		}
	}
	h.ring.markSent(c.id, h.seq)
	c.enc.Reset()
	return nil, nil
}

// reader receives replies until the socket fails.
func (h *helperProc) reader() {
	buf := make([]byte, proto.MaxReply+4)
	for {
		n, err := h.sock.Read(buf)
		if err != nil {
			h.die(lossCrash, "GPU process connection lost", nil)
			return
		}
		r := new(proto.Reply)
		if n > proto.MaxReply || proto.ParseReply(buf[:n], r) != nil {
			h.die(lossCrash, "GPU process protocol violation", nil)
			return
		}
		h.mu.Lock()
		w, ok := h.pending[r.Token]
		if !ok {
			h.dropped++ // IPC-01: never act on a reply we did not ask for
			var after func()
			if h.dropped >= maxDroppedReplies {
				after = h.dieLocked(lossCrash, "GPU process protocol violation", nil)
			}
			h.mu.Unlock()
			if after != nil {
				after()
				return
			}
			continue
		}
		delete(h.pending, r.Token)
		if w.seq > h.ackedSeq {
			h.ackedSeq = w.seq
			for site, seq := range h.siteSeq {
				if seq <= h.ackedSeq {
					delete(h.siteSeq, site)
				}
			}
		}
		if h.ring.complete(w.seq) {
			close(h.ringCh)
			h.ringCh = make(chan struct{})
		}
		if w.ch != nil {
			w.ch <- r
			h.mu.Unlock()
			continue
		}
		h.ackPending = false
		c := w.ctx
		c.carryLocked(r)
		var after func()
		if r.Reset != proto.ResetNone {
			after = h.dieLocked(lossReset, resetDetail(r.Reset), guiltyFor(c, r.Reset))
		}
		h.mu.Unlock()
		if after != nil {
			after()
		}
	}
}

func resetDetail(reset uint32) string {
	switch reset {
	case proto.ResetGuilty:
		return "GPU reset caused by this context"
	case proto.ResetInnocent:
		return "GPU reset caused by another context"
	}
	return "GPU reset"
}

func guiltyFor(c *ctxConn, reset uint32) *ctxConn {
	if reset == proto.ResetGuilty {
		return c
	}
	return nil
}

// soleSiteLocked returns c only if no other site has unacknowledged
// commands in flight on h; otherwise a hang on the shared helper cannot
// be reliably attributed to c's site.
func (h *helperProc) soleSiteLocked(c *ctxConn) *ctxConn {
	if c == nil || c.site == "" {
		return nil
	}
	for site, seq := range h.siteSeq {
		if site != c.site && seq > h.ackedSeq {
			return nil
		}
	}
	return c
}

// ---------------------------------------------------------------------------
// ctxConn: proto.Conn for one GL context.

type ctxConn struct {
	h    *helperProc
	id   uint32
	site string
	enc  proto.Encoder

	// Guarded by h.mu.
	lost        bool
	detail      string
	guilty      bool
	onLost      func()
	closed      bool
	created     bool        // OpCreateContext succeeded: commands go out prefixed by OpContext
	dlCur       []proto.Ref // downloads for the next Sync
	dlDone      []proto.Ref // downloads completed by the last Sync
	carry       []uint32    // results that arrived with unsolicited acknowledgements
	carryStatus proto.Status
	carryOp     proto.Op
	carryGLErr  uint32
}

var _ proto.Conn = (*ctxConn)(nil)

// loseLocked marks c lost and returns its callback.
func (c *ctxConn) loseLocked(detail string, guilty bool) func() {
	if c.lost {
		return nil
	}
	c.lost, c.detail, c.guilty = true, detail, guilty
	fn := c.onLost
	c.onLost = nil
	return fn
}

// carryLocked keeps what an unsolicited acknowledgement reported for the
// next Sync of c.
func (c *ctxConn) carryLocked(r *proto.Reply) {
	if r.Status != proto.StatusOK && c.carryStatus == proto.StatusOK {
		c.carryStatus, c.carryOp, c.carryGLErr = r.Status, r.FailedOp, r.GLError
	}
	room := proto.MaxResults - len(c.carry)
	if room > len(r.Results) {
		room = len(r.Results)
	}
	c.carry = append(c.carry, r.Results[:room]...)
}

func (c *ctxConn) Enc() *proto.Encoder { return &c.enc }

func (c *ctxConn) Lost() bool {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	return c.lost
}

func (c *ctxConn) LossCause() (string, bool) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	return c.detail, c.guilty
}

func (c *ctxConn) SetOnLost(fn func()) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	if !c.lost {
		c.onLost = fn
	}
}

func (c *ctxConn) Upload(n int) (proto.Ref, []byte, error) {
	h := c.h
	if n < 0 || n > int(h.up) {
		return proto.Ref{}, nil, ErrNoSpace
	}
	if n == 0 {
		return proto.Ref{}, nil, nil
	}
	deadline := time.Now().Add(proto.DefaultFlushDeadline)
	h.mu.Lock()
	for {
		if c.lost || c.closed || h.dead {
			h.mu.Unlock()
			return proto.Ref{}, nil, ErrLost
		}
		if off, ok := h.ring.alloc(uint32(n), c.id); ok {
			h.mu.Unlock()
			return proto.Ref{Off: off, Len: uint32(n)}, h.shm[off : off+uint32(n) : off+uint32(n)], nil
		}
		// Make progress: send our pending commands with an
		// acknowledgement request unless one is outstanding, then wait
		// for space.
		front, _ := h.ring.front()
		if !h.ackPending && (front.seq != 0 || front.owner == c.id) {
			tok := h.nextTokenLocked()
			if after, err := h.sendLocked(c, tok, &waiter{ctx: c}); err != nil {
				h.mu.Unlock()
				if after != nil {
					after()
				}
				return proto.Ref{}, nil, err
			}
			continue
		}
		ch, dead := h.ringCh, h.deadCh
		blockedByOther := front.seq == 0 && front.owner != c.id
		h.mu.Unlock()
		wait := time.Until(deadline)
		if wait <= 0 {
			if blockedByOther {
				return proto.Ref{}, nil, ErrNoSpace
			}
			h.mu.Lock()
			guilty := h.soleSiteLocked(c)
			after := h.dieLocked(lossHang, "GPU process did not consume uploads", guilty)
			h.mu.Unlock()
			if after != nil {
				after()
			}
			return proto.Ref{}, nil, ErrLost
		}
		t := time.NewTimer(wait)
		select {
		case <-ch:
		case <-dead:
		case <-t.C:
		}
		t.Stop()
		h.mu.Lock()
	}
}

func (c *ctxConn) Download(n int) (proto.Ref, error) {
	h := c.h
	if n <= 0 || n > int(h.down) {
		return proto.Ref{}, ErrNoSpace
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.lost || c.closed || h.dead {
		return proto.Ref{}, ErrLost
	}
	if len(c.dlCur) >= maxDownloads/4 {
		return proto.Ref{}, ErrNoSpace
	}
	off, ok := h.dl.alloc(uint32(n), c.id)
	if !ok {
		return proto.Ref{}, ErrNoSpace
	}
	end := off + uint32(n)
	switch {
	case !h.dlMulti && h.dlSoleOwner == 0:
		// Fresh memfd: kernel-zeroed, no other context has allocated yet.
		h.dlSoleOwner = c.id
	case !h.dlMulti && h.dlSoleOwner == c.id:
		// Same sole context reusing its own download area: no cross-context leak.
	case len(h.conns) == 1 && len(h.dl.iv) == 1:
		// Sole remaining context taking over from closed context(s): scrub
		// everything previously touched once, then track this context as sole owner.
		if h.dlHighWater > 0 {
			clear(h.shm[h.up : h.up+h.dlHighWater])
		}
		h.dlSoleOwner = c.id
		h.dlMulti = false
		h.dlHighWater = 0
	default:
		// Multiple contexts share the download area: always scrub the slot.
		h.dlMulti = true
		clear(h.shm[h.up+off : h.up+end])
	}
	if end > h.dlHighWater {
		h.dlHighWater = end
	}
	r := proto.Ref{Off: h.up + off, Len: uint32(n)}
	c.dlCur = append(c.dlCur, r)
	return r, nil
}

func (c *ctxConn) Flush() error {
	h := c.h
	h.mu.Lock()
	if c.lost || c.closed || h.dead {
		c.enc.Reset()
		h.mu.Unlock()
		return ErrLost
	}
	after, err := h.sendLocked(c, 0, nil)
	h.mu.Unlock()
	if after != nil {
		after()
	}
	return err
}

func (c *ctxConn) Sync(timeout time.Duration) (*proto.Reply, error) {
	h := c.h
	if timeout <= 0 {
		timeout = proto.DefaultFlushDeadline
	}
	h.mu.Lock()
	if c.lost || c.closed || h.dead {
		c.enc.Reset()
		h.mu.Unlock()
		return nil, ErrLost
	}
	for _, r := range c.dlDone {
		h.dl.free(r.Off - h.up)
	}
	c.dlDone, c.dlCur = c.dlCur, nil
	tok := h.nextTokenLocked()
	w := &waiter{ch: make(chan *proto.Reply, 1), ctx: c}
	after, err := h.sendLocked(c, tok, w)
	dead := h.deadCh
	h.mu.Unlock()
	if after != nil {
		after()
	}
	if err != nil {
		return nil, err
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	var r *proto.Reply
	select {
	case r = <-w.ch:
	case <-dead:
		h.awaitDeath()
		return nil, ErrLost
	case <-t.C:
		h.mu.Lock()
		guilty := h.soleSiteLocked(c)
		after := h.dieLocked(lossHang, fmt.Sprintf("GPU process did not answer within %v", timeout), guilty)
		h.mu.Unlock()
		if after != nil {
			after()
		}
		return nil, ErrLost
	}
	if r.Token != tok {
		return nil, ErrLost // cannot happen: replies are matched by token
	}
	h.mu.Lock()
	if c.carryStatus != proto.StatusOK && r.Status == proto.StatusOK {
		r.Status, r.FailedOp, r.GLError = c.carryStatus, c.carryOp, c.carryGLErr
	}
	if len(c.carry) > 0 {
		res := append(c.carry, r.Results...)
		if len(res) > proto.MaxResults {
			res = res[:proto.MaxResults]
		}
		r.Results = res
		c.carry = nil
	}
	c.carryStatus, c.carryOp, c.carryGLErr = proto.StatusOK, 0, 0
	var cb func()
	if r.Reset == proto.ResetNone && r.Status != proto.StatusOK && r.Status != proto.StatusGLError {
		// An internal error: this context cannot be trusted to match the
		// browser's state any more.
		cb = c.loseLocked("GPU context failed: "+r.Status.String(), false)
	}
	h.mu.Unlock()
	if r.Reset != proto.ResetNone {
		h.die(lossReset, resetDetail(r.Reset), guiltyFor(c, r.Reset))
		return r, ErrLost
	}
	if cb != nil {
		cb()
	}
	if r.Status != proto.StatusOK && r.Status != proto.StatusGLError {
		return r, ErrLost
	}
	return r, nil
}

func (c *ctxConn) Downloaded(r proto.Ref) []byte {
	h := c.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.lost || c.closed || h.dead {
		return nil
	}
	for _, d := range c.dlDone {
		if r.Off >= d.Off && uint64(r.Off)+uint64(r.Len) <= uint64(d.Off)+uint64(d.Len) {
			return h.shm[r.Off : r.Off+r.Len : r.Off+r.Len]
		}
	}
	return nil
}

func (c *ctxConn) Close() {
	h := c.h
	h.mu.Lock()
	if c.closed {
		h.mu.Unlock()
		return
	}
	var after func()
	if !c.lost && !h.dead && c.created {
		c.enc.Reset()
		c.enc.Op(proto.OpDestroyContext, c.id)
		after, _ = h.sendLocked(c, 0, nil)
	}
	c.closed = true
	c.onLost = nil
	c.enc.Reset()
	h.ring.abandon(c.id, h.seq)
	h.dl.freeOwner(c.id)
	c.dlCur, c.dlDone = nil, nil
	delete(h.conns, c.id)
	left := len(h.conns)
	h.maybeUnmapLocked()
	h.mu.Unlock()
	if after != nil {
		after()
	}
	h.sup.connClosed(h, left)
}

// helperStats is for tests and measurements.
type helperStats struct {
	pid     int
	dropped int
	ready   proto.Ready
}

func (h *helperProc) stats() helperStats {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := helperStats{dropped: h.dropped, ready: h.ready}
	if h.proc != nil {
		st.pid = h.proc.Pid
	}
	return st
}

// sandboxString is the helper's reported sandbox (logging).
func (h *helperProc) sandboxString() string { return strings.TrimSpace(h.ready.Sandbox) }
