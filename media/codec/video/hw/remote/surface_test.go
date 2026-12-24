package remote

import (
	"runtime"
	"sync"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video/hw"
)

func TestSurfaceProtoRoundTrip(t *testing.T) {
	// OpenDecoder with flagSurface carries SurfaceID; without it, SurfaceID stays 0.
	od := openDecoder{
		Backend:   "mediacodec",
		Accel:     hw.AccelHardware,
		Codec:     media.CodecH264,
		Profile:   100,
		Level:     40,
		Depth:     8,
		Width:     1920,
		Height:    1080,
		SurfaceID: 7,
	}
	w := newMessage(Header{Op: OpOpenDecoder, Flags: flagSurface, Session: 1, Channel: noChannel})
	writeOpenDecoder(w, od)
	h, r, err := parseHeader(w.b)
	if err != nil {
		t.Fatal(err)
	}
	got := readOpenDecoderFlags(r, h.Flags)
	if err := r.done(); err != nil {
		t.Fatalf("readOpenDecoderFlags: %v", err)
	}
	if got.SurfaceID != 7 || got.Codec != media.CodecH264 || got.Width != 1920 {
		t.Fatalf("got %+v, want SurfaceID=7 h264 1920x1080", got)
	}

	// Surface frames reply round trip
	sf := surfaceFramesReply{
		Frames: []surfaceFrameDesc{
			{Width: 1920, Height: 1080, PTS: 33 * time.Millisecond, Dur: 16 * time.Millisecond, FrameID: 42},
		},
		More: false,
	}
	sw := newMessage(Header{Op: OpReply, Flags: flagSurfaceFrames, Token: 9, Session: 1, Channel: 0})
	writeSurfaceFrames(sw, sf)
	sh, sr, err := parseHeader(sw.b)
	if err != nil || sh.Flags&flagSurfaceFrames == 0 {
		t.Fatalf("parseHeader flags=%d err=%v", sh.Flags, err)
	}
	gotSF := readSurfaceFrames(sr)
	if err := sr.done(); err != nil {
		t.Fatalf("readSurfaceFrames: %v", err)
	}
	if len(gotSF.Frames) != 1 || gotSF.Frames[0].FrameID != 42 || gotSF.Frames[0].Width != 1920 {
		t.Fatalf("got surface frames %+v", gotSF)
	}

	// OpPresent round trip
	pw := newMessage(Header{Op: OpPresent, Session: 1, Channel: noChannel})
	writePresent(pw, presentMsg{FrameID: 42, Render: true, Delay: 16 * time.Millisecond})
	_, pr, err := parseHeader(pw.b)
	if err != nil {
		t.Fatal(err)
	}
	gotP := readPresent(pr)
	if err := pr.done(); err != nil {
		t.Fatalf("readPresent: %v", err)
	}
	if gotP.FrameID != 42 || !gotP.Render || gotP.Delay != 16*time.Millisecond {
		t.Fatalf("got present %+v", gotP)
	}
}

type presentConn struct {
	mu   sync.Mutex
	msgs []presentMsg
}

func (c *presentConn) Send(msg []byte) error {
	h, r, err := parseHeader(msg)
	if err != nil || h.Op != OpPresent {
		return nil
	}
	p := readPresent(r)
	if r.done() == nil {
		c.mu.Lock()
		c.msgs = append(c.msgs, p)
		c.mu.Unlock()
	}
	return nil
}
func (c *presentConn) Recv([]byte) (int, error) { return 0, ErrClosed }
func (c *presentConn) Close() error             { return nil }
func (c *presentConn) sent() []presentMsg {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]presentMsg(nil), c.msgs...)
}

type presentProc struct {
	c    *presentConn
	done chan struct{}
}

func (p *presentProc) Conn() Conn            { return p.c }
func (p *presentProc) Shm() []byte           { return nil }
func (p *presentProc) Kill()                 {}
func (p *presentProc) Done() <-chan struct{} { return p.done }

// Surface frames: one OpPresent at most (Present or Release, whichever
// first), the GC cleanup drops a lost frame, and nothing goes to a dead
// helper.
func TestSurfaceFramePresentOnce(t *testing.T) {
	pc := &presentConn{}
	l := &link{p: &presentProc{c: pc, done: make(chan struct{})}, dead: make(chan struct{})}
	f := l.wrapSurfaceFrame(4, surfaceFrameDesc{Width: 64, Height: 32, FrameID: 11})
	if !f.IsSurface() || f.Y != nil {
		t.Fatalf("surface frame %+v", f)
	}
	f.Present(true, 5*time.Second)
	f.Present(true, 0)
	f.Release()
	if got := pc.sent(); len(got) != 1 || got[0].FrameID != 11 || !got[0].Render || got[0].Delay != time.Second {
		t.Fatalf("sent %+v, want one render of frame 11 with the delay clamped to 1s", got)
	}

	g := l.wrapSurfaceFrame(4, surfaceFrameDesc{Width: 64, Height: 32, FrameID: 12})
	g.Release()
	g.Present(true, 0)
	if got := pc.sent(); len(got) != 2 || got[1].FrameID != 12 || got[1].Render {
		t.Fatalf("sent %+v, want frame 12 dropped once", got)
	}

	// lost without Present or Release: the cleanup drops it
	func() { l.wrapSurfaceFrame(4, surfaceFrameDesc{Width: 64, Height: 32, FrameID: 13}) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(pc.sent()) < 3 {
		if time.Now().After(deadline) {
			t.Fatal("unreferenced surface frame never dropped (cleanup did not run)")
		}
		runtime.GC()
		time.Sleep(time.Millisecond)
	}
	if got := pc.sent(); got[2].FrameID != 13 || got[2].Render {
		t.Fatalf("cleanup sent %+v", got[2])
	}

	close(l.dead)
	h := l.wrapSurfaceFrame(4, surfaceFrameDesc{Width: 64, Height: 32, FrameID: 14})
	h.Present(true, 0)
	if got := pc.sent(); len(got) != 3 {
		t.Fatalf("OpPresent sent to a dead helper: %+v", got)
	}
}

// Truncated surface frames replies fail cleanly.
func TestSurfaceFramesTruncated(t *testing.T) {
	w := newMessage(Header{Op: OpReply, Flags: flagSurfaceFrames, Token: 1, Session: 1, Channel: 0})
	writeSurfaceFrames(w, surfaceFramesReply{Frames: []surfaceFrameDesc{{Width: 16, Height: 16, FrameID: 1}}})
	for n := 0; n < len(w.b); n++ {
		if _, r, err := parseHeader(w.b[:n]); err == nil {
			readSurfaceFrames(r)
			if r.done() == nil && n < len(w.b) {
				t.Fatalf("truncated surface frames reply (%d of %d bytes) accepted", n, len(w.b))
			}
		}
	}
}
