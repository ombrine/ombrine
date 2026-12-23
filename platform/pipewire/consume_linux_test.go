//go:build linux

package pipewire

import (
	"errors"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

const (
	tW, tH, tStride = 64, 48, 256
	tFrame          = tStride * tH // 12288 (3 pages)
	tNode           = 42
	tBound          = 77
)

// graph is the shared memory of a scripted server session.
type graph struct {
	s                 *fakeServer
	mem0, region, dat []byte
	readFd, driverFd  int
	cap               ptypes.VideoCapture
}

func (g *graph) act() shm    { return shm(g.mem0[0:2312]) }
func (g *graph) driver() shm { return shm(g.mem0[4096 : 4096+2312]) }
func (g *graph) io() shm     { return shm(g.mem0[8192 : 8192+8]) }

// startGraph runs Consume against a scripted server that negotiates
// BGRx 64x48 with two buffers.
func startGraph(t *testing.T, sealData bool, want ptypes.VideoFormat) *graph {
	t.Helper()
	s, cfd := newFakeServer(t)
	g := &graph{s: s}
	type result struct {
		c   ptypes.VideoCapture
		err error
	}
	res := make(chan result, 1)
	go func() {
		c, err := ConsumeWith(cfd, tNode, want, Options{NegotiateTimeout: 5 * time.Second, LinkFallback: -1})
		res <- result{c, err}
	}()

	fd0 := memfd(t, 16384, true)
	fd1 := memfd(t, 4096, true)
	fd2 := memfd(t, 2*tFrame, sealData)
	g.mem0, g.region, g.dat = mapTest(t, fd0, 16384), mapTest(t, fd1, 4096), mapTest(t, fd2, 2*tFrame)
	shm(g.mem0[0:]).store32(actServerVersion, 1)
	shm(g.mem0[4096:]).store32(actServerVersion, 1)
	le.PutUint32(g.mem0[12288+4:], 1234) // driver clock id
	g.readFd, g.driverFd = testEventfd(t), testEventfd(t)
	writeFd := testEventfd(t)

	co := s.expect(idCore, coreCreateObject)
	a, err := parseArgs(co)
	if err != nil {
		t.Fatal(err)
	}
	if fac, _ := a.str(); fac != "client-node" {
		t.Fatalf("factory %q", fac)
	}
	pu := s.expect(idClientNode, cnPortUpdate)
	if pa, _ := parseArgs(pu); len(pa.f) < 5 {
		t.Fatalf("port update %v", pa.f)
	}
	sm := s.expect(idCore, coreSync)
	sa, _ := parseArgs(sm)
	sa.int()
	seq, _ := sa.int()

	s.send(idRegistry, evRegistryGlobal, nil, int32(tNode), int32(0x1ff), typeInterfaceNode, int32(3),
		encodeDict([][2]string{{"media.class", "Video/Source"}, {"node.name", "test-src"}}))
	s.send(idCore, evCoreBoundProps, nil, int32(idClientNode), int32(tBound), encodeDict(nil))
	s.send(idCore, evCoreAddMem, []int{fd0}, int32(0), ID(dataMemFd), Fd(0), int32(3))
	s.send(idCore, evCoreAddMem, []int{fd1}, int32(1), ID(dataMemFd), Fd(0), int32(3))
	s.send(idCore, evCoreAddMem, []int{fd2}, int32(2), ID(dataMemFd), Fd(0), int32(3))
	s.send(idClientNode, evCNTransport, []int{g.readFd, writeFd}, Fd(0), Fd(1), int32(0), int32(0), int32(2312))
	s.send(idClientNode, evCNSetActivation, []int{g.driverFd}, int32(tNode), Fd(0), int32(0), int32(4096), int32(2312))
	s.send(idClientNode, evCNSetIO, nil, ID(ioPosition), int32(0), int32(12288), int32(1688))
	s.send(idCore, evCoreDone, nil, int32(0), seq)
	s.expect(idClientNode, cnSetActive)

	s.send(idClientNode, evCNPortSetMixInfo, nil, int32(0), int32(0), int32(0), int32(tNode), encodeDict(nil))
	s.send(idClientNode, evCNPortSetParam, nil, int32(0), int32(0), ID(paramFormat), int32(0), Object{
		Type: objectFormat, ID: paramFormat, Props: []Prop{
			{Key: formatMediaType, Value: ID(mediaTypeVideo)},
			{Key: formatMediaSubtype, Value: ID(mediaSubtypeRaw)},
			{Key: formatVideoFormat, Value: ID(spaBGRx)},
			{Key: formatVideoSize, Value: Rectangle{tW, tH}},
			{Key: formatVideoRate, Value: Fraction{30, 1}},
		}})
	bufs := []any{int32(0), int32(0), int32(0), int32(0), int32(2)}
	for i := 0; i < 2; i++ {
		bufs = append(bufs, int32(1), int32(i*256), int32(64), int32(2),
			ID(metaHeader), int32(metaHeaderSize), ID(metaVideoCrop), int32(metaRegionSize),
			int32(1), ID(dataMemID), int32(2), int32(1), int32(i*tFrame), int32(tFrame))
	}
	s.send(idClientNode, evCNPortUseBuffers, nil, bufs...)
	s.send(idClientNode, evCNPortSetIO, nil, int32(0), int32(0), int32(0), ID(ioBuffers), int32(0), int32(8192), int32(8))
	s.send(idClientNode, evCNCommand, nil, Object{Type: commandNode, ID: commandStart})
	s.send(idCore, evCorePing, nil, int32(idClientNode), int32(99))
	pong := s.expect(idCore, corePong)
	pa, _ := parseArgs(pong)
	if id, _ := pa.int(); id != idClientNode {
		t.Fatalf("pong id %d", id)
	}
	if v, _ := pa.int(); v != 99 {
		t.Fatalf("pong seq %d", v)
	}
	r := <-res
	if r.err != nil {
		t.Fatalf("Consume: %v", r.err)
	}
	g.cap = r.c
	t.Cleanup(func() { g.cap.Close(); <-g.cap.Done() })
	if got := g.act().load32(actActiveDriverID); got != 1234 {
		t.Errorf("active_driver_id %d", got)
	}
	if got := g.act().load32(actClientVersion); got != 1 {
		t.Errorf("client_version %d", got)
	}
	if got := g.act().load32(actStatus); got != statusFinished {
		t.Errorf("status after Start %d", got)
	}
	return g
}

// cycle queues buffer id with crop and fires one graph cycle.
func (g *graph) cycle(t *testing.T, id int, crop [4]uint32, chunkFlags uint32) {
	t.Helper()
	buf := g.dat[id*tFrame : (id+1)*tFrame]
	for y := 0; y < tH; y++ {
		for x := 0; x < tW; x++ {
			p := buf[y*tStride+x*4:]
			p[0], p[1], p[2], p[3] = byte(x), byte(y), byte(id), 0
		}
	}
	reg := shm(g.region[id*256:])
	reg.store32(32, crop[0])
	reg.store32(36, crop[1])
	reg.store32(40, crop[2])
	reg.store32(44, crop[3])
	reg.store32(48, 0)
	reg.store32(52, tFrame)
	reg.store32(56, tStride)
	reg.store32(60, chunkFlags)
	g.io().store32(4, uint32(id))
	g.io().store32(0, statusHaveData)
	g.driver().store32(actState0Pending, 1)
	g.driver().store32(actStatus, statusNotTriggered)
	g.act().store32(actStatus, statusTriggered)
	signalTest(g.readFd)
	if !waitEventfd(t, g.driverFd, 5*time.Second) {
		t.Fatal("driver not triggered")
	}
	if st := g.driver().load32(actStatus); st != statusTriggered {
		t.Errorf("driver status %d", st)
	}
	if st, bid := g.io().load32(0), g.io().load32(4); st != statusNeedData || bid != uint32(id) {
		t.Errorf("io %d/%d", st, bid)
	}
	if st := g.act().load32(actStatus); st != statusFinished {
		t.Errorf("our status %d", st)
	}
}

func signalTest(fd int) {
	(&linuxSys{}).signal(fd)
}

type gotFrame struct {
	f    ptypes.VideoFormat
	px   [4]byte // pixel (0,0) of the delivered frame
	last [4]byte // last pixel
}

func startCollect(t *testing.T, c ptypes.VideoCapture) chan gotFrame {
	ch := make(chan gotFrame, 16)
	if err := c.Start(func(f *ptypes.RawFrame) {
		if err := f.Validate(); err != nil {
			t.Errorf("invalid frame: %v", err)
			return
		}
		var g gotFrame
		g.f = f.Format
		copy(g.px[:], f.Planes[0])
		w, h := f.Format.Width, f.Format.Height
		copy(g.last[:], f.Planes[0][(h-1)*f.Strides[0]+(w-1)*4:])
		ch <- g
	}); err != nil {
		t.Fatal(err)
	}
	return ch
}

func TestConsumeFakeServer(t *testing.T) {
	for _, seal := range []bool{true, false} {
		g := startGraph(t, seal, ptypes.VideoFormat{Pix: ptypes.PixBGRA})
		if f := g.cap.Format(); f != (ptypes.VideoFormat{Width: tW, Height: tH, FPS: 30, Pix: ptypes.PixBGRA}) {
			t.Fatalf("format %v", f)
		}
		frames := startCollect(t, g.cap)
		g.cycle(t, 1, [4]uint32{}, 0)
		f := <-frames
		if f.f.Width != tW || f.f.Height != tH || f.px != [4]byte{0, 0, 1, 0} || f.last != [4]byte{tW - 1, tH - 1, 1, 0} {
			t.Fatalf("seal=%v frame %+v", seal, f)
		}
		// Crop 32x16 at (8,4).
		g.cycle(t, 0, [4]uint32{8, 4, 32, 16}, 0)
		f = <-frames
		if f.f.Width != 32 || f.f.Height != 16 || f.px != [4]byte{8, 4, 0, 0} || f.last != [4]byte{39, 19, 0, 0} {
			t.Fatalf("cropped frame %+v", f)
		}
		// A corrupted chunk is skipped but the graph still runs.
		g.cycle(t, 1, [4]uint32{}, chunkFlagCorrupted)
		select {
		case f := <-frames:
			t.Fatalf("corrupted chunk delivered %+v", f)
		default:
		}
		// The node disappears: device lost.
		g.s.send(idRegistry, evRegistryGlobalRemove, nil, int32(tNode))
		select {
		case <-g.cap.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("capture did not end")
		}
		if !errors.Is(g.cap.Err(), ptypes.ErrDeviceLost) {
			t.Fatalf("err %v", g.cap.Err())
		}
	}
}

func TestConsumeCloseInDeliver(t *testing.T) {
	g := startGraph(t, true, ptypes.VideoFormat{})
	n := 0
	g.cap.Start(func(f *ptypes.RawFrame) {
		n++
		g.cap.Close()
	})
	g.cycle(t, 0, [4]uint32{}, 0)
	select {
	case <-g.cap.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("capture did not end")
	}
	if n != 1 || !errors.Is(g.cap.Err(), ptypes.ErrCaptureClosed) {
		t.Fatalf("deliveries %d err %v", n, g.cap.Err())
	}
	if err := g.cap.Start(func(*ptypes.RawFrame) {}); err == nil {
		t.Fatal("Start after Close succeeded")
	}
}

func TestConsumeServerHangup(t *testing.T) {
	g := startGraph(t, true, ptypes.VideoFormat{})
	g.s.t = t
	syscallShutdown(g.s.fd)
	select {
	case <-g.cap.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("capture did not end")
	}
	if !errors.Is(g.cap.Err(), ptypes.ErrDeviceLost) {
		t.Fatalf("err %v", g.cap.Err())
	}
}

func TestConsumeNodeMissing(t *testing.T) {
	s, cfd := newFakeServer(t)
	res := make(chan error, 1)
	go func() {
		_, err := ConsumeWith(cfd, 5, ptypes.VideoFormat{}, Options{NegotiateTimeout: 5 * time.Second, LinkFallback: -1})
		res <- err
	}()
	sm := s.expect(idCore, coreSync)
	sa, _ := parseArgs(sm)
	sa.int()
	seq, _ := sa.int()
	s.send(idCore, evCoreDone, nil, int32(0), seq)
	if err := <-res; !errors.Is(err, ptypes.ErrDeviceNotFound) {
		t.Fatalf("err %v", err)
	}
}

func TestConsumeActivationMismatch(t *testing.T) {
	s, cfd := newFakeServer(t)
	res := make(chan error, 1)
	go func() {
		_, err := ConsumeWith(cfd, AnyNode, ptypes.VideoFormat{}, Options{NegotiateTimeout: 5 * time.Second, LinkFallback: -1})
		res <- err
	}()
	s.expect(idCore, coreSync)
	fd0 := memfd(t, 4096, true)
	r, w := testEventfd(t), testEventfd(t)
	s.send(idCore, evCoreAddMem, []int{fd0}, int32(0), ID(dataMemFd), Fd(0), int32(3))
	s.send(idClientNode, evCNTransport, []int{r, w}, Fd(0), Fd(1), int32(0), int32(0), int32(100))
	if err := <-res; !errors.Is(err, ptypes.ErrNoCapture) {
		t.Fatalf("err %v", err)
	}
}

func TestConsumeLinkFallback(t *testing.T) {
	s, cfd := newFakeServer(t)
	go ConsumeWith(cfd, AnyNode, ptypes.VideoFormat{}, Options{NegotiateTimeout: 3 * time.Second, LinkFallback: time.Millisecond})
	sm := s.expect(idCore, coreSync)
	sa, _ := parseArgs(sm)
	sa.int()
	seq, _ := sa.int()
	s.send(idRegistry, evRegistryGlobal, nil, int32(9), int32(0x1ff), typeInterfaceNode, int32(3),
		encodeDict([][2]string{{"media.class", "Video/Source"}}))
	s.send(idCore, evCoreBoundID, nil, int32(idClientNode), int32(tBound))
	s.send(idCore, evCoreDone, nil, int32(0), seq)
	m := s.expect(idCore, coreCreateObject)
	a, _ := parseArgs(m)
	if f, _ := a.str(); f != "link-factory" {
		t.Fatalf("factory %q", f)
	}
	a.str()
	a.int()
	d, err := a.dictStruct()
	if err != nil || d["link.output.node"] != "9" || d["link.input.node"] != "77" {
		t.Fatalf("link props %v %v", d, err)
	}
}

func TestListVideoSources(t *testing.T) {
	s, cfd := newFakeServer(t)
	res := make(chan []Source, 1)
	go func() {
		src, err := ListVideoSources(cfd)
		if err != nil {
			t.Error(err)
		}
		res <- src
	}()
	sm := s.expect(idCore, coreSync)
	sa, _ := parseArgs(sm)
	sa.int()
	seq, _ := sa.int()
	s.send(idRegistry, evRegistryGlobal, nil, int32(9), int32(0x1ff), typeInterfaceNode, int32(3),
		encodeDict([][2]string{{"media.class", "Video/Source"}, {"node.description", "Cam\x01era"}}))
	s.send(idRegistry, evRegistryGlobal, nil, int32(10), int32(0x1ff), typeInterfaceNode, int32(3),
		encodeDict([][2]string{{"media.class", "Audio/Source"}}))
	s.send(idCore, evCoreDone, nil, int32(0), seq)
	src := <-res
	if len(src) != 1 || src[0].ID != 9 || src[0].Description != "Camera" {
		t.Fatalf("sources %+v", src)
	}
}
