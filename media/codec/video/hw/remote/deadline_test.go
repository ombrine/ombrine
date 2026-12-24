package remote

import (
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

type finalAuditProc struct {
	conn Conn
	done chan struct{}
}

func (p *finalAuditProc) Conn() Conn            { return p.conn }
func (p *finalAuditProc) Shm() []byte           { return nil }
func (p *finalAuditProc) Kill()                 { p.conn.Close() }
func (p *finalAuditProc) Done() <-chan struct{} { return p.done }

func TestFinalAuditBlockedSendDeadline(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	defer a.Close()
	p := &finalAuditProc{StreamConn(a), make(chan struct{})}
	l := &link{c: &Client{}, p: p, pending: map[uint32]chan []byte{}, dead: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h := Header{Op: OpProbe}
		l.callHeader(h, newMessage(h), 20*time.Millisecond)
	}()
	select {
	case <-done:
	case <-time.After(150 * time.Millisecond):
		t.Error("20ms call deadline did not interrupt blocked request write")
	}
	a.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cleanup failed")
	}
}

// noDeadlineRWC hides SetWriteDeadline so only the independent watchdog can
// interrupt a blocked Write by closing/killing the transport.
type noDeadlineRWC struct{ io.ReadWriteCloser }

type trackingProc struct {
	conn   Conn
	done   chan struct{}
	killed atomic.Int32
}

func (p *trackingProc) Conn() Conn            { return p.conn }
func (p *trackingProc) Shm() []byte           { return nil }
func (p *trackingProc) Done() <-chan struct{} { return p.done }
func (p *trackingProc) Kill() {
	p.killed.Add(1)
	_ = p.conn.Close()
}

func TestWatchdogInterruptsNoDeadlineTransport(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	defer a.Close()
	p := &trackingProc{conn: StreamConn(noDeadlineRWC{a}), done: make(chan struct{})}
	c := NewClient(Options{CallTimeout: 30 * time.Millisecond})
	l := &link{c: c, p: p, pending: map[uint32]chan []byte{}, dead: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		h := Header{Op: OpProbe}
		_, _, err := l.callHeader(h, newMessage(h), 25*time.Millisecond)
		done <- err
	}()
	select {
	case err := <-done:
		if err != ErrLost {
			t.Fatalf("err = %v, want ErrLost", err)
		}
	case <-time.After(250 * time.Millisecond):
		a.Close()
		t.Fatal("watchdog did not interrupt blocked write without SetWriteDeadline")
	}
	if p.killed.Load() == 0 || !l.isDead() {
		t.Fatalf("helper not killed: killed=%d dead=%v", p.killed.Load(), l.isDead())
	}
}

func TestWatchdogInterruptsContendedSendMutex(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	defer a.Close()
	p := &trackingProc{conn: StreamConn(noDeadlineRWC{a}), done: make(chan struct{})}
	c := NewClient(Options{CallTimeout: 2 * time.Second})
	l := &link{c: c, p: p, pending: map[uint32]chan []byte{}, dead: make(chan struct{})}

	first := make(chan error, 1)
	go func() {
		h := Header{Op: OpProbe}
		_, _, err := l.callHeader(h, newMessage(h), 2*time.Second)
		first <- err
	}()
	// Wait until caller 1 holds sendMu inside Send.
	time.Sleep(15 * time.Millisecond)

	second := make(chan error, 1)
	go func() {
		h := Header{Op: OpProbe}
		_, _, err := l.callHeader(h, newMessage(h), 25*time.Millisecond)
		second <- err
	}()

	for i, ch := range []chan error{second, first} {
		select {
		case err := <-ch:
			if err != ErrLost {
				t.Fatalf("caller %d err = %v, want ErrLost", i, err)
			}
		case <-time.After(300 * time.Millisecond):
			a.Close()
			t.Fatalf("caller %d remained blocked past short watchdog deadline", i)
		}
	}
	if p.killed.Load() == 0 || !l.isDead() {
		t.Fatalf("helper not killed: killed=%d dead=%v", p.killed.Load(), l.isDead())
	}
}

func TestBlockedOneWayPresentBounded(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	defer a.Close()
	p := &trackingProc{conn: StreamConn(noDeadlineRWC{a}), done: make(chan struct{})}
	c := NewClient(Options{CallTimeout: 25 * time.Millisecond})
	l := &link{c: c, p: p, pending: map[uint32]chan []byte{}, dead: make(chan struct{})}

	f := l.wrapSurfaceFrame(1, surfaceFrameDesc{Width: 64, Height: 64, FrameID: 7})
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.Present(true, 0)
	}()
	select {
	case <-done:
	case <-time.After(250 * time.Millisecond):
		a.Close()
		t.Fatal("one-way OpPresent blocked past CallTimeout")
	}
	if p.killed.Load() == 0 || !l.isDead() {
		t.Fatalf("helper not killed on stalled OpPresent: killed=%d dead=%v", p.killed.Load(), l.isDead())
	}
}

func TestBlockedOneWayReleaseBounded(t *testing.T) {
	t.Run("standalone", func(t *testing.T) {
		a, b := net.Pipe()
		defer b.Close()
		defer a.Close()
		p := &trackingProc{conn: StreamConn(noDeadlineRWC{a}), done: make(chan struct{})}
		c := NewClient(Options{CallTimeout: 25 * time.Millisecond})
		l := &link{c: c, p: p, pending: map[uint32]chan []byte{}, dead: make(chan struct{})}
		l.rel = []int{0, 64}

		done := make(chan struct{})
		go func() {
			defer close(done)
			l.flushReleases()
		}()
		select {
		case <-done:
		case <-time.After(250 * time.Millisecond):
			a.Close()
			t.Fatal("standalone flushReleases blocked past CallTimeout")
		}
		if p.killed.Load() == 0 || !l.isDead() {
			t.Fatalf("helper not killed on stalled OpRelease: killed=%d dead=%v", p.killed.Load(), l.isDead())
		}
	})

	t.Run("inline_before_call", func(t *testing.T) {
		a, b := net.Pipe()
		defer b.Close()
		defer a.Close()
		p := &trackingProc{conn: StreamConn(a), done: make(chan struct{})}
		c := NewClient(Options{CallTimeout: 2 * time.Second})
		l := &link{c: c, p: p, pending: map[uint32]chan []byte{}, dead: make(chan struct{})}
		l.rel = []int{0, 64}

		done := make(chan error, 1)
		go func() {
			h := Header{Op: OpProbe}
			_, _, err := l.callHeader(h, newMessage(h), 25*time.Millisecond)
			done <- err
		}()
		select {
		case err := <-done:
			if err != ErrLost {
				t.Fatalf("err = %v, want ErrLost", err)
			}
		case <-time.After(250 * time.Millisecond):
			a.Close()
			t.Fatal("callHeader blocked in flushReleases past 25ms call timeout")
		}
		if p.killed.Load() == 0 || !l.isDead() {
			t.Fatalf("helper not killed: killed=%d dead=%v", p.killed.Load(), l.isDead())
		}
	})
}

func TestWithheldReplyOverStreamConnHitsDeadline(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	defer a.Close()
	// Peer reads the request (so Send succeeds) but never sends a reply.
	stopPeer := make(chan struct{})
	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		peer := StreamConn(b)
		buf := make([]byte, MaxMessage)
		_, _ = peer.Recv(buf)
		<-stopPeer
	}()
	defer func() {
		b.Close()
		close(stopPeer)
		<-peerDone
	}()
	p := &trackingProc{conn: StreamConn(a), done: make(chan struct{})}
	c := NewClient(Options{CallTimeout: 30 * time.Millisecond})
	l := &link{c: c, p: p, pending: map[uint32]chan []byte{}, dead: make(chan struct{})}

	done := make(chan error, 1)
	go func() {
		h := Header{Op: OpProbe}
		_, _, err := l.callHeader(h, newMessage(h), 30*time.Millisecond)
		done <- err
	}()
	select {
	case err := <-done:
		if err != ErrLost {
			t.Fatalf("err = %v, want ErrLost", err)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("withheld reply did not hit deadline")
	}
	if p.killed.Load() == 0 || !l.isDead() {
		t.Fatalf("helper not killed on withheld reply: killed=%d dead=%v", p.killed.Load(), l.isDead())
	}
}
