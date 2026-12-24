package x11

import (
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// clipState holds CLIPBOARD and PRIMARY selection ownership, the
// notification channels fed by the reader goroutine, and the INCR
// transfers we are serving.
type clipState struct {
	mu        sync.Mutex
	owned     bool   // CLIPBOARD
	text      string // CLIPBOARD
	png       []byte // CLIPBOARD holds an image (WriteClipboardImage) instead of text
	pngAtom   uint32 // "image/png" (interned on first use)
	primOwned bool
	primText  string

	notify     chan [32]byte // SelectionNotify events routed by the reader
	propNotify chan [32]byte // PropertyNotify(NewValue) of clipProp on our window (INCR reads)
	rmu        sync.Mutex    // serializes selection reads

	// INCR transfers being served; only touched by the event goroutine.
	incr map[incrKey]*incrTransfer
}

type incrKey struct{ requestor, prop uint32 }

type incrTransfer struct {
	typ  uint32
	data []byte
	off  int
	done bool // zero-length terminator written
	last time.Time
}

// Limits.
const (
	// maxClipboardBytes caps a single-property (non-INCR) transfer read.
	maxClipboardBytes = 4 << 20
	// maxIncrBytes caps an INCR transfer read and the text we serve.
	maxIncrBytes = 64 << 20
	// incrChunkMax is the largest chunk we write when serving INCR.
	incrChunkMax = 256 << 10
	// maxIncrTransfers bounds concurrent INCR transfers we serve.
	maxIncrTransfers = 8
	// maxIncrChunks bounds chunks read during a single INCR transfer.
	maxIncrChunks = 4096
)

// Timeouts (variables so that tests can shorten them).
var (
	selectionTimeout = 3 * time.Second  // owner's SelectionNotify / each INCR chunk
	incrIdleTimeout  = 10 * time.Second // served transfers idle longer are dropped
)

// ErrClipboardEmpty means no client owns the clipboard or the owner could
// not convert it to text.
var ErrClipboardEmpty = errors.New("x11: clipboard empty or not convertible to text")

func (w *Window) selState(sel uint32) (owned *bool, text *string) {
	if sel == atomPrimary {
		return &w.clip.primOwned, &w.clip.primText
	}
	return &w.clip.owned, &w.clip.text
}

// WriteClipboard takes ownership of the CLIPBOARD selection with text.
func (w *Window) WriteClipboard(text string) error { return w.writeSelection(w.atoms.clipboard, text) }

// WritePrimary takes ownership of the PRIMARY selection with text.
func (w *Window) WritePrimary(text string) error { return w.writeSelection(atomPrimary, text) }

// ReadClipboard returns the text content of the CLIPBOARD selection.
func (w *Window) ReadClipboard() (string, error) { return w.readSelection(w.atoms.clipboard) }

// ReadPrimary returns the text content of the PRIMARY selection.
func (w *Window) ReadPrimary() (string, error) { return w.readSelection(atomPrimary) }

// WriteClipboardImage takes ownership of the CLIPBOARD selection with a
// PNG image, offered as the image/png target (the browser's "Copy
// image"). The data is served as is; the caller encodes it.
func (w *Window) WriteClipboardImage(png []byte) error {
	if len(png) == 0 || len(png) > maxIncrBytes {
		return errors.New("x11: clipboard image empty or too large")
	}
	w.clip.mu.Lock()
	a := w.clip.pngAtom
	w.clip.mu.Unlock()
	if a == 0 {
		atoms, err := w.c.internAtoms([]string{"image/png"}, false)
		if err != nil || len(atoms) != 1 || atoms[0] == 0 {
			return errors.New("x11: cannot intern image/png")
		}
		a = atoms[0]
	}
	w.clip.mu.Lock()
	w.clip.pngAtom = a
	w.clip.mu.Unlock()
	return w.takeSelection(w.atoms.clipboard, "", append([]byte(nil), png...))
}

func (w *Window) writeSelection(sel uint32, text string) error {
	if len(text) > maxIncrBytes {
		return errors.New("x11: selection text too large")
	}
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "\uFFFD")
	}
	return w.takeSelection(sel, text, nil)
}

// takeSelection stores the content of sel (text, or for CLIPBOARD a PNG
// image) and acquires the selection.
func (w *Window) takeSelection(sel uint32, text string, png []byte) error {
	w.clip.mu.Lock()
	owned, t := w.selState(sel)
	*t, *owned = text, true
	if sel == w.atoms.clipboard {
		w.clip.png = png
	}
	w.clip.mu.Unlock()
	c := w.c
	if err := c.sendVoid(newReq(opSetSelectionOwner, 0, 12).u32(w.id).u32(sel).u32(w.lastEventTime())); err != nil {
		return err
	}
	data, err := c.roundTrip(newReq(opGetSelectionOwner, 0, 4).u32(sel))
	if err != nil {
		return err
	}
	if len(data) < 12 || le.Uint32(data[8:]) != w.id {
		w.clip.mu.Lock()
		*owned = false
		w.clip.mu.Unlock()
		return errors.New("x11: could not acquire selection ownership")
	}
	return nil
}

func (w *Window) lastEventTime() uint32 {
	// A stale value is fine (0 means CurrentTime).
	return w.lastTime.Load()
}

func (w *Window) readSelection(sel uint32) (string, error) {
	w.clip.mu.Lock()
	owned, text := w.selState(sel)
	if *owned {
		t := *text
		w.clip.mu.Unlock()
		// Another client may have taken the selection with our
		// SelectionClear still in flight: confirm with the server.
		data, err := w.c.roundTrip(newReq(opGetSelectionOwner, 0, 4).u32(sel))
		if err != nil || len(data) < 12 || le.Uint32(data[8:]) == w.id {
			return t, nil
		}
		w.clip.mu.Lock()
		*owned = false
		w.clip.mu.Unlock()
	} else {
		w.clip.mu.Unlock()
	}
	w.clip.rmu.Lock()
	defer w.clip.rmu.Unlock()
	for _, target := range []uint32{w.atoms.utf8String, atomString} {
		s, err := w.convertSel(sel, target)
		if err == nil {
			return s, nil
		}
		if err != ErrClipboardEmpty {
			return "", err
		}
	}
	return "", ErrClipboardEmpty
}

// convertSelection converts CLIPBOARD to target (caller holds rmu).
func (w *Window) convertSelection(target uint32) (string, error) {
	return w.convertSel(w.atoms.clipboard, target)
}

func drain(ch chan [32]byte) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// convertSel asks the owner of sel to convert it to target into our
// clipProp property and reads the result (following INCR if needed).
// The caller holds rmu.
func (w *Window) convertSel(sel, target uint32) (string, error) {
	c := w.c
	drain(w.clip.notify)
	r := newReq(opConvertSelection, 0, 20).u32(w.id).u32(sel).u32(target).
		u32(w.atoms.clipProp).u32(0)
	if err := c.sendVoid(r); err != nil {
		return "", err
	}
	timer := time.NewTimer(selectionTimeout)
	defer timer.Stop()
	var ev [32]byte
	for {
		select {
		case ev = <-w.clip.notify:
		case <-timer.C:
			return "", errors.New("x11: selection owner did not respond")
		case <-c.done:
			return "", ErrClosed
		}
		if le.Uint32(ev[12:]) == sel && le.Uint32(ev[16:]) == target {
			break
		}
	}
	prop := le.Uint32(ev[20:])
	if prop != w.atoms.clipProp {
		// None (refused), or a property we did not ask for: the event is
		// written by the selection owner (another client), which must not
		// be able to make us read and delete arbitrary properties of our
		// window.
		return "", ErrClipboardEmpty
	}
	// Every PropertyNotify generated before the SelectionNotify (e.g. the
	// owner writing the INCR header) has been routed by now: drop them so
	// that only chunk notifications remain.
	if w.clip.propNotify != nil {
		drain(w.clip.propNotify)
	}
	typ, format, value, _, err := c.getProperty(w.id, prop, true, 0, 0, maxClipboardBytes/4)
	if err != nil {
		return "", err
	}
	if len(value) > maxClipboardBytes {
		value = value[:maxClipboardBytes] // more than we asked for
	}
	if typ == w.atoms.incr {
		return w.readIncr(prop)
	}
	if format != 8 {
		return "", ErrClipboardEmpty
	}
	return decodeSelText(typ, value), nil
}

func decodeSelText(typ uint32, value []byte) string {
	if typ == atomString {
		var sb strings.Builder
		sb.Grow(len(value))
		for _, b := range value {
			sb.WriteRune(rune(b))
		}
		return sb.String()
	}
	return strings.ToValidUTF8(string(value), "\uFFFD")
}

// readIncr receives an ICCCM INCR transfer into prop: for each
// PropertyNotify(NewValue) read and delete the property; a zero-length
// chunk ends the transfer.
func (w *Window) readIncr(prop uint32) (string, error) {
	c := w.c
	if w.clip.propNotify == nil {
		return "", errors.New("x11: INCR transfers unavailable")
	}
	var buf []byte
	var typ uint32
	total := time.NewTimer(10 * selectionTimeout)
	defer total.Stop()
	timer := time.NewTimer(selectionTimeout)
	defer timer.Stop()
	for chunks := 0; ; chunks++ {
		if chunks >= maxIncrChunks {
			c.sendVoid(newReq(opDeleteProperty, 0, 8).u32(w.id).u32(prop))
			return "", errors.New("x11: INCR transfer exceeded chunk limit")
		}
		select {
		case <-w.clip.propNotify:
		case <-timer.C:
			return "", errors.New("x11: INCR transfer timed out")
		case <-total.C:
			c.sendVoid(newReq(opDeleteProperty, 0, 8).u32(w.id).u32(prop))
			return "", errors.New("x11: INCR transfer timed out")
		case <-c.done:
			return "", ErrClosed
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(selectionTimeout)
		remaining := maxIncrBytes - len(buf)
		t, format, value, after, err := c.getProperty(w.id, prop, true, 0, 0, uint32(remaining/4+1))
		if err != nil {
			return "", err
		}
		if after != 0 || len(value) > remaining {
			// The property was not deleted (bytes remain) or the total is
			// over the cap: abandon the transfer.
			c.sendVoid(newReq(opDeleteProperty, 0, 8).u32(w.id).u32(prop))
			return "", errors.New("x11: INCR transfer too large")
		}
		if len(value) == 0 {
			if typ == 0 && len(buf) == 0 {
				return "", nil
			}
			return decodeSelText(typ, buf), nil
		}
		if format != 8 {
			c.sendVoid(newReq(opDeleteProperty, 0, 8).u32(w.id).u32(prop))
			return "", ErrClipboardEmpty
		}
		if typ == 0 {
			typ = t
		}
		buf = append(buf, value...)
	}
}

// routeSelectionEvent is called by the reader goroutine (it must not
// block). It consumes SelectionNotify events for our window and copies
// PropertyNotify(NewValue) events of our transfer property to the INCR
// reader.
func (w *Window) routeSelectionEvent(ev *[32]byte) bool {
	switch ev[0] & 0x7f {
	case evSelectionNotify:
		if le.Uint32(ev[8:]) == w.id {
			select {
			case w.clip.notify <- *ev:
			default:
			}
			return true
		}
	case evPropertyNotify:
		if le.Uint32(ev[4:]) == w.id && le.Uint32(ev[8:]) == w.atoms.clipProp && ev[16] == 0 {
			w.lastTime.Store(le.Uint32(ev[12:]))
			if w.clip.propNotify != nil {
				select {
				case w.clip.propNotify <- *ev:
				default:
				}
			}
			return true
		}
	}
	return false
}

func (w *Window) handleSelectionClear(ev [32]byte) {
	sel := le.Uint32(ev[12:])
	if le.Uint32(ev[8:]) != w.id || (sel != w.atoms.clipboard && sel != atomPrimary) {
		return
	}
	w.clip.mu.Lock()
	owned, text := w.selState(sel)
	*owned, *text = false, ""
	if sel == w.atoms.clipboard {
		w.clip.png = nil
	}
	w.clip.mu.Unlock()
}

// incrChunk returns the chunk size used when serving INCR transfers.
func (w *Window) incrChunk() int {
	n := w.c.maxRequestBytes() - 64
	if n > incrChunkMax {
		n = incrChunkMax
	}
	if n < 1024 {
		n = 1024
	}
	return n
}

func (w *Window) handleSelectionRequest(ev [32]byte) {
	t := le.Uint32(ev[4:])
	owner := le.Uint32(ev[8:])
	requestor := le.Uint32(ev[12:])
	selection := le.Uint32(ev[16:])
	target := le.Uint32(ev[20:])
	prop := le.Uint32(ev[24:])
	if prop == atomNone {
		prop = target // obsolete clients
	}
	c, a := w.c, &w.atoms
	var owned bool
	var text string
	var png []byte
	var pngAtom uint32
	if selection == a.clipboard || selection == atomPrimary {
		w.clip.mu.Lock()
		o, tx := w.selState(selection)
		owned, text = *o, *tx
		if selection == a.clipboard {
			png, pngAtom = w.clip.png, w.clip.pngAtom
		}
		w.clip.mu.Unlock()
	}
	ok := false
	// Refuse requests naming our own window or the root window so a peer
	// cannot overwrite our properties or wipe our event mask via INCR.
	validRequestor := requestor != 0 && requestor != w.id && requestor != c.screen.Root
	if owner == w.id && owned && validRequestor && png != nil {
		// an image: TARGETS and image/png only
		var typ uint32
		var data []byte
		switch target {
		case a.targets:
			ok = c.changeProperty(propModeReplace, requestor, prop, atomAtom, 32, u32list(a.targets, pngAtom)) == nil
		case pngAtom:
			typ, data = pngAtom, png
		}
		if typ != 0 {
			if len(data) <= w.incrChunk() {
				ok = c.changeProperty(propModeReplace, requestor, prop, typ, 8, data) == nil
			} else {
				ok = w.startIncr(requestor, prop, typ, data)
			}
		}
	} else if owner == w.id && owned && validRequestor {
		var typ uint32
		var data []byte
		switch target {
		case a.targets:
			ok = c.changeProperty(propModeReplace, requestor, prop, atomAtom, 32,
				u32list(a.targets, a.utf8String, atomString, a.text)) == nil
		case a.utf8String, a.text:
			typ, data = a.utf8String, []byte(text)
		case atomString:
			typ, data = atomString, latin1(text)
		}
		if typ != 0 && len(data) <= maxIncrBytes {
			if len(data) <= w.incrChunk() {
				ok = c.changeProperty(propModeReplace, requestor, prop, typ, 8, data) == nil
			} else {
				ok = w.startIncr(requestor, prop, typ, data)
			}
		}
	}
	var n [32]byte
	n[0] = evSelectionNotify
	le.PutUint32(n[4:], t)
	le.PutUint32(n[8:], requestor)
	le.PutUint32(n[12:], selection)
	le.PutUint32(n[16:], target)
	if ok {
		le.PutUint32(n[20:], prop)
	}
	if requestor != 0 {
		c.sendEvent(false, requestor, 0, n)
	}
}

// startIncr begins serving an INCR transfer (event goroutine only).
func (w *Window) startIncr(requestor, prop, typ uint32, data []byte) bool {
	w.expireIncr()
	k := incrKey{requestor, prop}
	if w.clip.incr == nil {
		w.clip.incr = map[incrKey]*incrTransfer{}
	}
	if _, busy := w.clip.incr[k]; !busy && len(w.clip.incr) >= maxIncrTransfers {
		return false
	}
	c := w.c
	if c.sendVoid(newReq(opChangeWindowAttributes, 0, 12).u32(requestor).u32(cwEventMask).u32(maskPropertyChange)) != nil {
		return false
	}
	if c.changeProperty(propModeReplace, requestor, prop, w.atoms.incr, 32, u32list(uint32(len(data)))) != nil {
		w.endIncr(k)
		return false
	}
	w.clip.incr[k] = &incrTransfer{typ: typ, data: data, last: time.Now()}
	return true
}

// handleIncrProperty advances served INCR transfers on PropertyNotify
// (Deleted) of a requestor's property.
func (w *Window) handleIncrProperty(ev [32]byte) {
	if len(w.clip.incr) == 0 {
		return
	}
	k := incrKey{le.Uint32(ev[4:]), le.Uint32(ev[8:])}
	tr, ok := w.clip.incr[k]
	if !ok {
		w.expireIncr()
		return
	}
	if ev[16] != 1 { // only Deleted advances the transfer
		return
	}
	tr.last = time.Now()
	if tr.done {
		w.endIncr(k)
		return
	}
	n := min(w.incrChunk(), len(tr.data)-tr.off)
	chunk := tr.data[tr.off : tr.off+n]
	tr.off += n
	if n == 0 {
		tr.done = true
	}
	if w.c.changeProperty(propModeReplace, k.requestor, k.prop, tr.typ, 8, chunk) != nil {
		w.endIncr(k)
		return
	}
	if tr.done {
		// The terminator is written; nothing more to do once it is read.
		w.endIncr(k)
	}
	w.expireIncr()
}

func (w *Window) endIncr(k incrKey) {
	delete(w.clip.incr, k)
	for other := range w.clip.incr {
		if other.requestor == k.requestor {
			return // still serving another property of this window
		}
	}
	w.c.sendVoid(newReq(opChangeWindowAttributes, 0, 12).u32(k.requestor).u32(cwEventMask).u32(0))
}

func (w *Window) expireIncr() {
	now := time.Now()
	for k, tr := range w.clip.incr {
		if now.Sub(tr.last) > incrIdleTimeout {
			w.endIncr(k)
		}
	}
}
