package pulse

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// fakeServer speaks enough of the PulseAudio native protocol to host one
// playback stream, consuming audio in real time. Hostile behaviours are
// switched on with the mode fields.
type fakeServer struct {
	t       *testing.T
	ln      net.Listener
	version uint32

	// Hostile / unusual behaviours.
	noAuthReply   bool   // never answer AUTH
	createError   bool   // answer CREATE with an ERROR
	createTrunc   bool   // answer CREATE with a truncated tagstruct
	stopReading   bool   // stop reading the socket after the stream exists
	neverDrain    bool   // never answer DRAIN
	requestFlood  bool   // send REQUEST 0xFFFFFFFF after creation
	absurdLatency bool   // latency replies with huge/negative values
	sinkUsec      uint64 // custom sink latency in microseconds (0 = 10000)
	afterCreate   []byte // raw bytes written after the CREATE reply

	mu         sync.Mutex
	nc         net.Conn
	cookie     []byte
	created    bool
	corked     bool
	started    bool
	draining   []uint32 // drain tags waiting
	queue      int64
	readIndex  int64
	writeIndex int64
	outstand   int64
	tlength    int64
	prebuf     int64
	minreq     int64
	frameBytes int
	rate       float64 // bytes per second
	gotAudio   bytes.Buffer
	cmds       []uint32
	closed     chan struct{}
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "native")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	t.Setenv("PULSE_SERVER", "unix:"+sock)
	t.Setenv("PULSE_COOKIE", filepath.Join(dir, "no-cookie"))
	f := &fakeServer{t: t, ln: ln, version: 35, closed: make(chan struct{})}
	t.Cleanup(func() {
		ln.Close()
		f.mu.Lock()
		if f.nc != nil {
			f.nc.Close()
		}
		f.mu.Unlock()
	})
	return f
}

func (f *fakeServer) serve() {
	go func() {
		nc, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.nc = nc
		f.mu.Unlock()
		f.loop(nc)
		close(f.closed)
	}()
}

func (f *fakeServer) writeRaw(b []byte) {
	f.mu.Lock()
	nc := f.nc
	f.mu.Unlock()
	if nc != nil {
		nc.Write(b)
	}
}

func packet(channel uint32, payload []byte) []byte {
	var b []byte
	b = binary.BigEndian.AppendUint32(b, uint32(len(payload)))
	b = binary.BigEndian.AppendUint32(b, channel)
	b = append(b, make([]byte, 12)...)
	return append(b, payload...)
}

func (f *fakeServer) send(cmd, tag uint32, body func(*tsWriter)) {
	var w tsWriter
	w.u32(cmd)
	w.u32(tag)
	if body != nil {
		body(&w)
	}
	f.writeRaw(packet(channelControl, w.b))
}

func (f *fakeServer) loop(nc net.Conn) {
	var hdr [descriptorSize]byte
	for {
		f.mu.Lock()
		stop := f.stopReading && f.created
		f.mu.Unlock()
		if stop {
			<-f.closed
			return
		}
		nc.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		if _, err := io.ReadFull(nc, hdr[:1]); err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return
		}
		nc.SetReadDeadline(time.Time{})
		if _, err := io.ReadFull(nc, hdr[1:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(hdr[0:])
		ch := binary.BigEndian.Uint32(hdr[4:])
		if n > 1<<20 {
			f.t.Errorf("client sent %d-byte packet", n)
			return
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(nc, p); err != nil {
			return
		}
		if ch != channelControl {
			f.mu.Lock()
			if f.frameBytes > 0 && int(n)%f.frameBytes != 0 {
				f.t.Errorf("memblock of %d bytes is not frame aligned", n)
			}
			f.gotAudio.Write(p)
			f.queue += int64(n)
			f.writeIndex += int64(n)
			f.outstand -= int64(n)
			if f.outstand < 0 && !f.requestFlood {
				f.t.Errorf("client wrote %d bytes more than requested", -f.outstand)
			}
			f.mu.Unlock()
			continue
		}
		f.handle(p)
	}
}

func (f *fakeServer) handle(p []byte) {
	r := tsReader{b: p}
	cmd := r.u32()
	tag := r.u32()
	if r.err != nil {
		f.t.Errorf("bad command header")
		return
	}
	f.mu.Lock()
	f.cmds = append(f.cmds, cmd)
	f.mu.Unlock()
	switch cmd {
	case cmdAuth:
		v := r.u32()
		f.cookie = r.arbitrary()
		if r.err != nil || len(r.b) != 0 || v&versionMask != protocolVersion || len(f.cookie) != cookieLength {
			f.t.Errorf("bad AUTH: v=%x cookie=%d err=%v rest=%d", v, len(f.cookie), r.err, len(r.b))
		}
		if f.noAuthReply {
			return
		}
		f.send(cmdReply, tag, func(w *tsWriter) { w.u32(f.version) })
	case cmdSetClientName:
		r.proplist()
		if r.err != nil || len(r.b) != 0 {
			f.t.Errorf("bad SET_CLIENT_NAME")
		}
		f.send(cmdReply, tag, func(w *tsWriter) { w.u32(7) })
	case cmdCreatePlaybackStream:
		f.create(tag, &r)
	case cmdGetPlaybackLatency:
		ch := r.u32()
		r.timeval()
		if r.err != nil || len(r.b) != 0 || ch != 3 {
			f.t.Errorf("bad GET_PLAYBACK_LATENCY")
		}
		f.mu.Lock()
		ri, wi, playing := f.readIndex, f.writeIndex, f.started && !f.corked
		f.mu.Unlock()
		sinkUsec := f.sinkUsec
		if sinkUsec == 0 {
			sinkUsec = 10000
		}
		if f.absurdLatency {
			sinkUsec, ri, wi = 1<<62, -1<<40, 1<<62
		}
		f.send(cmdReply, tag, func(w *tsWriter) {
			w.b = append(w.b, tagUsec)
			w.b = binary.BigEndian.AppendUint64(w.b, sinkUsec)
			w.b = append(w.b, tagUsec)
			w.b = binary.BigEndian.AppendUint64(w.b, 0)
			w.boolean(playing)
			w.timeval(0, 0)
			w.timeval(0, 0)
			w.b = append(w.b, tagS64)
			w.b = binary.BigEndian.AppendUint64(w.b, uint64(wi))
			w.b = append(w.b, tagS64)
			w.b = binary.BigEndian.AppendUint64(w.b, uint64(ri))
		})
	case cmdCorkPlaybackStream:
		r.u32()
		on := r.boolean()
		f.mu.Lock()
		f.corked = on
		f.mu.Unlock()
		f.send(cmdReply, tag, nil)
	case cmdFlushPlaybackStream:
		r.u32()
		f.mu.Lock()
		f.writeIndex = f.readIndex
		f.queue = 0
		f.started = false
		f.mu.Unlock()
		f.send(cmdReply, tag, nil)
	case cmdDrainPlaybackStream:
		r.u32()
		if f.neverDrain {
			return
		}
		f.mu.Lock()
		f.draining = append(f.draining, tag)
		f.mu.Unlock()
	case cmdDeletePlaybackStream:
		f.send(cmdReply, tag, nil)
	default:
		f.send(cmdError, tag, func(w *tsWriter) { w.u32(19) }) // PA_ERR_NOTIMPLEMENTED
	}
}

// create parses CREATE_PLAYBACK_STREAM exactly as protocol-native.c does
// for the negotiated version and replies.
func (f *fakeServer) create(tag uint32, r *tsReader) {
	format, channels, rate := r.sampleSpec()
	cmap := r.channelMap()
	r.u32()
	r.str()
	maxlength := r.u32()
	r.boolean()
	tlength := r.u32()
	prebuf := r.u32()
	minreq := r.u32()
	r.u32()
	r.cvolume()
	for i := 0; i < 7+2; i++ {
		r.boolean()
	}
	r.proplist()
	ver := min(f.version, protocolVersion)
	nb := 0
	if ver >= 14 {
		nb += 2
	}
	if ver >= 15 {
		nb += 3
	}
	if ver >= 17 {
		nb++
	}
	if ver >= 18 {
		nb++
	}
	for i := 0; i < nb; i++ {
		r.boolean()
	}
	if ver >= 21 {
		if n := r.u8(); n != 0 {
			f.t.Errorf("unexpected formats")
		}
	}
	if r.err != nil || len(r.b) != 0 {
		f.t.Errorf("bad CREATE_PLAYBACK_STREAM: err=%v rest=%d", r.err, len(r.b))
		return
	}
	if format != sampleFloat32LE || int(channels) != len(cmap) || rate == 0 {
		f.t.Errorf("bad sample spec %d/%d/%d map %v", format, channels, rate, cmap)
	}
	if f.createError {
		f.send(cmdError, tag, func(w *tsWriter) { w.u32(3) })
		return
	}
	if f.createTrunc {
		f.send(cmdReply, tag, func(w *tsWriter) { w.u32(3); w.u32(1) })
		return
	}
	fb := int64(4 * int(channels))
	f.mu.Lock()
	f.frameBytes = int(fb)
	f.tlength = int64(tlength)
	f.minreq = int64(minreq)
	f.prebuf = int64(tlength) - int64(minreq) + fb
	if prebuf != invalidIndex {
		f.prebuf = int64(prebuf)
	}
	f.rate = float64(fb) * float64(rate)
	f.outstand = f.tlength
	f.created = true
	f.mu.Unlock()
	f.send(cmdReply, tag, func(w *tsWriter) {
		w.u32(3) // stream channel
		w.u32(9) // sink input
		w.u32(uint32(tlength))
		w.u32(maxlength)
		w.u32(tlength)
		w.u32(uint32(f.prebuf))
		w.u32(minreq)
		w.sampleSpec(format, channels, rate)
		w.channelMap(cmap)
		w.u32(0)
		w.str("fake")
		w.boolean(false)
		w.b = append(w.b, tagUsec)
		w.b = binary.BigEndian.AppendUint64(w.b, 10000)
		if ver >= 21 {
			w.b = append(w.b, tagFormatInfo)
			w.u8(1)
			w.proplist()
		}
	})
	if f.requestFlood {
		for i := 0; i < 10; i++ {
			f.send(cmdRequest, 0xFFFFFFFF, func(w *tsWriter) { w.u32(3); w.u32(0xFFFFFFFF) })
		}
	}
	if f.afterCreate != nil {
		f.writeRaw(f.afterCreate)
	}
	go f.play()
}

// play consumes audio in real time and sends REQUESTs.
func (f *fakeServer) play() {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	last := time.Now()
	for {
		select {
		case <-f.closed:
			return
		case now := <-tick.C:
			dt := now.Sub(last)
			last = now
			f.mu.Lock()
			if !f.corked {
				if !f.started && (f.queue >= f.prebuf || len(f.draining) > 0) && f.queue > 0 {
					f.started = true
				}
				if f.started {
					n := min(f.queue, int64(dt.Seconds()*f.rate))
					n -= n % 4
					f.queue -= n
					f.readIndex += n
					if f.queue == 0 {
						f.started = false
					}
				}
			}
			var drained []uint32
			if f.queue == 0 && len(f.draining) > 0 {
				drained, f.draining = f.draining, nil
			}
			var req int64
			if missing := f.tlength - f.queue - max(f.outstand, 0); missing >= f.minreq && !f.requestFlood {
				req = missing
				f.outstand += missing
			}
			f.mu.Unlock()
			for _, tag := range drained {
				f.send(cmdReply, tag, nil)
			}
			if req > 0 {
				f.send(cmdRequest, 0xFFFFFFFF, func(w *tsWriter) { w.u32(3); w.u32(uint32(req)) })
			}
		}
	}
}

func shortTimeouts(t *testing.T) {
	r, w := replyTimeout, writeTimeout
	replyTimeout, writeTimeout = 300*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { replyTimeout, writeTimeout = r, w })
}

var testCfg = ptypes.AudioConfig{SampleRate: 48000, Channels: 2, Name: "test", TargetLatency: 40 * time.Millisecond}

func TestFakeServerPlayback(t *testing.T) {
	for _, ver := range []uint32{13, 20, 35} {
		f := newFakeServer(t)
		f.version = ver
		f.serve()
		s, err := Open(testCfg)
		if err != nil {
			t.Fatalf("v%d: %v", ver, err)
		}
		const frames = 48000 / 5 // 200 ms
		buf := make([]float32, 2*frames)
		for i := range buf {
			buf[i] = float32(i%100) / 100
		}
		start := time.Now()
		if n, err := s.Write(buf); err != nil || n != len(buf) {
			t.Fatalf("write: %d %v", n, err)
		}
		if err := s.Drain(); err != nil {
			t.Fatal(err)
		}
		el := time.Since(start)
		if el < 150*time.Millisecond || el > 2*time.Second {
			t.Errorf("v%d: 200 ms of audio took %v", ver, el)
		}
		time.Sleep(3 * timingInterval / 2)
		pos, _ := s.Position()
		if pos < frames*8/10 || pos > frames {
			t.Errorf("v%d: position %d after draining %d frames", ver, pos, frames)
		}
		s.Close()
		f.mu.Lock()
		got := f.gotAudio.Bytes()
		if len(got) != 8*frames {
			t.Errorf("v%d: server got %d bytes", ver, len(got))
		} else if v := binary.LittleEndian.Uint32(got[4*37:]); v != 0x3ebd70a4 { // float32(0.37)
			t.Errorf("v%d: sample 37 = %#x", ver, v)
		}
		f.mu.Unlock()
		select {
		case <-s.Done():
		default:
			t.Error("Done not closed after Close")
		}
		if s.Err() != ptypes.ErrAudioClosed {
			t.Errorf("Err after close = %v", s.Err())
		}
	}
}

func TestFakeServerPauseFlush(t *testing.T) {
	f := newFakeServer(t)
	f.serve()
	s, err := Open(testCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	buf := make([]float32, 2*480)
	for i := 0; i < 20; i++ {
		s.Write(buf)
	}
	if err := s.Pause(); err != nil {
		t.Fatal(err)
	}
	p0, _ := s.Position()
	time.Sleep(150 * time.Millisecond)
	p1, _ := s.Position()
	if p1 != p0 {
		t.Errorf("position moved while paused: %d -> %d", p0, p1)
	}
	if w := s.Writable(); w < 0 {
		t.Errorf("writable %d", w)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if l := s.Latency(); l != 0 {
		t.Errorf("latency after flush = %v", l)
	}
	if err := s.Resume(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := s.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Drain(); err != nil {
		t.Fatal(err)
	}
	p2, _ := s.Position()
	if p2 < p1 {
		t.Errorf("position went backwards: %d -> %d", p1, p2)
	}
}

// expectLost waits for the stream to die with ErrAudioLost.
func expectLost(t *testing.T, s *Stream, what string) {
	t.Helper()
	buf := make([]float32, 2*480)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-s.Done():
			if !errors.Is(s.Err(), ptypes.ErrAudioLost) {
				t.Errorf("%s: Err = %v, want ErrAudioLost", what, s.Err())
			}
			if _, err := s.Write(buf); err == nil {
				t.Errorf("%s: write after loss succeeded", what)
			}
			return
		default:
		}
		done := make(chan struct{})
		go func() { s.Write(buf); close(done) }()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}
	t.Fatalf("%s: stream not lost", what)
}

func TestHostileServers(t *testing.T) {
	shortTimeouts(t)
	openFails := map[string]func(*fakeServer){
		"no auth reply": func(f *fakeServer) { f.noAuthReply = true },
		"old version":   func(f *fakeServer) { f.version = 12 },
		"create error":  func(f *fakeServer) { f.createError = true },
		"create trunc":  func(f *fakeServer) { f.createTrunc = true },
	}
	for name, setup := range openFails {
		f := newFakeServer(t)
		setup(f)
		f.serve()
		start := time.Now()
		s, err := Open(testCfg)
		if err == nil {
			s.Close()
			t.Errorf("%s: Open succeeded", name)
			continue
		}
		if !errors.Is(err, ptypes.ErrNoAudio) {
			t.Errorf("%s: error %v does not wrap ErrNoAudio", name, err)
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Errorf("%s: Open took %v", name, el)
		}
	}

	lost := map[string]func(*fakeServer){
		"huge control packet": func(f *fakeServer) {
			f.afterCreate = packet(channelControl, nil)[:0]
			f.afterCreate = hugeHeader(channelControl)
		},
		"huge memblock": func(f *fakeServer) { f.afterCreate = hugeHeader(5) },
		"killed": func(f *fakeServer) {
			var w tsWriter
			w.u32(cmdPlaybackStreamKilled)
			w.u32(invalidIndex)
			w.u32(3)
			f.afterCreate = packet(channelControl, w.b)
		},
		"garbage header": func(f *fakeServer) {
			f.afterCreate = packet(channelControl, []byte{1, 2, 3})
		},
		"stops reading": func(f *fakeServer) { f.stopReading = true },
	}
	for name, setup := range lost {
		f := newFakeServer(t)
		setup(f)
		f.serve()
		s, err := Open(testCfg)
		if err != nil {
			t.Errorf("%s: Open: %v", name, err)
			continue
		}
		expectLost(t, s, name)
		s.Close()
	}

	// Server disappears mid-stream.
	f := newFakeServer(t)
	f.serve()
	s, err := Open(testCfg)
	if err != nil {
		t.Fatal(err)
	}
	s.Write(make([]float32, 2*480))
	f.mu.Lock()
	f.nc.Close()
	f.mu.Unlock()
	expectLost(t, s, "disconnect")
	s.Close()

	// Drain that never completes times out instead of hanging.
	f = newFakeServer(t)
	f.neverDrain = true
	f.serve()
	s, err = Open(testCfg)
	if err != nil {
		t.Fatal(err)
	}
	s.Write(make([]float32, 2*480))
	start := time.Now()
	if err := s.Drain(); err == nil {
		t.Error("never-completing drain returned nil")
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Errorf("drain took %v", el)
	}
	s.Close()
}

func hugeHeader(channel uint32) []byte {
	var b []byte
	b = binary.BigEndian.AppendUint32(b, 0xFFFFFFF0)
	b = binary.BigEndian.AppendUint32(b, channel)
	return append(b, make([]byte, 12)...)
}

// A request flood and absurd timing values must not break accounting.
func TestHostileAccounting(t *testing.T) {
	f := newFakeServer(t)
	f.requestFlood = true
	f.absurdLatency = true
	f.serve()
	s, err := Open(testCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	time.Sleep(50 * time.Millisecond)
	if w := s.Writable(); w <= 0 || int64(w) > maxRequested/8 {
		t.Errorf("writable %d", w)
	}
	buf := make([]float32, 2*4800)
	for i := 0; i < 5; i++ {
		if _, err := s.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(2 * timingInterval)
	pos, _ := s.Position()
	if pos < 0 || pos > 5*4800 {
		t.Errorf("position %d out of range", pos)
	}
	if l := s.Latency(); l < 0 || l > time.Hour {
		t.Errorf("latency %v", l)
	}
}

// FuzzServerBytes feeds arbitrary server output to the client: the
// handshake, stream creation, the read loop and the dispatcher must fail
// cleanly, never panic or hang.
func FuzzServerBytes(f *testing.F) {
	// Seed: a valid handshake + create reply + a REQUEST.
	var seed []byte
	rep := func(tag uint32, body func(*tsWriter)) {
		var w tsWriter
		w.u32(cmdReply)
		w.u32(tag)
		body(&w)
		seed = append(seed, packet(channelControl, w.b)...)
	}
	rep(0, func(w *tsWriter) { w.u32(35) })
	rep(1, func(w *tsWriter) { w.u32(1) })
	rep(2, func(w *tsWriter) {
		w.u32(3)
		w.u32(9)
		w.u32(4096)
		w.u32(8192)
		w.u32(4096)
		w.u32(2048)
		w.u32(1024)
		w.sampleSpec(5, 2, 48000)
		w.channelMap([]uint8{1, 2})
		w.u32(0)
		w.str("x")
		w.boolean(false)
		w.b = append(w.b, tagUsec, 0, 0, 0, 0, 0, 0, 0x27, 0x10)
	})
	var w tsWriter
	w.u32(cmdRequest)
	w.u32(invalidIndex)
	w.u32(3)
	w.u32(4096)
	seed = append(seed, packet(channelControl, w.b)...)
	f.Add(seed)
	f.Add(seed[:40])
	f.Add(append(append([]byte(nil), seed...), hugeHeader(3)...))

	r0, w0 := replyTimeout, writeTimeout
	replyTimeout, writeTimeout = 200*time.Millisecond, 200*time.Millisecond
	defer func() { replyTimeout, writeTimeout = r0, w0 }()

	f.Fuzz(func(t *testing.T, data []byte) {
		cli, srv := net.Pipe()
		go io.Copy(io.Discard, srv)
		go func() {
			srv.Write(data)
			srv.Close()
		}()
		c, err := newConn(cli, "fuzz")
		if err != nil {
			cli.Close()
			return
		}
		s, err := newStream(c, testCfg)
		if err != nil {
			c.close(err)
			return
		}
		done := make(chan struct{})
		go func() {
			s.Write(make([]float32, 64))
			close(done)
		}()
		s.Position()
		s.Latency()
		s.Writable()
		s.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Write did not return after Close")
		}
	})
}
