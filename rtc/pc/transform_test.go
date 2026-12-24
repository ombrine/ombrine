package pc_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/media/mstream"
	"browser/rtc/pc"
)

// The test transforms scramble frames as end-to-end encryption does:
// part of the payload is changed (the fake codecs' magic bytes, so an
// unscrambled frame no longer decodes) and a trailer is appended, while
// the first bytes the packetizer and jitter buffer read stay in the
// clear (DAVE keeps codec headers unencrypted the same way).
const (
	xfVideoOff = 10 // the fake codec's VP8-like 10-byte prefix stays clear, as DAVE keeps VP8 key frame headers
	xfTrailer  = "\xfa\xfa"
)

func scramble(b []byte, video bool) []byte {
	off := 0
	if video {
		off = xfVideoOff
	}
	out := append([]byte(nil), b...)
	for i := off; i < off+4 && i < len(out); i++ {
		out[i] ^= 0x5a
	}
	return append(out, xfTrailer...)
}

func unscramble(b []byte, video bool) ([]byte, bool) {
	if !strings.HasSuffix(string(b), xfTrailer) {
		return nil, false
	}
	out := append([]byte(nil), b[:len(b)-len(xfTrailer)]...)
	off := 0
	if video {
		off = xfVideoOff
	}
	for i := off; i < off+4 && i < len(out); i++ {
		out[i] ^= 0x5a
	}
	return out, true
}

type xfLog struct {
	mu     sync.Mutex
	frames []pc.EncodedFrame
	bad    int
}

func (l *xfLog) add(f *pc.EncodedFrame) {
	l.mu.Lock()
	if len(l.frames) < 400 {
		c := *f
		c.Data = nil
		l.frames = append(l.frames, c)
	}
	l.mu.Unlock()
}

// sendTransform installs a scrambling transform on every sender of p.
func sendTransform(t *testing.T, p *peer, log *xfLog) []*pc.TransformPort {
	var ports []*pc.TransformPort
	for _, tr := range p.Transceivers() {
		var port *pc.TransformPort
		port = tr.Sender().SetTransform(func(f *pc.EncodedFrame) {
			log.add(f)
			f.Data = scramble(f.Data, f.Video)
			if err := port.Write(f); err != nil {
				t.Errorf("sender Write: %v", err)
			}
		})
		ports = append(ports, port)
	}
	return ports
}

// recvTransform installs the unscrambling transform on every receiver.
func recvTransform(t *testing.T, p *peer, log *xfLog) []*pc.TransformPort {
	var ports []*pc.TransformPort
	for _, tr := range p.Transceivers() {
		var port *pc.TransformPort
		port = tr.Receiver().SetTransform(func(f *pc.EncodedFrame) {
			log.add(f)
			d, ok := unscramble(f.Data, f.Video)
			if !ok {
				log.mu.Lock()
				log.bad++
				log.mu.Unlock()
				return
			}
			f.Data = d
			if err := port.Write(f); err != nil {
				t.Errorf("receiver Write: %v", err)
			}
		})
		ports = append(ports, port)
	}
	return ports
}

// TestEncodedTransformRoundTrip: frames scrambled by the sender's
// transform and restored by the receiver's are decoded as usual, with
// the metadata of RTCEncoded{Video,Audio}Frame.
func TestEncodedTransformRoundTrip(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond, Loss: 0.02})
	var sl, rl xfLog
	sp := sendTransform(t, m.a, &sl)
	rp := recvTransform(t, m.b, &rl)
	audible := m.run(4 * time.Second)
	if n := m.sink.Count(); n < 90 {
		t.Fatalf("video frames decoded through the transforms: %d of ~120", n)
	}
	mk := m.sink.MarkerList()
	for i := 1; i < len(mk); i++ {
		if mk[i] <= mk[i-1] {
			t.Fatalf("markers out of order at %d: %v", i, mk[:i+1])
		}
	}
	if audible < 300 {
		t.Fatalf("audible 10 ms blocks %d of ~400", audible)
	}
	if rl.bad > 0 {
		t.Fatalf("%d received frames were not scrambled by the sender transform", rl.bad)
	}
	var vid, aud, keys int
	lastID := int64(0)
	for _, f := range sl.frames {
		if f.Video {
			vid++
			if vid == 1 && !f.Key {
				t.Errorf("first sent video frame is not a key frame")
			}
			if f.Key {
				keys++
			}
			if f.FrameID <= lastID {
				t.Errorf("frame ids not increasing: %d after %d", f.FrameID, lastID)
			}
			lastID = f.FrameID
			if !strings.HasPrefix(f.MimeType, "video/") || f.SSRC == 0 || f.Width != 320 || f.Height != 240 {
				t.Fatalf("sent video metadata: %+v", f)
			}
			if !f.Key && (len(f.Dependencies) != 1 || f.Dependencies[0] != f.FrameID-1) {
				t.Fatalf("delta frame dependencies %v for id %d", f.Dependencies, f.FrameID)
			}
		} else {
			aud++
			if !strings.HasPrefix(f.MimeType, "audio/") || f.SequenceNumber != -1 || f.SSRC == 0 {
				t.Fatalf("sent audio metadata: %+v", f)
			}
		}
	}
	if vid == 0 || aud == 0 || keys == 0 {
		t.Fatalf("sender transform saw %d video (%d key), %d audio frames", vid, keys, aud)
	}
	var rseq int
	for _, f := range rl.frames {
		if !f.Video && f.SequenceNumber >= 0 && !f.ReceiveTime.IsZero() {
			rseq++
		}
	}
	if rseq == 0 {
		t.Fatal("received audio frames carry no sequence number / receive time")
	}
	for _, p := range append(sp, rp...) {
		if p.Delivered.Load() == 0 || p.Written.Load() == 0 {
			t.Errorf("port delivered %d written %d", p.Delivered.Load(), p.Written.Load())
		}
	}
}

// TestEncodedTransformReceiverLate: with only the sender scrambling,
// nothing decodes; installing the receiver transform later restores
// video (it asks for a key frame) and audio.
func TestEncodedTransformReceiverLate(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond})
	var sl, rl xfLog
	sendTransform(t, m.a, &sl)
	audible := m.run(2 * time.Second)
	if n := m.sink.Count(); n != 0 || audible != 0 {
		t.Fatalf("scrambled media decoded without the receiver transform: %d frames, %d audible blocks", n, audible)
	}
	recvTransform(t, m.b, &rl)
	audible = m.run(3 * time.Second)
	if n := m.sink.Count(); n < 60 {
		t.Fatalf("video frames after the receiver transform: %d of ~90", n)
	}
	if audible < 200 {
		t.Fatalf("audible blocks after the receiver transform: %d of ~300", audible)
	}
}

// TestEncodedTransformRemoved: removing both transforms mid-call (or
// closing their ports) goes back to the direct path; a closed port
// refuses writes, and frames of another sender are ignored.
func TestEncodedTransformRemoved(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond})
	var sl, rl xfLog
	sp := sendTransform(t, m.a, &sl)
	rp := recvTransform(t, m.b, &rl)
	m.run(2 * time.Second)
	n0 := m.sink.Count()
	if n0 < 40 {
		t.Fatalf("decoded %d frames through the transforms", n0)
	}
	for _, tr := range m.a.Transceivers() {
		tr.Sender().SetTransform(nil)
	}
	for _, p := range rp {
		p.Close()
	}
	m.run(500 * time.Millisecond)
	n1 := m.sink.Count()
	audible := m.run(2 * time.Second)
	if d := m.sink.Count() - n1; d < 45 {
		t.Fatalf("decoded %d frames in 2 s after removing the transforms", d)
	}
	if audible < 150 {
		t.Fatalf("audible %d blocks after removing the transforms", audible)
	}
	if err := sp[0].Write(&pc.EncodedFrame{}); err == nil {
		t.Fatal("Write on a replaced port succeeded")
	}
	// a frame from the other receiver is ignored, not sent
	var other *pc.TransformPort
	var got *pc.EncodedFrame
	kinds := m.a.Transceivers()
	other = kinds[0].Sender().SetTransform(func(f *pc.EncodedFrame) {
		if got == nil {
			got = f.Clone()
		}
		_ = other.Write(f)
	})
	m.run(200 * time.Millisecond)
	if got == nil {
		t.Fatal("no frame from the first sender")
	}
	p2 := kinds[1].Sender().SetTransform(func(f *pc.EncodedFrame) {})
	before := p2.Dropped.Load()
	if err := p2.Write(got); err != nil || p2.Dropped.Load() != before+1 {
		t.Fatalf("foreign frame: err %v, dropped %d -> %d", err, before, p2.Dropped.Load())
	}
	if got.Owner() != kinds[0].Sender() {
		t.Fatal("Owner is not the sender")
	}
	_ = mstream.Audio
}
