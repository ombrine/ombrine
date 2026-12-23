package x11

import (
	"encoding/binary"
	"errors"
	"image"
	"math/bits"
	"strings"
)

// Wire helpers and reply parsers for screen capture (capture.go). Every
// parser takes a complete reply (32-byte header included) as delivered
// by conn.wait, checks every length against the bytes actually present
// and bounds every count, so a hostile server can only produce errors
// or garbage pixels.

// Core requests used only by capture (not in proto.go).
const (
	capOpGetWindowAttributes  = 3
	capOpQueryTree            = 15
	capOpGetAtomName          = 17
	capOpTranslateCoordinates = 40
)

// Core events used by capture.
const (
	capEvDestroyNotify = 17
)

// Core error codes.
const (
	capErrWindow   = 3
	capErrPixmap   = 4
	capErrMatch    = 8
	capErrDrawable = 9
)

// Extension minor opcodes.
const (
	rrQueryVersion = 0
	rrGetMonitors  = 42

	compQueryVersion     = 0
	compRedirectWindow   = 1
	compUnredirectWindow = 3
	compNameWindowPixmap = 6

	fixesQueryVersion   = 0
	fixesGetCursorImage = 4

	shmGetImage = 4
)

// Capture limits (on top of the conn-level reply cap).
const (
	maxCapTreeChildren = 4096      // root children examined by the fallback window list
	maxCapClientList   = 4096      // _NET_CLIENT_LIST entries read
	maxCapCursorSide   = 512       // cursor image width/height accepted
	maxCapTitleLongs   = 256       // 4-byte units of a title property read (1 KiB)
	maxCapThumbSide    = 4096      // thumbnail side
	maxCapAtomName     = 1024      // bytes of a monitor name kept
	capMaxMonitors     = 64        // monitors kept from GetMonitors
	maxCapShmBytes     = 256 << 20 // shared segment for ShmGetImage
)

// maxCapGetImage bounds the bytes of one GetImage reply: larger regions
// are read in chunks of rows (a variable so that tests can force
// chunking).
var maxCapGetImage = 8 << 20

var errCapShortReply = errors.New("x11: short capture reply")

// capMonitor is one RandR 1.5 monitor.
type capMonitor struct {
	name    uint32 // atom
	primary bool
	rect    image.Rectangle // root coordinates
}

// parseMonitors parses an RRGetMonitors reply.
func parseMonitors(data []byte) ([]capMonitor, error) {
	if len(data) < 32 {
		return nil, errCapShortReply
	}
	n := le.Uint32(data[12:])
	r := &rd{b: data, off: 32}
	var out []capMonitor
	for i := uint32(0); i < n && len(out) < capMaxMonitors; i++ {
		name := r.u32()
		primary := r.u8() != 0
		r.skip(1) // automatic
		nout := int(r.u16())
		x, y := int(int16(r.u16())), int(int16(r.u16()))
		w, h := int(r.u16()), int(r.u16())
		r.skip(8)        // mm sizes
		r.skip(4 * nout) // outputs
		if r.err {
			if len(out) == 0 {
				return nil, errCapShortReply
			}
			break
		}
		if w <= 0 || h <= 0 {
			continue
		}
		out = append(out, capMonitor{name: name, primary: primary, rect: image.Rect(x, y, x+w, y+h)})
	}
	return out, nil
}

// parseAtomName parses a GetAtomName reply (bounded, any bytes).
func parseAtomName(data []byte) string {
	if len(data) < 32 {
		return ""
	}
	n := int(le.Uint16(data[8:]))
	n = min(n, len(data)-32, maxCapAtomName)
	return strings.ToValidUTF8(string(data[32:32+n]), "\uFFFD")
}

// parseQueryTree returns the children of a QueryTree reply (at most
// maxCapTreeChildren).
func parseQueryTree(data []byte) ([]uint32, error) {
	if len(data) < 32 {
		return nil, errCapShortReply
	}
	n := int(le.Uint16(data[16:]))
	n = min(n, (len(data)-32)/4, maxCapTreeChildren)
	out := make([]uint32, n)
	for i := range out {
		out[i] = le.Uint32(data[32+4*i:])
	}
	return out, nil
}

// capWinAttrs is the part of a GetWindowAttributes reply capture uses.
type capWinAttrs struct {
	visual           uint32
	class            uint16 // 1 InputOutput, 2 InputOnly
	mapState         byte   // 0 Unmapped, 1 Unviewable, 2 Viewable
	overrideRedirect bool
}

func parseWinAttrs(data []byte) (capWinAttrs, error) {
	if len(data) < 44 {
		return capWinAttrs{}, errCapShortReply
	}
	return capWinAttrs{visual: le.Uint32(data[8:]), class: le.Uint16(data[12:]),
		mapState: data[26], overrideRedirect: data[27] != 0}, nil
}

// capGeom is a GetGeometry reply.
type capGeom struct {
	depth      byte
	root       uint32
	x, y, w, h int
	border     int
}

func parseGeometry(data []byte) (capGeom, error) {
	if len(data) < 32 {
		return capGeom{}, errCapShortReply
	}
	return capGeom{depth: data[1], root: le.Uint32(data[8:]),
		x: int(int16(le.Uint16(data[12:]))), y: int(int16(le.Uint16(data[14:]))),
		w: int(le.Uint16(data[16:])), h: int(le.Uint16(data[18:])), border: int(le.Uint16(data[20:]))}, nil
}

// parseTranslate returns the destination coordinates of a
// TranslateCoordinates reply.
func parseTranslate(data []byte) (image.Point, error) {
	if len(data) < 32 {
		return image.Point{}, errCapShortReply
	}
	return image.Pt(int(int16(le.Uint16(data[12:]))), int(int16(le.Uint16(data[14:])))), nil
}

// parsePropertyReply decodes a GetProperty reply like conn.getProperty.
func parsePropertyReply(data []byte) (rtype uint32, format byte, value []byte, err error) {
	if len(data) < 32 {
		return 0, 0, nil, errCapShortReply
	}
	format = data[1]
	rtype = le.Uint32(data[8:])
	n := uint64(le.Uint32(data[16:]))
	if format != 0 && format != 8 && format != 16 && format != 32 {
		return 0, 0, nil, errors.New("x11: bad property format")
	}
	unit := uint64(format / 8)
	if n*unit > uint64(len(data)-32) {
		return 0, 0, nil, errors.New("x11: truncated GetProperty reply")
	}
	return rtype, format, data[32 : 32+n*unit], nil
}

// parseWindowList decodes a format-32 property of window ids (at most
// max entries).
func parseWindowList(format byte, value []byte, max int) []uint32 {
	if format != 32 {
		return nil
	}
	n := min(len(value)/4, max)
	out := make([]uint32, 0, n)
	for i := 0; i < n; i++ {
		if id := le.Uint32(value[4*i:]); id != 0 {
			out = append(out, id)
		}
	}
	return out
}

// capCursor is an XFixes cursor image (premultiplied ARGB words).
type capCursor struct {
	x, y       int // pointer position, root coordinates
	w, h       int
	xhot, yhot int
	serial     uint32
	pix        []byte // w*h little-endian ARGB words (client byte order)
}

func parseCursorImage(data []byte) (capCursor, error) {
	if len(data) < 32 {
		return capCursor{}, errCapShortReply
	}
	cur := capCursor{x: int(int16(le.Uint16(data[8:]))), y: int(int16(le.Uint16(data[10:]))),
		w: int(le.Uint16(data[12:])), h: int(le.Uint16(data[14:])),
		xhot: int(le.Uint16(data[16:])), yhot: int(le.Uint16(data[18:])), serial: le.Uint32(data[20:])}
	if cur.w > maxCapCursorSide || cur.h > maxCapCursorSide {
		return capCursor{}, errors.New("x11: cursor image too large")
	}
	n := 4 * cur.w * cur.h
	if len(data)-32 < n {
		return capCursor{}, errCapShortReply
	}
	cur.pix = data[32 : 32+n]
	return cur, nil
}

// capImageReply checks a GetImage reply for h rows of the given stride
// and depth and returns its pixel data.
func capImageReply(data []byte, depth byte, stride, h int) ([]byte, error) {
	if len(data) < 32 {
		return nil, errCapShortReply
	}
	if data[1] != depth {
		return nil, errCapDepth
	}
	if stride <= 0 || h <= 0 || (len(data)-32)/stride < h {
		return nil, errCapShortReply
	}
	return data[32 : 32+stride*h], nil
}

var errCapDepth = errors.New("x11: captured image has an unexpected depth")

// capVisual finds visual id in the screen's depths.
func capVisual(sc *Screen, id uint32) (VisualType, byte, bool) {
	for _, d := range sc.Depths {
		for _, v := range d.Visuals {
			if v.ID == id {
				return v, d.Depth, true
			}
		}
	}
	return VisualType{}, 0, false
}

// capPixfmt returns the pixel format of a capturable drawable: depth 24
// or 32, a TrueColor visual and 24 or 32 bits per pixel; anything else
// is errCapFormat (ptypes.ErrCaptureFormat for callers).
func capPixfmt(s *Setup, depth byte, v VisualType) (*pixfmt, error) {
	if (depth != 24 && depth != 32) || v.Class != visualTrueColor {
		return nil, errCapFormat
	}
	pf, err := newPixfmt(depth, v, s.Formats, s.ImageByteOrder == 1)
	if err != nil || (pf.bpp != 24 && pf.bpp != 32) || pf.rbits > 8 || pf.gbits > 8 || pf.bbits > 8 {
		return nil, errCapFormat
	}
	return pf, nil
}

var errCapFormat = errors.New("x11: unsupported visual for capture")

// The opaque-alpha masks are variables (see pixconv: constant bytes make
// the compiler split the 64-bit stores).
var (
	capAlpha64 uint64 = 0xff000000ff000000
	capAlpha32 uint32 = 0xff000000
)

// toBGRA converts h rows of ZPixmap data (row stride srcStride) of width
// w to opaque BGRA rows of stride 4*w in dst. The caller guarantees
// len(src) >= srcStride*(h-1)+pf.stride(w) and len(dst) >= 4*w*h.
func (pf *pixfmt) toBGRA(dst, src []byte, srcStride, w, h int) {
	bpp := pf.bpp / 8
	for y := 0; y < h; y++ {
		s := src[y*srcStride : y*srcStride+bpp*w]
		d := dst[y*4*w : (y+1)*4*w]
		switch pf.fast {
		case 1: // B G R X bytes already
			i := 0
			a := capAlpha64
			for ; i+8 <= len(d); i += 8 {
				binary.LittleEndian.PutUint64(d[i:i+8], binary.LittleEndian.Uint64(s[i:i+8])|a)
			}
			if i < len(d) {
				binary.LittleEndian.PutUint32(d[i:i+4], binary.LittleEndian.Uint32(s[i:i+4])|capAlpha32)
			}
		case 2: // X R G B bytes
			for i := 0; i+4 <= len(d); i += 4 {
				v := bits.ReverseBytes32(binary.LittleEndian.Uint32(s[i : i+4]))
				binary.LittleEndian.PutUint32(d[i:i+4], v|capAlpha32)
			}
		default:
			for x := 0; x < w; x++ {
				p := getPixel(s[x*bpp:], bpp, pf.msbFirst)
				o := d[4*x : 4*x+4 : 4*x+4]
				o[0] = expand((p&pf.bmask)>>pf.bshift, pf.bbits)
				o[1] = expand((p&pf.gmask)>>pf.gshift, pf.gbits)
				o[2] = expand((p&pf.rmask)>>pf.rshift, pf.rbits)
				o[3] = 0xff
			}
		}
	}
}

// blendCursor composites a premultiplied ARGB cursor image with its
// top-left corner at (cx, cy) over the opaque BGRA frame dst (w×h).
func blendCursor(dst []byte, w, h int, cur *capCursor, cx, cy int) {
	if cur.w <= 0 || cur.h <= 0 || len(cur.pix) < 4*cur.w*cur.h || len(dst) < 4*w*h {
		return
	}
	x0, y0 := max(cx, 0), max(cy, 0)
	x1, y1 := min(cx+cur.w, w), min(cy+cur.h, h)
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			p := le.Uint32(cur.pix[4*((y-cy)*cur.w+(x-cx)):])
			a := p >> 24
			if a == 0 && p == 0 {
				continue
			}
			o := dst[4*(y*w+x) : 4*(y*w+x)+4 : 4*(y*w+x)+4]
			inv := 255 - a
			o[0] = capClamp(p&0xff + (uint32(o[0])*inv+127)/255)
			o[1] = capClamp(p>>8&0xff + (uint32(o[1])*inv+127)/255)
			o[2] = capClamp(p>>16&0xff + (uint32(o[2])*inv+127)/255)
			o[3] = 0xff
		}
	}
}

func capClamp(v uint32) byte {
	if v > 255 {
		return 255
	}
	return byte(v)
}

// scaleBGRAToRGBA box-filters a BGRA frame (w×h, stride 4*w) down to fit
// within max (keeping the aspect ratio, never enlarging) and returns it
// as an opaque RGBA image.
func scaleBGRAToRGBA(src []byte, w, h int, max image.Point) *image.RGBA {
	if w <= 0 || h <= 0 || len(src) < 4*w*h {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	mx := min(maxInt(max.X, 1), maxCapThumbSide)
	my := min(maxInt(max.Y, 1), maxCapThumbSide)
	dw, dh := w, h
	if dw > mx || dh > my {
		// Fit inside mx×my.
		if w*my > h*mx {
			dw, dh = mx, maxInt(1, h*mx/w)
		} else {
			dw, dh = maxInt(1, w*my/h), my
		}
	}
	img := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for dy := 0; dy < dh; dy++ {
		sy0, sy1 := dy*h/dh, maxInt((dy+1)*h/dh, dy*h/dh+1)
		for dx := 0; dx < dw; dx++ {
			sx0, sx1 := dx*w/dw, maxInt((dx+1)*w/dw, dx*w/dw+1)
			var b, g, r, n uint32
			for sy := sy0; sy < sy1; sy++ {
				row := src[4*(sy*w+sx0) : 4*(sy*w+sx1)]
				for i := 0; i+4 <= len(row); i += 4 {
					b += uint32(row[i])
					g += uint32(row[i+1])
					r += uint32(row[i+2])
					n++
				}
			}
			o := img.PixOffset(dx, dy)
			img.Pix[o] = byte(r / n)
			img.Pix[o+1] = byte(g / n)
			img.Pix[o+2] = byte(b / n)
			img.Pix[o+3] = 0xff
		}
	}
	return img
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// isXErr reports whether err is an X protocol error with one of codes.
func isXErr(err error, codes ...byte) bool {
	var xe *Error
	if !errors.As(err, &xe) {
		return false
	}
	for _, c := range codes {
		if xe.Code == c {
			return true
		}
	}
	return false
}

// capWait waits for a reply like conn.wait. When the server does not
// answer in time (or the stream broke), the connection is closed: the
// remaining pipelined replies would each wait the full timeout, and the
// stream cannot be trusted any more. Capture connections are re-dialled
// on demand (control) or end the capture (ErrDeviceLost).
func capWait(c *conn, ck *cookie) ([]byte, error) {
	if ck == nil {
		return nil, ErrClosed
	}
	data, err := c.wait(ck)
	return data, capCheck(c, err)
}

// capCheck closes c after a failure that is not an X error (see
// capWait) and returns err.
func capCheck(c *conn, err error) error {
	if err != nil && err != errMissingReply {
		var xe *Error
		if !errors.As(err, &xe) {
			c.close()
		}
	}
	return err
}

// capRoundTrip is conn.roundTrip with capWait's failure handling.
func capRoundTrip(c *conn, r *req) ([]byte, error) {
	ck, err := c.send(r, nil, true)
	if err != nil {
		return nil, err
	}
	return capWait(c, ck)
}

// capQueryExtension is conn.queryExtension with capWait's failure
// handling.
func capQueryExtension(c *conn, name string) (extInfo, error) {
	e, err := c.queryExtension(name)
	return e, capCheck(c, err)
}
