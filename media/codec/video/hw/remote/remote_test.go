package remote

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/h264"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/hwtest"
)

// The helper side of these tests serves the fake backend "fake"; the
// browser side registers proxies of it under per-test names, so both run
// in this one process and registry.

var (
	fakeOnce sync.Once
	fake     = &hwtest.Backend{ID: "fake", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingParsed)}
)

func fakeCaps() []BackendCaps { return []BackendCaps{{Name: "fake", Caps: fake.Caps}} }

type testEnv struct {
	c        *Client
	name     string
	procs    []Process
	mu       sync.Mutex
	zeroCopy bool
}

func newEnv(t *testing.T, o Options, zeroCopy ...bool) *testEnv {
	t.Helper()
	fakeOnce.Do(func() { hw.Register(fake) })
	e := &testEnv{name: "p-" + strings.ToLower(strings.NewReplacer("/", "-", "_", "-").Replace(t.Name()))}
	e.zeroCopy = len(zeroCopy) > 0 && zeroCopy[0]
	if o.ArenaSize == 0 {
		o.ArenaSize = -1
	}
	if o.Launch == nil {
		o.Launch = func(size int) (Process, error) {
			p := LocalProcess(size, ServeOptions{AllowTest: true, Probe: fakeCaps, ZeroCopy: e.zeroCopy})
			e.mu.Lock()
			e.procs = append(e.procs, p)
			e.mu.Unlock()
			return p, nil
		}
	}
	if o.Channels == 0 {
		o.Channels = 2
	}
	if o.ChannelSize == 0 {
		o.ChannelSize = 1 << 20
	}
	if o.IdleTimeout == 0 {
		o.IdleTimeout = -1
	}
	var logMu sync.Mutex
	finished := false
	o.Logf = func(f string, a ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		if !finished {
			t.Logf(f, a...)
		}
	}
	t.Cleanup(func() { logMu.Lock(); finished = true; logMu.Unlock() })
	e.c = NewClient(o)
	hw.Replace(e.c.BackendAs(e.name, "fake"))
	t.Cleanup(func() {
		e.c.Shutdown()
		e.mu.Lock()
		for _, p := range e.procs {
			p.Kill()
		}
		e.mu.Unlock()
	})
	return e
}

// inject sends a test op to the running helper.
func (e *testEnv) inject(t *testing.T, kind uint32) {
	t.Helper()
	e.c.mu.Lock()
	l := e.c.cur
	e.c.mu.Unlock()
	if l == nil {
		t.Fatal("no helper running")
	}
	h := Header{Op: OpTest, Channel: noChannel}
	w := newMessage(h)
	w.u32(kind)
	if kind == TestHang {
		w.b = append(newMessage(Header{Op: OpTest, Token: 0xfffffff0, Channel: noChannel}).b, w.b[headerSize:]...)
		l.p.Conn().Send(w.b)
		return
	}
	l.call(h, w, 500*time.Millisecond)
}

// pcmStream encodes n frames of w x h (frame 0 and every key-th are IDR).
func pcmStream(t *testing.T, w, h, n, key int) ([]media.Sample, []*video.Frame) {
	t.Helper()
	enc := hwtest.NewEncoder()
	if err := enc.Configure(video.EncoderConfig{Width: w, Height: h, FPS: 30}); err != nil {
		t.Fatal(err)
	}
	var samples []media.Sample
	var frames []*video.Frame
	for i := 0; i < n; i++ {
		f := &video.Frame{Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1,
			Y: make([]byte, w*h), U: make([]byte, w*h/4), V: make([]byte, w*h/4), YStride: w, UVStride: w / 2,
			PTS: time.Duration(i) * 33 * time.Millisecond}
		for j := range f.Y {
			f.Y[j] = byte(j*7 + i*13)
		}
		for j := range f.U {
			f.U[j], f.V[j] = byte(j+i), byte(255-j-i)
		}
		ef, err := enc.Encode(f, key > 0 && i%key == 0)
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, media.Sample{PTS: f.PTS, DTS: f.PTS, Key: ef.Key, Data: append([]byte(nil), ef.Data...)})
		frames = append(frames, f)
	}
	return samples, frames
}

func sameFrame(a, b *video.Frame) bool {
	if a.Width != b.Width || a.Height != b.Height {
		return false
	}
	return bytes.Equal(a.Y[:a.Width*a.Height], b.Y[:b.Width*b.Height]) &&
		bytes.Equal(a.U[:len(b.U)], b.U) && bytes.Equal(a.V[:len(b.V)], b.V)
}

func (e *testEnv) decoder(t *testing.T) video.Decoder {
	t.Helper()
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{Backend: e.name, LowLatency: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Configure(nil, 0, 0); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDecodeThroughHelper(t *testing.T) {
	e := newEnv(t, Options{})
	samples, want := pcmStream(t, 64, 48, 6, 0)
	d := e.decoder(t)
	defer d.Close()
	var got []*video.Frame
	for _, s := range samples {
		fr, err := d.Decode(s)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, fr...)
	}
	got = append(got, d.Flush()...)
	if len(got) != len(want) {
		t.Fatalf("got %d frames, want %d", len(got), len(want))
	}
	for i := range got {
		if !sameFrame(got[i], want[i]) || got[i].PTS != want[i].PTS {
			t.Fatalf("frame %d differs (pts %v want %v)", i, got[i].PTS, want[i].PTS)
		}
		got[i].Release()
	}
	if name, hwAccel := d.(video.ImplementationReporter).Implementation(); name != e.name || !hwAccel {
		t.Fatalf("implementation %q %v", name, hwAccel)
	}
	if n := e.c.Spawns.Load(); n != 1 {
		t.Fatalf("%d spawns", n)
	}
}

func TestEncodeThroughHelper(t *testing.T) {
	e := newEnv(t, Options{})
	enc := hw.NewEncoderFor(media.CodecH264, e.name, hw.AccelUnknown)
	defer enc.Close()
	if err := enc.Configure(video.EncoderConfig{Width: 32, Height: 32, FPS: 30, Fmtp: map[string]string{"packetization-mode": "1"}}); err != nil {
		t.Fatal(err)
	}
	enc.SetRates(500000, 30)
	_, frames := pcmStream(t, 32, 32, 3, 0)
	for i, f := range frames {
		ef, err := enc.Encode(f, false)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if ef == nil || len(ef.Data) == 0 || ef.Key != (i == 0) || ef.Width != 32 {
			t.Fatalf("frame %d: %+v", i, ef)
		}
	}
}

func TestCrashRecoversAtKeyFrame(t *testing.T) {
	e := newEnv(t, Options{})
	samples, want := pcmStream(t, 32, 32, 8, 4)
	d := e.decoder(t)
	defer d.Close()
	for _, s := range samples[:2] {
		fr, err := d.Decode(s)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fr {
			f.Release()
		}
	}
	e.inject(t, TestCrash)
	// Non-key frames fail cleanly until the next key frame.
	for _, s := range samples[2:4] {
		start := time.Now()
		if _, err := d.Decode(s); err == nil {
			t.Fatal("decode after crash succeeded")
		}
		if time.Since(start) > time.Second {
			t.Fatal("decode after crash blocked")
		}
	}
	time.Sleep(150 * time.Millisecond) // first restart backoff
	fr, err := d.Decode(samples[4])
	if err != nil {
		t.Fatalf("key frame after restart: %v", err)
	}
	if len(fr) != 1 || !sameFrame(fr[0], want[4]) {
		t.Fatalf("key frame after restart: %d frames", len(fr))
	}
	if s, c := e.c.Spawns.Load(), e.c.Crashes.Load(); s != 2 || c != 1 {
		t.Fatalf("spawns %d crashes %d", s, c)
	}
}

func TestHangHitsDeadline(t *testing.T) {
	e := newEnv(t, Options{CallTimeout: 200 * time.Millisecond})
	samples, _ := pcmStream(t, 32, 32, 3, 0)
	d := e.decoder(t)
	defer d.Close()
	if _, err := d.Decode(samples[0]); err != nil {
		t.Fatal(err)
	}
	e.inject(t, TestHang)
	start := time.Now()
	_, err := d.Decode(samples[1])
	if err == nil {
		t.Fatal("decode on a hung helper succeeded")
	}
	if el := time.Since(start); el > 1500*time.Millisecond {
		t.Fatalf("hung call took %v", el)
	}
	if e.c.Crashes.Load() != 1 {
		t.Fatalf("crashes %d", e.c.Crashes.Load())
	}
}

func TestRepeatedCrashesDisable(t *testing.T) {
	e := newEnv(t, Options{MaxCrashes: 3})
	samples, _ := pcmStream(t, 32, 32, 2, 0)
	for i := 0; i < 3; i++ {
		var d video.Decoder
		var err error
		for try := 0; try < 20; try++ {
			d = e.decoder(t)
			if _, err = d.Decode(samples[0]); err == nil {
				break
			}
			d.Close()
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		e.inject(t, TestCrash)
		d.Close()
	}
	time.Sleep(50 * time.Millisecond)
	if !e.c.Disabled() {
		t.Fatal("not disabled after 3 crashes")
	}
	d := e.decoder(t)
	defer d.Close()
	if _, err := d.Decode(samples[0]); err == nil {
		t.Fatal("decode with a disabled helper succeeded")
	}
	if e.c.Spawns.Load() != 3 {
		t.Fatalf("spawns %d", e.c.Spawns.Load())
	}
}

func TestPanicInHelperIsACrash(t *testing.T) {
	e := newEnv(t, Options{})
	if _, err := e.c.Probe(); err != nil {
		t.Fatal(err)
	}
	e.inject(t, TestPanic)
	time.Sleep(100 * time.Millisecond)
	if e.c.Crashes.Load() != 1 {
		t.Fatalf("crashes %d", e.c.Crashes.Load())
	}
}

func TestIdleExit(t *testing.T) {
	e := newEnv(t, Options{IdleTimeout: 100 * time.Millisecond})
	if _, err := e.c.Probe(); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	p := e.procs[0]
	e.mu.Unlock()
	select {
	case <-p.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("idle helper did not exit")
	}
	if e.c.Crashes.Load() != 0 {
		t.Fatal("idle exit counted as a crash")
	}
	// Restarts on demand.
	samples, _ := pcmStream(t, 32, 32, 1, 0)
	d := e.decoder(t)
	defer d.Close()
	if _, err := d.Decode(samples[0]); err != nil {
		t.Fatal(err)
	}
}

// The idle exit counts from the last session close, not from the helper's
// start: a session closed just before a timer tick does not lose its
// helper at once (seen on Android after a quality switch).
func TestIdleCountsFromLastClose(t *testing.T) {
	const idle = time.Second
	e := newEnv(t, Options{IdleTimeout: idle})
	start := time.Now()
	if _, err := e.c.Probe(); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	p := e.procs[0]
	e.mu.Unlock()
	time.Sleep(idle - 150*time.Millisecond - time.Since(start))
	samples, _ := pcmStream(t, 32, 32, 1, 0)
	d := e.decoder(t)
	if _, err := d.Decode(samples[0]); err != nil {
		t.Fatal(err)
	}
	d.Close()
	closed := time.Now()
	select {
	case <-p.Done():
		t.Fatalf("helper exited %v after the session closed, want about %v", time.Since(closed), idle)
	case <-time.After(idle / 2):
	}
	select {
	case <-p.Done():
	case <-time.After(3 * idle):
		t.Fatal("idle helper did not exit")
	}
	e.mu.Lock()
	n := len(e.procs)
	e.mu.Unlock()
	if n != 1 || e.c.Crashes.Load() != 0 {
		t.Fatalf("%d helpers, %d crashes", n, e.c.Crashes.Load())
	}
}

// hostile is a fake helper that answers every request with reply(msg).
type hostile struct {
	conn, peer Conn
	shm        []byte
	done       chan struct{}
	once       sync.Once
}

func newHostile(size int, reply func(h Header, shm []byte) []byte) *hostile {
	a, b := Pipe()
	p := &hostile{conn: a, peer: b, shm: make([]byte, size), done: make(chan struct{})}
	go func() {
		buf := make([]byte, MaxMessage)
		for {
			n, err := b.Recv(buf)
			if err != nil {
				p.Kill()
				return
			}
			h, _, err := parseHeader(buf[:n])
			if err != nil {
				continue
			}
			if m := reply(h, p.shm); m != nil {
				b.Send(m)
			}
		}
	}()
	return p
}

func (p *hostile) Conn() Conn            { return p.conn }
func (p *hostile) Shm() []byte           { return p.shm }
func (p *hostile) Done() <-chan struct{} { return p.done }
func (p *hostile) Kill() {
	p.once.Do(func() { p.conn.Close(); close(p.done) })
}

func TestHostileRepliesKillHelper(t *testing.T) {
	cases := map[string]func(h Header, shm []byte) []byte{
		"not a reply": func(h Header, shm []byte) []byte {
			return newMessage(Header{Op: OpDecode, Token: h.Token}).b
		},
		"frame outside channel": func(h Header, shm []byte) []byte {
			w := newReply(h, StatusOK, "")
			if h.Op == OpDecode {
				writeFrames(w, framesReply{Frames: []frameDesc{{Width: 4096, Height: 4096, Depth: 8, Offset: 0}}})
			}
			return w.b
		},
		"too many frames": func(h Header, shm []byte) []byte {
			w := newReply(h, StatusOK, "")
			if h.Op == OpDecode || h.Op == OpMore {
				writeFrames(w, framesReply{Frames: []frameDesc{{Width: 16, Height: 16, Depth: 8}}, More: true})
			}
			return w.b
		},
		"trailing bytes": func(h Header, shm []byte) []byte {
			w := newReply(h, StatusOK, "")
			if h.Op == OpDecode {
				writeFrames(w, framesReply{})
				w.u32(7)
			}
			return w.b
		},
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			var procs []*hostile
			e := newEnv(t, Options{Launch: func(size int) (Process, error) {
				p := newHostile(size, reply)
				procs = append(procs, p)
				return p, nil
			}})
			d, err := e.c.BackendAs("x", "fake").NewDecoder(hw.Capability{Codec: media.CodecH264, Accel: hw.AccelHardware},
				hw.DecoderConfig{Codec: media.CodecH264, Width: 64, Height: 64, BitDepth: 8})
			if err != nil {
				if name == "not a reply" {
					return // killed at open
				}
				t.Fatal(err)
			}
			_, err = d.Decode(&hw.AccessUnit{Data: []byte{0, 0, 0, 1, 0x65}, Key: true})
			if err == nil {
				t.Fatal("hostile reply accepted")
			}
			select {
			case <-procs[0].Done():
			case <-time.After(time.Second):
				t.Fatal("hostile helper not killed")
			}
			d.Close()
		})
	}
}

func TestUnknownTokenDropped(t *testing.T) {
	e := newEnv(t, Options{Launch: func(size int) (Process, error) {
		return newHostile(size, func(h Header, shm []byte) []byte {
			// A stray reply first (wrong token), then the real one.
			return newReply(Header{Token: h.Token + 1000}, StatusOK, "").b
		}), nil
	}, OpenTimeout: 300 * time.Millisecond})
	if _, err := e.c.Probe(); err == nil {
		t.Fatal("probe answered by a stray token")
	}
}

func TestFrame16RoundTrip(t *testing.T) {
	w, h := 6, 4
	src, err := hw.NewFrame16(w, h, 10, 5*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	for i := range src.Y16 {
		src.Y16[i] = uint16(i*37) & 1023
	}
	for i := range src.U16 {
		src.U16[i], src.V16[i] = uint16(1023-i), uint16(i*3)
	}
	ch := make([]byte, 4096)
	if !packFrame(ch[64:], src, 10) {
		t.Fatal("pack failed")
	}
	got, err := copyFrame(ch, frameDesc{Width: w, Height: h, Depth: 10, Offset: 64, PTS: src.PTS})
	if err != nil {
		t.Fatal(err)
	}
	for i := range src.Y16 {
		if got.Y16[i] != src.Y16[i] {
			t.Fatalf("Y16[%d] %d want %d", i, got.Y16[i], src.Y16[i])
		}
	}
	for i := range src.U16 {
		if got.U16[i] != src.U16[i] || got.V16[i] != src.V16[i] {
			t.Fatalf("chroma %d differs", i)
		}
	}
}

func TestProbeCapsAdjusted(t *testing.T) {
	e := newEnv(t, Options{})
	caps, err := e.c.BackendAs("y", "fake").Probe()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range caps {
		if !c.Encode && (c.Framing != hw.FramingAVCC || c.DecodeOrder) {
			t.Fatalf("decoder cap not adjusted: %+v", c)
		}
	}
	if _, err := e.c.BackendAs("z", "nope").Probe(); err == nil {
		t.Fatal("unknown backend probed")
	}
}

func TestZeroCopyFrames(t *testing.T) {
	// The arena holds 4 frames of 64x48 (one page each... rounded up);
	// 40 frames only arrive zero-copy if releases reach the helper.
	e := newEnv(t, Options{ArenaSize: 64 << 10}, true)
	samples, want := pcmStream(t, 64, 48, 40, 0)
	d := e.decoder(t)
	defer d.Close()
	shared := 0
	for i, s := range samples {
		fr, err := d.Decode(s)
		if err != nil {
			t.Fatal(err)
		}
		e.mu.Lock()
		shm := e.procs[len(e.procs)-1].Shm()
		e.mu.Unlock()
		for _, f := range fr {
			if !sameFrame(f, want[i]) {
				t.Fatalf("frame %d differs", i)
			}
			p := uintptr(unsafe.Pointer(&f.Y[0]))
			if base := uintptr(unsafe.Pointer(&shm[0])); p >= base && p < base+uintptr(len(shm)) {
				shared++
			}
			f.Release()
		}
	}
	if shared != len(samples) {
		t.Fatalf("%d of %d frames zero-copy", shared, len(samples))
	}
}

func TestArenaAllocator(t *testing.T) {
	a := newArena(make([]byte, 16*arenaAlign))
	var frees []func()
	for i := 0; i < 8; i++ {
		b, free, ok := a.Alloc(arenaAlign + 1)
		if !ok || len(b) != 2*arenaAlign {
			t.Fatalf("alloc %d: ok %v len %d", i, ok, len(b))
		}
		frees = append(frees, free)
	}
	if _, _, ok := a.Alloc(1); ok {
		t.Fatal("full arena allocated")
	}
	for i := 0; i < 8; i += 2 {
		frees[i]()
		frees[i]() // idempotent
	}
	if _, _, ok := a.Alloc(3 * arenaAlign); ok {
		t.Fatal("fragmented arena gave a 3-page block")
	}
	for i := 1; i < 8; i += 2 {
		frees[i]()
	}
	if a.inUse() != 0 || len(a.free) != 1 {
		t.Fatalf("in use %d, %d free spans", a.inUse(), len(a.free))
	}
}

func TestStreamConn(t *testing.T) {
	a, b := net.Pipe()
	ca, cb := StreamConn(a), StreamConn(b)
	go func() {
		ca.Send([]byte("hello"))
		ca.Send(make([]byte, MaxMessage))
		a.Write([]byte{0xff, 0xff, 0xff, 0x7f}) // oversized length
	}()
	buf := make([]byte, MaxMessage)
	if n, err := cb.Recv(buf); err != nil || string(buf[:n]) != "hello" {
		t.Fatalf("%q %v", buf[:n], err)
	}
	if n, err := cb.Recv(buf); err != nil || n != MaxMessage {
		t.Fatalf("%d %v", n, err)
	}
	if _, err := cb.Recv(buf); err == nil {
		t.Fatal("oversized message accepted")
	}
}

// TestEncodeReplyUnknownQP: backends report QP -1 when they don't know it
// (VA-API); the reply must carry it rather than read as hostile.
func TestEncodeReplyUnknownQP(t *testing.T) {
	w := &writer{}
	writeEncodeReply(w, encodeReply{Has: true, Len: 10, QP: -1, Width: 64, Height: 48})
	r := &reader{b: w.b}
	got := readEncodeReply(r, 1<<20)
	if r.done() != nil || got.QP != -1 || got.Len != 10 {
		t.Fatalf("got %+v, err %v", got, r.done())
	}
	w = &writer{}
	writeEncodeReply(w, encodeReply{Has: true, Len: 10, QP: -2})
	r = &reader{b: w.b}
	readEncodeReply(r, 1<<20)
	if r.done() == nil {
		t.Fatal("QP -2 accepted")
	}
}

// TestSlowFirstProbe: a helper that takes longer than hw.ProbeTimeout to
// start is still found by a decoder opened at once (hw.ProbeWaiter), as
// a WebRTC stream right after browser start needs.
func TestSlowFirstProbe(t *testing.T) {
	var e *testEnv
	e = newEnv(t, Options{Launch: func(size int) (Process, error) {
		time.Sleep(3 * hw.ProbeTimeout)
		p := LocalProcess(size, ServeOptions{AllowTest: true, Probe: fakeCaps})
		e.mu.Lock()
		e.procs = append(e.procs, p)
		e.mu.Unlock()
		return p, nil
	}})
	t0 := time.Now()
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{Backend: e.name})
	if err != nil {
		t.Fatalf("open after a slow helper start: %v (%v)", err, time.Since(t0))
	}
	d.Close()
}

// TestSampleKeepsInBandParamSets: a PPS redefined between the two fields
// of one access unit (JVT CVPA1_TOSHIBA_B) must reach the helper in place,
// not moved to the front; stored sets are prepended only after a reopen.
func TestSampleKeepsInBandParamSets(t *testing.T) {
	sps := []byte{0x67, 1}
	ppsA, ppsB := []byte{0x68, 0xaa}, []byte{0x68, 0xbb}
	f1, f2 := []byte{0x65, 1}, []byte{0x65, 2}
	au := &hw.AccessUnit{Key: true, ParamSets: [][]byte{sps, ppsB}, H264: &h264.AccessUnit{NALs: []h264.NAL{
		{Type: h264.NALSPS, Data: sps}, {Type: h264.NALPPS, Data: ppsA}, {Type: h264.NALSliceIDR, Data: f1},
		{Type: h264.NALPPS, Data: ppsB}, {Type: h264.NALSliceIDR, Data: f2}}}}
	annexB := func(nals ...[]byte) []byte {
		var b []byte
		for _, n := range nals {
			b = h264.AppendAnnexB(b, n)
		}
		return b
	}
	d := &remoteDecoder{open: openDecoder{Codec: media.CodecH264}}
	if got, want := d.sample(au), annexB(sps, ppsA, f1, ppsB, f2); !bytes.Equal(got, want) {
		t.Fatalf("in-band sets moved:\n got %x\nwant %x", got, want)
	}
	// After a reopen, the stored sets go in front of the next key frame
	// (the in-band ones still follow in place).
	d.resend = true
	if got, want := d.sample(au), annexB(sps, ppsB, sps, ppsA, f1, ppsB, f2); !bytes.Equal(got, want) {
		t.Fatalf("after reopen:\n got %x\nwant %x", got, want)
	}
	// Out-of-band sets (no in-band copy) are prepended.
	oob := &hw.AccessUnit{Key: true, ParamSets: [][]byte{sps, ppsA}, H264: &h264.AccessUnit{NALs: []h264.NAL{
		{Type: h264.NALSliceIDR, Data: f1}}}}
	if got, want := d.sample(oob), annexB(sps, ppsA, f1); !bytes.Equal(got, want) {
		t.Fatalf("out of band:\n got %x\nwant %x", got, want)
	}
}

// Helper protocol and internal failures stay ErrUnsupported for callers,
// are logged (errFault) and retried (hw.ErrTransient); restarts, a busy
// helper and a lost helper are transient too.
func TestErrorClasses(t *testing.T) {
	for _, s := range []Status{StatusProtocol, StatusInternal} {
		err := errFor(s, "decode")
		if !errors.Is(err, video.ErrUnsupported) || !errors.Is(err, hw.ErrTransient) || !errors.Is(err, errFault) {
			t.Errorf("status %d: %v", s, err)
		}
	}
	if err := errFor(StatusUnsupported, "no"); errors.Is(err, hw.ErrTransient) || errors.Is(err, errFault) {
		t.Errorf("unsupported: %v", err)
	}
	for _, err := range []error{ErrBackoff, errBusy, ErrLost} {
		if !errors.Is(err, hw.ErrTransient) || errors.Is(err, errFault) {
			t.Errorf("%v: not transient", err)
		}
	}
	if !errors.Is(ErrLost, video.ErrCorrupt) || !errors.Is(ErrBackoff, video.ErrUnsupported) || errors.Is(ErrDisabled, hw.ErrTransient) {
		t.Error("error classes changed")
	}
	if !errors.Is(fmt.Errorf("x: %w", ErrLost), ErrLost) {
		t.Error("wrapped ErrLost not recognised")
	}
}
