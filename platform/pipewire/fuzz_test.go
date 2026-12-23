package pipewire

import (
	"errors"
	"testing"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/ptypes"
)

// fakeSys backs the state machine with heap memory: every fd is a
// virtual file of up to fakeFileMax bytes.
type fakeSys struct {
	files   map[int][]byte
	sent    int
	closed  map[int]int
	signals int
	maps    int
}

const fakeFileMax = 1 << 20

func newFakeSys() *fakeSys { return &fakeSys{files: map[int][]byte{}, closed: map[int]int{}} }

func (s *fakeSys) send(id, op uint32, p []byte, fds []int) error {
	s.sent++
	if s.sent > 100000 {
		return errors.New("too many sends")
	}
	return nil
}

func (s *fakeSys) mmap(fd int, off int64, size int, write bool) (*mapping, error) {
	if off < 0 || size <= 0 || off+int64(size) > fakeFileMax {
		return nil, errors.New("fake: mapping out of range")
	}
	f := s.files[fd]
	if need := int(off) + size; len(f) < need {
		nf := make([]byte, need)
		copy(nf, f)
		for i := len(f); i < need; i++ {
			nf[i] = byte(i * 7)
		}
		f = nf
		s.files[fd] = f
	}
	s.maps++
	return &mapping{mem: shm(f[off : off+int64(size)]), sealed: fd%2 == 0, release: func() { s.maps-- }}, nil
}

func (s *fakeSys) closeFd(fd int) { s.closed[fd]++ }
func (s *fakeSys) signal(fd int)  { s.signals++ }
func (s *fakeSys) now() uint64    { return 1 }

// FuzzPipeWirePOD decodes arbitrary bytes as a POD; a decoded value must
// re-encode, and encoding must be stable (decode(encode(v)) encodes to
// the same bytes).
func FuzzPipeWirePOD(f *testing.F) {
	for _, v := range []any{
		Struct{int32(1), "x", ID(2), int64(3), Fd(0), nil, true},
		enumFormats(ptypes.VideoFormat{})[0],
		bufferParams()[0],
		Sequence{Controls: []Control{{Offset: 1, Type: 2, Value: []byte{1}}}},
		Array{ChildType: TypeString, ChildSize: 4, Raw: []byte("abc\x00")},
		Struct{Rectangle{1, 2}, Fraction{3, 4}, Bitmap{5}, Pointer{6, 7}, float32(1), float64(2)},
	} {
		b, err := Encode(v)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			v, _, err := Decode(data)
			if err != nil {
				return
			}
			b1, err := Encode(v)
			if err != nil {
				t.Fatalf("decoded value does not encode: %v (%#v)", err, v)
			}
			v2, rest, err := Decode(b1)
			if err != nil || len(rest) != 0 {
				t.Fatalf("re-decode: %v rest %d", err, len(rest))
			}
			b2, err := Encode(v2)
			if err != nil || string(b1) != string(b2) {
				t.Fatalf("encoding not stable:\n%x\n%x", b1, b2)
			}
			if len(b1) > 2*len(data)+64 {
				t.Fatalf("re-encoding grew from %d to %d bytes", len(data), len(b1))
			}
		}, data)
	})
}

// fuzzSession feeds data as a message stream from the server, then runs
// a few graph cycles over whatever buffers it configured.
func fuzzSession(t *testing.T, data []byte) {
	sys := newFakeSys()
	c := newClient(sys, 42, ptypes.VideoFormat{}, nil)
	c.start()
	var f framer
	fds := make([]int, 64)
	for i := range fds {
		fds[i] = 1000 + i
	}
	f.addFds(fds)
	f.buf = append(f.buf, data...)
	handled := 0
	for c.err == nil {
		m, err := f.next()
		if err != nil || m == nil {
			break
		}
		c.handle(m)
		handled++
		if handled > 10000 {
			t.Fatal("message loop did not terminate")
		}
	}
	if len(c.mems) > maxMemBlock || len(c.targets) > maxTargets || len(c.mixes) > maxMixes {
		t.Fatalf("limits exceeded: mems %d targets %d mixes %d", len(c.mems), len(c.targets), len(c.mixes))
	}
	var fb frameBuilder
	for round := 0; round < 3 && c.act.m != nil; round++ {
		for _, x := range c.mixes {
			if x.io.m != nil {
				x.io.set(statusHaveData, uint32(round))
			}
		}
		c.act.m.store32(actStatus, statusTriggered)
		c.process(func(b *buffer) {
			if fr := fb.build(b, c.format); fr != nil {
				if err := fr.Validate(); err != nil {
					t.Fatalf("built an invalid frame: %v", err)
				}
				for i := 0; i < fr.Format.Pix.Planes(); i++ {
					_ = fr.Planes[i][len(fr.Planes[i])-1]
				}
			}
		})
	}
	c.close()
	if sys.maps != 0 {
		t.Fatalf("%d mappings leaked", sys.maps)
	}
}

// FuzzPipeWireMessages drives the protocol state machine with arbitrary
// server messages (fds are virtual memory files): it must never panic,
// hang, exceed its limits or leak mappings.
func FuzzPipeWireMessages(f *testing.F) {
	for _, seed := range fuzzSeeds() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() { fuzzSession(t, data) }, data)
	})
}

func seedMsg(id, op uint32, nfds int, fields ...any) []byte {
	p := payload(fields...)
	return append(header(id, op, len(p), 0, nfds), p...)
}

// fuzzSeeds is a complete negotiation (as in the fake-server test) and
// a few fragments of it.
func fuzzSeeds() [][]byte {
	var s []byte
	add := func(b []byte) { s = append(s, b...) }
	add(seedMsg(idRegistry, evRegistryGlobal, 0, int32(42), int32(0x1ff), typeInterfaceNode, int32(3),
		encodeDict([][2]string{{"media.class", "Video/Source"}})))
	add(seedMsg(idCore, evCoreBoundProps, 0, int32(idClientNode), int32(77), encodeDict(nil)))
	add(seedMsg(idCore, evCoreAddMem, 1, int32(0), ID(dataMemFd), Fd(0), int32(3)))
	add(seedMsg(idCore, evCoreAddMem, 1, int32(1), ID(dataMemFd), Fd(0), int32(3)))
	add(seedMsg(idCore, evCoreAddMem, 1, int32(2), ID(dataMemFd), Fd(0), int32(3)))
	add(seedMsg(idClientNode, evCNTransport, 2, Fd(0), Fd(1), int32(0), int32(0), int32(2312)))
	add(seedMsg(idClientNode, evCNSetActivation, 1, int32(42), Fd(0), int32(0), int32(4096), int32(2312)))
	add(seedMsg(idClientNode, evCNSetIO, 0, ID(ioPosition), int32(0), int32(12288), int32(1688)))
	add(seedMsg(idCore, evCoreDone, 0, int32(0), int32(1)))
	add(seedMsg(idClientNode, evCNPortSetMixInfo, 0, int32(0), int32(0), int32(0), int32(42), encodeDict(nil)))
	add(seedMsg(idClientNode, evCNPortSetParam, 0, int32(0), int32(0), ID(paramFormat), int32(0), Object{
		Type: objectFormat, ID: paramFormat, Props: []Prop{
			{Key: formatMediaType, Value: ID(mediaTypeVideo)},
			{Key: formatMediaSubtype, Value: ID(mediaSubtypeRaw)},
			{Key: formatVideoFormat, Value: ID(spaI420)},
			{Key: formatVideoSize, Value: Rectangle{64, 48}},
			{Key: formatVideoRate, Value: Fraction{30, 1}},
		}}))
	bufs := []any{int32(0), int32(0), int32(0), int32(0), int32(2)}
	for i := 0; i < 2; i++ {
		bufs = append(bufs, int32(1), int32(i*256), int32(96), int32(2),
			ID(metaHeader), int32(metaHeaderSize), ID(metaVideoCrop), int32(metaRegionSize),
			int32(3),
			ID(dataMemID), int32(2), int32(1), int32(i*8192), int32(4096),
			ID(dataMemPtr), int32(80), int32(1), int32(0), int32(16),
			ID(dataMemID), int32(2), int32(1), int32(i*8192+4096), int32(1024))
	}
	add(seedMsg(idClientNode, evCNPortUseBuffers, 0, bufs...))
	add(seedMsg(idClientNode, evCNPortSetIO, 0, int32(0), int32(0), int32(0), ID(ioBuffers), int32(0), int32(8192), int32(8)))
	add(seedMsg(idClientNode, evCNCommand, 0, Object{Type: commandNode, ID: commandStart}))
	add(seedMsg(idCore, evCorePing, 0, int32(3), int32(99)))
	add(seedMsg(idClientNode, evCNCommand, 0, Object{Type: commandNode, ID: commandPause}))
	add(seedMsg(idClientNode, evCNSetActivation, 0, int32(42), Fd(-1), int32(-1), int32(0), int32(0)))
	add(seedMsg(idRegistry, evRegistryGlobalRemove, 0, int32(42)))
	return [][]byte{s, s[:len(s)/2], seedMsg(idCore, evCoreError, 0, int32(3), int32(0), int32(-13), "denied")}
}

func TestFuzzSeedsRun(t *testing.T) {
	for _, s := range fuzzSeeds() {
		fuzzSession(t, s)
	}
	// The full seed negotiates and maps buffers.
	sys := newFakeSys()
	c := newClient(sys, 42, ptypes.VideoFormat{}, nil)
	var f framer
	f.addFds(make([]int, 64))
	f.buf = fuzzSeeds()[0]
	for i := 0; i < 15; i++ {
		m, err := f.next()
		if err != nil || m == nil {
			t.Fatal(err)
		}
		c.handle(m)
	}
	if c.err != nil || c.format == nil || len(c.mixes[0].buffers) != 2 || c.mixes[0].io.m == nil || !c.started {
		t.Fatalf("state err=%v format=%v mix=%+v", c.err, c.format, c.mixes[0])
	}
}
