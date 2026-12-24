package x11

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"browser/platform/internal/ptypes"
	"browser/platform/internal/xcursor"
)

const fakeRenderMajor = 150

// renderFake answers the requests of the themed-cursor code over the
// unit tests' fakeServer and records every request.
type renderFake struct {
	render     bool
	minor      uint32 // RENDER 0.minor
	failCursor bool   // answer RenderCreateCursor with BadMatch

	mu   sync.Mutex
	reqs [][]byte
}

func (f *renderFake) serve(srv net.Conn) {
	var seq uint16
	for {
		req, err := readReq(srv)
		if err != nil {
			return
		}
		seq++
		f.mu.Lock()
		f.reqs = append(f.reqs, req)
		f.mu.Unlock()
		var out []byte
		switch {
		case req[0] == opQueryExtension:
			name := string(req[8 : 8+int(le.Uint16(req[4:]))])
			rest := make([]byte, 24)
			if name == "RENDER" && f.render {
				rest[0], rest[1] = 1, fakeRenderMajor
			}
			out = rep(seq, 0, rest)
		case req[0] == opGetInputFocus:
			out = rep(seq, 0, make([]byte, 24))
		case req[0] == fakeRenderMajor && req[1] == renderQueryVersion:
			rest := make([]byte, 24)
			le.PutUint32(rest[4:], f.minor)
			out = rep(seq, 0, rest)
		case req[0] == fakeRenderMajor && req[1] == renderQueryPictFormats:
			out = rep(seq, 0, pictFormatsReply())
		case req[0] == fakeRenderMajor && req[1] == renderCreateCursor && f.failCursor:
			out = xerr(seq, 8 /* BadMatch */, fakeRenderMajor)
		}
		if out != nil {
			srv.Write(out)
		}
	}
}

// pictFormatsReply is a QueryPictFormats reply body (from byte 8): an
// RGB24 format (0x76), then ARGB32 (0x77).
func pictFormatsReply() []byte {
	b := make([]byte, 24)
	le.PutUint32(b, 2)
	format := func(id uint32, depth byte, shifts [8]uint16) {
		b = le.AppendUint32(b, id)
		b = append(b, 1, depth, 0, 0)
		for _, v := range shifts {
			b = le.AppendUint16(b, v)
		}
		b = le.AppendUint32(b, 0)
	}
	format(0x76, 24, [8]uint16{16, 0xff, 8, 0xff, 0, 0xff, 0, 0})
	format(0x77, 32, [8]uint16{16, 0xff, 8, 0xff, 0, 0xff, 24, 0xff})
	return b
}

// take returns and clears the recorded requests.
func (f *renderFake) take() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.reqs
	f.reqs = nil
	return r
}

func newRenderFake(t *testing.T, f *renderFake) *conn {
	t.Helper()
	c, err := fakeServer(t, f.serve)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.close() })
	// The unit setup has no depth 32: add the format and the depth.
	c.setup.Formats = append(c.setup.Formats, Format{Depth: 32, BitsPerPixel: 32, ScanlinePad: 32})
	c.screen.Depths = append(c.screen.Depths, Depth{Depth: 32})
	return c
}

type reqKind struct{ op, minor byte }

func kinds(reqs [][]byte) []reqKind {
	var out []reqKind
	for _, r := range reqs {
		k := reqKind{op: r[0]}
		if r[0] >= 128 {
			k.minor = r[1]
		}
		out = append(out, k)
	}
	return out
}

// frame makes an opaque test frame (valid premultiplied pixels: servers
// may normalise others).
func frame(w, h, xhot, yhot, delay int, seed uint32) xcursor.Image {
	pix := make([]uint32, w*h)
	for i := range pix {
		pix[i] = 0xff000000 | (seed*0x00102030+uint32(i)*0x00010203)&0xffffff
	}
	return xcursor.Image{Width: w, Height: h, XHot: xhot, YHot: yhot, Delay: delay, Pix: pix}
}

func TestFindARGB32(t *testing.T) {
	data := rep(1, 0, pictFormatsReply())
	if id, ok := findARGB32(data); !ok || id != 0x77 {
		t.Fatalf("got %#x %v", id, ok)
	}
	// Truncated or lying replies.
	for n := 0; n < len(data)-1; n += 7 {
		if id, ok := findARGB32(data[:n]); ok && n < 32+56 {
			t.Errorf("truncated %d: found %#x", n, id)
		}
	}
	bad := append([]byte(nil), data...)
	le.PutUint32(bad[8:], 0xffffffff)
	findARGB32(bad)
}

func TestRenderCursorEncoding(t *testing.T) {
	f := &renderFake{render: true, minor: 11}
	c := newRenderFake(t, f)
	ri := c.probeRender()
	if !ri.ok || !ri.anim || ri.argb32 != 0x77 || ri.major != fakeRenderMajor || ri.msb {
		t.Fatalf("probe %+v", ri)
	}
	f.take()

	fr := frame(3, 2, 2, 1, 0, 0x80402010)
	id, err := c.uploadCursor(ri, &xcursor.Cursor{Size: 24, Frames: []xcursor.Image{fr}})
	if err != nil {
		t.Fatal(err)
	}
	c.sync()
	reqs := f.take()
	want := []reqKind{{opCreatePixmap, 0}, {opCreateGC, 0}, {opPutImage, 0},
		{fakeRenderMajor, renderCreatePicture}, {fakeRenderMajor, renderCreateCursor}, {opGetInputFocus, 0},
		{fakeRenderMajor, renderFreePicture}, {opFreeGC, 0}, {opFreePixmap, 0}, {opGetInputFocus, 0}}
	if got := kinds(reqs); !equalKinds(got, want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
	cp, gc, put, pic, cur := reqs[0], reqs[1], reqs[2], reqs[3], reqs[4]
	pix := le.Uint32(cp[4:])
	if cp[1] != 32 || le.Uint32(cp[8:]) != c.screen.Root || le.Uint16(cp[12:]) != 3 || le.Uint16(cp[14:]) != 2 {
		t.Errorf("CreatePixmap % x", cp)
	}
	if le.Uint32(gc[8:]) != pix {
		t.Errorf("CreateGC % x", gc)
	}
	if put[1] != 2 || le.Uint32(put[4:]) != pix || le.Uint32(put[8:]) != le.Uint32(gc[4:]) ||
		le.Uint16(put[12:]) != 3 || le.Uint16(put[14:]) != 2 || le.Uint16(put[18:]) != 0 || put[21] != 32 ||
		len(put) != 24+3*2*4 {
		t.Errorf("PutImage header % x (len %d)", put[:24], len(put))
	}
	for i, p := range fr.Pix {
		if got := le.Uint32(put[24+4*i:]); got != p {
			t.Errorf("pixel %d: %#x, want %#x", i, got, p)
		}
	}
	picID := le.Uint32(pic[4:])
	if le.Uint32(pic[8:]) != pix || le.Uint32(pic[12:]) != 0x77 || le.Uint32(pic[16:]) != 0 || len(pic) != 20 {
		t.Errorf("CreatePicture % x", pic)
	}
	if le.Uint32(cur[4:]) != id || le.Uint32(cur[8:]) != picID || le.Uint16(cur[12:]) != 2 || le.Uint16(cur[14:]) != 1 || len(cur) != 16 {
		t.Errorf("CreateCursor % x", cur)
	}
	if le.Uint32(reqs[6][4:]) != picID || le.Uint32(reqs[7][4:]) != le.Uint32(gc[4:]) || le.Uint32(reqs[8][4:]) != pix {
		t.Error("freed the wrong resources")
	}

	// A server with MSB-first images gets big-endian pixels.
	ri2 := ri
	ri2.msb = true
	if _, err := c.uploadCursor(ri2, &xcursor.Cursor{Frames: []xcursor.Image{fr}}); err != nil {
		t.Fatal(err)
	}
	c.sync()
	reqs = f.take()
	if got := binary.BigEndian.Uint32(reqs[2][24:]); got != fr.Pix[0] {
		t.Errorf("MSB pixel %#x", got)
	}

	// Images larger than a request are sent in strips.
	c.maxReqLen = 4096
	big := frame(64, 80, 5, 6, 0, 1)
	if _, err := c.uploadCursor(ri, &xcursor.Cursor{Frames: []xcursor.Image{big}}); err != nil {
		t.Fatal(err)
	}
	c.sync()
	rows := 0
	for _, r := range f.take() {
		if r[0] == opPutImage {
			if len(r) > 4*4096 {
				t.Errorf("PutImage of %d bytes", len(r))
			}
			if int(le.Uint16(r[18:])) != rows {
				t.Errorf("strip at y %d, want %d", le.Uint16(r[18:]), rows)
			}
			if got := le.Uint32(r[24:]); got != big.Pix[rows*64] {
				t.Errorf("strip %d first pixel %#x", rows, got)
			}
			rows += int(le.Uint16(r[14:]))
		}
	}
	if rows != 80 {
		t.Errorf("strips cover %d rows", rows)
	}
}

func equalKinds(a, b []reqKind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRenderAnimCursor(t *testing.T) {
	f := &renderFake{render: true, minor: 11}
	c := newRenderFake(t, f)
	ri := c.probeRender()
	f.take()
	xc := &xcursor.Cursor{Frames: []xcursor.Image{frame(4, 4, 1, 1, 30, 1), frame(4, 4, 1, 1, 40, 2), frame(4, 4, 1, 1, 0, 3)}}
	id, err := c.uploadCursor(ri, xc)
	if err != nil {
		t.Fatal(err)
	}
	c.sync()
	var frames []uint32
	var anim []byte
	var freed []uint32
	for _, r := range f.take() {
		switch {
		case r[0] == fakeRenderMajor && r[1] == renderCreateCursor:
			frames = append(frames, le.Uint32(r[4:]))
		case r[0] == fakeRenderMajor && r[1] == renderCreateAnimCursor:
			anim = r
		case r[0] == opFreeCursor:
			freed = append(freed, le.Uint32(r[4:]))
		}
	}
	if len(frames) != 3 || anim == nil || le.Uint32(anim[4:]) != id || len(anim) != 8+3*8 {
		t.Fatalf("frames %v anim % x", frames, anim)
	}
	for i, d := range []uint32{30, 40, 1} {
		if le.Uint32(anim[8+8*i:]) != frames[i] || le.Uint32(anim[12+8*i:]) != d {
			t.Errorf("anim element %d: % x", i, anim[8+8*i:16+8*i])
		}
	}
	if len(freed) != 3 || freed[0] != frames[0] || freed[2] != frames[2] {
		t.Errorf("freed %v, frames %v", freed, frames)
	}

	// RENDER 0.7: first frame only.
	ri.anim = false
	if _, err := c.uploadCursor(ri, xc); err != nil {
		t.Fatal(err)
	}
	c.sync()
	n := 0
	for _, r := range f.take() {
		if r[0] == fakeRenderMajor && (r[1] == renderCreateCursor || r[1] == renderCreateAnimCursor) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d cursor requests without animation support", n)
	}
}

// themeDir writes a cursor theme "t" with pointer (sizes 24 and 48) and
// an animated wait cursor.
func themeDir(t *testing.T) string {
	d := t.TempDir()
	cur := filepath.Join(d, "t", "cursors")
	os.MkdirAll(cur, 0o755)
	os.WriteFile(filepath.Join(cur, "pointer"), xcursor.Encode(
		[]xcursor.Image{frame(24, 24, 3, 4, 0, 1), frame(48, 48, 6, 8, 0, 2)}, []int{24, 48}), 0o644)
	os.WriteFile(filepath.Join(cur, "watch"), xcursor.Encode(
		[]xcursor.Image{frame(8, 8, 4, 4, 20, 1), frame(8, 8, 4, 4, 20, 2)}, []int{24, 24}), 0o644)
	return d
}

func useLoader(t *testing.T, l *xcursor.Loader) {
	old, oldUse := xcursorLoader, useXcursor
	xcursorLoader, useXcursor = func() *xcursor.Loader { return l }, true
	t.Cleanup(func() { xcursorLoader, useXcursor = old, oldUse })
}

func TestThemedCursorFallbacks(t *testing.T) {
	useLoader(t, xcursor.NewLoader([]string{themeDir(t)}))
	t.Setenv("XCURSOR_THEME", "")
	t.Setenv("XCURSOR_SIZE", "")

	f := &renderFake{render: true, minor: 11}
	c := newRenderFake(t, f)
	w := &Window{c: c, id: 0x200001}
	w.xc.settings = cursorSettings([]byte("Xcursor.theme:\tt\nXcursor.size:\t42\nXft.dpi:\t168\n"))
	if w.xc.settings != (xcursor.Settings{Theme: "t", Size: 42}) {
		t.Fatalf("settings %+v", w.xc.settings)
	}
	count := func(reqs [][]byte) (render, glyph int, w32 uint16) {
		for _, r := range reqs {
			switch {
			case r[0] == fakeRenderMajor && r[1] == renderCreateCursor:
				render++
			case r[0] == opCreateGlyphCursor:
				glyph++
			case r[0] == opCreatePixmap && r[1] == 32:
				w32 = le.Uint16(r[12:])
			}
		}
		return
	}
	// pointer: in the theme, nominal 48 is closest to 42.
	if _, err := w.cursorID(ptypes.CursorPointer); err != nil {
		t.Fatal(err)
	}
	c.sync()
	if r, g, pw := count(f.take()); r != 1 || g != 0 || pw != 48 {
		t.Errorf("pointer: %d render, %d glyph cursors, pixmap width %d", r, g, pw)
	}
	// Cached: no requests the second time.
	w.cursorID(ptypes.CursorPointer)
	c.sync()
	if reqs := f.take(); len(reqs) != 1 {
		t.Errorf("cached cursor sent %v", kinds(reqs))
	}
	// wait: animated.
	w.cursorID(ptypes.CursorWait)
	c.sync()
	if r, _, _ := count(f.take()); r != 2 {
		t.Errorf("wait: %d frame cursors", r)
	}
	// help: not in the theme, nor in "default": the core glyph.
	w.cursorID(ptypes.CursorHelp)
	c.sync()
	if r, g, _ := count(f.take()); r != 0 || g != 1 {
		t.Errorf("help: %d render, %d glyph", r, g)
	}

	// The server refusing the cursor: glyph fallback.
	f2 := &renderFake{render: true, minor: 11, failCursor: true}
	w2 := &Window{c: newRenderFake(t, f2), id: 0x200001}
	w2.xc.settings = xcursor.Settings{Theme: "t", Size: 24}
	w2.c.logf = func(string, ...any) {}
	w2.cursorID(ptypes.CursorPointer)
	w2.c.sync()
	if r, g, _ := count(f2.take()); r != 1 || g != 1 {
		t.Errorf("refused: %d render, %d glyph", r, g)
	}

	// No RENDER, or RENDER older than 0.5: glyphs, after one probe.
	for _, f3 := range []*renderFake{{render: false}, {render: true, minor: 4}} {
		w3 := &Window{c: newRenderFake(t, f3), id: 0x200001}
		w3.xc.settings = xcursor.Settings{Theme: "t", Size: 24}
		w3.cursorID(ptypes.CursorPointer)
		w3.cursorID(ptypes.CursorText)
		w3.c.sync()
		reqs := f3.take()
		if r, g, _ := count(reqs); r != 0 || g != 2 {
			t.Errorf("RENDER %v 0.%d: %d render, %d glyph", f3.render, f3.minor, r, g)
		}
		q := 0
		for _, r := range reqs {
			if r[0] == opQueryExtension {
				q++
			}
		}
		if q != 1 {
			t.Errorf("RENDER probed %d times", q)
		}
	}
}

func TestCursorThemeChange(t *testing.T) {
	useLoader(t, xcursor.NewLoader([]string{themeDir(t)}))
	t.Setenv("XCURSOR_THEME", "")
	t.Setenv("XCURSOR_SIZE", "")
	f := &renderFake{render: true, minor: 11}
	c := newRenderFake(t, f)
	w := &Window{c: c, id: 0x200001}
	res := []byte("Xcursor.theme: t\nXcursor.size: 24\n")
	w.xc.settings = cursorSettings(res)
	w.SetCursor(ptypes.CursorPointer)
	c.sync()
	f.take()
	old := w.cursors[ptypes.CursorPointer]

	// Unrelated resource changes keep the cursors.
	w.updateCursorTheme(append(res, "Xft.antialias: 1\n"...))
	c.sync()
	if reqs := f.take(); len(reqs) != 1 {
		t.Errorf("unchanged settings sent %v", kinds(reqs))
	}
	// A new size recreates the current cursor, sets it and frees the old.
	w.updateCursorTheme([]byte("Xcursor.theme: t\nXcursor.size: 48\n"))
	c.sync()
	var set, freed uint32
	var pw uint16
	for _, r := range f.take() {
		switch r[0] {
		case opChangeWindowAttributes:
			if le.Uint32(r[4:]) == w.id && le.Uint32(r[8:]) == cwCursor {
				set = le.Uint32(r[12:])
			}
		case opFreeCursor:
			freed = le.Uint32(r[4:])
		case opCreatePixmap:
			pw = le.Uint16(r[12:])
		}
	}
	nu := w.cursors[ptypes.CursorPointer]
	if set == 0 || set != nu || nu == old || freed != old || pw != 48 {
		t.Errorf("set %#x new %#x old %#x freed %#x pixmap %d", set, nu, old, freed, pw)
	}
}

func TestXrmValue(t *testing.T) {
	res := []byte("Xft.dpi:\t168\nXcursor.theme:\tbreeze_cursors\n*Xcursor.size: 30\nXcursor.size:\t42\nbogus\nXcursor.themeX: no\n")
	if v, ok := xrmValue(res, "Xcursor.theme"); !ok || v != "breeze_cursors" {
		t.Errorf("theme %q %v", v, ok)
	}
	if v, ok := xrmValue(res, "Xcursor.size"); !ok || v != "42" {
		t.Errorf("size %q %v", v, ok)
	}
	if _, ok := xrmValue(res, "Xcursor.missing"); ok {
		t.Error("missing found")
	}
	t.Setenv("XCURSOR_THEME", "")
	t.Setenv("XCURSOR_SIZE", "")
	if s := cursorSettings(res); s != (xcursor.Settings{Theme: "breeze_cursors", Size: 42}) {
		t.Errorf("settings %+v", s)
	}
	if s := cursorSettings([]byte("Xft.dpi: 168\n")); s != (xcursor.Settings{Theme: "default", Size: 37}) {
		t.Errorf("dpi settings %+v", s)
	}
	t.Setenv("XCURSOR_SIZE", "64")
	if s := cursorSettings(res); s.Size != 64 {
		t.Errorf("env size %+v", s)
	}
}

func TestCursorTables(t *testing.T) {
	for c := ptypes.Cursor(0); int(c) < ptypes.NumCursors; c++ {
		g, names := cursorGlyphs[c], xcursor.Names(c.String())
		if c == ptypes.CursorNone {
			if g != -1 || names != nil {
				t.Errorf("none: glyph %d names %v", g, names)
			}
			continue
		}
		// Cursor font glyphs are the even indices 0..152 (the odd ones are masks).
		if g < 0 || g > 152 || g%2 != 0 || (g == 0 && c != ptypes.CursorNotAllowed && c != ptypes.CursorNoDrop) {
			t.Errorf("%v: glyph %d", c, g)
		}
		if len(names) == 0 || names[0] != c.String() {
			t.Errorf("%v: theme names %v", c, names)
		}
	}
	if cursorGlyphs[ptypes.CursorSWResize] != 12 || cursorGlyphs[ptypes.CursorNResize] != 138 {
		t.Error("single-edge resize glyphs")
	}
}
