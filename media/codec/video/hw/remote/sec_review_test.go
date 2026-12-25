package remote

import (
	"errors"
	"sync"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// TestOversizedFrameRejected verifies that a compromised media helper cannot
// return decoded frames exceeding the decoder's configured Limits() or
// media.MaxVideoPixels.
func TestOversizedFrameRejected(t *testing.T) {
	const chanSize = 2 << 20
	const arenaSize = 256 << 20
	c1, c2 := newMemPipe()
	shm := make([]byte, chanSize+arenaSize)
	done := make(chan struct{})
	// Hostile helper replies to OpDecode with an 8192x8192 8-bit frame
	// (67M pixels > media.MaxVideoPixels and > Opts.MaxWidth/MaxHeight).
	go func() {
		defer close(done)
		buf := make([]byte, MaxMessage)
		for {
			n, err := c2.Recv(buf)
			if err != nil {
				return
			}
			h, _, err := parseHeader(buf[:n])
			if err != nil {
				return
			}
			w := newReply(h, StatusOK, "")
			switch h.Op {
			case OpProbe:
				writeProbe(w, fakeCaps())
			case OpDecode:
				writeFrames(w, framesReply{
					Frames: []frameDesc{{
						Width: 8192, Height: 8192, DispW: 8192, DispH: 8192,
						Depth: 8, Shared: true, Offset: 0,
					}},
				})
			}
			_ = c2.Send(w.b)
		}
	}()

	lp := &memProc{c: c1, peer: c2, shm: shm, done: done}
	c := NewClient(Options{
		Launch:      func(int) (Process, error) { return lp, nil },
		Channels:    1,
		ChannelSize: chanSize,
		ArenaSize:   arenaSize,
		CallTimeout: time.Second,
		OpenTimeout: time.Second,
		IdleTimeout: -1,
	})
	defer c.Shutdown()

	dec, err := c.Backend("fake").NewDecoder(fake.Caps[0], hw.DecoderConfig{
		Codec:   media.CodecH264,
		Width:   320,
		Height:  240,
		Options: video.Options{MaxWidth: 640, MaxHeight: 480, MaxPixels: 640 * 480},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()

	frames, err := dec.Decode(&hw.AccessUnit{Data: []byte{0, 0, 0, 1, 0x65}, Key: true})
	for _, f := range frames {
		f.Release()
	}
	if !errors.Is(err, ErrLost) {
		t.Fatalf("oversized 8192x8192 frame was accepted (frames=%d, err=%v); want ErrLost", len(frames), err)
	}
}

// TestFailedOpenDoesNotLeakSession verifies that failing OpOpenDecoder calls
// release their session slots so 256+ failed opens cannot exhaust maxSessions.
func TestFailedOpenDoesNotLeakSession(t *testing.T) {
	fakeOnce.Do(func() { hw.Register(fake) })
	// Trigger > maxSessions (256) failed opens using an unsupported backend name.
	c1, c2 := newMemPipe()
	shm := make([]byte, 2<<20)
	go Serve(c2, shm, ServeOptions{Probe: fakeCaps})
	defer c1.Close()
	defer c2.Close()

	sendRecv := func(h Header, w *writer) Status {
		if err := c1.Send(w.b); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, MaxMessage)
		n, err := c1.Recv(buf)
		if err != nil {
			t.Fatal(err)
		}
		_, r, err := parseHeader(buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		return readReplyHead(r).Status
	}
	hwMsg := newMessage(Header{Op: OpHello, Token: 1, Channel: noChannel})
	hwMsg.u32(Version)
	hwMsg.u32(1)
	hwMsg.u64(1 << 20)
	hwMsg.u64(0)
	if st := sendRecv(Header{Op: OpHello}, hwMsg); st != StatusOK {
		t.Fatalf("hello: %v", st)
	}
	for i := uint32(1); i <= maxSessions+5; i++ {
		h := Header{Op: OpOpenDecoder, Token: i + 1, Session: i, Channel: noChannel}
		w := newMessage(h)
		writeOpenDecoder(w, openDecoder{Backend: "nonexistent", Codec: media.CodecH264, Width: 320, Height: 240})
		_ = sendRecv(h, w)
	}
	// Now open a valid decoder on the same server; it must not fail with StatusProtocol ("bad session id").
	h := Header{Op: OpOpenDecoder, Token: 9999, Session: maxSessions + 100, Channel: noChannel}
	w := newMessage(h)
	writeOpenDecoder(w, openDecoder{Backend: "fake", Accel: hw.AccelHardware, Codec: media.CodecH264, Width: 320, Height: 240})
	if st := sendRecv(h, w); st != StatusOK {
		t.Fatalf("valid open after %d failed opens returned status %v, want StatusOK (session leak)", maxSessions+5, st)
	}
}

// TestBlockingSendHonorsCallTimeout verifies that a compromised helper that
// stops reading from its IPC socket (causing Send to block) still trips
// CallTimeout instead of permanently deadlocking the browser.
func TestBlockingSendHonorsCallTimeout(t *testing.T) {
	c1, c2 := newMemPipe()
	block := &blockingSendConn{Conn: c1, blockCh: make(chan struct{})}
	shm := make([]byte, 2<<20)
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, MaxMessage)
		// Answer OpHello only, then stop reading so Send blocks.
		n, err := c2.Recv(buf)
		if err != nil {
			return
		}
		h, _, err := parseHeader(buf[:n])
		if err != nil {
			return
		}
		_ = c2.Send(newReply(h, StatusOK, "").b)
		<-block.blockCh
	}()

	lp := &memProc{c: block, peer: c2, shm: shm, done: done, onKill: func() { block.unblock() }}
	c := NewClient(Options{
		Launch:      func(int) (Process, error) { return lp, nil },
		Channels:    1,
		ChannelSize: 1 << 20,
		ArenaSize:   -1,
		CallTimeout: 150 * time.Millisecond,
		OpenTimeout: 300 * time.Millisecond,
		IdleTimeout: -1,
	})
	defer c.Shutdown()

	l, err := c.ensure()
	if err != nil {
		t.Fatal(err)
	}
	// Make subsequent Sends block until Kill closes the connection.
	block.setBlock(true)
	resCh := make(chan error, 1)
	go func() {
		h := Header{Op: OpPing, Channel: noChannel}
		_, err := l.call(h, newMessage(h), 150*time.Millisecond)
		resCh <- err
	}()
	select {
	case err := <-resCh:
		if !errors.Is(err, ErrLost) {
			t.Fatalf("got %v, want ErrLost", err)
		}
	case <-time.After(1 * time.Second):
		block.unblock()
		<-resCh
		t.Fatal("call deadlocked on blocking Send instead of honoring timeout")
	}
}

type blockingSendConn struct {
	Conn
	mu      sync.Mutex
	block   bool
	closed  bool
	blockCh chan struct{}
}

func (b *blockingSendConn) setBlock(v bool) {
	b.mu.Lock()
	b.block = v
	b.mu.Unlock()
}

func (b *blockingSendConn) unblock() {
	b.mu.Lock()
	if !b.closed {
		b.closed = true
		close(b.blockCh)
	}
	b.mu.Unlock()
}

func (b *blockingSendConn) Send(msg []byte) error {
	b.mu.Lock()
	blk := b.block && !b.closed
	b.mu.Unlock()
	if blk {
		<-b.blockCh
		return ErrClosed
	}
	return b.Conn.Send(msg)
}

func (b *blockingSendConn) Close() error {
	b.unblock()
	return b.Conn.Close()
}

type memProc struct {
	c      Conn
	peer   Conn
	shm    []byte
	done   chan struct{}
	onKill func()
	once   sync.Once
}

func (m *memProc) Conn() Conn            { return m.c }
func (m *memProc) Shm() []byte           { return m.shm }
func (m *memProc) Done() <-chan struct{} { return m.done }
func (m *memProc) Kill() {
	m.once.Do(func() {
		if m.onKill != nil {
			m.onKill()
		}
		_ = m.c.Close()
		_ = m.peer.Close()
	})
}

func newMemPipe() (Conn, Conn) {
	a := make(chan []byte, 4)
	b := make(chan []byte, 4)
	cl := make(chan struct{})
	var once sync.Once
	shut := func() { once.Do(func() { close(cl) }) }
	return &chanConn{tx: a, rx: b, cl: cl, shut: shut}, &chanConn{tx: b, rx: a, cl: cl, shut: shut}
}

type chanConn struct {
	tx, rx chan []byte
	cl     chan struct{}
	shut   func()
}

func (c *chanConn) Send(msg []byte) error {
	cp := append([]byte(nil), msg...)
	select {
	case c.tx <- cp:
		return nil
	case <-c.cl:
		return ErrClosed
	}
}

func (c *chanConn) Recv(buf []byte) (int, error) {
	select {
	case m := <-c.rx:
		return copy(buf, m), nil
	case <-c.cl:
		return 0, ErrClosed
	}
}

func (c *chanConn) Close() error { c.shut(); return nil }

// TestSecRemoteReadFrameEnforcesMaxVideoPixels verifies that a compromised
// media helper cannot return an 8192x8192 (67 MP > MaxVideoPixels) frame
// descriptor to the browser process.
func TestSecRemoteReadFrameEnforcesMaxVideoPixels(t *testing.T) {
	w := newMessage(Header{Op: OpDecode})
	f := frameDesc{
		Width:  media.MaxVideoWidth,  // 8192
		Height: media.MaxVideoHeight, // 8192 -> 67,108,864 px > MaxVideoPixels (33,554,432)
		Depth:  8,
		Shared: true,
		Offset: 0,
	}
	writeFrame(w, f)
	r := &reader{b: w.b[headerSize:]}
	// Provide a large enough arena limit so only the pixel-count check can reject it.
	_ = readFrame(r, 256<<20, 256<<20)
	if r.done() == nil {
		t.Fatalf("readFrame accepted %dx%d (%d px > MaxVideoPixels=%d)", f.Width, f.Height, f.Width*f.Height, media.MaxVideoPixels)
	}
}

// TestSecRemoteReadSurfaceFramesEnforcesMaxVideoPixels verifies surface frame
// descriptors from the media helper also enforce media.MaxVideoPixels.
func TestSecRemoteReadSurfaceFramesEnforcesMaxVideoPixels(t *testing.T) {
	w := newMessage(Header{Op: OpDecode, Flags: flagSurfaceFrames})
	writeSurfaceFrames(w, surfaceFramesReply{
		Frames: []surfaceFrameDesc{{
			Width:   media.MaxVideoWidth,
			Height:  media.MaxVideoHeight,
			FrameID: 1,
		}},
	})
	r := &reader{b: w.b[headerSize:]}
	_ = readSurfaceFrames(r)
	if r.done() == nil {
		t.Fatalf("readSurfaceFrames accepted %dx%d (> MaxVideoPixels)", media.MaxVideoWidth, media.MaxVideoHeight)
	}
}

// TestMisaligned10BitFrameSingleRelease verifies that when wrapFrame rejects a
// misaligned 10-bit shared frame, OpRelease is queued exactly once for that
// arena offset (not twice).
func TestMisaligned10BitFrameSingleRelease(t *testing.T) {
	const chanSize = 1 << 20
	const arenaSize = 1 << 20
	c1, c2 := newMemPipe()
	// Shift shm by 1 byte so l.arena starts at an odd address: Offset 0 passes
	// readFrame's protocol alignment checks, then trips u16View(b) == nil in wrapFrame.
	rawShm := make([]byte, chanSize+arenaSize+1)
	shm := rawShm[1:]
	done := make(chan struct{})
	var mu sync.Mutex
	releases := map[int]int{}
	go func() {
		defer close(done)
		buf := make([]byte, MaxMessage)
		for {
			n, err := c2.Recv(buf)
			if err != nil {
				return
			}
			h, r, err := parseHeader(buf[:n])
			if err != nil {
				return
			}
			if h.Op == OpRelease {
				cnt := r.u32()
				mu.Lock()
				for i := uint32(0); i < cnt; i++ {
					releases[r.int(0, maxArena)]++
				}
				mu.Unlock()
				continue
			}
			w := newReply(h, StatusOK, "")
			switch h.Op {
			case OpProbe:
				writeProbe(w, fakeCaps())
			case OpDecode:
				// Return a 10-bit shared frame at Offset 0 (arena base is odd -> u16View fails).
				writeFrames(w, framesReply{
					Frames: []frameDesc{{
						Width: 16, Height: 16, DispW: 16, DispH: 16,
						Depth: 10, Shared: true, Offset: 0,
					}},
				})
			}
			_ = c2.Send(w.b)
		}
	}()

	lp := &memProc{c: c1, peer: c2, shm: shm, done: done}
	c := NewClient(Options{
		Launch:      func(int) (Process, error) { return lp, nil },
		Channels:    1,
		ChannelSize: chanSize,
		ArenaSize:   arenaSize,
		CallTimeout: time.Second,
		OpenTimeout: time.Second,
		IdleTimeout: -1,
	})
	defer c.Shutdown()

	dec, err := c.Backend("fake").NewDecoder(fake.Caps[0], hw.DecoderConfig{
		Codec: media.CodecH264, Width: 16, Height: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	frames, err := dec.Decode(&hw.AccessUnit{Data: []byte{0, 0, 0, 1, 0x65}, Key: true})
	for _, f := range frames {
		f.Release()
	}
	if !errors.Is(err, video.ErrCorrupt) {
		t.Fatalf("Decode(misaligned 10-bit) err = %v, want ErrCorrupt", err)
	}
	// Close sends OpClose, which first flushes all queued OpRelease messages.
	dec.Close()
	mu.Lock()
	got := releases[0]
	mu.Unlock()
	if got != 1 {
		t.Fatalf("OpRelease count for misaligned frame offset 0 = %d, want 1", got)
	}
}
