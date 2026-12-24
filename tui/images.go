package tui

import (
	"context"
	"image"
	"os"
	"time"

	"browser/engine"
	"browser/internal/i18n"
	"browser/textgrid"
	"browser/tui/vt"
)

// Inline images. With -images (or I), pages load their images and the
// grid keeps their cells blank (textgrid.Grid.Images, pixels scaled to
// the cell size); after each Flush the visible ones are drawn with the
// terminal's graphics protocol: kitty (images stored once, placed by id
// with a source rectangle), iTerm2 (OSC 1337 PNG) or sixel. The protocol
// comes from -image-proto or is detected at start (vt.EnvImages, then
// vt.ProbeQuery: the kitty query, XTVERSION, XTGETTCAP, the cell size,
// DA1). Terminals without one, multiplexers, the Linux console and dumb
// terminals get [alt] boxes and are sent no graphics at all; the queries
// go out before the first full repaint, which wipes anything a terminal
// printed instead of understanding them.
//
// Sixel and iTerm2 images are cell content: when the placements change
// (scrolling, a box opening over them) the screen is repainted and the
// images drawn again. Kitty images float over the cells: their
// placements are cleared and redone. Images under a dialog, list, help
// or any non-blank cell are not drawn.

// probeWait bounds the wait for the terminal's answers.
const probeWait = 600 * time.Millisecond

// limits of the encoded-image cache
const (
	maxEncBytes   = 64 << 20
	maxKittyIDs   = 512
	defaultCellW  = 10
	defaultCellH  = 20
	maxPlacements = 64
)

type imageState struct {
	proto  vt.ImageProto // ImageNone: [alt] only
	forced bool          // -image-proto named it
	on     bool          // images loaded and shown
	caps   vt.Caps

	probing     bool
	probeStart  time.Time
	pendingHome *string

	last    []placeKey // what the terminal shows
	enc     map[placeKey]vt.ImageSeq
	encSize int
	kitty   map[*image.RGBA]uint32 // images the terminal stores (kitty)
	kittyN  uint32
	shown   bool // images are on the screen (Leave clears kitty's)
}

// placeKey identifies a drawn image: the pixels, the part of them and
// where.
type placeKey struct {
	pix        *image.RGBA
	crop       image.Rectangle
	x, y, w, h int // screen cells
}

// startProbe decides the protocol from the flag and the environment and
// queries the terminal when that is safe (before the first Flush).
func (a *app) startProbe() {
	st := &a.img
	st.on = a.cfg.Images
	getenv := a.cfg.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if p, ok := vt.ParseImageProto(a.cfg.ImageProto); ok {
		st.proto, st.forced = p, true
		if p == vt.ImageSixel {
			// sixel draws real pixels: it needs the cell size (DA1 after
			// it says when all is answered)
			if _, err := a.t.Write(append(vt.CellSizeQuery(), "\x1b[c"...)); err == nil {
				st.probing, st.probeStart = true, time.Now()
			}
		}
		return
	}
	known, probe := vt.EnvImages(getenv)
	st.proto = known
	if !probe {
		return
	}
	if _, err := a.t.Write(vt.ProbeQuery()); err != nil {
		return
	}
	st.probing, st.probeStart = true, time.Now()
}

// probeReply takes in a terminal reply (EvReply).
func (a *app) probeReply(ev vt.Event) {
	st := &a.img
	st.caps.Reply(ev, a.cols, a.rows)
	if st.probing && (st.caps.Done || st.forced && st.caps.CellW > 0) {
		a.probeDone()
	} else if !st.probing && ev.Rune == 't' {
		st.last = nil // a new cell size: draw again
	}
}

// probeTimeout ends a probe the terminal did not answer (ticker).
func (a *app) probeTimeout() {
	if a.img.probing && time.Since(a.img.probeStart) > probeWait {
		a.probeDone()
	}
}

func (a *app) probeDone() {
	st := &a.img
	st.probing = false
	if !st.forced {
		if b := st.caps.Best(); b != vt.ImageNone && (st.proto == vt.ImageNone || st.caps.Kitty) {
			st.proto = b
		}
	}
	if h := st.pendingHome; h != nil {
		st.pendingHome = nil
		a.navigateFirst(*h)
	}
}

// navigateFirst loads the start page once the protocol is known (the
// page must know whether to load images).
func (a *app) navigateFirst(home string) {
	if a.img.probing {
		a.img.pendingHome = &home
		return
	}
	if !a.imagesWanted() {
		a.navigate(home)
		return
	}
	p, t := a.page, a.tabState
	a.loading, a.loadStart = true, time.Now()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		p.Do(ctx, func(d *engine.Doc) { d.TextSetImages(true) })
		cancel()
		a.post(func() { a.onTab(t, func() { a.navigate(home) }) })
	}()
}

// usable reports whether images can be drawn: a protocol, and for sixel
// a known cell size.
func (st *imageState) usable() bool {
	switch st.proto {
	case vt.ImageNone:
		return false
	case vt.ImageSixel:
		return st.caps.CellW > 0
	}
	return true
}

// imagesWanted reports whether pages load and show images.
func (a *app) imagesWanted() bool { return a.img.on && !a.img.probing && a.img.usable() }

func (st *imageState) cellSize() (int, int) {
	if st.caps.CellW > 0 && st.caps.CellH > 0 {
		return st.caps.CellW, st.caps.CellH
	}
	return defaultCellW, defaultCellH
}

// gridOptions are the textgrid options of tab t's next grid.
func (a *app) gridOptions(t *tabState) textgrid.Options {
	o := textgrid.Options{Wide: true}
	if a.imagesWanted() {
		o.ImagePixels = true
		o.ImageCellW, o.ImageCellH = a.img.cellSize()
		if t.cachePage != t.page || t.cache == nil {
			// a cache per page: it is used on that page's loop only
			t.cache, t.cachePage = textgrid.NewImageCache(), t.page
		}
		o.Cache = t.cache
	}
	return o
}

// toggleImages is the I key.
func (a *app) toggleImages() {
	st := &a.img
	if !st.usable() {
		if st.proto == vt.ImageSixel {
			a.setStatus(i18n.T("tui.images.no_cell_size", "images: the terminal did not report its cell size (sixel needs it)"), true)
		} else {
			a.setStatus(i18n.T("tui.images.unsupported", "images: this terminal shows no inline images (kitty, iTerm2 or sixel needed; -image-proto)"), true)
		}
		return
	}
	st.on = !st.on
	on := st.on
	for _, t := range a.tabs {
		p, cur := t.page, t == a.tabState
		if p == nil {
			continue
		}
		if cur {
			a.userNav = true
			a.loading = true
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			p.Do(ctx, func(d *engine.Doc) { d.TextSetImages(on) })
			cancel()
			if cur {
				p.Reload()
			}
		}()
	}
	if on {
		a.setStatus(i18n.T("tui.images.on", "images on ({proto})", "proto", st.proto.String()), false)
	} else {
		a.setStatus(i18n.T("tui.images.off", "images off"), false)
	}
}

// imagesResized forgets the placements (and asks for the new cell size).
func (a *app) imagesResized() {
	a.img.last = nil
	if a.img.proto == vt.ImageSixel || a.img.caps.CellW > 0 {
		a.t.Write(vt.CellSizeQuery())
	}
}

// underImage reports whether grid cell (col, row) is under a drawn image
// (its cells are not highlighted: that would draw over the picture).
func (a *app) underImage(col, row int) bool {
	if a.grid == nil || !a.imagesWanted() {
		return false
	}
	for _, im := range a.grid.Images {
		if im.Pix != nil && im.Rect.Contains(col, row) {
			return true
		}
	}
	return false
}

// placements returns the images to draw on this frame, in screen cells.
func (a *app) placements() []placeKey {
	g := a.grid
	if g == nil || len(g.Images) == 0 || !a.imagesWanted() {
		return nil
	}
	switch a.mode {
	case modeDialog, modeSelect, modeArea, modeHelp:
		return nil // boxes over the page
	}
	top, rows := a.pageTop(), a.pageRows()
	var out []placeKey
	for _, im := range g.Images {
		if im.Pix == nil || len(out) >= maxPlacements {
			continue
		}
		r := im.Rect
		v := textgrid.Rect{C0: max(r.C0, a.left), R0: max(r.R0, a.top), C1: min(r.C1, a.left+a.cols), R1: min(r.R1, a.top+rows)}
		if v.Empty() {
			continue
		}
		pb := im.Pix.Bounds()
		fw, fh := float64(pb.Dx())/float64(r.C1-r.C0), float64(pb.Dy())/float64(r.R1-r.R0)
		crop := image.Rect(int(float64(v.C0-r.C0)*fw), int(float64(v.R0-r.R0)*fh),
			int(float64(v.C1-r.C0)*fw+0.5), int(float64(v.R1-r.R0)*fh+0.5)).Intersect(pb)
		if crop.Empty() {
			continue
		}
		k := placeKey{pix: im.Pix, crop: crop, x: v.C0 - a.left, y: v.R0 - a.top + top, w: v.C1 - v.C0, h: v.R1 - v.R0}
		if !a.cellsBlank(k) {
			continue // a label, an editor or a message over it
		}
		out = append(out, k)
	}
	return out
}

// cellsBlank reports whether the back buffer has only blanks under k.
func (a *app) cellsBlank(k placeKey) bool {
	for y := k.y; y < k.y+k.h; y++ {
		for x := k.x; x < k.x+k.w; x++ {
			c := a.scr.Get(x, y)
			if c.R != ' ' || c.Attr&vt.AttrReverse != 0 {
				return false
			}
		}
	}
	return true
}

func samePlacements(a, b []placeKey) bool {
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

// flushWithImages flushes the screen and (re)draws the images when what
// should show differs from what the terminal shows.
func (a *app) flushWithImages() {
	st := &a.img
	cur := a.placements()
	full := a.scr.NeedsRepaint()
	if !full && samePlacements(cur, st.last) {
		a.scr.Flush()
		return
	}
	var cmds []vt.ImageSeq
	switch st.proto {
	case vt.ImageKitty:
		if st.shown {
			cmds = append(cmds, vt.KittyClear())
		}
	case vt.ImageSixel, vt.ImageITerm2:
		if len(st.last) > 0 && !full {
			a.scr.Invalidate() // the old pixels go with the repaint
		}
	}
	if err := a.scr.Flush(); err != nil {
		return
	}
	var ims []vt.ImagePlacement
	for _, k := range cur {
		seq := a.encodePlacement(k, &cmds)
		if !seq.Empty() {
			ims = append(ims, vt.ImagePlacement{X: k.x, Y: k.y, Seq: seq})
		}
	}
	if len(cmds) > 0 || len(ims) > 0 {
		a.scr.WriteImages(cmds, ims)
	}
	st.last = cur
	st.shown = st.shown || len(ims) > 0
}

// encodePlacement returns the sequence that draws k (kitty: the
// placement; the image itself is added to cmds the first time).
func (a *app) encodePlacement(k placeKey, cmds *[]vt.ImageSeq) vt.ImageSeq {
	st := &a.img
	if st.proto == vt.ImageKitty {
		if st.kitty == nil || len(st.kitty) >= maxKittyIDs {
			if len(st.kitty) > 0 {
				*cmds = append(*cmds, vt.KittyFree())
			}
			st.kitty = map[*image.RGBA]uint32{}
		}
		id, ok := st.kitty[k.pix]
		if !ok {
			st.kittyN++
			if st.kittyN == 0 {
				st.kittyN = 1
			}
			id = st.kittyN
			tx := vt.KittyTransmit(id, k.pix)
			if tx.Empty() {
				return vt.ImageSeq{}
			}
			*cmds = append(*cmds, tx)
			st.kitty[k.pix] = id
		}
		return vt.KittyPlace(id, k.crop, k.w, k.h)
	}
	ek := placeKey{pix: k.pix, crop: k.crop, w: k.w, h: k.h}
	if seq, ok := st.enc[ek]; ok {
		return seq
	}
	sub := k.pix.SubImage(k.crop)
	var seq vt.ImageSeq
	switch st.proto {
	case vt.ImageSixel:
		seq = vt.EncodeSixel(sub)
	case vt.ImageITerm2:
		seq = vt.EncodeITerm2(sub, k.w, k.h)
	}
	if st.enc == nil || st.encSize+seq.Len() > maxEncBytes {
		st.enc, st.encSize = map[placeKey]vt.ImageSeq{}, 0
	}
	st.enc[ek] = seq
	st.encSize += seq.Len()
	return seq
}

// imagesLeave deletes kitty's stored images on the way out.
func (a *app) imagesLeave() {
	if a.img.proto == vt.ImageKitty && (a.img.shown || len(a.img.kitty) > 0) {
		a.scr.WriteImages([]vt.ImageSeq{vt.KittyFree()}, nil)
	}
}
