package pulse

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// recFake is an in-process PulseAudio server for capture: several
// connections, server info, source/sink introspection, record streams fed
// by the test (memblocks are pushed explicitly, so tests are exact and
// need no sleeps), stream events and subscription events. It parses
// every request as protocol-native.c does for the negotiated version and
// fails the test on malformed ones.
type recFake struct {
	t       *testing.T
	sock    string
	version uint32

	mu                 sync.Mutex
	ln                 net.Listener
	conns              map[*fkConn]bool
	sources, sinks     []fkDev
	defSink, defSource string

	// Knobs.
	replyFormat uint8   // sample format in the CREATE reply (0: as requested)
	replyRate   uint32  // rate in the CREATE reply (0: as requested)
	replyName   *string // source name in the CREATE reply (nil: the real one)
	replyNoIdx  bool    // source index invalidIndex in the CREATE reply
	createErr   uint32  // answer CREATE_RECORD_STREAM with this error
	latencyUsec uint64  // source latency in GET_RECORD_LATENCY
	noLatency   bool    // never answer GET_RECORD_LATENCY
	subscribeN  int     // SUBSCRIBE requests seen

	streams chan *fkStream
	subs    chan *fkConn
	gone    chan struct{} // one value per finished connection
}

type fkDev struct {
	index       uint32
	name, desc  string
	monitor     uint32 // source: monitored sink; sink: its monitor source
	monitorName string
	driver      string
	card        uint32
	bus         string
	sysfs       string
	rate        uint32
	channels    uint8
}

type fkConn struct {
	f   *recFake
	nc  net.Conn
	wmu sync.Mutex
	ver uint32
}

type fkStream struct {
	c         *fkConn
	index     uint32
	source    fkDev
	format    uint8
	channels  uint8
	rate      uint32
	fragsize  uint32
	maxlength uint32
	adjust    bool
	props     map[string]string
}

func newRecFake(t *testing.T) *recFake {
	t.Helper()
	dir := t.TempDir()
	f := &recFake{
		t: t, sock: filepath.Join(dir, "native"), version: 35,
		conns:       map[*fkConn]bool{},
		streams:     make(chan *fkStream, 16),
		subs:        make(chan *fkConn, 16),
		gone:        make(chan struct{}, 64),
		latencyUsec: 5000,
		defSink:     "sink0",
		defSource:   "mic0",
	}
	f.sinks = []fkDev{
		{index: 0, name: "sink0", desc: "Speakers", monitor: 1, monitorName: "sink0.monitor", driver: "module-alsa-card.c", card: 0, bus: "pci-0000:00:1f.3", rate: 48000, channels: 2},
		{index: 1, name: "sink1", desc: "Headset", monitor: 3, monitorName: "sink1.monitor", driver: "module-bluez5-device.c", card: 1, rate: 44100, channels: 2},
	}
	f.sources = []fkDev{
		{index: 0, name: "mic0", desc: "Built-in Microphone", monitor: invalidIndex, driver: "module-alsa-card.c", card: 0, bus: "pci-0000:00:1f.3", rate: 48000, channels: 2},
		{index: 1, name: "sink0.monitor", desc: "Monitor of Speakers", monitor: 0, driver: "module-alsa-card.c", card: 0, rate: 48000, channels: 2},
		{index: 2, name: "mic1", desc: "USB Mic", monitor: invalidIndex, driver: "module-alsa-card.c", card: invalidIndex, rate: 16000, channels: 1,
			bus: "pci-0000:00:14.0-usb-0:1:1.0", sysfs: "/devices/pci0000:00/0000:00:14.0/usb3/3-1/3-1:1.0/sound/card1"},
		{index: 3, name: "sink1.monitor", desc: "Monitor of Headset", monitor: 1, driver: "module-bluez5-device.c", card: 1, rate: 44100, channels: 2},
	}
	t.Setenv("PULSE_SERVER", "unix:"+f.sock)
	t.Setenv("PULSE_COOKIE", filepath.Join(dir, "no-cookie"))
	f.listen()
	t.Cleanup(f.stop)
	return f
}

func (f *recFake) listen() {
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		f.t.Skipf("unix sockets unavailable: %v", err)
	}
	f.mu.Lock()
	f.ln = ln
	f.mu.Unlock()
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			c := &fkConn{f: f, nc: nc}
			f.mu.Lock()
			f.conns[c] = true
			f.mu.Unlock()
			go c.loop()
		}
	}()
}

// stop closes the listener and every connection (a server exit).
func (f *recFake) stop() {
	f.mu.Lock()
	ln := f.ln
	f.ln = nil
	conns := f.conns
	f.conns = map[*fkConn]bool{}
	f.mu.Unlock()
	if ln != nil {
		ln.Close()
	}
	for c := range conns {
		c.nc.Close()
	}
}

func (f *recFake) waitStream() *fkStream {
	f.t.Helper()
	select {
	case s := <-f.streams:
		return s
	case <-time.After(5 * time.Second):
		f.t.Fatal("no record stream created")
	}
	return nil
}

// set changes knobs under the lock (the accept loop already runs).
func (f *recFake) set(fn func(f *recFake)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// drainStreams forgets streams the client rejected after creation.
func (f *recFake) drainStreams() {
	for {
		select {
		case <-f.streams:
		default:
			return
		}
	}
}

func (f *recFake) waitSub() *fkConn {
	f.t.Helper()
	select {
	case c := <-f.subs:
		return c
	case <-time.After(5 * time.Second):
		f.t.Fatal("no subscription")
	}
	return nil
}

func (f *recFake) waitGone() {
	f.t.Helper()
	select {
	case <-f.gone:
	case <-time.After(5 * time.Second):
		f.t.Fatal("connection not closed")
	}
}

func (c *fkConn) write(b []byte) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.nc.SetWriteDeadline(time.Now().Add(5 * time.Second))
	c.nc.Write(b)
}

func (c *fkConn) send(cmd, tag uint32, body func(*tsWriter)) {
	var w tsWriter
	w.u32(cmd)
	w.u32(tag)
	if body != nil {
		body(&w)
	}
	c.write(packet(channelControl, w.b))
}

func (c *fkConn) loop() {
	defer func() {
		c.nc.Close()
		c.f.gone <- struct{}{}
	}()
	var hdr [descriptorSize]byte
	for {
		if _, err := io.ReadFull(c.nc, hdr[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(hdr[0:])
		ch := binary.BigEndian.Uint32(hdr[4:])
		if n > 1<<20 {
			c.f.t.Errorf("client sent %d-byte packet", n)
			return
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(c.nc, p); err != nil {
			return
		}
		if ch != channelControl {
			c.f.t.Errorf("capture client sent a memblock")
			continue
		}
		c.handle(p)
	}
}

func usecTag(w *tsWriter, v uint64) {
	w.b = append(w.b, tagUsec)
	w.b = binary.BigEndian.AppendUint64(w.b, v)
}

func s64Tag(w *tsWriter, v int64) {
	w.b = append(w.b, tagS64)
	w.b = binary.BigEndian.AppendUint64(w.b, uint64(v))
}

// writeDev writes a source or sink entry as source_fill_tagstruct /
// sink_fill_tagstruct do for version ver.
func writeDev(w *tsWriter, d fkDev, ver uint32, sink bool) {
	w.u32(d.index)
	w.str(d.name)
	if d.desc == "" {
		w.str("(null)")
	} else {
		w.str(d.desc)
	}
	ch := max(d.channels, 1)
	w.sampleSpec(sampleS16LE, ch, d.rate)
	pos := make([]uint8, ch)
	for i := range pos {
		pos[i] = uint8(i + 1)
	}
	w.channelMap(pos)
	w.u32(invalidIndex)
	w.cvolume(int(ch), volumeNorm)
	w.boolean(false)
	w.u32(d.monitor)
	if d.monitorName != "" {
		w.str(d.monitorName)
	} else if !sink && d.monitor != invalidIndex {
		w.str("some-sink")
	} else {
		w.strNull()
	}
	usecTag(w, 1000)
	w.str(d.driver)
	w.u32(0)
	if ver >= 13 {
		kv := []string{"device.class", "sound"}
		if d.bus != "" {
			kv = append(kv, "device.bus_path", d.bus)
		}
		if d.sysfs != "" {
			kv = append(kv, "sysfs.path", d.sysfs)
		}
		w.proplist(kv...)
		usecTag(w, 0)
	}
	if ver >= 15 {
		w.b = append(w.b, tagVolume)
		w.b = binary.BigEndian.AppendUint32(w.b, volumeNorm)
		w.u32(0)
		w.u32(65537)
		w.u32(d.card)
	}
	if ver >= 16 {
		w.u32(2)
		for _, p := range []string{"analog-input-mic", "analog-input-line"} {
			w.str(p)
			w.str("Port " + p)
			w.u32(100)
			if ver >= 24 {
				w.u32(2)
				if ver >= 34 {
					w.str("group")
					w.u32(3)
				}
			}
		}
		w.str("analog-input-mic")
	}
	if (sink && ver >= 21) || (!sink && ver >= 22) {
		w.u8(1)
		w.b = append(w.b, tagFormatInfo)
		w.u8(1)
		w.proplist()
	}
}

func (f *recFake) findDev(sink bool, idx uint32, name string) (fkDev, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.sources
	if sink {
		list = f.sinks
	}
	for _, d := range list {
		if (name != "" && d.name == name) || (name == "" && d.index == idx) {
			return d, true
		}
	}
	return fkDev{}, false
}

func (c *fkConn) handle(p []byte) {
	f := c.f
	r := tsReader{b: p}
	cmd := r.u32()
	tag := r.u32()
	if r.err != nil {
		f.t.Errorf("bad command header")
		return
	}
	ver := min(c.ver, protocolVersion)
	switch cmd {
	case cmdAuth:
		v := r.u32()
		r.arbitrary()
		if r.err != nil || v&versionMask != protocolVersion {
			f.t.Errorf("bad AUTH")
		}
		f.mu.Lock()
		c.ver = f.version
		f.mu.Unlock()
		c.send(cmdReply, tag, func(w *tsWriter) { w.u32(c.ver) })
	case cmdSetClientName:
		r.proplist()
		c.send(cmdReply, tag, func(w *tsWriter) { w.u32(7) })
	case cmdGetServerInfo:
		f.mu.Lock()
		ds, dsrc := f.defSink, f.defSource
		f.mu.Unlock()
		c.send(cmdReply, tag, func(w *tsWriter) {
			w.str("pulseaudio")
			w.str("17.0")
			w.str("user")
			w.str("host")
			w.sampleSpec(sampleS16LE, 2, 44100)
			if ds == "" {
				w.strNull()
			} else {
				w.str(ds)
			}
			if dsrc == "" {
				w.strNull()
			} else {
				w.str(dsrc)
			}
			w.u32(0x1234)
			if ver >= 15 {
				w.channelMap([]uint8{1, 2})
			}
		})
	case cmdGetSourceInfoList, cmdGetSinkInfoList:
		sink := cmd == cmdGetSinkInfoList
		f.mu.Lock()
		list := append([]fkDev(nil), f.sources...)
		if sink {
			list = append([]fkDev(nil), f.sinks...)
		}
		f.mu.Unlock()
		c.send(cmdReply, tag, func(w *tsWriter) {
			for _, d := range list {
				writeDev(w, d, ver, sink)
			}
		})
	case cmdGetSourceInfo, cmdGetSinkInfo:
		sink := cmd == cmdGetSinkInfo
		idx := r.u32()
		name := r.str()
		if r.err != nil || len(r.b) != 0 || (idx == invalidIndex) == (name == "") {
			f.t.Errorf("bad GET_*_INFO: idx %d name %q err %v", idx, name, r.err)
		}
		d, ok := f.findDev(sink, idx, name)
		if !ok {
			c.send(cmdError, tag, func(w *tsWriter) { w.u32(errCodeNoEntity) })
			return
		}
		c.send(cmdReply, tag, func(w *tsWriter) { writeDev(w, d, ver, sink) })
	case cmdCreateRecordStream:
		c.createRecord(tag, &r, ver)
	case cmdGetRecordLatency:
		r.u32()
		sec, usec := r.timeval()
		if r.err != nil || len(r.b) != 0 {
			f.t.Errorf("bad GET_RECORD_LATENCY")
		}
		f.mu.Lock()
		lat, no := f.latencyUsec, f.noLatency
		f.mu.Unlock()
		if no {
			return
		}
		c.send(cmdReply, tag, func(w *tsWriter) {
			usecTag(w, 0)
			usecTag(w, lat)
			w.boolean(true)
			w.timeval(sec, usec)
			w.timeval(sec, usec)
			s64Tag(w, 1000)
			s64Tag(w, 1000)
		})
	case cmdSubscribe:
		mask := r.u32()
		if r.err != nil || len(r.b) != 0 || mask&(subMaskSink|subMaskSource|subMaskServer) != subMaskSink|subMaskSource|subMaskServer {
			f.t.Errorf("bad SUBSCRIBE mask %#x", mask)
		}
		f.mu.Lock()
		f.subscribeN++
		f.mu.Unlock()
		c.send(cmdReply, tag, nil)
		f.subs <- c
	default:
		c.send(cmdError, tag, func(w *tsWriter) { w.u32(23) }) // PA_ERR_NOTIMPLEMENTED
	}
}

// createRecord parses CREATE_RECORD_STREAM as command_create_record_stream
// does and replies.
func (c *fkConn) createRecord(tag uint32, r *tsReader, ver uint32) {
	f := c.f
	format, channels, rate := r.sampleSpec()
	cmap := r.channelMap()
	srcIdx := r.u32()
	srcName := r.str()
	maxlength := r.u32()
	corked := r.boolean()
	fragsize := r.u32()
	for i := 0; i < 7; i++ {
		r.boolean()
	}
	r.boolean() // peak detect
	adjust := r.boolean()
	props := r.propValues("media.role", "filter.want", "media.name", "application.name")
	direct := r.u32()
	if ver >= 14 {
		r.boolean()
	}
	if ver >= 15 {
		r.boolean()
		r.boolean()
	}
	if ver >= 22 {
		if n := r.u8(); n != 0 {
			f.t.Errorf("unexpected format list")
		}
		r.cvolume()
		for i := 0; i < 5; i++ {
			r.boolean()
		}
	}
	if r.err != nil || len(r.b) != 0 {
		f.t.Errorf("v%d: bad CREATE_RECORD_STREAM: err=%v rest=%d", ver, r.err, len(r.b))
		return
	}
	if format != sampleFloat32LE || int(channels) != len(cmap) || rate == 0 || srcIdx != invalidIndex || corked || direct != invalidIndex {
		f.t.Errorf("bad record request: fmt %d ch %d map %v rate %d idx %d", format, channels, cmap, rate, srcIdx)
	}
	f.mu.Lock()
	cerr := f.createErr
	if srcName == "" {
		srcName = f.defSource
	}
	f.mu.Unlock()
	if cerr != 0 {
		c.send(cmdError, tag, func(w *tsWriter) { w.u32(cerr) })
		return
	}
	src, ok := f.findDev(false, 0, srcName)
	if !ok {
		c.send(cmdError, tag, func(w *tsWriter) { w.u32(errCodeNoEntity) })
		return
	}
	f.mu.Lock()
	st := &fkStream{c: c, index: 4, source: src, format: format, channels: channels, rate: rate,
		fragsize: fragsize, maxlength: maxlength, adjust: adjust, props: props}
	if f.replyFormat != 0 {
		st.format = f.replyFormat
	}
	rrate := rate
	if f.replyRate != 0 {
		rrate = f.replyRate
	}
	rname := src.name
	if f.replyName != nil {
		rname = *f.replyName
	}
	ridx := src.index
	if f.replyNoIdx {
		ridx = invalidIndex
	}
	f.mu.Unlock()
	c.send(cmdReply, tag, func(w *tsWriter) {
		w.u32(st.index)
		w.u32(11) // source output
		w.u32(maxlength)
		w.u32(fragsize)
		w.sampleSpec(st.format, channels, rrate)
		w.channelMap(cmap)
		w.u32(ridx)
		if rname == "" {
			w.strNull()
		} else {
			w.str(rname)
		}
		w.boolean(false)
		usecTag(w, 10000)
		if ver >= 22 {
			w.b = append(w.b, tagFormatInfo)
			w.u8(1)
			w.proplist()
		}
	})
	f.streams <- st
}

// memblock sends raw stream data with descriptor flags.
func (s *fkStream) memblock(b []byte, flags uint32) {
	var p []byte
	p = binary.BigEndian.AppendUint32(p, uint32(len(b)))
	p = binary.BigEndian.AppendUint32(p, s.index)
	p = binary.BigEndian.AppendUint32(p, 0)
	p = binary.BigEndian.AppendUint32(p, 0)
	p = binary.BigEndian.AppendUint32(p, flags)
	s.c.write(append(p, b...))
}

// encode returns samples in the stream's wire format.
func (s *fkStream) encode(v []float32) []byte {
	var b []byte
	for _, x := range v {
		if s.format == sampleS16LE {
			b = binary.LittleEndian.AppendUint16(b, uint16(int16(x*32767)))
		} else {
			b = binary.LittleEndian.AppendUint32(b, math.Float32bits(x))
		}
	}
	return b
}

// push sends samples, split into memblocks at the given byte offsets
// (which need not be frame aligned).
func (s *fkStream) push(v []float32, splits ...int) {
	b := s.encode(v)
	last := 0
	for _, at := range splits {
		if at > last && at < len(b) {
			s.memblock(b[last:at], 0)
			last = at
		}
	}
	s.memblock(b[last:], 0)
}

func (s *fkStream) event(cmd uint32, body func(*tsWriter)) {
	s.c.send(cmd, invalidIndex, body)
}

func (s *fkStream) kill() {
	s.event(cmdRecordStreamKilled, func(w *tsWriter) { w.u32(s.index) })
}

func (s *fkStream) suspend(on bool) {
	s.event(cmdRecordStreamSuspended, func(w *tsWriter) { w.u32(s.index); w.boolean(on) })
}

func (s *fkStream) move(d fkDev) {
	s.event(cmdRecordStreamMoved, func(w *tsWriter) {
		w.u32(s.index)
		w.u32(d.index)
		w.str(d.name)
		w.boolean(false)
		w.u32(s.maxlength)
		w.u32(s.fragsize)
		usecTag(w, 10000)
	})
}

// subEvent sends a subscription event to a subscribed connection.
func (c *fkConn) subEvent(ev, idx uint32) {
	c.send(cmdSubscribeEvent, invalidIndex, func(w *tsWriter) { w.u32(ev); w.u32(idx) })
}

// removeSource deletes a source from the fake's lists.
func (f *recFake) removeSource(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, d := range f.sources {
		if d.name == name {
			f.sources = append(f.sources[:i:i], f.sources[i+1:]...)
			return
		}
	}
}

func errorsIs(err, target error) bool { return errors.Is(err, target) }
