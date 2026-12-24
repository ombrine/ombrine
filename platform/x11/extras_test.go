package x11

import (
	"bytes"
	"image"
	"image/color"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseXftDPI(t *testing.T) {
	for _, tc := range []struct {
		in  string
		dpi float64
		ok  bool
	}{
		{"Xft.dpi:\t192\n", 192, true},
		{"Xft.antialias:\t1\nXft.dpi: 144\nXft.hinting:\t1\n", 144, true},
		{"Xft.dpi:96\nXft.dpi:120", 120, true},
		{"*dpi: 192\n", 0, false},
		{"Xft.dpi:\tabc\n", 0, false},
		{"Xft.dpi:\t-5\nXft.dpi: NaN\nXft.dpi: 1e9", 0, false},
		{"", 0, false},
		{"Xft.dpix: 192", 0, false},
	} {
		dpi, ok := parseXftDPI([]byte(tc.in))
		if dpi != tc.dpi || ok != tc.ok {
			t.Errorf("%q: got %v,%v want %v,%v", tc.in, dpi, ok, tc.dpi, tc.ok)
		}
	}
	if clampScale(100) != maxScale || clampScale(0.1) != minScale || clampScale(-1) != 1 || clampScale(1.5) != 1.5 {
		t.Error("clampScale")
	}
	t.Setenv("BROWSER_SCALE", "2.5")
	if s, ok := envScale(); !ok || s != 2.5 {
		t.Error("envScale")
	}
	t.Setenv("BROWSER_SCALE", "Inf")
	if _, ok := envScale(); ok {
		t.Error("envScale Inf")
	}
}

func TestIconEncoding(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 1))
	img.SetRGBA(0, 0, color.RGBA{0x80, 0x40, 0x00, 0x80}) // premultiplied half-alpha
	img.SetRGBA(1, 0, color.RGBA{0x11, 0x22, 0x33, 0xff})
	b := encodeNetWMIcon([]*image.RGBA{img})
	if len(b) != 4*4 || le.Uint32(b) != 2 || le.Uint32(b[4:]) != 1 {
		t.Fatalf("header %x", b)
	}
	if p := le.Uint32(b[8:]); p != 0x80ff8000 {
		t.Errorf("pixel 0 %#x", p)
	}
	if p := le.Uint32(b[12:]); p != 0xff112233 {
		t.Errorf("pixel 1 %#x", p)
	}
	// the default icon is the logo at every size, each as width,
	// height and width*height ARGB cardinals
	icons := defaultIcons(1 << 30)
	if len(icons) != len(defaultIconSizes) {
		t.Fatalf("%d default icons, want %d", len(icons), len(defaultIconSizes))
	}
	prop := encodeNetWMIcon(icons)
	off := 0
	for _, n := range defaultIconSizes {
		if off+8 > len(prop) || le.Uint32(prop[off:]) != uint32(n) || le.Uint32(prop[off+4:]) != uint32(n) {
			t.Fatalf("icon %d: bad header at %d", n, off)
		}
		px := prop[off+8:]
		corner, centre := le.Uint32(px), le.Uint32(px[4*(n/8*n+n/2):])
		if corner>>24 != 0 || centre>>24 != 0xff {
			t.Errorf("icon %d: corner %#x, disc %#x", n, corner, centre)
		}
		off += 8 + 4*n*n
	}
	if off != len(prop) || 24+len(prop) > 65535*4 {
		t.Errorf("property is %d bytes (parsed %d), must fit a core request", len(prop), off)
	}
	if small := defaultIcons(48); len(small) != 4 || small[3].Bounds().Dx() != 48 {
		t.Errorf("defaultIcons(48): %d icons", len(small))
	}
	// 16 px is the logo's dedicated drawing, Ink disc (#102B40) opaque
	if p := icons[0].RGBAAt(8, 2); p != (color.RGBA{0x10, 0x2b, 0x40, 0xff}) {
		t.Errorf("16 px icon disc colour %v", p)
	}
	src := image.NewRGBA(image.Rect(10, 10, 13, 1000))
	for i := range src.Pix {
		src.Pix[i] = 0xff
	}
	if s := scaleIcon(src, 48); s.RGBAAt(47, 47) != (color.RGBA{255, 255, 255, 255}) {
		t.Errorf("scaleIcon %v", s.RGBAAt(47, 47))
	}
}

// incrServer is a fake X server that owns a selection and answers our
// ConvertSelection with an INCR transfer of data split into chunks.
func incrServer(t *testing.T, data []byte, chunk int, mode string) *conn {
	t.Helper()
	c, err := fakeServer(t, func(srv net.Conn) {
		var wmu sync.Mutex
		write := func(b []byte) { wmu.Lock(); srv.Write(b); wmu.Unlock() }
		notify := func() {
			ev := make([]byte, 32)
			ev[0] = evPropertyNotify
			le.PutUint32(ev[4:], 0x200001)
			le.PutUint32(ev[8:], 320)
			write(ev) // state 0 = NewValue
		}
		seq, step, off := 0, 0, 0
		for {
			b, err := readReq(srv)
			if err != nil {
				return
			}
			seq++
			switch b[0] {
			case opConvertSelection:
				// The owner writes the INCR header, then notifies.
				notify()
				ev := make([]byte, 32)
				ev[0] = evSelectionNotify
				copy(ev[8:], b[4:20])
				write(ev)
			case opGetProperty:
				var typ, after uint32
				var val []byte
				format := byte(8)
				switch {
				case step == 0:
					typ, format, val = 313, 32, u32list(uint32(len(data)))
				case mode == "after":
					typ, val, after = 305, []byte("abcd"), 100
				default:
					n := min(chunk, len(data)-off)
					typ, val = 305, data[off:off+n]
					off += n
				}
				step++
				r := make([]byte, 32+len(val)+pad4(len(val)))
				r[0], r[1] = 1, format
				le.PutUint16(r[2:], uint16(seq))
				le.PutUint32(r[4:], uint32((len(r)-32)/4))
				le.PutUint32(r[8:], typ)
				le.PutUint32(r[12:], after)
				le.PutUint32(r[16:], uint32(len(val)/int(format/8)))
				copy(r[32:], val)
				write(r)
				if (step == 1 || len(val) > 0) && mode != "stall" {
					notify() // next chunk ready (or the terminator)
				}
			case opGetInputFocus:
				replyFocus(srv, seq)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func incrWindow(t *testing.T, c *conn) *Window {
	w := reviewWindow(c, reviewPixfmt(t, 24, 32, 32))
	w.clip.propNotify = make(chan [32]byte, 16)
	c.setIntercept(w.routeSelectionEvent)
	t.Cleanup(func() { c.close(); <-w.done })
	return w
}

func TestIncrReadFakeServer(t *testing.T) {
	data := []byte(strings.Repeat("INCR chunk data ✓ ", 20000))
	w := incrWindow(t, incrServer(t, data, 7000, ""))
	got, err := w.ReadClipboard()
	if err != nil || got != string(data) {
		t.Fatalf("got %d bytes %v, want %d", len(got), err, len(data))
	}
}

func TestIncrReadHostile(t *testing.T) {
	old := selectionTimeout
	selectionTimeout = 200 * time.Millisecond
	defer func() { selectionTimeout = old }()
	for _, mode := range []string{"stall", "after"} {
		w := incrWindow(t, incrServer(t, bytes.Repeat([]byte("x"), 100000), 1000, mode))
		start := time.Now()
		if s, err := w.ReadClipboard(); err == nil {
			t.Errorf("%s: got %d bytes, want error", mode, len(s))
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%s: took %v", mode, d)
		}
	}
}

// TestIncrServe drives our INCR sending side: the fake server plays a
// requestor that deletes the property after each chunk.
func TestIncrServe(t *testing.T) {
	text := strings.Repeat("served via INCR — ", 25000)
	const requestor, prop = 0x400001, 500
	var mu sync.Mutex
	var got []byte
	var masks []uint32
	var headerLen uint32
	finished := make(chan struct{})
	c, err := fakeServer(t, func(srv net.Conn) {
		var wmu sync.Mutex
		write := func(b []byte) { wmu.Lock(); srv.Write(b); wmu.Unlock() }
		deleted := func() {
			ev := make([]byte, 32)
			ev[0] = evPropertyNotify
			le.PutUint32(ev[4:], requestor)
			le.PutUint32(ev[8:], prop)
			ev[16] = 1 // Deleted
			write(ev)
		}
		// SelectionRequest for CLIPBOARD (310) as UTF8_STRING (305).
		ev := make([]byte, 32)
		ev[0] = evSelectionRequest
		le.PutUint32(ev[8:], 0x200001)
		le.PutUint32(ev[12:], requestor)
		le.PutUint32(ev[16:], 310)
		le.PutUint32(ev[20:], 305)
		le.PutUint32(ev[24:], prop)
		time.Sleep(50 * time.Millisecond)
		write(ev)
		seq := 0
		for {
			b, err := readReq(srv)
			if err != nil {
				return
			}
			seq++
			switch b[0] {
			case opChangeWindowAttributes:
				if le.Uint32(b[4:]) == requestor {
					mu.Lock()
					masks = append(masks, le.Uint32(b[12:]))
					if le.Uint32(b[12:]) == 0 {
						close(finished)
					}
					mu.Unlock()
				}
			case opChangeProperty:
				if le.Uint32(b[4:]) != requestor || le.Uint32(b[8:]) != prop {
					continue
				}
				n := int(le.Uint32(b[20:])) * int(b[16]/8)
				mu.Lock()
				if le.Uint32(b[12:]) == 313 {
					headerLen = le.Uint32(b[24:])
				} else {
					got = append(got, b[24:24+n]...)
				}
				mu.Unlock()
				deleted()
			case opGetInputFocus:
				replyFocus(srv, seq)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	w := reviewWindow(c, reviewPixfmt(t, 24, 32, 32))
	w.clip.mu.Lock()
	w.clip.owned, w.clip.text = true, text
	w.clip.mu.Unlock()
	go func() {
		for range w.Events() {
		}
	}()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		mu.Lock()
		t.Fatalf("INCR transfer did not finish: masks %v got %d header %d", masks, len(got), headerLen)
	}
	mu.Lock()
	defer mu.Unlock()
	if string(got) != text || int(headerLen) != len(text) {
		t.Errorf("served %d bytes (header %d), want %d", len(got), headerLen, len(text))
	}
	if len(masks) != 2 || masks[0] != maskPropertyChange || masks[1] != 0 {
		t.Errorf("requestor event masks %v", masks)
	}
	c.close()
	<-w.done
}
