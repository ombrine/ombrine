//go:build linux

package android

import (
	"bytes"
	"fmt"
	"image"
	"io"
	"net"
	"testing"
	"time"

	"browser/platform/internal/hostsvc"
	"browser/platform/internal/ptypes"
)

func newPipe(token string) (*io.PipeReader, *io.PipeWriter) {
	pr, pw := io.Pipe()
	go func() {
		_, _ = fmt.Fprintln(pw, token)
		_ = pw.Close()
	}()
	return pr, pw
}

func dialFakeShell(t *testing.T, path, token string, out chan<- *fakeShell) {
	for i := 0; i < 500; i++ {
		c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
		if err == nil {
			s := &fakeShell{t: t, c: c}
			s.send(sHello, new(enc).u32(ProtocolVersion).u32(37).str(token).b)
			s.recv(gHello)
			s.send(sConfig, configMsg(64, 32))
			out <- s
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	out <- nil
}

func TestEncodeVideoLayersBoundsAndValidation(t *testing.T) {
	// 6 layers with zero ID, duplicate ID, negative/huge coords, and inverted rect.
	in := []ptypes.VideoLayer{
		{ID: 0, Dst: image.Rect(0, 0, 100, 100), Clip: image.Rect(0, 0, 100, 100), Visible: true},
		{ID: 1, Dst: image.Rect(-50, 20, 450, 320), Clip: image.Rect(0, 20, 400, 300), Visible: true, Z: 2},
		{ID: 1, Dst: image.Rect(0, 0, 50, 50), Clip: image.Rect(0, 0, 50, 50), Visible: true, Z: 9}, // duplicate ID skipped
		{ID: 2, Dst: image.Rectangle{Min: image.Pt(-99999, 99999), Max: image.Pt(-50000, -100)}, Clip: image.Rect(-10, -10, 99999, 99999), Visible: true, Z: 0},
		{ID: 3, Dst: image.Rect(0, 0, 100, 100), Clip: image.Rect(0, 0, 100, 100), Visible: true, Z: 1},
		{ID: 4, Dst: image.Rect(0, 0, 100, 100), Clip: image.Rect(0, 0, 100, 100), Visible: true, Z: 2},
		{ID: 5, Dst: image.Rect(0, 0, 100, 100), Clip: image.Rect(0, 0, 100, 100), Visible: true, Z: 3},
		{ID: 6, Dst: image.Rect(0, 0, 100, 100), Clip: image.Rect(0, 0, 100, 100), Visible: true, Z: 4}, // exceeds MaxVideoLayers=4
	}
	b := encodeVideoLayers(in)
	d := newDec(b)
	n := d.u32()
	if n != ptypes.MaxVideoLayers {
		t.Fatalf("encoded count = %d, want %d", n, ptypes.MaxVideoLayers)
	}
	// Layer 1
	if id := d.u32(); id != 1 {
		t.Fatalf("layer[0].id = %d, want 1", id)
	}
	dx0, dy0, dx1, dy1 := d.i32(), d.i32(), d.i32(), d.i32()
	cx0, cy0, cx1, cy1 := d.i32(), d.i32(), d.i32(), d.i32()
	flags, z := d.u32(), d.i32()
	if dx0 != -50 || dy0 != 20 || dx1 != 450 || dy1 != 320 {
		t.Errorf("layer 1 dst = (%d,%d)-(%d,%d)", dx0, dy0, dx1, dy1)
	}
	if cx0 != 0 || cy0 != 20 || cx1 != 400 || cy1 != 300 || flags != videoLayerFlagVisible || z != 2 {
		t.Errorf("layer 1 clip/flags/z = (%d,%d)-(%d,%d) flags=%d z=%d", cx0, cy0, cx1, cy1, flags, z)
	}
	// Layer 2: inverted dy1 clamped to dy0 -> visible bit cleared
	if id := d.u32(); id != 2 {
		t.Fatalf("layer[1].id = %d, want 2", id)
	}
	dx0, dy0, dx1, dy1 = d.i32(), d.i32(), d.i32(), d.i32()
	cx0, cy0, cx1, cy1 = d.i32(), d.i32(), d.i32(), d.i32()
	flags, _ = d.u32(), d.i32()
	if dx0 != videoMinCoord || dy0 != videoMaxCoord || dy1 != dy0 {
		t.Errorf("layer 2 clamped dst = (%d,%d)-(%d,%d)", dx0, dy0, dx1, dy1)
	}
	if cx0 != 0 || cy0 != 0 || cx1 != maxDim || cy1 != maxDim {
		t.Errorf("layer 2 clamped clip = (%d,%d)-(%d,%d)", cx0, cy0, cx1, cy1)
	}
	if flags != 0 {
		t.Errorf("layer 2 flags = %d, want 0 (empty dst forces invisible)", flags)
	}
	// Layers 3 and 4 present; 5 and 6 dropped by MaxVideoLayers cap.
	for _, wantID := range []uint32{3, 4} {
		if id := d.u32(); id != wantID {
			t.Fatalf("got id %d, want %d", id, wantID)
		}
		for i := 0; i < 10; i++ {
			_ = d.u32()
		}
	}
	if !d.ok || len(d.b) != 0 {
		t.Errorf("decoder state ok=%v rem=%d", d.ok, len(d.b))
	}
}

func TestEncodeVideoLayersDeterministic(t *testing.T) {
	a := encodeVideoLayers([]ptypes.VideoLayer{{ID: 7, Dst: image.Rect(10, 20, 310, 220), Clip: image.Rect(10, 20, 310, 220), Visible: true}})
	b := encodeVideoLayers([]ptypes.VideoLayer{{ID: 7, Dst: image.Rect(10, 20, 310, 220), Clip: image.Rect(10, 20, 310, 220), Visible: true}})
	if !bytes.Equal(a, b) {
		t.Fatal("encoding not deterministic")
	}
	empty := encodeVideoLayers(nil)
	if !bytes.Equal(empty, []byte{0, 0, 0, 0}) {
		t.Fatalf("empty encoding = %x, want 00000000", empty)
	}
}

func TestWindowSetVideoLayersDedup(t *testing.T) {
	exitAfterLoss.Store(0)
	dir := t.TempDir()
	path := dir + "/vl.sock"
	token := "11223344556677889900aabbccddeeff"
	pr, pw := newPipe(token)
	shc := make(chan *fakeShell, 1)
	go dialFakeShell(t, path, token, shc)
	w, err := openAt(path, pr)
	if err != nil {
		t.Fatal(err)
	}
	sh := <-shc
	if sh == nil {
		t.Fatal("fake shell did not connect")
	}
	t.Cleanup(func() {
		sh.c.Close()
		w.Close()
		<-w.runDone
		hostsvc.Set(nil)
	})
	_ = pw

	l1 := []ptypes.VideoLayer{{ID: 1, Dst: image.Rect(0, 10, 64, 30), Clip: image.Rect(0, 10, 64, 30), Visible: true}}
	w.SetVideoLayers(l1)
	w.SetVideoLayers(l1) // identical: must be deduplicated
	l2 := []ptypes.VideoLayer{{ID: 1, Dst: image.Rect(0, 12, 64, 32), Clip: image.Rect(0, 12, 64, 32), Visible: true}}
	w.SetVideoLayers(l2)

	m1 := sh.recv(gVideoLayers)
	m2 := sh.recv(gVideoLayers)
	if !bytes.Equal(m1.p, encodeVideoLayers(l1)) {
		t.Errorf("first G_VIDEO_LAYERS payload mismatch")
	}
	if !bytes.Equal(m2.p, encodeVideoLayers(l2)) {
		t.Errorf("second G_VIDEO_LAYERS payload mismatch (dedup failed?)")
	}
}
