package x11

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"browser/platform/internal/ptypes"
	"browser/platform/internal/urilist"
)

// XDND (drag and drop protocol, version 5): files and text dragged from
// other clients (file managers, editors) onto our window become
// ptypes.DragEvents. We advertise XdndAware, answer XdndPosition with
// XdndStatus (accepting XdndActionCopy when a URI list or text is
// offered), and on XdndDrop convert XdndSelection to text/uri-list (or
// text) with the clipboard code, then send XdndFinished. The source is
// another, untrusted client: messages from any window but the current
// source are ignored, and counts and sizes are bounded.

const (
	xdndVersion = 5
	// maxDropBytes bounds the uri-list and text read at a drop.
	maxDropBytes = 1 << 20
	// maxXdndTypes bounds the XdndTypeList we read.
	maxXdndTypes = 64

	opTranslateCoordinates = 40
)

var xdndAtomNames = []string{"XdndAware", "XdndEnter", "XdndPosition", "XdndStatus", "XdndLeave",
	"XdndDrop", "XdndFinished", "XdndSelection", "XdndActionCopy", "XdndTypeList",
	"text/uri-list", "text/plain;charset=utf-8", "text/plain", "text/x-moz-url", "_NETSCAPE_URL"}

type xdndAtoms struct {
	aware, enter, position, status, leave, drop, finished, selection, actionCopy, typeList,
	uriList, textUTF8, textPlain, mozURL, netscapeURL uint32
}

// dndState is the XDND target state (event goroutine only).
type dndState struct {
	a       xdndAtoms
	source  uint32 // window of the drag in progress (0: none)
	version uint32
	uriList uint32 // offered target to read at the drop (0: none)
	text    uint32
	files   bool // HasFiles
	entered bool // DragEnter emitted
	x, y    int
}

// initXDND interns the XDND atoms and marks the window XdndAware. On
// failure drag and drop stays off.
func (w *Window) initXDND() {
	atoms, err := w.c.internAtoms(xdndAtomNames, false)
	if err != nil || len(atoms) != len(xdndAtomNames) {
		return
	}
	a := &w.dnd.a
	for i, p := range []*uint32{&a.aware, &a.enter, &a.position, &a.status, &a.leave, &a.drop,
		&a.finished, &a.selection, &a.actionCopy, &a.typeList, &a.uriList, &a.textUTF8, &a.textPlain,
		&a.mozURL, &a.netscapeURL} {
		*p = atoms[i]
	}
	w.c.changeProperty(propModeReplace, w.id, a.aware, atomAtom, 32, u32list(xdndVersion))
}

// PortalParent names the window to xdg-desktop-portal ("x11:<hex XID>").
func (w *Window) PortalParent() string { return fmt.Sprintf("x11:%x", w.id) }

// handleXdnd handles an XDND client message; false if ev is not one.
func (w *Window) handleXdnd(ev [32]byte) bool {
	d := &w.dnd
	if d.a.enter == 0 || ev[1] != 32 || le.Uint32(ev[4:]) != w.id {
		return false
	}
	typ := le.Uint32(ev[8:])
	l := func(i int) uint32 { return le.Uint32(ev[12+4*i:]) }
	src := l(0)
	switch typ {
	case d.a.enter:
		if d.source != 0 && d.entered {
			w.emit(ptypes.DragEvent{Kind: ptypes.DragLeave})
		}
		d.reset()
		if src == 0 {
			return true
		}
		d.source, d.version = src, l(1)>>24
		var types []uint32
		if l(1)&1 != 0 {
			t, format, value, _, err := w.c.getProperty(src, d.a.typeList, false, atomAtom, 0, maxXdndTypes)
			if err == nil && t == atomAtom && format == 32 {
				for i := 0; i+4 <= len(value) && i/4 < maxXdndTypes; i += 4 {
					types = append(types, le.Uint32(value[i:]))
				}
			}
		} else {
			types = []uint32{l(2), l(3), l(4)}
		}
		d.chooseTypes(types, w.atoms.utf8String)
	case d.a.position:
		if src == 0 || src != d.source {
			return true
		}
		rx, ry := int(int16(l(2)>>16)), int(int16(l(2)))
		if x, y, ok := w.rootToWindow(rx, ry); ok {
			d.x, d.y = x, y
		}
		if d.version >= 1 && l(3) != 0 {
			w.lastTime.Store(l(3))
		}
		accept := d.uriList != 0 || d.text != 0
		w.sendXdndStatus(src, accept)
		kind := ptypes.DragOver
		if !d.entered {
			d.entered, kind = true, ptypes.DragEnter
		}
		w.emit(ptypes.DragEvent{Kind: kind, X: d.x, Y: d.y, HasFiles: d.files})
	case d.a.leave:
		if src == 0 || src != d.source {
			return true
		}
		if d.entered {
			w.emit(ptypes.DragEvent{Kind: ptypes.DragLeave})
		}
		d.reset()
	case d.a.drop:
		if src == 0 || src != d.source {
			return true
		}
		uriList, text, x, y, entered := d.uriList, d.text, d.x, d.y, d.entered
		d.reset()
		if uriList == 0 && text == 0 {
			w.sendXdndFinished(src, false)
			if entered {
				w.emit(ptypes.DragEvent{Kind: ptypes.DragLeave})
			}
			return true
		}
		go w.readDrop(src, uriList, text, x, y)
	default:
		return false
	}
	return true
}

func (d *dndState) reset() {
	d.source, d.version, d.uriList, d.text, d.files, d.entered = 0, 0, 0, 0, false, false
}

// chooseTypes picks the targets to read from the offered types.
func (d *dndState) chooseTypes(types []uint32, utf8String uint32) {
	var link bool
	var textRank int
	for _, t := range types {
		switch {
		case t == 0:
		case t == d.a.uriList:
			d.uriList = t
		case t == d.a.mozURL || t == d.a.netscapeURL:
			link = true // a link dragged from a browser, not files
		case t == d.a.textUTF8 && textRank < 3:
			d.text, textRank = t, 3
		case t == utf8String && utf8String != 0 && textRank < 2:
			d.text, textRank = t, 2
		case t == d.a.textPlain && textRank < 1:
			d.text, textRank = t, 1
		}
	}
	d.files = d.uriList != 0 && !link
}

// readDrop reads the dropped data (off the event goroutine: the source
// answers through the reader), emits DragDrop and finishes the drag.
func (w *Window) readDrop(src uint32, uriList, text uint32, x, y int) {
	ev := ptypes.DragEvent{Kind: ptypes.DragDrop, X: x, Y: y}
	w.clip.rmu.Lock()
	if uriList != 0 {
		if s, err := w.convertSel(w.dnd.a.selection, uriList); err == nil {
			ev.Files, ev.URIs = urilist.Parse(clipBytes(s, maxDropBytes), ptypes.MaxDragFiles)
		}
	}
	if text != 0 && len(ev.Files) == 0 {
		if s, err := w.convertSel(w.dnd.a.selection, text); err == nil {
			ev.Text = clipBytes(s, maxDropBytes)
		}
	}
	w.clip.rmu.Unlock()
	ev.HasFiles = len(ev.Files) > 0
	ok := ev.HasFiles || len(ev.URIs) > 0 || ev.Text != ""
	w.sendXdndFinished(src, ok)
	if ok {
		w.emit(ev)
	} else {
		w.emit(ptypes.DragEvent{Kind: ptypes.DragLeave})
	}
}

// clipBytes cuts s to at most n bytes on a rune boundary.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

// rootToWindow translates root coordinates to window coordinates.
func (w *Window) rootToWindow(x, y int) (int, int, bool) {
	r := newReq(opTranslateCoordinates, 0, 12).u32(w.c.screen.Root).u32(w.id).i16(int16(x)).i16(int16(y))
	data, err := w.c.roundTrip(r)
	if err != nil || len(data) < 16 || data[1] == 0 {
		return 0, 0, false
	}
	return i16at(data[12:]), i16at(data[14:]), true
}

func (w *Window) xdndMessage(src, typ uint32, l1, l2, l3, l4 uint32) [32]byte {
	var ev [32]byte
	ev[0] = evClientMessage
	ev[1] = 32
	le.PutUint32(ev[4:], src)
	le.PutUint32(ev[8:], typ)
	le.PutUint32(ev[12:], w.id)
	le.PutUint32(ev[16:], l1)
	le.PutUint32(ev[20:], l2)
	le.PutUint32(ev[24:], l3)
	le.PutUint32(ev[28:], l4)
	return ev
}

// sendXdndStatus answers XdndPosition: accept with XdndActionCopy (and
// ask for a position message on every move: no "silent" rectangle).
func (w *Window) sendXdndStatus(src uint32, accept bool) {
	var flags, action uint32 = 2, 0
	if accept {
		flags, action = 3, w.dnd.a.actionCopy
	}
	w.c.sendEvent(false, src, 0, w.xdndMessage(src, w.dnd.a.status, flags, 0, 0, action))
}

// sendXdndFinished ends a drop.
func (w *Window) sendXdndFinished(src uint32, ok bool) {
	var flags, action uint32
	if ok {
		flags, action = 1, w.dnd.a.actionCopy
	}
	w.c.sendEvent(false, src, 0, w.xdndMessage(src, w.dnd.a.finished, flags, action, 0, 0))
}
