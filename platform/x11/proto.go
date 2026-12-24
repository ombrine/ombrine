package x11

import (
	"errors"
	"fmt"
)

// Core request opcodes.
const (
	opCreateWindow           = 1
	opChangeWindowAttributes = 2
	opDestroyWindow          = 4
	opMapWindow              = 8
	opConfigureWindow        = 12
	opGetGeometry            = 14
	opInternAtom             = 16
	opChangeProperty         = 18
	opDeleteProperty         = 19
	opGetProperty            = 20
	opSetSelectionOwner      = 22
	opGetSelectionOwner      = 23
	opConvertSelection       = 24
	opSendEvent              = 25
	opWarpPointer            = 41
	opSetInputFocus          = 42
	opGetInputFocus          = 43
	opOpenFont               = 45
	opCloseFont              = 46
	opCreatePixmap           = 53
	opFreePixmap             = 54
	opCreateGC               = 55
	opFreeGC                 = 60
	opPutImage               = 72
	opGetImage               = 73
	opCreateColormap         = 78
	opFreeColormap           = 79
	opCreateCursor           = 93
	opCreateGlyphCursor      = 94
	opFreeCursor             = 95
	opQueryExtension         = 98
	opGetKeyboardMapping     = 101
	opBell                   = 104
	opGetModifierMapping     = 119
)

// Event codes.
const (
	evKeyPress         = 2
	evKeyRelease       = 3
	evButtonPress      = 4
	evButtonRelease    = 5
	evMotionNotify     = 6
	evEnterNotify      = 7
	evLeaveNotify      = 8
	evFocusIn          = 9
	evFocusOut         = 10
	evExpose           = 12
	evGraphicsExpose   = 13
	evNoExpose         = 14
	evUnmapNotify      = 18
	evMapNotify        = 19
	evReparentNotify   = 21
	evConfigureNotify  = 22
	evPropertyNotify   = 28
	evSelectionClear   = 29
	evSelectionRequest = 30
	evSelectionNotify  = 31
	evClientMessage    = 33
	evMappingNotify    = 34
	evGenericEvent     = 35
)

// Event masks.
const (
	maskKeyPress        = 1 << 0
	maskKeyRelease      = 1 << 1
	maskButtonPress     = 1 << 2
	maskButtonRelease   = 1 << 3
	maskEnterWindow     = 1 << 4
	maskLeaveWindow     = 1 << 5
	maskPointerMotion   = 1 << 6
	maskExposure        = 1 << 15
	maskStructureNotify = 1 << 17
	maskFocusChange     = 1 << 21
	maskPropertyChange  = 1 << 22
)

// Window attribute value-mask bits (CreateWindow / ChangeWindowAttributes).
const (
	cwBackPixmap  = 1 << 0
	cwBackPixel   = 1 << 1
	cwBorderPixel = 1 << 3
	cwBitGravity  = 1 << 4
	cwEventMask   = 1 << 11
	cwColormap    = 1 << 13
	cwCursor      = 1 << 14
)

// Core modifier state bits.
const (
	stShift   = 1 << 0
	stLock    = 1 << 1
	stControl = 1 << 2
	stMod1    = 1 << 3
	stButton1 = 1 << 8
	stButton2 = 1 << 9
	stButton3 = 1 << 10
)

const (
	atomNone            = 0
	atomPrimary         = 1
	atomAtom            = 4
	atomCardinal        = 6
	atomString          = 31
	atomWindow          = 33
	atomWMIconName      = 37
	atomWMName          = 39
	atomWMNormHints     = 40
	atomWMSizeHints     = 41
	atomWMClientMachine = 36
	atomWMClass         = 67
)

const (
	propModeReplace = 0
	propModeAppend  = 2
)

// internAtoms interns several atoms with pipelined requests.
func (c *conn) internAtoms(names []string, onlyIfExists bool) ([]uint32, error) {
	cks := make([]*cookie, len(names))
	for i, n := range names {
		if len(n) > 0xffff {
			return nil, errors.New("x11: atom name too long")
		}
		var oie byte
		if onlyIfExists {
			oie = 1
		}
		r := newReq(opInternAtom, oie, 4+len(n)).u16(uint16(len(n))).zero(2).str(n).pad()
		ck, err := c.send(r, nil, true)
		if err != nil {
			return nil, err
		}
		cks[i] = ck
	}
	out := make([]uint32, len(names))
	var firstErr error
	for i, ck := range cks {
		data, err := c.wait(ck)
		if err == nil && len(data) < 12 {
			err = errors.New("x11: short InternAtom reply")
		}
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("x11: InternAtom %q: %w", names[i], err)
			}
			continue
		}
		out[i] = le.Uint32(data[8:])
	}
	return out, firstErr
}

// queryExtension looks up (and caches) an extension.
func (c *conn) queryExtension(name string) (extInfo, error) {
	c.extMu.Lock()
	if e, ok := c.exts[name]; ok {
		c.extMu.Unlock()
		return e, nil
	}
	c.extMu.Unlock()
	r := newReq(opQueryExtension, 0, 4+len(name)).u16(uint16(len(name))).zero(2).str(name).pad()
	data, err := c.roundTrip(r)
	if err != nil {
		return extInfo{}, err
	}
	if len(data) < 12 {
		return extInfo{}, errors.New("x11: short QueryExtension reply")
	}
	e := extInfo{present: data[8] != 0, major: data[9], firstEvent: data[10], firstError: data[11]}
	if e.present && (e.major < 128 || (e.firstEvent != 0 && e.firstEvent < 64)) {
		// Extension opcodes are 128-255 and extension events 64-127: a
		// reply outside those ranges is bogus, so don't use the extension
		// (it would alias core requests or events).
		e = extInfo{}
	}
	c.extMu.Lock()
	c.exts[name] = e
	c.extMu.Unlock()
	return e, nil
}

// enableBigRequests enables the BIG-REQUESTS extension if present.
func (c *conn) enableBigRequests() {
	e, err := c.queryExtension("BIG-REQUESTS")
	if err != nil || !e.present {
		return
	}
	data, err := c.roundTrip(newReq(e.major, 0, 0)) // BigReqEnable
	if err != nil || len(data) < 12 {
		return
	}
	max := le.Uint32(data[8:])
	const maxBigReqLen = 16 << 20 // 64 MiB in 32-bit words; prevents 32-bit int overflow in maxRequestBytes
	if max > maxBigReqLen {
		max = maxBigReqLen
	}
	if max > uint32(c.maxReqLen) {
		c.wmu.Lock()
		c.maxReqLen = max
		c.bigReq = true
		c.wmu.Unlock()
	}
}

// changeProperty sets a property; data is in format-sized units.
func (c *conn) changeProperty(mode byte, win, prop, typ uint32, format byte, data []byte) error {
	unit := int(format / 8)
	if unit == 0 || len(data)%unit != 0 {
		return errors.New("x11: bad property data")
	}
	// Fixed request part is 24 bytes.
	if 24+len(data)+3 > c.maxRequestBytes() {
		return errRequestTooLarge
	}
	r := newReq(opChangeProperty, mode, 20+len(data)+3).
		u32(win).u32(prop).u32(typ).u8(format).zero(3).u32(uint32(len(data) / unit)).
		bytes(data).pad()
	return c.sendVoid(r)
}

func u32list(v ...uint32) []byte {
	b := make([]byte, 0, 4*len(v))
	for _, x := range v {
		b = le.AppendUint32(b, x)
	}
	return b
}

// getProperty reads a property. It returns the type, format and value
// bytes, and bytesAfter.
func (c *conn) getProperty(win, prop uint32, del bool, typ uint32, longOffset, longLength uint32) (rtype uint32, format byte, value []byte, after uint32, err error) {
	var d byte
	if del {
		d = 1
	}
	r := newReq(opGetProperty, d, 20).u32(win).u32(prop).u32(typ).u32(longOffset).u32(longLength)
	data, err := c.roundTrip(r)
	if err != nil {
		return 0, 0, nil, 0, err
	}
	if len(data) < 32 {
		return 0, 0, nil, 0, errors.New("x11: short GetProperty reply")
	}
	format = data[1]
	rtype = le.Uint32(data[8:])
	after = le.Uint32(data[12:])
	n := uint64(le.Uint32(data[16:]))
	unit := uint64(format / 8)
	if format != 0 && format != 8 && format != 16 && format != 32 {
		return 0, 0, nil, 0, errors.New("x11: bad property format")
	}
	if n*unit > uint64(len(data)-32) {
		return 0, 0, nil, 0, errors.New("x11: truncated GetProperty reply")
	}
	value = data[32 : 32+n*unit]
	return rtype, format, value, after, nil
}

func (c *conn) sendEvent(propagate bool, dest uint32, mask uint32, ev [32]byte) error {
	var p byte
	if propagate {
		p = 1
	}
	r := newReq(opSendEvent, p, 40).u32(dest).u32(mask).bytes(ev[:])
	return c.sendVoid(r)
}
