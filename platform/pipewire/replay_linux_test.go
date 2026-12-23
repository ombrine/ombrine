//go:build linux

package pipewire

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// The replay test plays back an exchange recorded from a real PipeWire
// 1.4 daemon (a private instance with a videotestsrc node, recorded by
// TestLiveDaemon with BROWSER_PIPEWIRE_RECORD) against the client: the
// server's messages are sent in the recorded order, with fresh memfds
// and eventfds in place of the recorded fds, and the client must send
// the recorded requests, negotiate the recorded format and then process
// a graph cycle on the recorded buffer layout.

type traceLine struct {
	out     bool
	id, op  uint32
	seq     uint32
	payload []byte
	fds     []string
}

func readTrace(t *testing.T, path string) []traceLine {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []traceLine
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		p := strings.Fields(sc.Text())
		if len(p) < 4 {
			continue
		}
		var l traceLine
		l.out = p[0] == ">"
		id, _ := strconv.ParseUint(p[1], 10, 32)
		op, _ := strconv.ParseUint(p[2], 10, 32)
		l.id, l.op = uint32(id), uint32(op)
		hx := p[3]
		if !l.out {
			seq, _ := strconv.ParseUint(p[3], 10, 32)
			l.seq = uint32(seq)
			hx = p[4]
			if len(p) > 5 {
				l.fds = strings.Split(p[5], ",")
			}
		}
		if l.payload, err = hex.DecodeString(hx); err != nil {
			t.Fatal(err)
		}
		out = append(out, l)
	}
	return out
}

func TestReplayRecordedSession(t *testing.T) {
	lines := readTrace(t, "testdata/videotestsrc-uyvy.trace")
	s, cfd := newFakeServer(t)
	type result struct {
		c   ptypes.VideoCapture
		err error
	}
	res := make(chan result, 1)
	go func() {
		c, err := ConsumeWith(cfd, 11, ptypes.VideoFormat{Width: 320, Height: 240, FPS: 30, Pix: ptypes.PixUYVY},
			Options{NegotiateTimeout: 5 * time.Second, LinkFallback: time.Millisecond})
		res <- result{c, err}
	}()

	mems := map[uint32]int{}     // memid -> our memfd
	sizes := map[uint32]int{}    // memid -> size
	var readFd int               // Transport readfd
	targetFd := map[uint32]int{} // node -> signal eventfd
	var setIO, useBufs, transport *args
	var targets []*args
	pending := map[[2]uint32]int{}
	waitOut := func(id, op uint32) {
		key := [2]uint32{id, op}
		tm := time.NewTimer(5 * time.Second)
		defer tm.Stop()
		for pending[key] == 0 {
			select {
			case m, ok := <-s.msgs:
				if !ok {
					t.Fatalf("connection closed waiting for %d.%d", id, op)
				}
				pending[[2]uint32{m.ID, m.Opcode}]++
			case <-tm.C:
				t.Fatalf("client did not send %d.%d", id, op)
			}
		}
		pending[key]--
	}
	for _, l := range lines {
		if l.out {
			waitOut(l.id, l.op)
			continue
		}
		var fds []int
		for _, spec := range l.fds {
			if n, ok := strings.CutPrefix(spec, "mem:"); ok {
				size, _ := strconv.Atoi(n)
				fds = append(fds, memfd(t, size, true))
			} else {
				fds = append(fds, testEventfd(t))
			}
		}
		m := &message{ID: l.id, Opcode: l.op, Payload: l.payload, Fds: append([]int(nil), fds...)}
		a, err := parseArgs(m)
		if err != nil {
			t.Fatalf("recorded message %d.%d: %v", l.id, l.op, err)
		}
		switch {
		case l.id == idCore && l.op == evCoreAddMem:
			memid, _ := a.uint()
			mems[memid] = fds[0]
			var st syscall.Stat_t
			syscall.Fstat(fds[0], &st)
			sizes[memid] = int(st.Size)
		case l.id == idClientNode && l.op == evCNTransport:
			if readFd, err = a.fd(); err != nil || readFd < 0 {
				t.Fatalf("transport readfd: %v", err)
			}
			transport = a
		case l.id == idClientNode && l.op == evCNSetActivation:
			node, _ := a.uint()
			if len(fds) > 0 {
				targetFd[node] = fds[0]
				targets = append(targets, a)
			}
		case l.id == idClientNode && l.op == evCNPortSetIO:
			setIO = a
		case l.id == idClientNode && l.op == evCNPortUseBuffers:
			useBufs = a
		}
		s.sendRaw(l.id, l.op, l.payload, fds)
	}
	r := <-res
	if r.err != nil {
		t.Fatalf("Consume: %v", r.err)
	}
	defer func() { r.c.Close(); <-r.c.Done() }()
	if f := r.c.Format(); f != (ptypes.VideoFormat{Width: 320, Height: 240, FPS: 25, Pix: ptypes.PixUYVY}) {
		t.Fatalf("format %v", f)
	}
	// Every recorded request was sent; nothing unexpected beyond them.
	for k, n := range pending {
		if n != 0 && k != [2]uint32{idCore, corePong} {
			t.Errorf("unexpected extra client messages %d.%d x%d", k[0], k[1], n)
		}
	}

	// One graph cycle on the recorded layout.
	mapMem := func(memid uint32) shm { return shm(mapTest(t, mems[memid], sizes[memid])) }
	transport.i = 2
	actID, _ := transport.uint()
	actOff, _ := transport.uint()
	act := mapMem(actID)[actOff:]
	setIO.i = 4
	ioMem, _ := setIO.uint()
	ioOff, _ := setIO.uint()
	io := mapMem(ioMem)[ioOff:]
	useBufs.i = 4
	nb, _ := useBufs.int()
	if nb < 1 {
		t.Fatal("no buffers")
	}
	regID, _ := useBufs.uint()
	regOff, _ := useBufs.uint()
	useBufs.uint() // size
	nmetas, _ := useBufs.int()
	metaBytes := 0
	for j := int32(0); j < nmetas; j++ {
		useBufs.id()
		sz, _ := useBufs.uint()
		metaBytes += pad8(int(sz))
	}
	useBufs.int() // ndatas
	dtyp, _ := useBufs.id()
	dataID, _ := useBufs.uint()
	if dtyp != dataMemPtr {
		t.Fatalf("recorded data type %d", dtyp)
	}
	region := mapMem(regID)[regOff:]
	data := region[dataID : dataID+320*2*240]
	for y := 0; y < 240; y++ {
		for x := 0; x < 640; x++ {
			data[y*640+x] = byte(x + y)
		}
	}
	region.store32(metaBytes, 0)
	region.store32(metaBytes+4, 640*240)
	region.store32(metaBytes+8, 640)
	region.store32(metaBytes+12, 0)
	// The last SetActivation (the videotestsrc driver; the earlier one
	// for our own node was removed again) is the live target.
	ta := targets[len(targets)-1]
	ta.i = 0
	tnode, _ := ta.uint()
	ta.next()
	tmem, _ := ta.uint()
	toff, _ := ta.uint()
	tact := mapMem(tmem)[toff:]
	tact.store32(actServerVersion, 1)
	tact.store32(actState0Pending, 1)
	tact.store32(actStatus, statusNotTriggered)
	frames := make(chan string, 4)
	r.c.Start(func(f *ptypes.RawFrame) {
		frames <- fmt.Sprintf("%v %d %d %d", f.Format, f.Strides[0], f.Planes[0][0], f.Planes[0][641])
	})
	io.store32(4, 0)
	io.store32(0, statusHaveData)
	act.store32(actStatus, statusTriggered)
	signalTest(readFd)
	select {
	case got := <-frames:
		if want := "320x240@25 UYVY 640 0 2"; got != want {
			t.Fatalf("frame %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no frame: act %d io %d/%d driver %d", act.load32(actStatus), io.load32(0), io.load32(4), tact.load32(actStatus))
	}
	if !waitEventfd(t, targetFd[tnode], 5*time.Second) {
		t.Fatal("driver not triggered")
	}
	if st := tact.load32(actStatus); st != statusTriggered {
		t.Fatalf("driver status %d", st)
	}
	if st := io.load32(0); st != statusNeedData {
		t.Fatalf("io status %d", st)
	}
}
