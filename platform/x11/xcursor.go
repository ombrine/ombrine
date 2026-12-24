package x11

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"browser/platform/internal/ptypes"
	"browser/platform/internal/xcursor"
)

// Themed cursors, as libXcursor makes them: the theme and size come from
// $XCURSOR_THEME/$XCURSOR_SIZE or the Xcursor.theme/Xcursor.size X
// resources (Xft.dpi×16/72 without a size), the images from the theme's
// Xcursor files (platform/internal/xcursor), uploaded as ARGB32 RENDER
// pictures and turned into cursors with RenderCreateCursor (animated ones
// with RenderCreateAnimCursor). Without RENDER, an ARGB32 format or a
// cursor in the theme, the core "cursor" font glyphs are used.

// RENDER minor opcodes.
const (
	renderQueryVersion     = 0
	renderQueryPictFormats = 1
	renderCreatePicture    = 4
	renderFreePicture      = 7
	renderCreateCursor     = 27
	renderCreateAnimCursor = 31
)

// renderInfo is what the cursor code needs from RENDER (probed once per
// window).
type renderInfo struct {
	probed bool
	ok     bool   // RENDER ≥ 0.5 with an ARGB32 format and depth-32 pixmaps
	anim   bool   // RENDER ≥ 0.8: animated cursors
	major  byte   // extension opcode
	argb32 uint32 // PICTFORMAT
	msb    bool   // server image byte order
}

// xcurState is the themed-cursor state of a window (guarded by curMu).
type xcurState struct {
	settings xcursor.Settings
	render   renderInfo
}

// xcursorLoader returns the loader used for theme lookups (tests
// substitute one over a temporary icon directory).
var xcursorLoader = xcursor.Default

// useXcursor turns themed cursors on; BROWSER_XCURSOR=0 (or tests) turn
// them off, leaving the core font glyphs.
var useXcursor = os.Getenv("BROWSER_XCURSOR") != "0"

// maxPictFormats bounds the formats read from a QueryPictFormats reply.
const maxPictFormats = 4096

// xrmValue returns the value of resource name in a RESOURCE_MANAGER string
// (the last line wins, as with Xrm; "*name" counts too).
func xrmValue(res []byte, name string) (string, bool) {
	val, found := "", false
	for _, ln := range strings.Split(string(res), "\n") {
		k, v, ok := strings.Cut(ln, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k == name || k == "*"+name {
			val, found = strings.TrimSpace(v), true
		}
	}
	return val, found
}

// cursorSettings derives the theme and size from the environment and the
// RESOURCE_MANAGER string.
func cursorSettings(res []byte) xcursor.Settings {
	theme, _ := xrmValue(res, "Xcursor.theme")
	size := 0
	if v, ok := xrmValue(res, "Xcursor.size"); ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			size = n
		}
	}
	dpi, _ := parseXftDPI(res)
	return xcursor.Resolve(os.Getenv, theme, size, dpi)
}

// probeRender queries the RENDER version and the ARGB32 picture format.
func (c *conn) probeRender() renderInfo {
	ri := renderInfo{probed: true, msb: c.setup.ImageByteOrder == 1}
	e, err := c.queryExtension("RENDER")
	if err != nil || !e.present {
		return ri
	}
	ri.major = e.major
	data, err := c.roundTrip(newReq(e.major, renderQueryVersion, 8).u32(0).u32(11))
	if err != nil || len(data) < 16 {
		return ri
	}
	maj, minor := le.Uint32(data[8:]), le.Uint32(data[12:])
	if maj == 0 && minor < 5 {
		return ri // RenderCreateCursor is 0.5
	}
	ri.anim = maj > 0 || minor >= 8
	data, err = c.roundTrip(newReq(e.major, renderQueryPictFormats, 0))
	if err != nil {
		return ri
	}
	f, ok := findARGB32(data)
	if !ok || !c.hasDepth32() {
		return ri
	}
	ri.argb32, ri.ok = f, true
	return ri
}

// findARGB32 finds the standard ARGB32 format (direct, depth 32, alpha
// 24, red 16, green 8, blue 0, 8-bit masks) in a QueryPictFormats reply.
func findARGB32(data []byte) (uint32, bool) {
	if len(data) < 32 {
		return 0, false
	}
	n := int(min(le.Uint32(data[8:]), maxPictFormats))
	for i := 0; i < n; i++ {
		o := 32 + i*28
		if o+28 > len(data) {
			break
		}
		f := data[o:]
		const direct = 1
		if f[4] != direct || f[5] != 32 {
			continue
		}
		rs, rm, gs, gm := le.Uint16(f[8:]), le.Uint16(f[10:]), le.Uint16(f[12:]), le.Uint16(f[14:])
		bs, bm, as, am := le.Uint16(f[16:]), le.Uint16(f[18:]), le.Uint16(f[20:]), le.Uint16(f[22:])
		if rs == 16 && rm == 0xff && gs == 8 && gm == 0xff && bs == 0 && bm == 0xff && as == 24 && am == 0xff {
			return le.Uint32(f), true
		}
	}
	return 0, false
}

// hasDepth32 reports whether the screen supports depth-32 pixmaps with 32
// bits per pixel.
func (c *conn) hasDepth32() bool {
	okFmt := false
	for _, f := range c.setup.Formats {
		if f.Depth == 32 && f.BitsPerPixel == 32 {
			okFmt = true
		}
	}
	if !okFmt {
		return false
	}
	for _, d := range c.screen.Depths {
		if d.Depth == 32 {
			return true
		}
	}
	return false
}

// themedCursor creates the theme's cursor for cur. ok is false when the
// glyph fallback should be used. Caller holds curMu.
func (w *Window) themedCursor(cur ptypes.Cursor) (id uint32, ok bool) {
	if !useXcursor {
		return 0, false
	}
	if !w.xc.render.probed {
		w.xc.render = w.c.probeRender()
	}
	ri := w.xc.render
	if !ri.ok {
		return 0, false
	}
	s := w.xc.settings
	if s.Size == 0 {
		s = xcursor.Resolve(os.Getenv, "", 0, 0)
	}
	xc := xcursorLoader().Load(s.Theme, xcursor.Names(cur.String()), s.Size)
	if xc == nil {
		return 0, false
	}
	id, err := w.c.uploadCursor(ri, xc)
	if err != nil {
		w.c.logf("x11: themed cursor %v: %v", cur, err)
		return 0, false
	}
	return id, true
}

// uploadCursor creates a cursor from Xcursor frames: one RENDER cursor
// per frame, combined with RenderCreateAnimCursor when there are several
// and RENDER ≥ 0.8 (else the first frame alone).
func (c *conn) uploadCursor(ri renderInfo, xc *xcursor.Cursor) (uint32, error) {
	frames := xc.Frames
	if len(frames) == 0 {
		return 0, errors.New("no frames")
	}
	if !ri.anim || len(frames) == 1 {
		return c.renderFrameCursor(ri, frames[0], true)
	}
	ids := make([]uint32, 0, len(frames))
	free := func() {
		for _, id := range ids {
			c.sendVoid(newReq(opFreeCursor, 0, 4).u32(id))
		}
	}
	for _, f := range frames {
		id, err := c.renderFrameCursor(ri, f, false)
		if err != nil {
			free()
			return 0, err
		}
		ids = append(ids, id)
	}
	anim, err := c.newID()
	if err != nil {
		free()
		return 0, err
	}
	r := newReq(ri.major, renderCreateAnimCursor, 4+8*len(frames)).u32(anim)
	for i, f := range frames {
		r.u32(ids[i]).u32(uint32(max(f.Delay, 1)))
	}
	err = c.checked(r)
	free() // the animated cursor keeps its own references
	if err != nil {
		return 0, err
	}
	return anim, nil
}

// checked sends a request and waits for its success or error.
func (c *conn) checked(r *req) error {
	ck, err := c.sendChecked(r, nil)
	if err != nil {
		return err
	}
	return checkedResult(c.wait(ck))
}

// renderFrameCursor uploads one frame into a depth-32 pixmap, wraps it in
// an ARGB32 picture and creates a cursor from it with the frame's
// hotspot. The pixmap, GC and picture are freed right away (the cursor
// keeps its own copy). check waits for the server's verdict.
func (c *conn) renderFrameCursor(ri renderInfo, f xcursor.Image, check bool) (uint32, error) {
	if f.Width < 1 || f.Height < 1 || f.Width > xcursor.MaxDim || f.Height > xcursor.MaxDim || len(f.Pix) < f.Width*f.Height {
		return 0, fmt.Errorf("bad frame %dx%d", f.Width, f.Height)
	}
	var ids [4]uint32 // pixmap, gc, picture, cursor
	for i := range ids {
		id, err := c.newID()
		if err != nil {
			return 0, err
		}
		ids[i] = id
	}
	pix, gc, pic, cid := ids[0], ids[1], ids[2], ids[3]
	w, h := f.Width, f.Height
	c.sendVoid(newReq(opCreatePixmap, 32, 12).u32(pix).u32(c.screen.Root).u16(uint16(w)).u16(uint16(h)))
	c.sendVoid(newReq(opCreateGC, 0, 12).u32(gc).u32(pix).u32(0))
	// PutImage in strips that fit the request length limit.
	stride := 4 * w
	rows := max(1, min(h, (c.maxRequestBytes()-24-4)/stride))
	var order binary.ByteOrder = binary.LittleEndian
	if ri.msb {
		order = binary.BigEndian
	}
	buf := make([]byte, stride*rows)
	for y0 := 0; y0 < h; y0 += rows {
		n := min(rows, h-y0)
		b := buf[:stride*n]
		for i := range n * w {
			order.PutUint32(b[4*i:], f.Pix[y0*w+i])
		}
		hdr := newReq(opPutImage, 2 /* ZPixmap */, 20).u32(pix).u32(gc).u16(uint16(w)).u16(uint16(n)).
			i16(0).i16(int16(y0)).u8(0).u8(32).zero(2)
		if _, err := c.send(hdr, b, false); err != nil {
			return 0, err
		}
	}
	c.sendVoid(newReq(ri.major, renderCreatePicture, 12).u32(pic).u32(pix).u32(ri.argb32).u32(0))
	cr := newReq(ri.major, renderCreateCursor, 8).u32(cid).u32(pic).u16(uint16(f.XHot)).u16(uint16(f.YHot))
	var err error
	if check {
		err = c.checked(cr)
	} else {
		err = c.sendVoid(cr)
	}
	c.sendVoid(newReq(ri.major, renderFreePicture, 4).u32(pic))
	c.sendVoid(newReq(opFreeGC, 0, 4).u32(gc))
	c.sendVoid(newReq(opFreePixmap, 0, 4).u32(pix))
	if err != nil {
		return 0, err
	}
	return cid, nil
}

// updateCursorTheme re-reads the cursor settings after a RESOURCE_MANAGER
// change (KDE and GNOME rewrite it when the user picks another cursor
// theme or size). If they changed, the cursors are recreated and the
// current one set again (event goroutine).
func (w *Window) updateCursorTheme(res []byte) {
	s := cursorSettings(res)
	w.curMu.Lock()
	if s == w.xc.settings {
		w.curMu.Unlock()
		return
	}
	w.xc.settings = s
	old := w.cursors
	w.cursors = [ptypes.NumCursors]uint32{}
	cur, wasSet := w.cursor, old[w.cursor] != 0
	w.curMu.Unlock()
	if useXcursor {
		xcursorLoader().Flush() // also picks up newly installed themes
	}
	if wasSet {
		if id, err := w.cursorID(cur); err == nil {
			w.c.sendVoid(newReq(opChangeWindowAttributes, 0, 12).u32(w.id).u32(cwCursor).u32(id))
		}
	}
	for _, id := range old {
		if id != 0 {
			w.c.sendVoid(newReq(opFreeCursor, 0, 4).u32(id))
		}
	}
}
