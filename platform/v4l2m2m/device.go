//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"browser/media"
)

// device is every kernel interaction of one open codec device. The real
// implementation is sysDev (sys_linux.go); tests use a simulated device.
type device interface {
	// ioctl issues one request; arg points at the request's struct.
	// Errors are syscall.Errno values, ErrTimeout or errDead.
	ioctl(req uintptr, arg unsafe.Pointer) error
	// mmap maps length bytes of the buffer at the given V4L2 offset
	// cookie (read-write, shared).
	mmap(offset uint32, length int) ([]byte, error)
	munmap(b []byte) error
	// poll waits up to timeout for the requested poll(2) events and
	// returns the received ones (0 when the timeout expired).
	poll(events int16, timeout time.Duration) (int16, error)
	close() error
}

// backend opens devices and lists candidate paths.
type backend struct {
	open func(path string, timeout time.Duration) (device, error)
	list func() []string
}

const (
	pollIn  = 0x1
	pollPri = 0x2
	pollOut = 0x4
	pollErr = 0x8
	pollHup = 0x10
	pollNvl = 0x20
)

var (
	errDead  = fmt.Errorf("%w: device handle is dead after an earlier timeout", ErrTimeout)
	errAgain = errors.New("v4l2m2m: no buffer ready")
	errPipe  = errors.New("v4l2m2m: last buffer already dequeued")
)

const defaultTimeout = 2 * time.Second

// Limits on what devices may report.
const (
	maxBuffers   = 32
	maxEnumIndex = 64        // formats / frame sizes enumerated per queue
	maxPlaneLen  = 256 << 20 // one mmap'd plane
	maxQueueMap  = (512 << 20) * int(ptrSize/4)
	maxStride    = 1 << 16
	maxEvents    = 32 // events dequeued per wake-up
)

// ioErr wraps a failed ioctl.
func ioErr(what string, err error) error {
	if errors.Is(err, ErrTimeout) || errors.Is(err, ErrDevice) {
		return fmt.Errorf("%s: %w", what, err)
	}
	return fmt.Errorf("%w: %s: %v", ErrDevice, what, err)
}

func devErrf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrDevice, fmt.Sprintf(format, a...))
}

func cString(b []byte) string {
	if i := strings.IndexByte(string(b), 0); i >= 0 {
		b = b[:i]
	}
	s := []rune(string(b))
	for i, r := range s {
		if r < 0x20 || r == 0x7f || r == '\uFFFD' {
			s[i] = '?'
		}
	}
	return string(s)
}

// capInfo is the validated result of VIDIOC_QUERYCAP.
type capInfo struct {
	driver, card string
	mplane       bool
}

// queryCaps runs QUERYCAP and reports whether the node is a streaming
// memory-to-memory device (and which buffer API it speaks).
func queryCaps(d device) (capInfo, bool, error) {
	var c v4l2Capability
	if err := d.ioctl(vidiocQuerycap, unsafe.Pointer(&c)); err != nil {
		return capInfo{}, false, ioErr("VIDIOC_QUERYCAP", err)
	}
	caps := c.Capabilities
	if caps&capDeviceCaps != 0 {
		caps = c.DeviceCaps
	}
	ci := capInfo{driver: cString(c.Driver[:]), card: cString(c.Card[:])}
	if caps&capStreaming == 0 {
		return ci, false, nil
	}
	switch {
	case caps&capVideoM2MMplane != 0:
		ci.mplane = true
	case caps&capVideoM2M != 0:
	case caps&(capVideoCaptureMplane|capVideoOutputMplane) == capVideoCaptureMplane|capVideoOutputMplane:
		ci.mplane = true // some old drivers advertise both directions instead of M2M
	case caps&(capVideoCapture|capVideoOutput) == capVideoCapture|capVideoOutput:
	default:
		return ci, false, nil
	}
	return ci, true, nil
}

func bufTypes(mplane bool) (out, capt uint32) {
	if mplane {
		return bufTypeVideoOutputMplane, bufTypeVideoCaptureMplane
	}
	return bufTypeVideoOutput, bufTypeVideoCapture
}

type fmtDesc struct {
	fourcc     uint32
	compressed bool
}

// enumFormats lists a queue's formats (bounded).
func enumFormats(d device, typ uint32) ([]fmtDesc, error) {
	var out []fmtDesc
	for i := 0; i < maxEnumIndex; i++ {
		fd := v4l2Fmtdesc{Index: uint32(i), Type: typ}
		if err := d.ioctl(vidiocEnumFmt, unsafe.Pointer(&fd)); err != nil {
			if err == syscall.EINVAL || err == syscall.ENOTTY {
				break
			}
			if len(out) > 0 {
				break
			}
			return nil, ioErr("VIDIOC_ENUM_FMT", err)
		}
		dup := false
		for _, o := range out {
			dup = dup || o.fourcc == fd.Pixelformat
		}
		if !dup {
			out = append(out, fmtDesc{fourcc: fd.Pixelformat, compressed: fd.Flags&fmtFlagCompressed != 0})
		}
	}
	return out, nil
}

// codecOf maps a stateful coded format to a canonical codec name.
func codecOf(f uint32) (Codec, bool) {
	switch f {
	case pixH264:
		return media.CodecH264, true
	case pixHEVC:
		return media.CodecHEVC, true
	case pixVP8:
		return media.CodecVP8, true
	case pixVP9:
		return media.CodecVP9, true
	case pixAV1:
		return media.CodecAV1, true
	}
	return "", false
}

// fourccOf maps a canonical codec name to its stateful coded format.
func fourccOf(c Codec) (uint32, bool) {
	switch c {
	case media.CodecH264:
		return pixH264, true
	case media.CodecHEVC:
		return pixHEVC, true
	case media.CodecVP8:
		return pixVP8, true
	case media.CodecVP9:
		return pixVP9, true
	case media.CodecAV1:
		return pixAV1, true
	}
	return 0, false
}

func hasFormat(l []fmtDesc, f uint32) bool {
	for _, d := range l {
		if d.fourcc == f {
			return true
		}
	}
	return false
}

// maxFrameSize returns the largest size ENUM_FRAMESIZES reports for a
// format (0, 0 when unknown), clamped to the media limits.
func maxFrameSize(d device, f uint32) (int, int) {
	mw, mh := 0, 0
	for i := 0; i < maxEnumIndex; i++ {
		fs := v4l2Frmsizeenum{Index: uint32(i), PixelFormat: f}
		if d.ioctl(vidiocEnumFramesizes, unsafe.Pointer(&fs)) != nil {
			break
		}
		var w, h uint32
		switch fs.Type {
		case frmsizeDiscrete:
			w, h = fs.U[0], fs.U[1]
		case frmsizeContinuous, frmsizeStepwise:
			w, h = fs.U[1], fs.U[4]
		default:
			continue
		}
		if int64(w) > int64(mw) {
			mw = int(min(w, media.MaxVideoWidth))
		}
		if int64(h) > int64(mh) {
			mh = int(min(h, media.MaxVideoHeight))
		}
		if fs.Type != frmsizeDiscrete {
			break
		}
	}
	return mw, mh
}

func streamOn(d device, typ uint32) error {
	t := int32(typ)
	if err := d.ioctl(vidiocStreamon, unsafe.Pointer(&t)); err != nil {
		return ioErr("VIDIOC_STREAMON", err)
	}
	return nil
}

func streamOff(d device, typ uint32) error {
	t := int32(typ)
	if err := d.ioctl(vidiocStreamoff, unsafe.Pointer(&t)); err != nil {
		return ioErr("VIDIOC_STREAMOFF", err)
	}
	return nil
}

func subscribe(d device, typ uint32) error {
	s := v4l2EventSubscription{Type: typ}
	if err := d.ioctl(vidiocSubscribeEvent, unsafe.Pointer(&s)); err != nil {
		return ioErr("VIDIOC_SUBSCRIBE_EVENT", err)
	}
	return nil
}

// setCtrl sets one codec control through VIDIOC_S_EXT_CTRLS.
func setCtrl(d device, id uint32, v int32) error {
	c := v4l2ExtControl{ID: id, Value: v}
	cs := v4l2ExtControls{Which: ctrlClassCodec, Count: 1, Controls: &c}
	if id&0xffff0000 == ctrlClassUser {
		cs.Which = ctrlClassUser
	}
	if err := d.ioctl(vidiocSExtCtrls, unsafe.Pointer(&cs)); err != nil {
		return ioErr("VIDIOC_S_EXT_CTRLS", err)
	}
	return nil
}

func getCtrl(d device, id uint32) (int32, error) {
	c := v4l2Control{ID: id}
	if err := d.ioctl(vidiocGCtrl, unsafe.Pointer(&c)); err != nil {
		return 0, ioErr("VIDIOC_G_CTRL", err)
	}
	return c.Value, nil
}

// ctrlRange reports a control's range; ok is false when the control is
// absent, disabled, read-only or reports an inverted range.
func ctrlRange(d device, id uint32) (lo, hi int32, ok bool) {
	q := v4l2Queryctrl{ID: id}
	if d.ioctl(vidiocQueryctrl, unsafe.Pointer(&q)) != nil || q.ID != id {
		return 0, 0, false
	}
	if q.Flags&(ctrlFlagDisabled|ctrlFlagReadOnly) != 0 || q.Minimum > q.Maximum {
		return 0, 0, false
	}
	return q.Minimum, q.Maximum, true
}

// setCtrlClamped sets an optional control, clamped to its reported range;
// absent controls are skipped silently.
func setCtrlClamped(d device, id uint32, v int32) bool {
	lo, hi, ok := ctrlRange(d, id)
	if !ok {
		return false
	}
	v = max(lo, min(hi, v))
	return setCtrl(d, id, v) == nil
}

func selection(d device, typ, target uint32) (v4l2Rect, error) {
	s := v4l2Selection{Type: typ, Target: target}
	if err := d.ioctl(vidiocGSelection, unsafe.Pointer(&s)); err != nil {
		return v4l2Rect{}, ioErr("VIDIOC_G_SELECTION", err)
	}
	return s.R, nil
}

func setSelection(d device, typ, target uint32, r v4l2Rect) error {
	s := v4l2Selection{Type: typ, Target: target, R: r}
	if err := d.ioctl(vidiocSSelection, unsafe.Pointer(&s)); err != nil {
		return ioErr("VIDIOC_S_SELECTION", err)
	}
	return nil
}

// setFrameRate sets the OUTPUT queue's frame interval (VIDIOC_S_PARM).
func setFrameRate(d device, typ uint32, fps float64) error {
	p := v4l2Streamparm{Type: typ}
	o := p.output()
	o.Timeperframe = v4l2Fract{Numerator: 1000, Denominator: uint32(fps*1000 + 0.5)}
	if err := d.ioctl(vidiocSParm, unsafe.Pointer(&p)); err != nil {
		return ioErr("VIDIOC_S_PARM", err)
	}
	return nil
}

// dequeueEvents drains pending events and reports whether a resolution
// change was among them.
func dequeueEvents(d device) (resChange bool, err error) {
	for i := 0; i < maxEvents; i++ {
		var ev v4l2Event
		if e := d.ioctl(vidiocDqevent, unsafe.Pointer(&ev)); e != nil {
			if e == syscall.ENOENT || e == syscall.EAGAIN || e == syscall.EINVAL {
				return resChange, nil
			}
			return resChange, ioErr("VIDIOC_DQEVENT", e)
		}
		if ev.Type == eventSourceChange {
			ch := uint32(ev.U[0]) | uint32(ev.U[1])<<8 | uint32(ev.U[2])<<16 | uint32(ev.U[3])<<24
			if ch&eventSrcChResolution != 0 {
				resChange = true
			}
		}
		if ev.Pending == 0 {
			return resChange, nil
		}
	}
	return resChange, nil
}

// tsMap maps synthetic V4L2 timestamps back to sample PTS values.
type tsMap struct {
	next int64
	ring [256]struct {
		id  int64
		pts time.Duration
	}
	last time.Duration
}

// add returns the timestamp for a new sample.
func (m *tsMap) add(pts time.Duration) v4l2Timeval {
	m.next++
	id := m.next
	e := &m.ring[id%int64(len(m.ring))]
	e.id, e.pts = id, pts
	return v4l2Timeval{Sec: int(id / 1000000), Usec: int(id % 1000000)}
}

// lookup maps a dequeued timestamp to its PTS (the last PTS when the
// timestamp is unknown).
func (m *tsMap) lookup(tv v4l2Timeval) time.Duration {
	if tv.Sec >= 0 && tv.Usec >= 0 && tv.Usec < 1000000 {
		id := int64(tv.Sec)*1000000 + int64(tv.Usec)
		if id > 0 && id <= m.next {
			if e := &m.ring[id%int64(len(m.ring))]; e.id == id {
				m.last = e.pts
				return e.pts
			}
		}
	}
	return m.last
}

// waitDev polls the device until one of events arrives, the deadline
// passes (ErrTimeout) or the device fails. A bare POLLERR (nothing queued
// anywhere yet) is retried after a short sleep.
func waitDev(d device, events int16, deadline time.Time) (int16, error) {
	for i := 0; i < 1<<16; i++ {
		left := time.Until(deadline)
		if left < 0 {
			left = 0
		}
		re, err := d.poll(events, left)
		if err != nil {
			return 0, ioErr("ppoll", err)
		}
		if re&pollNvl != 0 {
			return 0, devErrf("ppoll: POLLNVAL")
		}
		if re&(events|pollHup) != 0 {
			return re, nil
		}
		if left == 0 {
			return 0, ErrTimeout
		}
		if re == 0 {
			return 0, ErrTimeout // ppoll returns 0 only when the timeout expired
		}
		// POLLERR only: no buffer queued on either side right now.
		time.Sleep(min(time.Millisecond, left))
	}
	return 0, ErrTimeout
}
