package x11

import (
	"image"
	"io"
	"net"
	"sync"
	"testing"

	"browser/platform/internal/ptypes"
)

// An in-process fake X server for the capture code: enough of the core
// protocol, RandR 1.5, Composite and XFixes to list sources and serve
// frames, with switches for the fallbacks and for hostile replies. It
// runs over net.Pipe (so never MIT-SHM; the Xvfb integration test covers
// that).

const (
	fakeRoot      = 0x100
	fakeVisual    = 0x21
	fakeRandR     = 140
	fakeComposite = 141
	fakeXFixes    = 142
)

type fakeProp struct {
	typ    uint32
	format byte
	data   []byte
}

type fakeWin struct {
	id         uint32
	x, y, w, h int
	bw         int
	mapped     bool
	override   bool
	class      uint16
	seed       byte
	props      map[uint32]fakeProp
	destroyed  bool
}

// fakeSetupOpts patches the setup reply of buildSetup.
type fakeSetupOpts struct {
	msb     bool
	bpp     byte // 0: 32
	depth16 bool
	class   byte // 0: TrueColor
}

func fakeSetupBytes(o fakeSetupOpts) []byte {
	b := buildSetup()
	if o.msb {
		b[22] = 1
	}
	if o.bpp != 0 {
		b[37] = o.bpp
	}
	if o.depth16 {
		b[36], b[37], b[82], b[84] = 16, 16, 16, 16
		le.PutUint32(b[100:], 0xf800)
		le.PutUint32(b[104:], 0x7e0)
		le.PutUint32(b[108:], 0x1f)
	}
	if o.class != 0 {
		b[96] = o.class
	}
	return b
}

type capFake struct {
	t     *testing.T
	setup []byte
	pf    *pixfmt
	depth byte

	mu        sync.Mutex
	clients   []*fakeClient
	exts      map[string]byte
	randr     bool
	monitors  []capMonitor
	composite bool
	fixes     bool
	wins      map[uint32]*fakeWin
	order     []uint32 // stacking, bottom first
	rootProps map[uint32]fakeProp
	atoms     map[string]uint32
	pixmaps   map[uint32]uint32 // pixmap -> window
	cursor    *capCursor
	getImages int
	redirects int
	// hostile hooks: return a full reply/error (or nil for the normal
	// answer) for a request.
	override func(req []byte, seq uint16) []byte
}

func newCapFake(t *testing.T, o fakeSetupOpts) *capFake {
	f := &capFake{t: t, setup: fakeSetupBytes(o), exts: map[string]byte{"RANDR": fakeRandR, "Composite": fakeComposite, "XFIXES": fakeXFixes},
		randr: true, composite: true, fixes: true, wins: map[uint32]*fakeWin{}, rootProps: map[uint32]fakeProp{},
		atoms: map[string]uint32{}, pixmaps: map[uint32]uint32{}}
	s, err := parseSetup(f.setup)
	if err != nil {
		t.Fatal(err)
	}
	sc := &s.Screens[0]
	v, d, _ := capVisual(sc, fakeVisual)
	f.depth = d
	if pf, err := newPixfmt(d, v, s.Formats, s.ImageByteOrder == 1); err == nil {
		f.pf = pf
	}
	for i, n := range []string{"_NET_CLIENT_LIST", "_NET_WM_NAME", "UTF8_STRING", "WM_STATE", "DP-1", "HDMI-2", "_NET_WM_PID"} {
		f.atoms[n] = uint32(300 + i)
	}
	return f
}

func (f *capFake) atom(name string) uint32 { return f.atoms[name] }

func (f *capFake) addWin(id uint32, x, y, w, h int, seed byte) *fakeWin {
	win := &fakeWin{id: id, x: x, y: y, w: w, h: h, mapped: true, class: 1, seed: seed, props: map[uint32]fakeProp{}}
	f.mu.Lock()
	f.wins[id] = win
	f.order = append(f.order, id)
	f.mu.Unlock()
	return win
}

// winColor is the content of window win at window pixel (x, y).
func winColor(seed byte, x, y int) (r, g, b byte) { return byte(x*7) + seed, byte(y * 3), seed ^ 0x5a }

// rootColor is the screen at root pixel (x, y): the topmost mapped
// window there, else a background pattern.
func (f *capFake) rootColor(x, y int) (r, g, b byte) {
	for i := len(f.order) - 1; i >= 0; i-- {
		w := f.wins[f.order[i]]
		if w.mapped && !w.destroyed && x >= w.x && y >= w.y && x < w.x+w.w && y < w.y+w.h {
			return winColor(w.seed, x-w.x, y-w.y)
		}
	}
	return byte(x * 3), byte(y * 5), byte(x ^ y)
}

// fakeClient is one connection to the fake server.
type fakeClient struct {
	f        *capFake
	wmu      sync.Mutex
	srv      net.Conn
	seq      uint16          // guarded by f.mu
	selected map[uint32]bool // StructureNotify selected (f.mu)
}

// start connects a new client conn to the fake.
func (f *capFake) start() *conn {
	cli, srv := net.Pipe()
	cl := &fakeClient{f: f, srv: srv, selected: map[uint32]bool{}}
	f.mu.Lock()
	f.clients = append(f.clients, cl)
	f.mu.Unlock()
	go cl.serve()
	c, err := newConn(cli, "", nil, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	c.logf = func(string, ...any) {}
	f.t.Cleanup(func() { c.close(); srv.Close() })
	return c
}

func (cl *fakeClient) write(b []byte) {
	cl.wmu.Lock()
	defer cl.wmu.Unlock()
	cl.srv.Write(b)
}

func (cl *fakeClient) serve() {
	f := cl.f
	defer cl.srv.Close()
	hdr := make([]byte, 12)
	if _, err := io.ReadFull(cl.srv, hdr); err != nil {
		return
	}
	n := int(le.Uint16(hdr[6:])) + int(le.Uint16(hdr[8:]))
	io.ReadFull(cl.srv, make([]byte, n+pad4(int(le.Uint16(hdr[6:])))+pad4(int(le.Uint16(hdr[8:])))))
	body := append([]byte(nil), f.setup...)
	for len(body)%4 != 0 {
		body = append(body, 0)
	}
	reply := []byte{1, 0, 11, 0, 0, 0, 0, 0}
	le.PutUint16(reply[6:], uint16(len(body)/4))
	cl.write(append(reply, body...))
	for {
		req, err := readReq(cl.srv)
		if err != nil {
			return
		}
		f.mu.Lock()
		cl.seq++
		seq := cl.seq
		var out []byte
		if f.override != nil {
			out = f.override(req, seq)
		}
		if out == nil {
			out = f.handle(cl, req, seq)
		}
		f.mu.Unlock()
		if out != nil {
			cl.write(out)
		}
	}
}

// rep builds a reply: rest starts at byte 8.
func rep(seq uint16, b1 byte, rest []byte) []byte {
	b := make([]byte, 8, 32+len(rest))
	b[0], b[1] = 1, b1
	le.PutUint16(b[2:], seq)
	b = append(b, rest...)
	for len(b) < 32 || len(b)%4 != 0 {
		b = append(b, 0)
	}
	le.PutUint32(b[4:], uint32((len(b)-32)/4))
	return b
}

func xerr(seq uint16, code byte, major byte) []byte {
	b := make([]byte, 32)
	b[1] = code
	le.PutUint16(b[2:], seq)
	b[10] = major
	return b
}

func (f *capFake) win(id uint32) *fakeWin {
	w := f.wins[id]
	if w == nil || w.destroyed {
		return nil
	}
	return w
}

func (f *capFake) handle(cl *fakeClient, req []byte, seq uint16) []byte {
	op := req[0]
	u32 := func(o int) uint32 {
		if o+4 > len(req) {
			return 0
		}
		return le.Uint32(req[o:])
	}
	u16 := func(o int) uint16 {
		if o+2 > len(req) {
			return 0
		}
		return le.Uint16(req[o:])
	}
	switch op {
	case opQueryExtension:
		name := string(req[8 : 8+int(u16(4))])
		if major, ok := f.exts[name]; ok && (name != "RANDR" || f.randr) && (name != "Composite" || f.composite) && (name != "XFIXES" || f.fixes) {
			return rep(seq, 0, []byte{1, major, 0, 0})
		}
		return rep(seq, 0, []byte{0, 0, 0, 0})
	case opInternAtom:
		name := string(req[8 : 8+int(u16(4))])
		return rep(seq, 0, le.AppendUint32(nil, f.atoms[name]))
	case capOpGetAtomName:
		for n, a := range f.atoms {
			if a == u32(4) {
				rest := le.AppendUint16(nil, uint16(len(n)))
				rest = append(rest, make([]byte, 22)...)
				return rep(seq, 0, append(rest, n...))
			}
		}
		return xerr(seq, 5, op)
	case opGetProperty:
		wid, prop := u32(4), u32(8)
		var p fakeProp
		var ok bool
		if wid == fakeRoot {
			p, ok = f.rootProps[prop]
		} else if w := f.win(wid); w != nil {
			p, ok = w.props[prop]
		} else {
			return xerr(seq, capErrWindow, op)
		}
		if !ok {
			return rep(seq, 0, make([]byte, 24))
		}
		data := p.data
		if max := int(u32(20)) * 4; len(data) > max {
			data = data[:max]
		}
		unit := int(p.format / 8)
		rest := le.AppendUint32(nil, p.typ)
		rest = le.AppendUint32(rest, uint32(len(p.data)-len(data)))
		rest = le.AppendUint32(rest, uint32(len(data)/unit))
		rest = append(rest, make([]byte, 12)...)
		return rep(seq, p.format, append(rest, data...))
	case opGetGeometry:
		d := u32(4)
		var x, y, w, h, bw int
		switch {
		case d == fakeRoot:
			w, h = 1280, 800
		case f.pixmaps[d] != 0:
			win := f.win(f.pixmaps[d])
			if win == nil {
				return xerr(seq, capErrDrawable, op)
			}
			w, h = win.w+2*win.bw, win.h+2*win.bw
		default:
			win := f.win(d)
			if win == nil {
				return xerr(seq, capErrDrawable, op)
			}
			x, y, w, h, bw = win.x, win.y, win.w, win.h, win.bw
		}
		rest := le.AppendUint32(nil, fakeRoot)
		rest = le.AppendUint16(rest, uint16(int16(x)))
		rest = le.AppendUint16(rest, uint16(int16(y)))
		rest = le.AppendUint16(rest, uint16(w))
		rest = le.AppendUint16(rest, uint16(h))
		rest = le.AppendUint16(rest, uint16(bw))
		return rep(seq, f.depth, rest)
	case capOpTranslateCoordinates:
		w := f.win(u32(4))
		if w == nil {
			return xerr(seq, capErrWindow, op)
		}
		rest := le.AppendUint32(nil, 0)
		rest = le.AppendUint16(rest, uint16(int16(w.x+int(int16(u16(12))))))
		rest = le.AppendUint16(rest, uint16(int16(w.y+int(int16(u16(14))))))
		return rep(seq, 1, rest)
	case capOpGetWindowAttributes:
		w := f.win(u32(4))
		if w == nil {
			return xerr(seq, capErrWindow, op)
		}
		rest := make([]byte, 36)
		le.PutUint32(rest[0:], fakeVisual)
		le.PutUint16(rest[4:], w.class)
		if w.mapped {
			rest[18] = 2
		}
		if w.override {
			rest[19] = 1
		}
		return rep(seq, 0, rest)
	case capOpQueryTree:
		rest := le.AppendUint32(nil, fakeRoot)
		rest = le.AppendUint32(rest, 0)
		rest = le.AppendUint16(rest, uint16(len(f.order)))
		rest = append(rest, make([]byte, 14)...)
		for _, id := range f.order {
			rest = le.AppendUint32(rest, id)
		}
		return rep(seq, 0, rest)
	case opGetImage:
		return f.getImage(req, seq)
	case opChangeWindowAttributes:
		w := f.win(u32(4))
		if w == nil {
			return xerr(seq, capErrWindow, op)
		}
		if u32(8)&cwEventMask != 0 {
			cl.selected[w.id] = u32(12)&maskStructureNotify != 0
		}
		return nil
	case opGetInputFocus:
		return rep(seq, 0, make([]byte, 4))
	case opFreePixmap:
		delete(f.pixmaps, u32(4))
		return nil
	case fakeRandR:
		switch req[1] {
		case rrQueryVersion:
			return rep(seq, 0, append(le.AppendUint32(le.AppendUint32(nil, 1), 6), make([]byte, 16)...))
		case rrGetMonitors:
			rest := le.AppendUint32(nil, 0)
			rest = le.AppendUint32(rest, uint32(len(f.monitors)))
			rest = le.AppendUint32(rest, 0)
			rest = append(rest, make([]byte, 12)...)
			for _, m := range f.monitors {
				rest = le.AppendUint32(rest, m.name)
				p := byte(0)
				if m.primary {
					p = 1
				}
				rest = append(rest, p, 1)
				rest = le.AppendUint16(rest, 1)
				rest = le.AppendUint16(rest, uint16(int16(m.rect.Min.X)))
				rest = le.AppendUint16(rest, uint16(int16(m.rect.Min.Y)))
				rest = le.AppendUint16(rest, uint16(m.rect.Dx()))
				rest = le.AppendUint16(rest, uint16(m.rect.Dy()))
				rest = le.AppendUint32(rest, 300)
				rest = le.AppendUint32(rest, 200)
				rest = le.AppendUint32(rest, 0x77)
			}
			return rep(seq, 0, rest)
		}
	case fakeComposite:
		switch req[1] {
		case compQueryVersion:
			return rep(seq, 0, append(le.AppendUint32(le.AppendUint32(nil, 0), 4), make([]byte, 16)...))
		case compRedirectWindow:
			if f.win(u32(4)) == nil {
				return xerr(seq, capErrWindow, op)
			}
			f.redirects++
			return nil
		case compUnredirectWindow:
			f.redirects--
			return nil
		case compNameWindowPixmap:
			w := f.win(u32(4))
			if w == nil {
				return xerr(seq, capErrWindow, op)
			}
			if !w.mapped {
				return xerr(seq, capErrMatch, op)
			}
			f.pixmaps[u32(8)] = w.id
			return nil
		}
	case fakeXFixes:
		switch req[1] {
		case fixesQueryVersion:
			return rep(seq, 0, append(le.AppendUint32(le.AppendUint32(nil, 5), 0), make([]byte, 16)...))
		case fixesGetCursorImage:
			cur := f.cursor
			if cur == nil {
				return rep(seq, 0, make([]byte, 24))
			}
			rest := make([]byte, 24)
			le.PutUint16(rest[0:], uint16(int16(cur.x)))
			le.PutUint16(rest[2:], uint16(int16(cur.y)))
			le.PutUint16(rest[4:], uint16(cur.w))
			le.PutUint16(rest[6:], uint16(cur.h))
			le.PutUint16(rest[8:], uint16(cur.xhot))
			le.PutUint16(rest[10:], uint16(cur.yhot))
			le.PutUint32(rest[12:], cur.serial)
			return rep(seq, 0, append(rest, cur.pix...))
		}
	}
	if op >= 128 {
		return nil
	}
	return nil
}

// getImage serves GetImage of the root, a window (visible part on
// screen only, as without backing store) or a named pixmap.
func (f *capFake) getImage(req []byte, seq uint16) []byte {
	f.getImages++
	d := le.Uint32(req[4:])
	x, y := int(int16(le.Uint16(req[8:]))), int(int16(le.Uint16(req[10:])))
	w, h := int(le.Uint16(req[12:])), int(le.Uint16(req[14:]))
	r := image.Rect(x, y, x+w, y+h)
	if f.pf == nil {
		return xerr(seq, capErrMatch, opGetImage)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var color func(x, y int) (byte, byte, byte)
	switch {
	case d == fakeRoot:
		if !r.In(image.Rect(0, 0, 1280, 800)) {
			return xerr(seq, capErrMatch, opGetImage)
		}
		color = f.rootColor
	case f.pixmaps[d] != 0:
		win := f.win(f.pixmaps[d])
		if win == nil {
			return xerr(seq, capErrDrawable, opGetImage)
		}
		if !r.In(image.Rect(0, 0, win.w+2*win.bw, win.h+2*win.bw)) {
			return xerr(seq, capErrMatch, opGetImage)
		}
		color = func(px, py int) (byte, byte, byte) {
			px, py = px-win.bw, py-win.bw
			if px < 0 || py < 0 || px >= win.w || py >= win.h {
				return 1, 2, 3 // border
			}
			return winColor(win.seed, px, py)
		}
	default:
		win := f.win(d)
		if win == nil {
			return xerr(seq, capErrDrawable, opGetImage)
		}
		onScreen := image.Rect(0, 0, 1280, 800).Sub(image.Pt(win.x, win.y))
		if !win.mapped || !r.In(image.Rect(0, 0, win.w, win.h).Intersect(onScreen)) {
			return xerr(seq, capErrMatch, opGetImage)
		}
		color = func(px, py int) (byte, byte, byte) { return f.rootColor(px+win.x, py+win.y) }
	}
	for py := 0; py < h; py++ {
		for px := 0; px < w; px++ {
			cr, cg, cb := color(x+px, y+py)
			o := img.PixOffset(px, py)
			img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = cr, cg, cb, 255
		}
	}
	data := f.pf.encode(nil, img, img.Rect)
	return rep(seq, f.depth, append(le.AppendUint32(nil, fakeVisual), append(make([]byte, 20), data...)...))
}

// notify sends a core event about window id to the clients that
// selected StructureNotify on it (f.mu not held).
func (f *capFake) notify(id uint32, ev []byte) {
	f.mu.Lock()
	var to []*fakeClient
	var evs [][]byte
	for _, cl := range f.clients {
		if cl.selected[id] {
			e := append([]byte(nil), ev...)
			le.PutUint16(e[2:], cl.seq)
			to = append(to, cl)
			evs = append(evs, e)
		}
	}
	f.mu.Unlock()
	for i, cl := range to {
		cl.write(evs[i])
	}
}

func fakeEvent(code byte, words ...uint32) []byte {
	ev := make([]byte, 32)
	ev[0] = code
	for i, w := range words {
		le.PutUint32(ev[4+4*i:], w)
	}
	return ev
}

// destroy destroys a window.
func (f *capFake) destroy(id uint32) {
	f.mu.Lock()
	f.wins[id].destroyed = true
	f.mu.Unlock()
	f.notify(id, fakeEvent(capEvDestroyNotify, id, id))
}

// resize changes a window's size and sends ConfigureNotify.
func (f *capFake) resize(id uint32, w, h int) {
	f.mu.Lock()
	win := f.wins[id]
	win.w, win.h = w, h
	ev := fakeEvent(evConfigureNotify, id, id, 0)
	le.PutUint16(ev[16:], uint16(win.x))
	le.PutUint16(ev[18:], uint16(win.y))
	le.PutUint16(ev[20:], uint16(w))
	le.PutUint16(ev[22:], uint16(h))
	f.mu.Unlock()
	f.notify(id, ev)
}

// setMapped maps or unmaps a window and sends Map/UnmapNotify.
func (f *capFake) setMapped(id uint32, mapped bool) {
	f.mu.Lock()
	f.wins[id].mapped = mapped
	f.mu.Unlock()
	code := byte(evUnmapNotify)
	if mapped {
		code = evMapNotify
	}
	f.notify(id, fakeEvent(code, id, id))
}

// useFake routes captureDial to new connections to f.
func useFake(t *testing.T, f *capFake) {
	old := captureDial
	captureDial = func(string) (*conn, error) { return f.start(), nil }
	t.Cleanup(func() { captureDial = old })
}

var _ = ptypes.ErrNoCapture
