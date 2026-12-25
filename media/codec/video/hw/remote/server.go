package remote

import (
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// ServeOptions configure the helper side.
type ServeOptions struct {
	// AllowTest makes the server obey OpTest (crash/hang injection).
	AllowTest bool
	// Crash is called for TestCrash and when a request panics: a real
	// helper exits (os.Exit); the in-process test server returns.
	Crash func()
	// ProbeWait bounds the first probe of the backends (default 10 s).
	ProbeWait time.Duration
	// Probe overrides the probe (tests); default: hw.ProbeResults over the
	// in-process backends, pure-Go codecs left out.
	Probe func() []BackendCaps
	// ZeroCopy installs the frame arena as hw's frame allocator, so
	// backends decode straight into shared memory (the real helper; it is
	// process-wide, so in-process tests turn it on one server at a time).
	ZeroCopy bool
}

// Serve answers the browser's requests on c until the connection closes,
// using the in-process backends registered with hw. shm is the shared
// region; its layout comes with OpHello.
func Serve(c Conn, shm []byte, o ServeOptions) error {
	if o.ProbeWait <= 0 {
		o.ProbeWait = 10 * time.Second
	}
	if o.Probe == nil {
		o.Probe = func() []BackendCaps { return localCaps(o.ProbeWait) }
	}
	s := &server{conn: c, shm: shm, opts: o, sessions: map[uint32]*session{}, quit: make(chan struct{}),
		inflight: map[int]*video.Frame{}}
	defer s.shutdown()
	buf := make([]byte, MaxMessage)
	for {
		n, err := c.Recv(buf)
		if err != nil {
			return err
		}
		h, r, err := parseHeader(buf[:n])
		if err != nil {
			continue // not answerable: no trustworthy token
		}
		if h.Op == OpHello {
			s.hello(h, r)
			continue
		}
		if s.chanSize == 0 {
			s.reply(newReply(h, StatusProtocol, "no hello"))
			continue
		}
		if h.Op == OpRelease {
			s.release(r)
			continue
		}
		if h.Op == OpPresent {
			// Surface-mode presentation is Android-only; ignore cleanly here.
			_ = readPresent(r)
			continue
		}
		if s.dispatch(h, r) {
			return errors.New("remote: test crash")
		}
	}
}

// LocalCaps reports the in-process backends' capabilities as the helper
// sends them (the helper probes once, before it locks down).
func LocalCaps(wait time.Duration) []BackendCaps { return localCaps(wait) }

// localCaps reports the registered backends' capabilities, without pure-Go
// codecs (the browser has its own).
func localCaps(wait time.Duration) []BackendCaps {
	var out []BackendCaps
	for _, r := range hw.ProbeResults(wait) {
		b := BackendCaps{Name: r.Name}
		if !validName(b.Name) {
			continue
		}
		switch {
		case !r.Ready:
			b.Err = "probe timed out"
		case r.Err != nil:
			b.Err = r.Err.Error()
		}
		for _, c := range r.Caps {
			if c.Accel != hw.AccelGo && knownCodecs[c.Codec] {
				b.Caps = append(b.Caps, c)
			}
		}
		if len(b.Caps) == 0 && b.Err == "" {
			continue // a pure-Go backend
		}
		out = append(out, b)
	}
	return out
}

type server struct {
	conn     Conn
	shm      []byte
	opts     ServeOptions
	channels int
	chanSize int

	sendMu   sync.Mutex
	mu       sync.Mutex
	sessions map[uint32]*session
	quit     chan struct{}
	hung     bool

	arena    *arena
	infMu    sync.Mutex
	inflight map[int]*video.Frame // arena offset -> frame the browser holds
}

type request struct {
	h Header
	r *reader
}

type session struct {
	id      uint32
	q       chan request
	done    chan struct{}
	qClosed bool
	dec     video.Decoder
	enc     video.Encoder
	// pending frames of the last decode that did not fit the channel.
	pending []*video.Frame
	encBuf  []byte
}

func (s *server) reply(w *writer) {
	if len(w.b) > MaxMessage {
		return
	}
	s.sendMu.Lock()
	hung := s.hung
	if !hung {
		s.conn.Send(w.b)
	}
	s.sendMu.Unlock()
}

func (s *server) hello(h Header, r *reader) {
	ver := r.u32()
	ch := r.u32()
	size := r.u64()
	arenaSize := r.u64()
	if r.done() != nil || ver != Version || ch < 1 || ch > maxChannels || size < minChannel || size > maxChannel ||
		arenaSize > maxArena || arenaSize%arenaAlign != 0 ||
		uint64(ch)*size+arenaSize > uint64(len(s.shm)) || s.chanSize != 0 {
		s.reply(newReply(h, StatusProtocol, "bad hello"))
		return
	}
	s.channels, s.chanSize = int(ch), int(size)
	if arenaSize > 0 {
		off := int(ch) * int(size)
		s.arena = newArena(s.shm[off : off+int(arenaSize) : off+int(arenaSize)])
		if s.opts.ZeroCopy {
			hw.SetFrameAllocator(s.arena)
		}
	}
	s.reply(newReply(h, StatusOK, ""))
}

// release frees arena frames the browser has finished with.
func (s *server) release(r *reader) {
	n := r.u32()
	if n > maxRelease {
		return
	}
	offs := make([]int, 0, n)
	for i := uint32(0); i < n; i++ {
		offs = append(offs, r.int(0, maxArena))
	}
	if r.done() != nil {
		return
	}
	s.infMu.Lock()
	var fs []*video.Frame
	for _, o := range offs {
		if f := s.inflight[o]; f != nil {
			fs = append(fs, f)
			delete(s.inflight, o)
		}
	}
	s.infMu.Unlock()
	for _, f := range fs {
		f.Release()
	}
}

func (s *server) channel(h Header) []byte {
	if h.Channel >= uint32(s.channels) {
		return nil
	}
	off := int(h.Channel) * s.chanSize
	return s.shm[off : off+s.chanSize : off+s.chanSize]
}

// dispatch handles one request; it reports whether the server must stop
// (test crash).
func (s *server) dispatch(h Header, r *reader) bool {
	switch h.Op {
	case OpPing:
		if r.done() != nil {
			s.reply(newReply(h, StatusProtocol, ""))
			return false
		}
		s.reply(newReply(h, StatusOK, ""))
	case OpProbe:
		if r.done() != nil {
			s.reply(newReply(h, StatusProtocol, ""))
			return false
		}
		go func() {
			list := s.opts.Probe()
			w := newReply(h, StatusOK, "")
			writeProbe(w, list)
			s.reply(w)
		}()
	case OpTest:
		kind := r.u32()
		if !s.opts.AllowTest || r.done() != nil {
			s.reply(newReply(h, StatusUnsupported, "test ops disabled"))
			return false
		}
		switch kind {
		case TestCrash:
			if s.opts.Crash != nil {
				s.opts.Crash()
			}
			return true
		case TestHang:
			s.sendMu.Lock()
			s.hung = true
			s.sendMu.Unlock()
		case TestPanic:
			go s.run(&session{}, request{h: h, r: r}, func() { panic("remote: injected panic") })
		}
	case OpOpenDecoder, OpOpenEncoder:
		s.mu.Lock()
		_, dup := s.sessions[h.Session]
		full := len(s.sessions) >= maxSessions
		var ss *session
		if !dup && !full && h.Session != 0 {
			ss = &session{id: h.Session, q: make(chan request, 8), done: make(chan struct{})}
			s.sessions[h.Session] = ss
		}
		s.mu.Unlock()
		if ss == nil {
			s.reply(newReply(h, StatusProtocol, "bad session id"))
			return false
		}
		go s.loop(ss)
		ss.q <- request{h, ownReader(r)}
	default:
		s.mu.Lock()
		ss := s.sessions[h.Session]
		closing := ss != nil && h.Op == OpClose
		if closing {
			delete(s.sessions, h.Session)
		}
		alreadyClosed := ss != nil && ss.qClosed
		if closing && !alreadyClosed {
			ss.qClosed = true
		}
		s.mu.Unlock()
		if ss == nil || alreadyClosed {
			s.reply(newReply(h, StatusClosed, "no such session"))
			return false
		}
		select {
		case ss.q <- request{h, ownReader(r)}:
		case <-ss.done:
			s.reply(newReply(h, StatusClosed, "no such session"))
			return false
		default:
			s.reply(newReply(h, StatusProtocol, "session queue full"))
		}
		if closing {
			close(ss.q)
		}
	}
	return false
}

// ownReader copies a request's unread bytes out of serve's receive buffer:
// serve reads the next message (often an OpRelease batch) into the same
// buffer while the session goroutine may not have parsed this request yet.
// Messages are at most MaxMessage bytes.
func ownReader(r *reader) *reader {
	return &reader{b: append([]byte(nil), r.b...), err: r.err}
}

// loop runs one session's requests in order.
func (s *server) loop(ss *session) {
	defer func() {
		close(ss.done)
		ss.close()
	}()
	for req := range ss.q {
		drop := false
		s.run(ss, req, func() { drop = s.handle(ss, req) })
		if drop {
			s.mu.Lock()
			if s.sessions[ss.id] == ss {
				delete(s.sessions, ss.id)
			}
			s.mu.Unlock()
			return
		}
	}
}

// run executes fn; a panic is a helper crash (the browser restarts it):
// backend state after a panic inside a driver binding is not trustworthy.
func (s *server) run(ss *session, req request, fn func()) {
	defer func() {
		if p := recover(); p != nil {
			s.reply(newReply(req.h, StatusInternal, fmt.Sprint("panic: ", p)))
			if s.opts.Crash != nil {
				s.opts.Crash()
			}
			s.conn.Close()
		}
	}()
	fn()
}

func (ss *session) close() {
	ss.dropPending()
	if ss.dec != nil {
		ss.dec.Close()
		ss.dec = nil
	}
	if ss.enc != nil {
		ss.enc.Close()
		ss.enc = nil
	}
}

func (ss *session) dropPending() {
	for _, f := range ss.pending {
		f.Release()
	}
	ss.pending = nil
}

func (s *server) shutdown() {
	if s.opts.ZeroCopy && s.arena != nil {
		hw.SetFrameAllocator(nil)
	}
	s.infMu.Lock()
	for o, f := range s.inflight {
		f.Release()
		delete(s.inflight, o)
	}
	s.infMu.Unlock()
	s.mu.Lock()
	list := s.sessions
	s.sessions = map[uint32]*session{}
	var toClose []*session
	for _, ss := range list {
		if !ss.qClosed {
			ss.qClosed = true
			toClose = append(toClose, ss)
		}
	}
	s.mu.Unlock()
	for _, ss := range toClose {
		close(ss.q)
	}
}

// handle executes one request and reports whether the session failed to
// open and must be removed immediately.
func (s *server) handle(ss *session, req request) (drop bool) {
	h, r := req.h, req.r
	fail := func(st Status, msg string) { s.reply(newReply(h, st, msg)) }
	switch h.Op {
	case OpOpenDecoder:
		o := readOpenDecoder(r)
		if r.done() != nil {
			fail(StatusProtocol, "open decoder")
			return true
		}
		d, err := hw.NewDecoder(o.Codec, hw.DecoderOptions{Options: o.Opts, LowLatency: o.Low, Backend: o.Backend, Accel: o.Accel})
		if err == nil {
			if err = d.Configure(o.Config, o.Width, o.Height); err != nil {
				d.Close()
			}
		}
		if err != nil {
			fail(statusFor(err), err.Error())
			return true
		}
		ss.dec = d
		fail(StatusOK, "")
		return false
	case OpDecode:
		sm := readSample(r, s.chanSize)
		ch := s.channel(h)
		if r.done() != nil || ch == nil || ss.dec == nil || sm.Len == 0 {
			fail(StatusProtocol, "decode")
			return
		}
		ss.dropPending()
		// Copy the sample out of shared memory before parsing it.
		data := append([]byte(nil), ch[:sm.Len]...)
		frames, err := ss.dec.Decode(media.Sample{Data: data, PTS: sm.PTS, DTS: sm.PTS, Duration: sm.Dur, Key: sm.Key})
		ss.pending = frames
		if err != nil && len(frames) == 0 {
			fail(statusFor(err), err.Error())
			return
		}
		// Frames that came out before an error are delivered; the
		// wrapper on this side already reset its stream state.
		s.sendFrames(h, ss, ch)
	case OpMore:
		ch := s.channel(h)
		if r.done() != nil || ch == nil || ss.dec == nil {
			fail(StatusProtocol, "more")
			return
		}
		s.sendFrames(h, ss, ch)
	case OpFlush:
		discard := r.bool()
		if r.done() != nil || ss.dec == nil {
			fail(StatusProtocol, "flush")
			return
		}
		ss.dropPending()
		frames := ss.dec.Flush()
		if discard {
			for _, f := range frames {
				f.Release()
			}
			fail(StatusOK, "")
			return
		}
		ch := s.channel(h)
		if ch == nil {
			for _, f := range frames {
				f.Release()
			}
			fail(StatusProtocol, "flush channel")
			return
		}
		ss.pending = frames
		s.sendFrames(h, ss, ch)
	case OpClose:
		ss.close()
		fail(StatusOK, "")
	case OpOpenEncoder:
		o := readOpenEncoder(r)
		if r.done() != nil {
			fail(StatusProtocol, "open encoder")
			return true
		}
		ss.enc = hw.NewEncoderFor(o.Codec, o.Backend, o.Accel)
		fail(StatusOK, "")
		return false
	case OpEncConfigure:
		c := readEncoderConfig(r)
		if r.done() != nil || ss.enc == nil {
			fail(StatusProtocol, "configure")
			return
		}
		if err := ss.enc.Configure(c); err != nil {
			fail(statusFor(err), err.Error())
			return
		}
		fail(StatusOK, "")
	case OpEncode:
		e := readEncodeReq(r, s.chanSize)
		ch := s.channel(h)
		if r.done() != nil || ch == nil || ss.enc == nil {
			fail(StatusProtocol, "encode")
			return
		}
		f := i420View(ch, e.Width, e.Height, e.PTS, e.Dur)
		ef, err := ss.enc.Encode(f, e.ForceKey)
		if err != nil {
			fail(statusFor(err), err.Error())
			return
		}
		w := newReply(h, StatusOK, "")
		if ef == nil {
			writeEncodeReply(w, encodeReply{})
			s.reply(w)
			return
		}
		if len(ef.Data) == 0 || len(ef.Data) > len(ch) || len(ef.Data) > media.MaxSampleSize {
			fail(StatusCorrupt, "encoded frame size")
			return
		}
		// The input frame is no longer needed: the output overwrites it.
		copy(ch, ef.Data)
		qp, tid := ef.QP, ef.TemporalID
		if qp < 0 || qp > 255 {
			qp = -1 // not reported
		}
		if tid < 0 || tid > 7 {
			tid = 0
		}
		writeEncodeReply(w, encodeReply{Has: true, Len: len(ef.Data), Key: ef.Key, PTS: ef.PTS, Width: ef.Width,
			Height: ef.Height, TemporalID: tid, LayerSync: ef.LayerSync, Droppable: ef.Droppable, QP: qp})
		s.reply(w)
	case OpEncRates:
		bitrate := r.int(0, maxBitrate)
		fps := r.f64(0, 240)
		if r.done() != nil || ss.enc == nil {
			fail(StatusProtocol, "rates")
			return
		}
		ss.enc.SetRates(bitrate, fps)
		fail(StatusOK, "")
	case OpEncRecovery:
		if r.done() != nil || ss.enc == nil {
			fail(StatusProtocol, "recovery")
			return
		}
		if rr, ok := ss.enc.(hw.RecoveryRequester); ok {
			rr.RequestRecovery()
		}
		fail(StatusOK, "")
	case OpEncSpeed:
		sp := r.int(-1, 16)
		if r.done() != nil || ss.enc == nil {
			fail(StatusProtocol, "speed")
			return
		}
		if st, ok := ss.enc.(hw.SpeedSetter); ok {
			st.SetSpeed(sp)
		}
		fail(StatusOK, "")
	default:
		fail(StatusProtocol, "unexpected op "+h.Op.String())
	}
	return false
}

// sendFrames packs as many pending frames as fit into the channel and
// replies; the rest stay pending (More).
func (s *server) sendFrames(h Header, ss *session, ch []byte) {
	var fr framesReply
	off := 0
	i := 0
	// abort drops this reply's frames (arena ones included) and the rest.
	abort := func(st Status, msg string) {
		s.infMu.Lock()
		for _, d := range fr.Frames {
			if d.Shared {
				if f := s.inflight[d.Offset]; f != nil {
					delete(s.inflight, d.Offset)
					f.Release()
				}
			}
		}
		s.infMu.Unlock()
		for _, f := range ss.pending[i:] {
			f.Release()
		}
		ss.pending = nil
		s.reply(newReply(h, st, msg))
	}
	for ; i < len(ss.pending) && len(fr.Frames) < MaxFrames; i++ {
		f := ss.pending[i]
		depth := f.BitDepth
		if depth == 0 {
			depth = 8
		}
		n, ok := frameBytes(f.Width, f.Height, depth)
		if !ok || f.ChromaShiftX != 1 || f.ChromaShiftY != 1 {
			abort(StatusUnsupported, fmt.Sprintf("frame %dx%d %d-bit", f.Width, f.Height, depth))
			return
		}
		if aoff, ok := s.arenaOffset(f, depth); ok {
			// Decoded straight into shared memory: the browser wraps it
			// and sends OpRelease when done.
			fr.Frames = append(fr.Frames, frameDesc{Width: f.Width, Height: f.Height, DispW: f.DisplayWidth, DispH: f.DisplayHeight,
				Depth: depth, Shared: true, Offset: aoff, PTS: f.PTS, Dur: f.Duration, Color: f.Color})
			s.infMu.Lock()
			s.inflight[aoff] = f
			s.infMu.Unlock()
			continue
		}
		if n > len(ch) {
			abort(StatusUnsupported, fmt.Sprintf("frame %dx%d %d-bit does not fit", f.Width, f.Height, depth))
			return
		}
		if off+n > len(ch) {
			break
		}
		if !packFrame(ch[off:off+n], f, depth) {
			abort(StatusCorrupt, "frame planes")
			return
		}
		fr.Frames = append(fr.Frames, frameDesc{Width: f.Width, Height: f.Height, DispW: f.DisplayWidth, DispH: f.DisplayHeight,
			Depth: depth, Offset: off, PTS: f.PTS, Dur: f.Duration, Color: f.Color})
		f.Release()
		off += (n + 63) &^ 63
	}
	ss.pending = ss.pending[i:]
	if len(ss.pending) == 0 {
		ss.pending = nil
	}
	fr.More = len(ss.pending) > 0
	w := newReply(h, StatusOK, "")
	writeFrames(w, fr)
	s.reply(w)
}

// arenaOffset reports whether f lives in the frame arena with the packed
// layout (Y, U, V consecutive, tight strides), and where.
func (s *server) arenaOffset(f *video.Frame, depth int) (int, bool) {
	if s.arena == nil || len(s.arena.base) == 0 {
		return 0, false
	}
	w, h := f.Width, f.Height
	cw, ch := (w+1)/2, (h+1)/2
	if f.YStride != w || f.UVStride != cw {
		return 0, false
	}
	var y, u, v uintptr
	es := uintptr(1)
	if depth == 8 {
		if len(f.Y) < w*h || len(f.U) < cw*ch || len(f.V) < cw*ch {
			return 0, false
		}
		y, u, v = uintptr(unsafe.Pointer(&f.Y[0])), uintptr(unsafe.Pointer(&f.U[0])), uintptr(unsafe.Pointer(&f.V[0]))
	} else {
		if len(f.Y16) < w*h || len(f.U16) < cw*ch || len(f.V16) < cw*ch {
			return 0, false
		}
		y, u, v = uintptr(unsafe.Pointer(&f.Y16[0])), uintptr(unsafe.Pointer(&f.U16[0])), uintptr(unsafe.Pointer(&f.V16[0]))
		es = 2
	}
	base := uintptr(unsafe.Pointer(&s.arena.base[0]))
	n, _ := frameBytes(w, h, depth)
	if y < base || y+uintptr(n) > base+uintptr(len(s.arena.base)) ||
		u != y+uintptr(w*h)*es || v != u+uintptr(cw*ch)*es || (y-base)%arenaAlign != 0 {
		return 0, false
	}
	return int(y - base), true
}

// packFrame writes f's visible planes tightly packed into dst.
func packFrame(dst []byte, f *video.Frame, depth int) bool {
	w, h := f.Width, f.Height
	cw, ch := (w+1)/2, (h+1)/2
	if depth == 8 {
		if !planeOK(len(f.Y), f.YStride, w, h) || !planeOK(len(f.U), f.UVStride, cw, ch) || !planeOK(len(f.V), f.UVStride, cw, ch) {
			return false
		}
		o := copyPlane(dst, f.Y, f.YStride, w, h)
		o += copyPlane(dst[o:], f.U, f.UVStride, cw, ch)
		copyPlane(dst[o:], f.V, f.UVStride, cw, ch)
		return true
	}
	if !planeOK(len(f.Y16), f.YStride, w, h) || !planeOK(len(f.U16), f.UVStride, cw, ch) || !planeOK(len(f.V16), f.UVStride, cw, ch) {
		return false
	}
	d16 := u16View(dst)
	if d16 == nil {
		return false
	}
	o := copyPlane16(d16, f.Y16, f.YStride, w, h)
	o += copyPlane16(d16[o:], f.U16, f.UVStride, cw, ch)
	copyPlane16(d16[o:], f.V16, f.UVStride, cw, ch)
	return true
}

func planeOK(n, stride, w, h int) bool {
	return w > 0 && h > 0 && stride >= w && n >= (h-1)*stride+w
}

func copyPlane(dst, src []byte, stride, w, h int) int {
	if stride == w {
		return copy(dst[:w*h], src[:w*h])
	}
	for y := 0; y < h; y++ {
		copy(dst[y*w:y*w+w], src[y*stride:y*stride+w])
	}
	return w * h
}

func copyPlane16(dst, src []uint16, stride, w, h int) int {
	if stride == w {
		return copy(dst[:w*h], src[:w*h])
	}
	for y := 0; y < h; y++ {
		copy(dst[y*w:y*w+w], src[y*stride:y*stride+w])
	}
	return w * h
}

// u16View reinterprets an even-length, 2-byte aligned byte slice as
// little-endian uint16 samples (every supported platform is little
// endian; the protocol fixes little endian). It is a view for bulk
// copies, not a parser: lengths come from frameBytes.
func u16View(b []byte) []uint16 {
	if len(b) < 2 || uintptr(unsafe.Pointer(&b[0]))%2 != 0 {
		return nil
	}
	return unsafe.Slice((*uint16)(unsafe.Pointer(&b[0])), len(b)/2)
}

// i420View is an 8-bit I420 frame whose planes alias the channel (the
// encoder reads it during Encode only).
func i420View(ch []byte, w, h int, pts, dur time.Duration) *video.Frame {
	cw, chh := (w+1)/2, (h+1)/2
	ys, cs := w*h, cw*chh
	return &video.Frame{Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1,
		Y: ch[:ys:ys], U: ch[ys : ys+cs : ys+cs], V: ch[ys+cs : ys+2*cs : ys+2*cs],
		YStride: w, UVStride: cw, PTS: pts, Duration: dur}
}
