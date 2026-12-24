//go:build linux

package android

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// fakeTrack is the shell's side of one audio stream.
type fakeTrack struct {
	t     *testing.T
	c     net.Conn
	msgs  chan fakeMsg
	epoch uint32
}

type fakeMsg struct {
	typ uint32
	p   []byte
}

func newFakeTrack(t *testing.T, c net.Conn) *fakeTrack {
	f := &fakeTrack{t: t, c: c, msgs: make(chan fakeMsg, 64)}
	go func() {
		defer close(f.msgs)
		var h [aHeader]byte
		for {
			if _, err := io.ReadFull(c, h[:]); err != nil {
				return
			}
			p := make([]byte, binary.LittleEndian.Uint32(h[4:]))
			if _, err := io.ReadFull(c, p); err != nil {
				return
			}
			f.msgs <- fakeMsg{binary.LittleEndian.Uint32(h[:]), p}
		}
	}()
	return f
}

func (f *fakeTrack) next() fakeMsg {
	f.t.Helper()
	select {
	case m, ok := <-f.msgs:
		if !ok {
			f.t.Fatal("stream closed")
		}
		return m
	case <-time.After(5 * time.Second):
		f.t.Fatal("no message")
	}
	return fakeMsg{}
}

func (f *fakeTrack) report(epoch uint32, consumed, played, lag int64) {
	b := make([]byte, aHeader+aPosLen)
	binary.LittleEndian.PutUint32(b[0:], aPos)
	binary.LittleEndian.PutUint32(b[4:], aPosLen)
	binary.LittleEndian.PutUint32(b[8:], epoch)
	binary.LittleEndian.PutUint64(b[16:], uint64(consumed))
	binary.LittleEndian.PutUint64(b[24:], uint64(played))
	binary.LittleEndian.PutUint64(b[32:], uint64(lag))
	if _, err := f.c.Write(b); err != nil {
		f.t.Fatal(err)
	}
}

func pipeStream(t *testing.T, cfg ptypes.AudioConfig, capFrames int64) (*audioStream, *fakeTrack) {
	a, b := net.Pipe()
	s := newAudioStream(cfg, a, min(cfg.Channels, 2), capFrames)
	t.Cleanup(func() { s.Close(); b.Close() })
	return s, newFakeTrack(t, b)
}

func TestAudioStreamCredit(t *testing.T) {
	cfg := ptypes.AudioConfig{SampleRate: 48000, Channels: 2}
	s, f := pipeStream(t, cfg, 100)
	p := make([]float32, 2*250) // 250 frames: 2.5 times the credit
	p[0] = 0.5
	done := make(chan error, 1)
	go func() { _, err := s.Write(p); done <- err }()
	m := f.next()
	if m.typ != aData || len(m.p) != 100*8 {
		t.Fatalf("first message %d len %d, want DATA 800", m.typ, len(m.p))
	}
	if v := math.Float32frombits(binary.LittleEndian.Uint32(m.p)); v != 0.5 {
		t.Fatalf("first sample %v", v)
	}
	if m = f.next(); m.typ != aAudible || m.p[0] != 1 {
		t.Fatalf("want AUDIBLE 1, got %d %v", m.typ, m.p)
	}
	select {
	case <-done:
		t.Fatal("Write returned without credit")
	case <-time.After(50 * time.Millisecond):
	}
	if w := s.Writable(); w != 0 {
		t.Fatalf("Writable %d, want 0", w)
	}
	f.report(0, 100, 80, 20)
	if m = f.next(); m.typ != aData || len(m.p) != 100*8 {
		t.Fatalf("second message %d len %d", m.typ, len(m.p))
	}
	f.report(0, 200, 180, 20)
	if m = f.next(); len(m.p) != 50*8 {
		t.Fatalf("third message len %d", len(m.p))
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Position(); n != 180 {
		t.Fatalf("Position %d, want 180", n)
	}
	if l, want := s.Latency(), 70*time.Second/48000; l < want-time.Microsecond || l > want+time.Microsecond {
		t.Fatalf("Latency %v", l)
	}
	// Flush starts a new epoch: stale reports do not give credit
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if m = f.next(); m.typ != aFlush || binary.LittleEndian.Uint32(m.p) != 1 {
		t.Fatalf("want FLUSH 1, got %d %v", m.typ, m.p)
	}
	if w := s.Writable(); w != 100 {
		t.Fatalf("Writable after Flush %d", w)
	}
	f.report(0, 250, 190, 0) // old epoch
	time.Sleep(20 * time.Millisecond)
	if n, _ := s.Position(); n != 190 {
		t.Fatalf("Position %d, want 190 (monotonic across epochs)", n)
	}
	if err := s.Pause(); err != nil {
		t.Fatal(err)
	}
	if m = f.next(); m.typ != aPause {
		t.Fatalf("want PAUSE, got %d", m.typ)
	}
	if err := s.Resume(); err != nil {
		t.Fatal(err)
	}
	if m = f.next(); m.typ != aResume {
		t.Fatalf("want RESUME, got %d", m.typ)
	}
	if _, err := s.Write(make([]float32, 3)); !errors.Is(err, ptypes.ErrAudioFormat) {
		t.Fatalf("odd write: %v", err)
	}
	s.Close()
	if _, ok := <-f.msgs; ok {
		t.Fatal("message after Close")
	}
	if _, err := s.Write(p); !errors.Is(err, ptypes.ErrAudioClosed) {
		t.Fatalf("Write after Close: %v", err)
	}
}

func TestAudioStreamLost(t *testing.T) {
	cfg := ptypes.AudioConfig{SampleRate: 44100, Channels: 1}
	s, f := pipeStream(t, cfg, 10)
	go s.Write(make([]float32, 100))
	f.next()
	f.c.Close() // the shell released its track
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done not closed")
	}
	if !errors.Is(s.Err(), ptypes.ErrAudioLost) {
		t.Fatalf("Err %v", s.Err())
	}
	if err := s.Drain(); !errors.Is(err, ptypes.ErrAudioLost) {
		t.Fatalf("Drain %v", err)
	}
}

func TestAudioStreamBadReport(t *testing.T) {
	s, f := pipeStream(t, ptypes.AudioConfig{SampleRate: 48000, Channels: 2}, 10)
	go f.c.Write([]byte{99, 0, 0, 0, 0, 0, 1, 0}) // unknown type, huge length
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a bad message did not end the stream")
	}
}

func TestAudioDownmix(t *testing.T) {
	cfg := ptypes.AudioConfig{SampleRate: 48000, Channels: 6} // FL FR FC LFE SL SR
	s, f := pipeStream(t, cfg, 100)
	go s.Write([]float32{1, 0, 0, 1, 0, 0})
	m := f.next()
	if len(m.p) != 8 {
		t.Fatalf("len %d, want one stereo frame", len(m.p))
	}
	l := math.Float32frombits(binary.LittleEndian.Uint32(m.p))
	r := math.Float32frombits(binary.LittleEndian.Uint32(m.p[4:]))
	if r != 0 || l <= 0.4 || l > 1 { // FL scaled by 1/(1+0.707+0.707); LFE dropped
		t.Fatalf("downmix L %v R %v", l, r)
	}
	// every channel at full scale does not clip
	for _, g := range downmix(8, 0) {
		if g[0] < 0 || g[1] < 0 {
			t.Fatal("negative gain")
		}
	}
	var sl, sr float32
	for _, g := range downmix(8, 0) {
		sl += g[0]
		sr += g[1]
	}
	if sl > 1.0001 || sr > 1.0001 {
		t.Fatalf("gains sum %v %v", sl, sr)
	}
}
