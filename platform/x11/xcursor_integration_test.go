package x11

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
	"browser/platform/internal/xcursor"
)

// setResources replaces the root window's RESOURCE_MANAGER on the test
// display (restored at the end of the test) through its own connection.
func setResources(t *testing.T, d string) func(res string) {
	t.Helper()
	other, err := dial(d)
	if err != nil {
		t.Fatal(err)
	}
	atoms, err := other.internAtoms([]string{"RESOURCE_MANAGER"}, false)
	if err != nil {
		t.Fatal(err)
	}
	rm, root := atoms[0], other.screen.Root
	typ, _, orig, _, err := other.getProperty(root, rm, false, 0, 0, maxResourceBytes/4)
	if err != nil {
		t.Fatal(err)
	}
	orig = append([]byte(nil), orig...)
	t.Cleanup(func() {
		if typ == atomString {
			other.changeProperty(propModeReplace, root, rm, atomString, 8, orig)
		} else {
			other.sendVoid(newReq(opDeleteProperty, 0, 8).u32(root).u32(rm))
		}
		other.sync()
		other.close()
	})
	return func(res string) {
		other.changeProperty(propModeReplace, root, rm, atomString, 8, []byte(res))
		other.sync()
	}
}

// shownCursor moves the pointer to (x, y) in win and returns the cursor
// image the server shows there (XFixesGetCursorImage).
func shownCursor(t *testing.T, win *Window, x, y int) capCursor {
	t.Helper()
	c := win.c
	e, err := c.queryExtension("XFIXES")
	if err != nil || !e.present {
		t.Skip("no XFIXES on the test display")
	}
	if _, err := c.roundTrip(newReq(e.major, fixesQueryVersion, 8).u32(4).u32(0)); err != nil {
		t.Fatal(err)
	}
	c.sendVoid(newReq(opWarpPointer, 0, 24).u32(0).u32(win.id).i16(0).i16(0).u16(0).u16(0).i16(int16(x)).i16(int16(y)))
	data, err := c.roundTrip(newReq(e.major, fixesGetCursorImage, 0))
	if err != nil {
		t.Fatal(err)
	}
	cur, err := parseCursorImage(data)
	if err != nil {
		t.Fatal(err)
	}
	cur.pix = append([]byte(nil), cur.pix...)
	return cur
}

// settledCursor is shownCursor waiting up to a second for an animated
// cursor's first frame (the server reports a 1×1 placeholder before).
func settledCursor(t *testing.T, win *Window, x, y int) capCursor {
	t.Helper()
	end := time.Now().Add(time.Second)
	for {
		cur := shownCursor(t, win, x, y)
		if cur.w != 1 || cur.h != 1 || time.Now().After(end) {
			return cur
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func openMapped(t *testing.T, w, h int) (*Window, *errLog) {
	t.Helper()
	win, el := openTest(t, w, h)
	waitExpose(t, win)
	return win, el
}

func samePixels(cur capCursor, f xcursor.Image) bool {
	if cur.w != f.Width || cur.h != f.Height || len(cur.pix) != 4*len(f.Pix) {
		return false
	}
	for i, p := range f.Pix {
		if le.Uint32(cur.pix[4*i:]) != p {
			return false
		}
	}
	return true
}

func TestX11XcursorIntegration(t *testing.T) {
	d := testDisplay(t)
	t.Setenv("XCURSOR_THEME", "")
	t.Setenv("XCURSOR_SIZE", "")
	t.Setenv("BROWSER_SCALE", "")
	setRes := setResources(t, d)
	setRes("Xft.dpi:\t168\nXcursor.theme:\tt\nXcursor.size:\t42\n")
	useLoader(t, xcursor.NewLoader([]string{themeDir(t)}))

	win, el := openMapped(t, 200, 150)
	win.SetCursor(ptypes.CursorPointer)
	cur := shownCursor(t, win, 100, 80)
	if !samePixels(cur, frame(48, 48, 6, 8, 0, 2)) || cur.xhot != 6 || cur.yhot != 8 {
		t.Fatalf("pointer shown %dx%d hot %d,%d, want the theme's 48 px image", cur.w, cur.h, cur.xhot, cur.yhot)
	}
	// Animated cursor (RENDER ≥ 0.8 on Xvfb): one of its 8 px frames.
	// The server reports an animated cursor as its 1×1 placeholder until
	// the animation timer shows a frame.
	win.SetCursor(ptypes.CursorWait)
	if cur := settledCursor(t, win, 100, 80); cur.w != 8 || cur.h != 8 {
		t.Errorf("wait shown %dx%d", cur.w, cur.h)
	}
	// Not in the theme: the core font glyph, still a valid cursor.
	win.SetCursor(ptypes.CursorHelp)
	if cur := shownCursor(t, win, 100, 80); cur.w == 0 || cur.w > 32 {
		t.Errorf("help glyph shown %dx%d", cur.w, cur.h)
	}
	// A size change in RESOURCE_MANAGER (as KDE writes it) is followed.
	win.SetCursor(ptypes.CursorPointer)
	setRes("Xft.dpi:\t96\nXcursor.theme:\tt\nXcursor.size:\t24\n")
	deadline := time.Now().Add(5 * time.Second)
	for {
		cur := shownCursor(t, win, 100, 80)
		if cur.w == 24 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cursor still %dx%d after the size change", cur.w, cur.h)
		}
		time.Sleep(20 * time.Millisecond)
	}
	win.SetCursor(ptypes.CursorNone)
	if cur := shownCursor(t, win, 100, 80); cur.w > 1 && cur.h > 1 {
		for i := 0; i+4 <= len(cur.pix); i += 4 {
			if le.Uint32(cur.pix[i:]) != 0 {
				t.Errorf("hidden cursor has visible pixels (%dx%d)", cur.w, cur.h)
				break
			}
		}
	}
	win.c.sync()
	if msgs := el.get(); len(msgs) > 0 {
		t.Errorf("X errors: %v", msgs)
	}
}

// TestX11XcursorBreeze checks the KDE setup of the bug report (breeze at
// size 42 from RESOURCE_MANAGER) when the theme is installed, and with
// BROWSER_XCURSOR_SHOT=file.png writes the shown cursors, themed and
// core-font glyphs side by side, at their real size.
func TestX11XcursorBreeze(t *testing.T) {
	d := testDisplay(t)
	const dir = "/usr/share/icons"
	if _, err := os.Stat(filepath.Join(dir, "breeze_cursors", "cursors", "left_ptr")); err != nil {
		t.Skip("breeze_cursors not installed")
	}
	t.Setenv("XCURSOR_THEME", "")
	t.Setenv("XCURSOR_SIZE", "")
	setRes := setResources(t, d)
	setRes("Xft.dpi:\t168\nXcursor.theme:\tbreeze_cursors\nXcursor.size:\t42\n")
	useLoader(t, xcursor.NewLoader([]string{dir}))

	kinds := []ptypes.Cursor{ptypes.CursorDefault, ptypes.CursorPointer, ptypes.CursorText,
		ptypes.CursorWait, ptypes.CursorNotAllowed, ptypes.CursorNWSEResize}
	win, el := openMapped(t, 200, 150)
	var themed []capCursor
	for _, k := range kinds {
		win.SetCursor(k)
		themed = append(themed, settledCursor(t, win, 100, 80))
	}
	data, err := os.ReadFile(filepath.Join(dir, "breeze_cursors", "cursors", "default"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := xcursor.DecodeBytes(data, 42)
	if err != nil {
		t.Fatal(err)
	}
	if !samePixels(themed[0], want.Frames[0]) || themed[0].xhot != want.Frames[0].XHot {
		t.Errorf("default shown %dx%d hot %d,%d, want breeze %dx%d (nominal %d)", themed[0].w, themed[0].h,
			themed[0].xhot, themed[0].yhot, want.Frames[0].Width, want.Frames[0].Height, want.Size)
	}
	t.Logf("breeze 42: default %dx%d hot %d,%d", themed[0].w, themed[0].h, themed[0].xhot, themed[0].yhot)
	win.c.sync()
	if msgs := el.get(); len(msgs) > 0 {
		t.Errorf("X errors: %v", msgs)
	}

	useXcursor = false // the old core-font cursors, for comparison
	win2, _ := openMapped(t, 200, 150)
	var glyphs []capCursor
	for _, k := range kinds {
		win2.SetCursor(k)
		glyphs = append(glyphs, settledCursor(t, win2, 100, 80))
	}
	t.Logf("core font: default %dx%d", glyphs[0].w, glyphs[0].h)
	if themed[0].w <= glyphs[0].w {
		t.Errorf("themed cursor (%d px) not larger than the glyph (%d px)", themed[0].w, glyphs[0].w)
	}
	if out := os.Getenv("BROWSER_XCURSOR_SHOT"); out != "" {
		writeCursorSheet(t, out, themed, glyphs)
	}
}

// writeCursorSheet draws the themed cursors on the top row and the glyph
// cursors below, each in a 72 px cell over a light background.
func writeCursorSheet(t *testing.T, path string, rows ...[]capCursor) {
	const cell = 72
	n := 0
	for _, r := range rows {
		n = max(n, len(r))
	}
	img := image.NewRGBA(image.Rect(0, 0, cell*n, cell*len(rows)))
	for y := 0; y < img.Rect.Dy(); y++ {
		for x := 0; x < img.Rect.Dx(); x++ {
			v := uint8(0xe8)
			if (x/cell+y/cell)%2 == 1 {
				v = 0xc8
			}
			img.SetRGBA(x, y, color.RGBA{v, v, v + 8, 255})
		}
	}
	for ri, r := range rows {
		for ci, cur := range r {
			x0, y0 := ci*cell+(cell-cur.w)/2, ri*cell+(cell-cur.h)/2
			for y := 0; y < cur.h; y++ {
				for x := 0; x < cur.w; x++ {
					p := le.Uint32(cur.pix[4*(y*cur.w+x):])
					a := p >> 24
					if a == 0 && p == 0 {
						continue
					}
					px, py := x0+x, y0+y
					if !image.Pt(px, py).In(img.Rect) {
						continue
					}
					o := img.RGBAAt(px, py)
					inv := 255 - a
					img.SetRGBA(px, py, color.RGBA{
						uint8(min(255, p>>16&0xff+(uint32(o.R)*inv+127)/255)),
						uint8(min(255, p>>8&0xff+(uint32(o.G)*inv+127)/255)),
						uint8(min(255, p&0xff+(uint32(o.B)*inv+127)/255)), 255})
				}
			}
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}
