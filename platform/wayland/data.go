//go:build linux

package wayland

import (
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// ErrClipboardEmpty means no client offers text in the selection.
var ErrClipboardEmpty = errors.New("wayland: clipboard empty or not convertible to text")

// errNoSelection means the compositor lacks the selection protocol.
var errNoSelection = errors.New("wayland: selection protocol not available")

// Selection transfer limits.
var (
	maxSelectionBytes = 64 << 20
	selectionTimeout  = 3 * time.Second
	maxOfferMimes     = 64
	maxPendingOffers  = 16
	maxActiveWriters  = 8
)

// Text MIME types we offer, in order of preference when reading.
var textMimes = []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain", "TEXT", "STRING"}

// selKind describes one selection protocol (wl_data_device for the
// clipboard, primary-selection-unstable-v1 for PRIMARY).
type selKind struct {
	name                           string
	ifSource, ifDevice             *iface
	opCreateSource, opGetDevice    uint16
	opSourceOffer, opSourceDestroy uint16
	opSetSelection                 uint16
	opOfferReceive, opOfferDestroy uint16
	opDeviceDestroy                uint16
	deviceDestroyMinVer            uint32
	evSourceSend, evSourceCancel   uint16
	evDeviceOffer, evDeviceSel     uint16
	evDeviceEnter                  int // -1 if none
}

var clipboardKind = &selKind{name: "clipboard", ifSource: ifDataSource, ifDevice: ifDataDevice,
	opCreateSource: opDDMCreateSource, opGetDevice: opDDMGetDevice,
	opSourceOffer: opSourceOffer, opSourceDestroy: opSourceDestroy, opSetSelection: opDeviceSetSelection,
	opOfferReceive: opOfferReceive, opOfferDestroy: opOfferDestroy,
	opDeviceDestroy: opDeviceRelease, deviceDestroyMinVer: 2,
	evSourceSend: 1, evSourceCancel: 2, evDeviceOffer: 0, evDeviceSel: 5, evDeviceEnter: 1}

var primaryKind = &selKind{name: "primary", ifSource: ifPrimarySource, ifDevice: ifPrimaryDevice,
	opCreateSource: opPrimaryMgrCreateSource, opGetDevice: opPrimaryMgrGetDevice,
	opSourceOffer: opPrimarySourceOffer, opSourceDestroy: opPrimarySourceDestroy,
	opSetSelection: opPrimaryDeviceSetSelection,
	opOfferReceive: opPrimaryOfferReceive, opOfferDestroy: opPrimaryOfferDestroy,
	opDeviceDestroy: opPrimaryDeviceDestroy, deviceDestroyMinVer: 1,
	evSourceSend: 0, evSourceCancel: 1, evDeviceOffer: 0, evDeviceSel: 1, evDeviceEnter: -1}

type selOffer struct {
	obj    *object
	mimes  []string
	action uint32 // wl_data_offer.action (drag and drop, dnd.go)
}

// selection is the state of one selection (clipboard or primary).
type selection struct {
	w    *Window
	kind *selKind
	mgr  *object

	mu      sync.Mutex
	device  *object
	owned   bool
	text    string
	source  *object
	offers  map[uint32]*selOffer
	current *selOffer
	writers int
	drag    *dndDrag // drag over our surface (clipboard kind only, dnd.go)

	rmu sync.Mutex // serializes reads
}

type selections struct {
	clipboard *selection
	primary   *selection
}

func newSelections(w *Window) *selections {
	return &selections{
		clipboard: &selection{w: w, kind: clipboardKind, mgr: w.ddm, offers: map[uint32]*selOffer{}},
		primary:   &selection{w: w, kind: primaryKind, mgr: w.primaryMgr, offers: map[uint32]*selOffer{}},
	}
}

func (s *selections) attachSeat(seat *object) {
	s.clipboard.attach(seat)
	s.primary.attach(seat)
}

func (s *selections) destroy() {
	if s == nil {
		return
	}
	s.clipboard.destroy()
	s.primary.destroy()
}

func (s *selection) attach(seat *object) {
	if s.mgr == nil {
		return
	}
	c := s.w.c
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.device != nil {
		return
	}
	dev, err := c.create(s.mgr, s.kind.opGetDevice, s.kind.ifDevice, s.mgr.version,
		func(*object) handler { return s.handleDevice },
		func(m *msg, dev *object) { m.u32(dev.id).u32(seat.id) },
		seat)
	if err != nil {
		return
	}
	s.device = dev
}

func (s *selection) destroy() {
	c := s.w.c
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.source != nil {
		c.destroy(s.source, s.kind.opSourceDestroy)
		s.source = nil
	}
	for id, o := range s.offers {
		s.destroyOfferLocked(o)
		delete(s.offers, id)
	}
	if s.current != nil {
		s.destroyOfferLocked(s.current)
		s.current = nil
	}
	if s.drag != nil {
		s.destroyOfferLocked(s.drag.offer)
		s.drag = nil
	}
	if s.device != nil {
		if s.device.version >= s.kind.deviceDestroyMinVer {
			c.destroy(s.device, s.kind.opDeviceDestroy)
		} else {
			c.destroyed(s.device)
		}
		s.device = nil
	}
	s.owned = false
	s.text = ""
}

func (s *selection) destroyOfferLocked(o *selOffer) {
	if o == nil || o.obj == nil {
		return
	}
	s.w.c.destroy(o.obj, s.kind.opOfferDestroy)
	o.obj = nil
}

func (s *selection) handleDevice(op uint16, args []arg) {
	c := s.w.c
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case op == s.kind.evDeviceOffer:
		obj := c.lookup(args[0].u)
		if obj == nil {
			return
		}
		off := &selOffer{obj: obj}
		c.setHandler(obj, func(op uint16, a []arg) {
			if op == 2 && s.kind == clipboardKind { // action(dnd_action)
				s.mu.Lock()
				off.action = a[0].u
				s.mu.Unlock()
				return
			}
			if op != 0 { // offer(mime)
				return
			}
			s.mu.Lock()
			if len(off.mimes) < maxOfferMimes && len(a[0].s) <= 256 {
				off.mimes = append(off.mimes, a[0].s)
			}
			s.mu.Unlock()
		})
		if len(s.offers) >= maxPendingOffers {
			for id, o := range s.offers {
				s.destroyOfferLocked(o)
				delete(s.offers, id)
				break
			}
		}
		s.offers[obj.id] = off
	case int(op) == s.kind.evDeviceEnter:
		s.dndEnter(args) // dnd.go
	case s.kind == clipboardKind && op == 2: // leave
		s.dndAbandonLocked(true)
	case s.kind == clipboardKind && op == 3: // motion
		s.dndMotion(args)
	case s.kind == clipboardKind && op == 4: // drop
		s.dndDrop()
	case op == s.kind.evDeviceSel:
		if s.current != nil {
			s.destroyOfferLocked(s.current)
			s.current = nil
		}
		a := args[0]
		if a.null {
			return
		}
		if o := s.offers[a.u]; o != nil {
			delete(s.offers, a.u)
			s.current = o
		}
	}
}

// write takes ownership of the selection with text.
func (s *selection) write(text string) error {
	if s.mgr == nil {
		return errNoSelection
	}
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "\uFFFD")
	}
	if len(text) > maxSelectionBytes {
		return errors.New("wayland: selection text too large")
	}
	c := s.w.c
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.device == nil {
		return errNoSelection
	}
	src, err := c.create(s.mgr, s.kind.opCreateSource, s.kind.ifSource, s.mgr.version,
		func(o *object) handler { return func(op uint16, args []arg) { s.handleSource(o, op, args) } },
		func(m *msg, o *object) { m.u32(o.id) })
	if err != nil {
		return err
	}
	for _, mt := range textMimes {
		if err := c.request(src, s.kind.opSourceOffer, func(m *msg) { m.str(mt) }); err != nil {
			c.destroy(src, s.kind.opSourceDestroy)
			return err
		}
	}
	serial := s.w.inp.Load().serial()
	if err := c.request(s.device, s.kind.opSetSelection, func(m *msg) { m.u32(src.id).u32(serial) }, src); err != nil {
		c.destroy(src, s.kind.opSourceDestroy)
		return err
	}
	old := s.source
	s.source = src
	s.owned = true
	s.text = text
	if old != nil {
		// Destroying old is atomic and idempotent (conn.destroy), so a
		// cancelled event for old racing on the reader goroutine cannot
		// send a second destroy.
		c.destroy(old, s.kind.opSourceDestroy)
	}
	return nil
}

func (s *selection) handleSource(src *object, op uint16, args []arg) {
	c := s.w.c
	s.mu.Lock()
	defer s.mu.Unlock()
	switch op {
	case s.kind.evSourceSend:
		fd := args[1].fd
		if s.source != src || s.writers >= maxActiveWriters || !isTextMime(args[0].s) {
			return // fd closed by the dispatcher
		}
		args[1].fd = -1
		data := s.text
		toLatin1 := args[0].s == "STRING"
		s.writers++
		go func() {
			if toLatin1 {
				data = latin1(data)
			}
			writeFD(fd, data)
			s.mu.Lock()
			s.writers--
			s.mu.Unlock()
		}()
	case s.kind.evSourceCancel:
		if s.source == src {
			s.source = nil
			s.owned = false
			s.text = ""
		}
		c.destroy(src, s.kind.opSourceDestroy)
	}
}

func isTextMime(m string) bool {
	for _, t := range textMimes {
		if m == t {
			return true
		}
	}
	return false
}

func latin1(s string) string {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		if r < 0x100 {
			b = append(b, byte(r))
		} else {
			b = append(b, '?')
		}
	}
	return string(b)
}

// writeFD writes data to a pipe or socket fd from the compositor, bounded
// in time. Regular files and other non-pollable fds are refused because
// SetWriteDeadline has no effect on them.
func writeFD(fd int, data string) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return
	}
	if mode := st.Mode & syscall.S_IFMT; mode != syscall.S_IFIFO && mode != syscall.S_IFSOCK {
		syscall.Close(fd)
		return
	}
	syscall.SetNonblock(fd, true)
	f := os.NewFile(uintptr(fd), "selection")
	defer f.Close()
	f.SetWriteDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(f, data)
}

// read returns the selection text.
func (s *selection) read() (string, error) {
	if s.mgr == nil {
		return "", errNoSelection
	}
	s.mu.Lock()
	if s.owned {
		t := s.text
		s.mu.Unlock()
		return t, nil
	}
	s.mu.Unlock()
	s.rmu.Lock()
	defer s.rmu.Unlock()
	s.mu.Lock()
	cur := s.current
	var mime string
	if cur != nil && cur.obj != nil {
	pick:
		for _, want := range textMimes {
			for _, m := range cur.mimes {
				if m == want {
					mime = m
					break pick
				}
			}
		}
	}
	if mime == "" {
		s.mu.Unlock()
		return "", ErrClipboardEmpty
	}
	var p [2]int
	if err := syscall.Pipe2(p[:], syscall.O_CLOEXEC); err != nil {
		s.mu.Unlock()
		return "", err
	}
	err := s.w.c.request(cur.obj, s.kind.opOfferReceive, func(m *msg) { m.str(mime).fd(p[1]) })
	s.mu.Unlock()
	syscall.Close(p[1])
	if err != nil {
		syscall.Close(p[0])
		return "", err
	}
	data, err := readFD(p[0], maxSelectionBytes, selectionTimeout)
	if err != nil {
		return "", err
	}
	if mime == "STRING" {
		var sb strings.Builder
		for _, b := range data {
			sb.WriteRune(rune(b))
		}
		return sb.String(), nil
	}
	return strings.ToValidUTF8(string(data), "\uFFFD"), nil
}

// readFD reads a pipe until EOF, the size cap or the deadline.
func readFD(fd int, maxBytes int, timeout time.Duration) ([]byte, error) {
	syscall.SetNonblock(fd, true)
	f := os.NewFile(uintptr(fd), "selection")
	defer f.Close()
	f.SetReadDeadline(time.Now().Add(timeout))
	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil, errors.New("wayland: selection owner did not respond")
		}
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, errors.New("wayland: selection too large")
	}
	return data, nil
}

// ReadClipboard returns the clipboard text.
func (w *Window) ReadClipboard() (string, error) { return w.clip.clipboard.read() }

// WriteClipboard puts text on the clipboard.
func (w *Window) WriteClipboard(text string) error { return w.clip.clipboard.write(text) }

// ReadPrimary returns the primary selection text.
func (w *Window) ReadPrimary() (string, error) { return w.clip.primary.read() }

// WritePrimary sets the primary selection.
func (w *Window) WritePrimary(text string) error { return w.clip.primary.write(text) }
