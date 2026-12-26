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

func resetRetainedMmapForTest(t *testing.T) {
	t.Helper()
	clear := func() {
		retainedMu.Lock()
		bufs := retainedBufs
		retainedBufs = nil
		retainedGens = 0
		retainedBytes = 0
		retainedMu.Unlock()
		for _, b := range bufs {
			_ = syscall.Munmap(b)
		}
	}
	clear()
	t.Cleanup(clear)
}

func retainedMmapStats() (gens, totalBytes int) {
	retainedMu.Lock()
	defer retainedMu.Unlock()
	return retainedGens, retainedBytes
}

// TestIOSSocketpairMmapBuffers exercises the iOS transport over a
// socketpair: HELLO handshake, CONFIG, anonymous mmap BUFFERS with
// page-aligned (addr, size) pairs, pixel readback from raw addresses,
// resize keeping old buffers mapped until ACK of the new generation,
// memory warning delivery, and clean disconnect retaining remaining
// mappings without os.Exit.
func TestIOSSocketpairMmapBuffers(t *testing.T) {
	resetRetainedMmapForTest(t)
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
	want2 := color.RGBA{R: 0xaa, G: 0xbb, B: 0xcc, A: 0xff}
	img2.SetRGBA(1, 1, want2)
	if err := w.Present(img2, img2.Rect); err != nil {
		t.Fatal(err)
	}
	fm2 := sh.recv(gFrame)
	fd2 := newDec(fm2.p)
	g2, bi2 := fd2.u32(), fd2.u32()
	if g2 != 2 {
		t.Fatalf("expected gen 2 frame, got %d", g2)
	}
	w.mu.Lock()
	buf2Slice := mp.cur[bi2]
	w.mu.Unlock()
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

	// Close shell end -> Window closes cleanly without os.Exit and detaches
	// its pool while keeping gen 2 mapped so Swift readers cannot fault.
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
		t.Errorf("pool not detached on close: cur=%d retired=%d", len(mp.cur), len(mp.retired))
	}
	w.mu.Unlock()
	if rGens, _ := retainedMmapStats(); rGens != 1 {
		t.Fatalf("retained gens after disconnect = %d, want 1", rGens)
	}
	off2 := 1*b2.stride + 1*4
	gotPx2 := color.RGBA{buf2Slice[off2], buf2Slice[off2+1], buf2Slice[off2+2], buf2Slice[off2+3]}
	if gotPx2 != want2 {
		t.Fatalf("gen 2 pixel after disconnect = %v, want %v", gotPx2, want2)
	}
}

// TestMmapPoolRetiredBound verifies that rapid unacknowledged resizes
// hit the bounded retired-generation cap rather than exhausting memory.
func TestMmapPoolRetiredBound(t *testing.T) {
	resetRetainedMmapForTest(t)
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

// TestMmapPoolDisconnectRetainsBuffers verifies that neither a shell-initiated
// nor a Go-initiated disconnect unmaps active or unacknowledged retired
// buffers, so Swift readers (retained CGImages, queued FRAMEs, in-progress
// copies) cannot fault on unmapped memory.
func TestMmapPoolDisconnectRetainsBuffers(t *testing.T) {
	resetRetainedMmapForTest(t)

	for _, goInitiated := range []bool{false, true} {
		name := "shell-close"
		if goInitiated {
			name = "go-close"
		}
		t.Run(name, func(t *testing.T) {
			resetRetainedMmapForTest(t)
			goFD, sh := newSocketpairShell(t)

			winCh := make(chan *Window, 1)
			errCh := make(chan error, 1)
			go func() {
				w, err := OpenFD(goFD, OpenOptions{InProcess: true, CacheDir: t.TempDir()})
				if err != nil {
					errCh <- err
					return
				}
				winCh <- w
			}()

			sh.send(sHello, new(enc).u32(ProtocolVersion).u32(26).str("").b)
			sh.recv(gHello)
			sh.send(sConfig, configMsg(32, 16))

			var w *Window
			select {
			case err := <-errCh:
				t.Fatal(err)
			case w = <-winCh:
			case <-time.After(5 * time.Second):
				t.Fatal("OpenFD timed out")
			}

			b1 := parseIOSBuffers(t, sh.recv(gBuffers))
			img1 := image.NewRGBA(image.Rect(0, 0, 32, 16))
			want1 := color.RGBA{R: 0x33, G: 0x66, B: 0x99, A: 0xff}
			img1.SetRGBA(2, 1, want1)
			if err := w.Present(img1, img1.Rect); err != nil {
				t.Fatal(err)
			}
			fm1 := sh.recv(gFrame)
			fd1 := newDec(fm1.p)
			_, bi1 := fd1.u32(), fd1.u32()

			mp := w.bufs.(*mmapPool)
			w.mu.Lock()
			gen1Slice := mp.cur[bi1]
			w.mu.Unlock()

			// Resize to gen 2 without ACKing gen 2 so gen 1 stays retired.
			sh.send(sConfig, configMsg(40, 20))
			b2 := parseIOSBuffers(t, sh.recv(gBuffers))
			nextEvent(t, w, func(e ptypes.Event) bool {
				re, ok := e.(ptypes.ResizeEvent)
				return ok && re.W == 40 && re.H == 20
			})
			img2 := image.NewRGBA(image.Rect(0, 0, 40, 20))
			want2 := color.RGBA{R: 0xde, G: 0xad, B: 0xbe, A: 0xff}
			img2.SetRGBA(4, 3, want2)
			if err := w.Present(img2, img2.Rect); err != nil {
				t.Fatal(err)
			}
			// Leave the gen 2 FRAME unread/unacked when closing.
			w.mu.Lock()
			gen2Slice := mp.cur[0]
			w.mu.Unlock()

			if goInitiated {
				w.Close()
			} else {
				sh.c.Close()
			}
			select {
			case <-w.runDone:
			case <-time.After(5 * time.Second):
				t.Fatal("window did not shut down")
			}

			// Both gen 1 (retired) and gen 2 (current) MUST remain mapped and readable.
			rGens, _ := retainedMmapStats()
			if rGens != 2 {
				t.Fatalf("retained gens = %d, want 2", rGens)
			}
			off1 := 1*b1.stride + 2*4
			got1 := color.RGBA{gen1Slice[off1], gen1Slice[off1+1], gen1Slice[off1+2], gen1Slice[off1+3]}
			if got1 != want1 {
				t.Fatalf("gen 1 pixel after disconnect = %v, want %v", got1, want1)
			}
			off2 := 3*b2.stride + 4*4
			got2 := color.RGBA{gen2Slice[off2], gen2Slice[off2+1], gen2Slice[off2+2], gen2Slice[off2+3]}
			if got2 != want2 {
				t.Fatalf("gen 2 pixel after disconnect = %v, want %v", got2, want2)
			}
		})
	}
}

// TestMmapPoolReconnectBound verifies that repeated connect/disconnect cycles
// cannot grow retained mmap memory past maxRetiredGens / maxRetiredBytes.
func TestMmapPoolReconnectBound(t *testing.T) {
	resetRetainedMmapForTest(t)

	var kept [][]byte
	for i := 0; i < maxRetiredGens; i++ {
		goFD, sh := newSocketpairShell(t)
		c, err := dialFD(goFD)
		if err != nil {
			t.Fatal(err)
		}
		go func(uc *net.UnixConn) {
			buf := make([]byte, 4096)
			for {
				if _, err := uc.Read(buf); err != nil {
					return
				}
			}
		}(sh.c)
		p := newMmapPool()
		if err := p.alloc(c, 16, 16, 64, 1); err != nil {
			c.shutdown()
			t.Fatalf("reconnect %d alloc failed: %v", i, err)
		}
		p.cur[0][0] = byte(i + 1)
		kept = append(kept, p.cur[0])
		p.close()
		c.shutdown()
	}

	if rGens, _ := retainedMmapStats(); rGens != maxRetiredGens {
		t.Fatalf("retained gens = %d, want %d", rGens, maxRetiredGens)
	}
	for i, b := range kept {
		if b[0] != byte(i+1) {
			t.Fatalf("retained buf %d corrupted: got %d, want %d", i, b[0], i+1)
		}
	}

	// Next reconnect MUST be rejected by the retained-generation bound.
	goFD, sh := newSocketpairShell(t)
	c, err := dialFD(goFD)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown()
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
	if err := p.alloc(c, 16, 16, 64, 1); err == nil {
		t.Fatal("alloc beyond maxRetiredGens across reconnects succeeded, want error")
	}

	// Also verify the retained-byte cap across reconnects.
	resetRetainedMmapForTest(t)
	retainedMu.Lock()
	retainedGens = 1
	retainedBytes = maxRetiredBytes - 1024
	retainedMu.Unlock()
	if err := p.alloc(c, 16, 16, 64, 1); err == nil {
		t.Fatal("alloc beyond maxRetiredBytes across reconnects succeeded, want error")
	}
}

// LOGIN_HINT precedes the TEXT_INPUT of a sign-in field, and LOGIN_FILL
// comes back as an event (iOS AutoFill).
func TestIOSLoginHintAndFill(t *testing.T) {
	resetRetainedMmapForTest(t)
	goFD, sh := newSocketpairShell(t)
	winCh := make(chan *Window, 1)
	go func() {
		w, err := OpenFD(goFD, OpenOptions{InProcess: true, CacheDir: t.TempDir(), InitialScale: 3})
		if err != nil {
			t.Error(err)
		}
		winCh <- w
	}()
	sh.send(sHello, new(enc).u32(ProtocolVersion).u32(0).str("").b)
	sh.recv(gHello)
	sh.send(sConfig, configMsg(32, 16))
	w := <-winCh
	if w == nil {
		t.FailNow()
	}
	defer w.Close()
	st := ptypes.TextInputState{Kind: ptypes.TextInputText, CompStart: -1, CompEnd: -1,
		Login: ptypes.LoginHint{Field: ptypes.LoginUsername, Pair: true, Origin: "https://example.org", Seq: 7}}
	w.SetTextInputState(st)
	d := newDec(sh.recv(gLoginHint).p)
	if f, p, q, o := d.u32(), d.u32(), d.u32(), d.str(1024); !d.ok || f != 1 || p != 1 || q != 7 || o != "https://example.org" {
		t.Errorf("LOGIN_HINT %d %d %d %q", f, p, q, o)
	}
	sh.recv(gTextInput)
	st.Login = ptypes.LoginHint{} // the same field description otherwise
	w.SetTextInputState(st)
	if d := newDec(sh.recv(gLoginHint).p); d.u32() != 0 {
		t.Error("the hint was not cleared")
	}
	sh.recv(gTextInput)

	sh.send(sLoginFill, new(enc).u32(7).u32(9).str("bad field").b)
	sh.send(sLoginFill, new(enc).u32(7).u32(2).str("s3cret").b)
	e := nextEvent(t, w, func(e ptypes.Event) bool { _, ok := e.(ptypes.LoginFillEvent); return ok })
	if e != (ptypes.LoginFillEvent{Seq: 7, Field: ptypes.LoginPassword, Value: "s3cret"}) {
		t.Errorf("event %+v", e)
	}
}

// Text for a sign-in field names the field: it is typed only while the
// shell's last description is of that field, and a field that takes over
// without the user closes the keyboard first.
func TestIOSLoginTextBound(t *testing.T) {
	resetRetainedMmapForTest(t)
	goFD, sh := newSocketpairShell(t)
	winCh := make(chan *Window, 1)
	go func() {
		w, err := OpenFD(goFD, OpenOptions{InProcess: true, CacheDir: t.TempDir(), InitialScale: 3})
		if err != nil {
			t.Error(err)
		}
		winCh <- w
	}()
	sh.send(sHello, new(enc).u32(ProtocolVersion).u32(0).str("").b)
	sh.recv(gHello)
	sh.send(sConfig, configMsg(32, 16))
	w := <-winCh
	if w == nil {
		t.FailNow()
	}
	defer w.Close()
	key := func() ptypes.KeyEvent {
		return nextEvent(t, w, func(e ptypes.Event) bool { k, ok := e.(ptypes.KeyEvent); return ok && k.Down }).(ptypes.KeyEvent)
	}
	st := ptypes.TextInputState{Kind: ptypes.TextInputPassword, CompStart: -1, CompEnd: -1,
		Login: ptypes.LoginHint{Field: ptypes.LoginPassword, Pair: true, Origin: "https://example.org", Seq: 7}}
	w.SetTextInputState(st)
	sh.recv(gLoginHint)
	sh.recv(gTextInput)
	sh.send(sLoginText, new(enc).u32(7).str("one").b)
	if k := key(); k.Text != "one" || k.Login != 7 {
		t.Errorf("text for the focused field: %+v", k)
	}
	st.Login.Origin, st.Login.Seq = "https://evil.example", 8
	w.SetTextInputState(st)
	sh.recv(gLoginHint)
	if d := newDec(sh.recv(gTextInput).p); d.u32() != uint32(ptypes.TextInputNone) {
		t.Error("the keyboard stayed open for another sign-in field")
	}
	if d := newDec(sh.recv(gLoginHint).p); d.u32() != 2 || d.u32() != 1 || d.u32() != 8 {
		t.Error("no hint for the new field")
	}
	if d := newDec(sh.recv(gTextInput).p); d.u32() != uint32(ptypes.TextInputPassword) || d.u32() == 99 || d.u32()&tiShow != 0 {
		t.Error("the new field opened the keyboard")
	}
	sh.send(sLoginText, new(enc).u32(7).str("stale").b)
	sh.send(sLoginText, new(enc).u32(0).str("none").b)
	sh.send(sLoginText, new(enc).u32(8).str("two").b)
	if k := key(); k.Text != "two" || k.Login != 8 {
		t.Errorf("after stale text: %+v", k)
	}
}

// Which field gets the keyboard and the text after a sign-in field: one of
// the same page as ever, one of another page only after a new tap.
func TestIOSLoginOtherPage(t *testing.T) {
	resetRetainedMmapForTest(t)
	goFD, sh := newSocketpairShell(t)
	winCh := make(chan *Window, 1)
	go func() {
		w, err := OpenFD(goFD, OpenOptions{InProcess: true, CacheDir: t.TempDir(), InitialScale: 3})
		if err != nil {
			t.Error(err)
		}
		winCh <- w
	}()
	sh.send(sHello, new(enc).u32(ProtocolVersion).u32(0).str("").b)
	sh.recv(gHello)
	sh.send(sConfig, configMsg(32, 16))
	w := <-winCh
	if w == nil {
		t.FailNow()
	}
	defer w.Close()
	tap := func() {
		w.mu.Lock()
		w.lastTap = time.Now()
		w.mu.Unlock()
	}
	field := func(seq uint32, doc uint64) ptypes.TextInputState {
		return ptypes.TextInputState{Kind: ptypes.TextInputPassword, CompStart: -1, CompEnd: -1, Doc: doc,
			Login: ptypes.LoginHint{Field: ptypes.LoginPassword, Origin: "https://example.org", Seq: seq}}
	}
	want := func(what string, kind ptypes.TextInputKind, show bool) {
		t.Helper()
		d := newDec(sh.recv(gTextInput).p)
		k, _, flags := d.u32(), d.u32(), d.u32()
		if k != uint32(kind) || flags&tiShow != 0 != show {
			t.Errorf("%s: kind %d flags %d, want kind %d show %v", what, k, flags, kind, show)
		}
	}
	none := ptypes.TextInputState{CompStart: -1, CompEnd: -1}
	tap()
	w.SetTextInputState(field(1, 1))
	want("tapped", ptypes.TextInputPassword, true)
	w.SetTextInputState(field(2, 1))
	want("next field of the page", ptypes.TextInputPassword, true)
	sh.send(sLoginText, new(enc).u32(1).str("late").b)
	k := nextEvent(t, w, func(e ptypes.Event) bool { k, ok := e.(ptypes.KeyEvent); return ok && k.Down }).(ptypes.KeyEvent)
	if k.Text != "late" || k.Login != 1 {
		t.Errorf("text for the field before: %+v", k)
	}
	// the page goes elsewhere within the tap's time
	w.TextInputGesture()
	w.SetTextInputState(field(3, 2))
	want("another page closes the keyboard", ptypes.TextInputNone, false)
	want("and does not open it", ptypes.TextInputPassword, false)
	sh.send(sLoginText, new(enc).u32(2).str("stale").b)
	sh.send(sLoginText, new(enc).u32(3).str("new").b)
	k = nextEvent(t, w, func(e ptypes.Event) bool { k, ok := e.(ptypes.KeyEvent); return ok && k.Down }).(ptypes.KeyEvent)
	if k.Text != "new" {
		t.Errorf("after stale text: %+v", k)
	}
	// also when no field had the focus in between
	tap()
	w.SetTextInputState(none)
	want("blurred", ptypes.TextInputNone, false)
	w.SetTextInputState(field(4, 3))
	want("another page after a blur", ptypes.TextInputPassword, false)
	w.SetTextInputState(none)
	want("blurred again", ptypes.TextInputNone, false)
	tap()
	w.SetTextInputState(field(5, 4))
	want("a tap on the other page", ptypes.TextInputPassword, true)
	bar := none
	bar.Kind = ptypes.TextInputSearch
	w.SetTextInputState(bar)
	want("the address bar", ptypes.TextInputSearch, true)

	// a second page with two sign-in fields: the first one's loss of the
	// focus does not make the old tap count for that page
	tap()
	w.SetTextInputState(field(6, 5))
	want("tapped again", ptypes.TextInputPassword, true)
	w.SetTextInputState(field(7, 6))
	want("the second page closes the keyboard", ptypes.TextInputNone, false)
	want("its first field", ptypes.TextInputPassword, false)
	w.SetTextInputState(field(8, 6))
	want("its first field is gone", ptypes.TextInputNone, false)
	want("its second field", ptypes.TextInputPassword, false)
	w.TextInputGesture()
	w.SetTextInputState(field(9, 6))
	want("its second field is gone", ptypes.TextInputNone, false)
	want("its third field, with a gesture", ptypes.TextInputPassword, false)
	w.SetTextInputState(field(10, 7))
	want("a third page closes the keyboard", ptypes.TextInputNone, false)
	want("a third page", ptypes.TextInputPassword, false)
	tap()
	w.SetTextInputState(field(11, 7))
	want("a tap on the third page", ptypes.TextInputPassword, true)

	// from the sign-in field to a plain one of the page, then to another
	// page's field of the same kind
	plain := field(0, 7)
	plain.Login = ptypes.LoginHint{}
	w.SetTextInputState(plain)
	want("a plain field of the page", ptypes.TextInputPassword, true)
	plain.Doc = 8
	w.SetTextInputState(plain)
	want("another page's plain field closes the keyboard", ptypes.TextInputNone, false)
	want("another page's plain field", ptypes.TextInputPassword, false)
	plain.Rect = image.Rect(1, 1, 2, 9)
	w.SetTextInputState(plain)
	want("its caret moves", ptypes.TextInputPassword, false)

	// a page editable known by its caret only
	tap()
	w.SetTextInputState(field(12, 8))
	want("tapped once more", ptypes.TextInputPassword, true)
	w.SetPageTextInputRect(image.Rect(1, 1, 2, 9), 8)
	want("the page's caret", ptypes.TextInputText, true)
	w.SetPageTextInputRect(image.Rect(1, 1, 2, 9), 9)
	want("another page's caret closes the keyboard", ptypes.TextInputNone, false)
	want("another page's caret", ptypes.TextInputText, false)
	tap()
	w.SetPageTextInputRect(image.Rect(1, 1, 2, 9), 9)
	want("a tap there", ptypes.TextInputText, true)
}
