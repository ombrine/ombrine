package remote

import (
	"bytes"
	"errors"
	"sync"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// scriptConn feeds the server a fixed list of messages. The reply to the
// encoder open blocks until the last message has been received, so the
// session goroutine has not parsed its queued request yet when the next
// Recv overwrites the server's receive buffer.
type scriptConn struct {
	msgs    [][]byte
	next    int
	gate    chan struct{} // closed once the last message has been read
	gateOne sync.Once
	block   uint32 // token whose reply waits for gate
	mu      sync.Mutex
	replies map[uint32]replyHead
	got     chan uint32
	closed  chan struct{}
}

func (c *scriptConn) Send(msg []byte) error {
	h, r, err := parseHeader(msg)
	if err != nil {
		return err
	}
	if h.Token == c.block {
		<-c.gate
	}
	head := readReplyHead(r)
	c.mu.Lock()
	c.replies[h.Token] = head
	c.mu.Unlock()
	c.got <- h.Token
	return nil
}

func (c *scriptConn) Recv(buf []byte) (int, error) {
	if c.next == len(c.msgs) {
		// Every message is in; the previous one already overwrote buf.
		c.gateOne.Do(func() { close(c.gate) })
		<-c.closed
		return 0, ErrClosed
	}
	m := c.msgs[c.next]
	c.next++
	return copy(buf, m), nil
}

func (c *scriptConn) Close() error { return nil }

// TestServerCopiesQueuedRequest: a request queued for a busy session keeps
// its own bytes when the server reads the next message (here an OpRelease,
// as the browser batches them) into its receive buffer.
func TestServerCopiesQueuedRequest(t *testing.T) {
	fakeOnce.Do(func() { hw.Register(fake) })
	hw.ProbeResults(5 * time.Second) // the fake encoder is a candidate
	const chanSize = minChannel
	hello := newMessage(Header{Op: OpHello, Token: 1, Channel: noChannel})
	hello.u32(Version)
	hello.u32(1)
	hello.u64(chanSize)
	hello.u64(0)

	open := newMessage(Header{Op: OpOpenEncoder, Token: 2, Session: 7, Channel: noChannel})
	writeOpenEncoder(open, openEncoder{Backend: "fake", Accel: hw.AccelHardware, Codec: media.CodecH264})

	conf := newMessage(Header{Op: OpEncConfigure, Token: 3, Session: 7, Channel: noChannel})
	writeEncoderConfig(conf, video.EncoderConfig{Width: 320, Height: 240, FPS: 30, TemporalLayers: 1,
		Fmtp: map[string]string{"packetization-mode": "1"}})

	// An OpRelease as long as the configure request, all 0xff: it
	// overwrites the configure body in a shared buffer (the server ignores
	// it: the count is over maxRelease).
	rel := newMessage(Header{Op: OpRelease, Channel: noChannel})
	rel.b = append(rel.b, bytes.Repeat([]byte{0xff}, len(conf.b)-headerSize)...)

	c := &scriptConn{msgs: [][]byte{hello.b, open.b, conf.b, rel.b}, gate: make(chan struct{}), block: 2,
		replies: map[uint32]replyHead{}, got: make(chan uint32, 8), closed: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- Serve(c, make([]byte, chanSize), ServeOptions{Probe: fakeCaps}) }()
	defer func() {
		close(c.closed)
		if err := <-done; err != nil && !errors.Is(err, ErrClosed) {
			t.Error(err)
		}
	}()
	deadline := time.After(10 * time.Second)
	for {
		c.mu.Lock()
		head, ok := c.replies[3]
		c.mu.Unlock()
		if ok {
			if head.Status != StatusOK {
				t.Fatalf("configure reply %d %q: the queued request was read from a reused buffer", head.Status, head.Msg)
			}
			return
		}
		select {
		case <-c.got:
		case <-deadline:
			t.Fatal("no configure reply")
		}
	}
}
