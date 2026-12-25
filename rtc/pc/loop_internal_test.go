package pc

import (
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"browser/rtc/rtp"
)

// TestLoopCloseRunsLastWhenFull: close's last function (tc.close in
// PeerConnection.Close) runs even when the queue is full, and after
// everything queued before close.
func TestLoopCloseRunsLastWhenFull(t *testing.T) {
	l := newLoop(false, nil)
	gate := make(chan struct{})
	l.do(func() { <-gate }) // hold the goroutine
	var ran atomic.Int64
	n := 0
	for l.do(func() { ran.Add(1) }) {
		n++
		if n > 2*loopQueue {
			t.Fatal("queue never fills")
		}
	}
	var lastAt atomic.Int64
	lastAt.Store(-1)
	closed := make(chan struct{})
	go func() {
		l.close(func() { lastAt.Store(ran.Load()) }, 5*time.Second)
		close(closed)
	}()
	for deadline := time.Now().Add(5 * time.Second); ; runtime.Gosched() {
		l.mu.Lock()
		c := l.closed
		l.mu.Unlock()
		if c {
			break // closed while full
		}
		if time.Now().After(deadline) {
			t.Fatal("close never marked the loop closed")
		}
	}
	if l.do(func() {}) {
		t.Error("do accepted work after close")
	}
	close(gate)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("close did not return")
	}
	if got := lastAt.Load(); got != int64(n) {
		t.Errorf("last ran after %d of %d queued functions", got, n)
	}
}

// TestDoPanicResolvesFailCallback verifies that if a signaling task panics on
// the transport loop before resolving, PeerConnection.do recovers the panic
// and invokes its fail callback rather than leaving promises stuck forever.
func TestDoPanicResolvesFailCallback(t *testing.T) {
	l := newLoop(false, nil)
	defer l.close(nil, time.Second)
	var panics atomic.Int32
	l.onPanic = func(any) { panics.Add(1) }

	p := &PeerConnection{env: &Env{}, loop: l}
	failed := make(chan struct{})
	p.do(func() {
		panic("boom")
	}, func() {
		close(failed)
	})
	select {
	case <-failed:
	case <-time.After(2 * time.Second):
		t.Fatal("fail callback was not invoked after task panic")
	}
	if panics.Load() != 1 {
		t.Fatalf("onPanic count = %d, want 1", panics.Load())
	}
}

// TestVP8LayerPayloader: a simulcast layer's VP8 descriptors carry
// TL0PICIDX (one per frame) and TID 0 after the picture ID, within the
// MTU, with the frame data intact.
func TestVP8LayerPayloader(t *testing.T) {
	p := &vp8LayerPayloader{inner: &rtp.VP8Payloader{}}
	data := make([]byte, 3000)
	for i := range data {
		data[i] = byte(i)
	}
	for frame := 0; frame < 3; frame++ {
		var got []byte
		p.Payload(&rtp.Unit{Data: data, Key: frame == 0}, 1000, func(b []byte, marker bool) {
			if len(b) > 1000 {
				t.Fatalf("payload %d bytes over the MTU", len(b))
			}
			info, n, err := rtp.ParseVP8Descriptor(b)
			if err != nil || info.TL0PicIdx != frame || info.TemporalID != 0 || info.PictureID < 0 {
				t.Fatalf("frame %d descriptor %+v %v", frame, info, err)
			}
			got = append(got, b[n:]...)
		})
		if string(got) != string(data) {
			t.Fatalf("frame %d: %d bytes back, want %d", frame, len(got), len(data))
		}
	}
}
