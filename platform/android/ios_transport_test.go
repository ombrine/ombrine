//go:build linux || ios

package android

import (
	"image"
	"image/color"
	"net"
	"os"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"browser/platform/internal/hostsvc"
	"browser/platform/internal/ptypes"
)

type iosBufDesc struct {
	addr uint64
	size uint64
}

type iosBuffersMsg struct {
	w, h, stride int
	gen          uint32
	nbuf         uint32
	totalSize    int
	bufs         []iosBufDesc
}

func parseIOSBuffers(t *testing.T, m msg) iosBuffersMsg {
	t.Helper()
	if len(m.fds) != 0 {
		t.Fatalf("iOS BUFFERS carried %d fds, want 0", len(m.fds))
	}
	d := newDec(m.p)
	out := iosBuffersMsg{
		w:         d.i32(),
		h:         d.i32(),
		stride:    d.i32(),
		gen:       d.u32(),
		nbuf:      d.u32(),
		totalSize: d.i32(),
	}
	if !d.ok || out.nbuf != numBuffers {
		t.Fatalf("bad iOS BUFFERS header: %+v ok=%v", out, d.ok)
	}
	for i := uint32(0); i < out.nbuf; i++ {
		out.bufs = append(out.bufs, iosBufDesc{addr: d.u64(), size: d.u64()})
	}
	if !d.ok || len(d.b) != 0 {
		t.Fatalf("bad iOS BUFFERS body: ok=%v trailing=%d", d.ok, len(d.b))
	}
	return out
}

func newSocketpairShell(t *testing.T) (goFD int, sh *fakeShell) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fds[0]), "shell-end")
	fc, err := net.FileConn(f)
	f.Close()
	if err != nil {
		syscall.Close(fds[1])
		t.Fatal(err)
	}
	uc, ok := fc.(*net.UnixConn)
	if !ok {
		fc.Close()
		syscall.Close(fds[1])
		t.Fatal("socketpair end is not UnixConn")
	}
	t.Cleanup(func() { uc.Close() })
	return fds[1], &fakeShell{t: t, c: uc}
}

// TestIOSSocketpairMmapBuffers exercises the iOS transport over a
// socketpair: HELLO handshake, CONFIG, anonymous mmap BUFFERS with
// page-aligned (addr, size) pairs, pixel readback from raw addresses,
// resize keeping old buffers mapped until ACK of the new generation,
// memory warning delivery, and clean disconnect without os.Exit.
func TestIOSSocketpairMmapBuffers(t *testing.T) {
	goFD, sh := newSocketpairShell(t)
	cacheDir := t.TempDir()
	var gotLocales []string
	netChanges := 0

	winCh := make(chan *Window, 1)
	errCh := make(chan error, 1)
	go func() {
		w, err := OpenFD(goFD, OpenOptions{
			InProcess:    true,
			CacheDir:     cacheDir,
			KeyringName:  "iOS Keychain",
			InitialScale: 3.0,
			OnLocales:    func(l []string) { gotLocales = l },
			OnNetwork:    func(string, string, bool) { netChanges++ },
		})
		if err != nil {
			errCh <- err
			return
		}
		winCh <- w
	}()

	// Send HELLO (empty token, as on iOS) and expect HELLO reply.
	sh.send(sHello, new(enc).u32(ProtocolVersion).u32(26).str("").b)
	hm := sh.recv(gHello)
	hd := newDec(hm.p)
	if v := hd.u32(); v != ProtocolVersion {
		t.Fatalf("gHello version = %d, want %d", v, ProtocolVersion)
	}

	// Send initial CONFIG (32x16).
	sh.send(sConfig, configMsg(32, 16))
	var w *Window
	select {
	case err := <-errCh:
		t.Fatal(err)
	case w = <-winCh:
	case <-time.After(5 * time.Second):
		t.Fatal("OpenFD timed out waiting for CONFIG")
	}

	if h := hostsvc.Get(); h == nil || h.Keyring == nil || h.Keyring.Name() != "iOS Keychain" {
		t.Fatalf("unexpected hostsvc keyring: %+v", h)
	}

	// Receive BUFFERS gen 1.
	b1 := parseIOSBuffers(t, sh.recv(gBuffers))
	if b1.w != 32 || b1.h != 16 || b1.stride != 128 || b1.gen != 1 || b1.totalSize != 2*16*128 {
		t.Fatalf("gen 1 BUFFERS mismatch: %+v", b1)
	}
	pageMask := uint64(os.Getpagesize() - 1)
	for i, bd := range b1.bufs {
		if bd.addr == 0 || bd.size != 16*128 {
			t.Fatalf("gen 1 buf %d: bad desc %+v", i, bd)
		}
		if bd.addr&pageMask != 0 {
			t.Errorf("gen 1 buf %d addr %#x is not page-aligned", i, bd.addr)
		}
	}

	// Present a frame and verify pixels are readable directly from the mmap address.
	img := image.NewRGBA(image.Rect(0, 0, 32, 16))
	want := color.RGBA{R: 0x12, G: 0x34, B: 0x56, A: 0xff}
	img.SetRGBA(5, 3, want)
	if err := w.Present(img, img.Rect); err != nil {
		t.Fatal(err)
	}
	fm1 := sh.recv(gFrame)
	fd1 := newDec(fm1.p)
	fGen, fBuf := fd1.u32(), fd1.u32()
	if fGen != 1 || fBuf >= numBuffers {
		t.Fatalf("FRAME gen=%d buf=%d", fGen, fBuf)
	}
	// Verify BUFFERS addr matches the off-heap mmap base and read the pixel.
	mp := w.bufs.(*mmapPool)
	w.mu.Lock()
	bufSlice := mp.cur[fBuf]
	w.mu.Unlock()
	if gotAddr := uint64(uintptr(unsafe.Pointer(&bufSlice[0]))); gotAddr != b1.bufs[fBuf].addr {
		t.Fatalf("BUFFERS addr %#x != mmap base %#x", b1.bufs[fBuf].addr, gotAddr)
	}
	if uint64(len(bufSlice)) != b1.bufs[fBuf].size {
		t.Fatalf("BUFFERS size %d != mmap len %d", b1.bufs[fBuf].size, len(bufSlice))
	}
	off := 3*b1.stride + 5*4
	gotPx := color.RGBA{bufSlice[off], bufSlice[off+1], bufSlice[off+2], bufSlice[off+3]}
	if gotPx != want {
		t.Fatalf("pixel at mmap addr = %v, want %v", gotPx, want)
	}
	sh.send(sAck, new(enc).u32(fGen).u32(fBuf).b)

	// Resize to 48x24: gen 1 MUST remain retired (not yet unmapped) until gen 2 is ACKed.
	sh.send(sConfig, configMsg(48, 24))
	b2 := parseIOSBuffers(t, sh.recv(gBuffers))
	if b2.w != 48 || b2.h != 24 || b2.gen != 2 {
		t.Fatalf("gen 2 BUFFERS mismatch: %+v", b2)
	}
	nextEvent(t, w, func(e ptypes.Event) bool {
		re, ok := e.(ptypes.ResizeEvent)
		return ok && re.W == 48 && re.H == 24
	})

	w.mu.Lock()
	retiredBeforeAck := len(mp.retired)
	w.mu.Unlock()
	if retiredBeforeAck != 1 {
		t.Fatalf("retired gens before gen 2 ACK = %d, want 1", retiredBeforeAck)
	}
	// Gen 1 mapping is still readable until gen 2 ACK arrives.
	if bufSlice[off] != want.R {
		t.Fatalf("gen 1 pixel changed before gen 2 ACK")
	}

	// Present a gen 2 frame and ACK it -> gen 1 MUST now be unmapped.
	img2 := image.NewRGBA(image.Rect(0, 0, 48, 24))
	img2.SetRGBA(1, 1, color.RGBA{R: 0xaa, G: 0xbb, B: 0xcc, A: 0xff})
	if err := w.Present(img2, img2.Rect); err != nil {
		t.Fatal(err)
	}
	fm2 := sh.recv(gFrame)
	fd2 := newDec(fm2.p)
	g2, bi2 := fd2.u32(), fd2.u32()
	if g2 != 2 {
		t.Fatalf("expected gen 2 frame, got %d", g2)
	}
	sh.send(sAck, new(enc).u32(g2).u32(bi2).b)

	// Wait for the ACK to be processed and gen 1 unmapped.
	deadline := time.Now().Add(2 * time.Second)
	for {
		w.mu.Lock()
		n := len(mp.retired)
		w.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("gen 1 was not unmapped after gen 2 ACK (retired=%d)", n)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Memory warning callback emits MemoryCritical immediately.
	NotifyMemoryWarning()
	nextEvent(t, w, func(e ptypes.Event) bool {
		me, ok := e.(ptypes.MemoryPressureEvent)
		return ok && me.Level == ptypes.MemoryCritical
	})

	// LOCALES and NETWORK route through iOS callbacks.
	sh.send(sLocales, new(enc).str("de-DE,en-US").b)
	sh.send(sNetwork, new(enc).str("").str("off").u32(1).b)

	// Close shell end -> Window closes cleanly without os.Exit, unmaps all buffers.
	sh.c.Close()
	select {
	case <-w.runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("window did not shut down after socket close")
	}
	if len(gotLocales) != 2 || gotLocales[0] != "de-DE" || netChanges != 1 {
		t.Errorf("callbacks: locales=%v netChanges=%d", gotLocales, netChanges)
	}
	w.mu.Lock()
	if len(mp.cur) != 0 || len(mp.retired) != 0 {
		t.Errorf("buffers not unmapped on close: cur=%d retired=%d", len(mp.cur), len(mp.retired))
	}
	w.mu.Unlock()
}

// TestMmapPoolRetiredBound verifies that rapid unacknowledged resizes
// hit the bounded retired-generation cap rather than exhausting memory.
func TestMmapPoolRetiredBound(t *testing.T) {
	goFD, sh := newSocketpairShell(t)
	c, err := dialFD(goFD)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown()
	// Drain writes on shell end so send never blocks.
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := sh.c.Read(buf); err != nil {
				return
			}
		}
	}()
	p := newMmapPool()
	defer p.close()
	// First alloc + maxRetiredGens resizes succeed.
	for g := uint32(1); g <= maxRetiredGens+1; g++ {
		if err := p.alloc(c, 16, 16, 64, g); err != nil {
			t.Fatalf("alloc gen %d failed unexpectedly: %v", g, err)
		}
	}
	// Next unacknowledged resize must be rejected by the bound.
	if err := p.alloc(c, 16, 16, 64, maxRetiredGens+2); err == nil {
		t.Fatal("alloc beyond maxRetiredGens succeeded, want error")
	}
	// After ACK of the latest gen, retired generations are unmapped and alloc works again.
	p.onAck(maxRetiredGens + 1)
	if len(p.retired) != 0 {
		t.Fatalf("retired = %d after ACK, want 0", len(p.retired))
	}
	if err := p.alloc(c, 16, 16, 64, maxRetiredGens+2); err != nil {
		t.Fatalf("alloc after ACK failed: %v", err)
	}
}
