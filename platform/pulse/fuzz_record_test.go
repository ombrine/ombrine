package pulse

import (
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/ptypes"
)

// FuzzPulseRecordReplies feeds hostile server output to the capture code.
//
// mode&3 == 0: data is one reply tagstruct, parsed as server info, a
// source list and a sink list (protocol version from mode>>2) and as a
// subscription event; the device list built from it must respect the
// limits.
//
// Otherwise a record stream is opened (1: default microphone, 2: a named
// source, 3: loopback; mode&4 Voice, mode&8 stereo) against a scripted
// server: data is a sequence of segments (2-byte big-endian length +
// raw bytes: replies, memblocks, events, garbage) and the server writes
// the next segment after each request it receives, then hangs up. Open,
// Read, Position, Latency and Close must never panic or hang, samples
// stay in [-1, 1], and buffering stays bounded.
func FuzzPulseRecordReplies(f *testing.F) {
	var w tsWriter
	parseSeedServer := func() []byte {
		w = tsWriter{}
		w.str("pulseaudio")
		w.str("17.0")
		w.strNull()
		w.str("h")
		w.sampleSpec(3, 2, 44100)
		w.str("sink0")
		w.str("mic0")
		w.u32(1)
		return w.b
	}
	f.Add(byte(6<<2), parseSeedServer())
	for _, ver := range []uint32{13, 16, 22, 32} {
		w = tsWriter{}
		for _, d := range []fkDev{
			{index: 0, name: "mic0", desc: "Mic", monitor: invalidIndex, card: 0, bus: "pci-1", rate: 48000, channels: 2},
			{index: 1, name: "sink0.monitor", monitor: 0, card: 0, rate: 48000, channels: 2},
		} {
			writeDev(&w, d, ver, false)
		}
		vi := map[uint32]byte{13: 0, 16: 2, 22: 4, 32: 6}[ver]
		f.Add(vi<<2, w.b)
	}
	w = tsWriter{}
	w.u32(subFacilitySrc | subTypeNew)
	w.u32(3)
	f.Add(byte(0), w.b)

	for _, mode := range []byte{1 | 8, 2, 3 | 8, 1 | 4} {
		f.Add(mode, recordScript(mode))
	}

	r0, w0, t0 := replyTimeout, writeTimeout, recordTimingInterval
	replyTimeout, writeTimeout, recordTimingInterval = 100*time.Millisecond, 200*time.Millisecond, time.Millisecond
	defer func() { replyTimeout, writeTimeout, recordTimingInterval = r0, w0, t0 }()

	f.Fuzz(func(t *testing.T, mode byte, data []byte) {
		fuzzcheck.Run(t, func() {
			if mode&3 == 0 {
				fuzzParse(t, mode, data)
				return
			}
			fuzzRecord(t, mode, data)
		}, mode, data)
	})
}

var fuzzVersions = []uint32{13, 15, 16, 21, 22, 24, 32, 34, 35}

func fuzzParse(t *testing.T, mode byte, data []byte) {
	ver := fuzzVersions[int(mode>>2)%len(fuzzVersions)]
	si, _ := parseServerInfo(&tsReader{b: data})
	sources, _ := parseDeviceList(&tsReader{b: data}, ver, false)
	sinks, _ := parseDeviceList(&tsReader{b: data}, ver, true)
	if len(sources) > maxListEntries || len(sinks) > maxListEntries {
		t.Fatalf("%d/%d entries", len(sources), len(sinks))
	}
	if len(sources) > 0 {
		si.defaultSource = sources[len(sources)-1].name
	}
	devs := buildDevices(si, sources, sinks)
	count := map[ptypes.DeviceKind]int{}
	for i, d := range devs {
		count[d.Kind]++
		if len(d.Label) > ptypes.MaxDeviceLabel || !strings.HasPrefix(d.ID, devicePrefix) || len(d.ID) > len(devicePrefix)+maxDeviceName {
			t.Fatalf("bad device %+v", d)
		}
		if d.Default && i > 0 && devs[i-1].Kind == d.Kind {
			t.Fatalf("default not first: %+v", devs)
		}
	}
	for k, n := range count {
		if n > ptypes.MaxCaptureDevices {
			t.Fatalf("%d devices of kind %v", n, k)
		}
	}
	wr := &watchRun{kick: make(chan struct{}, 1)}
	wr.event(cmdSubscribeEvent, &tsReader{b: data})
}

func fuzzRecord(t *testing.T, mode byte, data []byte) {
	cfg := ptypes.AudioCaptureConfig{SampleRate: 48000, Channels: 1, Voice: mode&4 != 0}
	if mode&8 != 0 {
		cfg.Channels = 2
	}
	switch mode & 3 {
	case 2:
		cfg.DeviceID = "pulse:mic0"
	case 3:
		cfg.Loopback = true
	}
	cfg, _ = ptypes.NormalizeAudioCaptureConfig(cfg)

	cli, srv := net.Pipe()
	defer cli.Close()
	go scriptServer(srv, data)
	c, err := newConn(cli, "fuzz")
	if err != nil {
		return
	}
	s, err := newRecord(c, cfg)
	if err != nil {
		c.close(err)
		return
	}
	read := make(chan struct{})
	go func() {
		defer close(read)
		buf := make([]float32, 64*cfg.Channels)
		for {
			if _, err := s.Read(buf); err != nil {
				return
			}
			for _, v := range buf {
				if !(v >= -1 && v <= 1) {
					t.Errorf("sample %v out of range", v)
					return
				}
			}
		}
	}()
	select {
	case <-s.Done():
	case <-time.After(300 * time.Millisecond):
	}
	s.Position()
	if l := s.Latency(); l < 0 || l > 2*ptypes.MaxAudioCaptureBuffer+maxArrivalGap {
		t.Errorf("latency %v", l)
	}
	s.Processing()
	s.mu.Lock()
	if s.n > len(s.ring) || len(s.ring) > 4*cfg.Channels*cfg.SampleRate || len(s.carry) >= s.fb {
		t.Errorf("buffer %d/%d carry %d", s.n, len(s.ring), len(s.carry))
	}
	s.mu.Unlock()
	s.Close()
	select {
	case <-read:
	case <-time.After(2 * time.Second):
		t.Fatal("Read did not return after Close")
	}
}

// scriptServer answers each client request with the next segment of
// data, then hangs up. When the client stays silent (it is waiting for a
// reply the segment did not contain) the next segment follows after a
// short pause, so mutated scripts do not wait for reply timeouts.
func scriptServer(srv net.Conn, data []byte) {
	defer srv.Close()
	var hdr [descriptorSize]byte
	for len(data) >= 2 {
		srv.SetReadDeadline(time.Now().Add(2 * time.Millisecond))
		if _, err := io.ReadFull(srv, hdr[:]); err == nil {
			// The client writes each packet in one Write: the payload is
			// already pending.
			srv.SetReadDeadline(time.Now().Add(time.Second))
			n := binary.BigEndian.Uint32(hdr[0:])
			if _, err := io.CopyN(io.Discard, srv, int64(n)); err != nil {
				return
			}
		} else if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
			return
		}
		l := int(binary.BigEndian.Uint16(data))
		data = data[2:]
		l = min(l, len(data))
		srv.SetWriteDeadline(time.Now().Add(time.Second))
		if _, err := srv.Write(data[:l]); err != nil {
			return
		}
		data = data[l:]
	}
}

// recordScript builds a valid conversation for a fuzz mode: handshake,
// lookups, CREATE reply with audio and events, source check, latency
// replies, then a kill.
func recordScript(mode byte) []byte {
	ch := uint8(1)
	if mode&8 != 0 {
		ch = 2
	}
	var out []byte
	tag := uint32(0)
	seg := func(pkts ...[]byte) {
		var b []byte
		for _, p := range pkts {
			b = append(b, p...)
		}
		out = binary.BigEndian.AppendUint16(out, uint16(len(b)))
		out = append(out, b...)
	}
	rep := func(body func(*tsWriter)) []byte {
		var w tsWriter
		w.u32(cmdReply)
		w.u32(tag)
		tag++
		body(&w)
		return packet(channelControl, w.b)
	}
	ev := func(cmd uint32, body func(*tsWriter)) []byte {
		var w tsWriter
		w.u32(cmd)
		w.u32(invalidIndex)
		body(&w)
		return packet(channelControl, w.b)
	}
	mic := fkDev{index: 0, name: "mic0", desc: "Mic", monitor: invalidIndex, card: 0, rate: 48000, channels: 2}
	mon := fkDev{index: 1, name: "sink0.monitor", monitor: 0, card: 0, rate: 48000, channels: 2}
	sink := fkDev{index: 0, name: "sink0", monitor: 1, monitorName: "sink0.monitor", card: 0, rate: 48000, channels: 2}
	src := mic
	seg(rep(func(w *tsWriter) { w.u32(32) }))
	seg(rep(func(w *tsWriter) { w.u32(5) }))
	switch mode & 3 {
	case 2:
		seg(rep(func(w *tsWriter) { writeDev(w, mic, 32, false) }))
	case 3:
		src = mon
		seg(rep(func(w *tsWriter) {
			w.str("pw")
			w.str("1")
			w.str("u")
			w.str("h")
			w.sampleSpec(3, 2, 48000)
			w.str("sink0")
			w.str("mic0")
			w.u32(0)
		}))
		seg(rep(func(w *tsWriter) { writeDev(w, sink, 32, true) }))
	}
	audio := make([]byte, 480*4*int(ch))
	for i := range audio {
		audio[i] = byte(i * 7)
	}
	var mb []byte
	mb = binary.BigEndian.AppendUint32(mb, uint32(len(audio)))
	mb = binary.BigEndian.AppendUint32(mb, 4)
	mb = append(mb, make([]byte, 12)...)
	mb = append(mb, audio...)
	seg(rep(func(w *tsWriter) {
		w.u32(4)
		w.u32(11)
		w.u32(192000)
		w.u32(1920)
		w.sampleSpec(sampleFloat32LE, ch, 48000)
		if ch == 1 {
			w.channelMap([]uint8{0})
		} else {
			w.channelMap([]uint8{1, 2})
		}
		w.u32(src.index)
		w.str(src.name)
		w.boolean(false)
		usecTag(w, 10000)
	}), mb, ev(cmdRecordStreamSuspended, func(w *tsWriter) { w.u32(4); w.boolean(true) }), mb[:30])
	// The second half of the split memblock comes before the next reply.
	seg(mb[30:], rep(func(w *tsWriter) { writeDev(w, src, 32, false) }), mb)
	for i := 0; i < 3; i++ {
		seg(rep(func(w *tsWriter) {
			usecTag(w, 0)
			usecTag(w, 3000)
			w.boolean(true)
			w.timeval(1, 2)
			w.timeval(1, 2)
			s64Tag(w, 100)
			s64Tag(w, 50)
		}), mb)
	}
	seg(ev(cmdRecordStreamMoved, func(w *tsWriter) { w.u32(4); w.u32(src.index); w.str(src.name); w.boolean(false) }),
		ev(cmdRecordStreamKilled, func(w *tsWriter) { w.u32(4) }))
	return out
}

// The scripted seeds must be valid conversations, or the fuzzer starts
// from nothing.
func TestRecordScriptSeeds(t *testing.T) {
	r0, t0 := replyTimeout, recordTimingInterval
	replyTimeout, recordTimingInterval = time.Second, time.Millisecond
	defer func() { replyTimeout, recordTimingInterval = r0, t0 }()
	for _, mode := range []byte{1 | 8, 2, 3 | 8, 1 | 4} {
		cfg := ptypes.AudioCaptureConfig{SampleRate: 48000, Channels: 1, Voice: mode&4 != 0}
		if mode&8 != 0 {
			cfg.Channels = 2
		}
		switch mode & 3 {
		case 2:
			cfg.DeviceID = "pulse:mic0"
		case 3:
			cfg.Loopback = true
		}
		cfg, _ = ptypes.NormalizeAudioCaptureConfig(cfg)
		cli, srv := net.Pipe()
		go scriptServer(srv, recordScript(mode))
		c, err := newConn(cli, "seed")
		if err != nil {
			t.Fatalf("mode %d: %v", mode, err)
		}
		s, err := newRecord(c, cfg)
		if err != nil {
			t.Fatalf("mode %d: %v", mode, err)
		}
		if _, err := s.Read(make([]float32, 480*cfg.Channels)); err != nil {
			t.Errorf("mode %d: read: %v", mode, err)
		}
		<-s.Done()
		if !errorsIs(s.Err(), ptypes.ErrDeviceLost) {
			t.Errorf("mode %d: end %v", mode, s.Err())
		}
		s.Close()
	}
}
