//go:build linux

package wayland

import (
	"strings"
	"syscall"

	"browser/platform/internal/ptypes"
	"browser/platform/internal/urilist"
)

// Drag and drop from other clients on the wl_data_device of the
// clipboard: a drag entering our surface comes with a wl_data_offer
// (announced by data_offer and its offer events just before enter). We
// accept text/uri-list (or text) with the copy action, report
// enter/motion/leave as ptypes.DragEvents and, on drop, receive the data
// through a pipe (bounded in size and time), emit DragDrop and finish
// the offer. The data comes from another, untrusted client.

// wl_data_offer requests not used by the clipboard code.
const (
	opOfferAccept     = 0
	opOfferFinish     = 3 // version 3
	opOfferSetActions = 4 // version 3

	dndActionCopy = 1
	// maxDropBytes bounds the data read at a drop.
	maxDropBytes = 1 << 20
)

// dndDrag is a drag over our surface.
type dndDrag struct {
	offer    *selOffer
	files    bool   // HasFiles
	uriMime  string // "text/uri-list" when offered
	textMime string // best text type offered
	x, y     float64
	dropped  bool // the drop transfer owns the offer
}

// dndEnter handles wl_data_device.enter (s.mu held).
func (s *selection) dndEnter(args []arg) {
	c := s.w.c
	s.dndAbandonLocked(true)
	a := args[4]
	if a.null {
		return
	}
	o := s.offers[a.u]
	if o == nil {
		return
	}
	delete(s.offers, a.u)
	if args[1].null || s.w.surface == nil || args[1].u != s.w.surface.id {
		s.destroyOfferLocked(o)
		return
	}
	d := &dndDrag{offer: o, x: args[2].fixed(), y: args[3].fixed()}
	link := false
	for _, m := range o.mimes {
		switch m {
		case "text/uri-list":
			d.uriMime = m
		case "text/x-moz-url", "_NETSCAPE_URL":
			link = true
		}
	}
pick:
	for _, want := range textMimes {
		for _, m := range o.mimes {
			if m == want {
				d.textMime = m
				break pick
			}
		}
	}
	d.files = d.uriMime != "" && !link
	s.drag = d
	serial := args[0].u
	mime := d.uriMime
	if mime == "" {
		mime = d.textMime
	}
	c.request(o.obj, opOfferAccept, func(m *msg) {
		m.u32(serial)
		if mime == "" {
			m.nullStr()
		} else {
			m.str(mime)
		}
	})
	if mime != "" && o.obj.version >= 3 {
		c.request(o.obj, opOfferSetActions, func(m *msg) { m.u32(dndActionCopy).u32(dndActionCopy) })
	}
	s.w.evq.push(ptypes.DragEvent{Kind: ptypes.DragEnter, X: s.w.toDevice(d.x), Y: s.w.toDevice(d.y), HasFiles: d.files})
}

// dndMotion handles wl_data_device.motion (s.mu held).
func (s *selection) dndMotion(args []arg) {
	d := s.drag
	if d == nil || d.dropped {
		return
	}
	d.x, d.y = args[1].fixed(), args[2].fixed()
	s.w.evq.push(ptypes.DragEvent{Kind: ptypes.DragOver, X: s.w.toDevice(d.x), Y: s.w.toDevice(d.y), HasFiles: d.files})
}

// dndAbandonLocked ends the current drag unless a drop transfer owns it
// (wl_data_device.leave also follows a drop), destroying its offer and
// reporting DragLeave when emit is set.
func (s *selection) dndAbandonLocked(emit bool) {
	d := s.drag
	if d == nil {
		return
	}
	s.drag = nil
	if d.dropped {
		return
	}
	s.destroyOfferLocked(d.offer)
	if emit {
		s.w.evq.push(ptypes.DragEvent{Kind: ptypes.DragLeave})
	}
}

// dndDrop handles wl_data_device.drop (s.mu held).
func (s *selection) dndDrop() {
	d := s.drag
	if d == nil || d.dropped {
		return
	}
	if d.uriMime == "" && d.textMime == "" {
		s.dndAbandonLocked(true)
		return
	}
	d.dropped = true
	go s.dndReceive(d)
}

// receiveLocked asks the offer's owner for mime into a pipe and returns
// the read end (-1 on failure).
func (s *selection) receiveLocked(o *selOffer, mime string) int {
	if o.obj == nil {
		return -1
	}
	var p [2]int
	if err := syscall.Pipe2(p[:], syscall.O_CLOEXEC); err != nil {
		return -1
	}
	err := s.w.c.request(o.obj, s.kind.opOfferReceive, func(m *msg) { m.str(mime).fd(p[1]) })
	syscall.Close(p[1])
	if err != nil {
		syscall.Close(p[0])
		return -1
	}
	return p[0]
}

func (s *selection) receiveDrop(o *selOffer, mime string) string {
	s.mu.Lock()
	fd := s.receiveLocked(o, mime)
	s.mu.Unlock()
	if fd < 0 {
		return ""
	}
	data, err := readFD(fd, maxDropBytes, selectionTimeout)
	if err != nil {
		return ""
	}
	return strings.ToValidUTF8(string(data), "\uFFFD")
}

// dndReceive reads the dropped data, emits DragDrop (or DragLeave when
// nothing usable arrived) and finishes the offer.
func (s *selection) dndReceive(d *dndDrag) {
	ev := ptypes.DragEvent{Kind: ptypes.DragDrop, X: s.w.toDevice(d.x), Y: s.w.toDevice(d.y)}
	if d.uriMime != "" {
		ev.Files, ev.URIs = urilist.Parse(s.receiveDrop(d.offer, d.uriMime), ptypes.MaxDragFiles)
	}
	if d.textMime != "" && len(ev.Files) == 0 {
		ev.Text = s.receiveDrop(d.offer, d.textMime)
	}
	ev.HasFiles = len(ev.Files) > 0
	ok := ev.HasFiles || len(ev.URIs) > 0 || ev.Text != ""
	s.mu.Lock()
	if o := d.offer; o.obj != nil {
		// finish is valid only once an action was negotiated.
		if ok && o.obj.version >= 3 && o.action&(1|2) != 0 {
			s.w.c.request(o.obj, opOfferFinish, nil)
		}
		s.destroyOfferLocked(o)
	}
	if s.drag == d {
		s.drag = nil
	}
	s.mu.Unlock()
	if ok {
		s.w.evq.push(ev)
	} else {
		s.w.evq.push(ptypes.DragEvent{Kind: ptypes.DragLeave})
	}
}
