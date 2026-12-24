//go:build windows

package mf

import (
	"errors"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	mfVersion      = 0x00020070
	mfStartupLite  = 1
	enumSync       = 0x01
	enumAsync      = 0x02
	enumHardware   = 0x04
	enumLocal      = 0x10
	enumSortFilter = 0x40

	msgFlush          = 0x0
	msgDrain          = 0x1
	msgSetD3DManager  = 0x2
	msgBeginStreaming = 0x10000000
	msgEndStreaming   = 0x10000001
	msgEndOfStream    = 0x10000002
	msgStartOfStream  = 0x10000003

	outProvidesSamples   = 0x100
	outCanProvideSamples = 0x200
	lockRead             = 1
	interlaceProgressive = 2
	clsctxInprocServer   = 1
	callTimeout          = 5 * time.Second
	probeTimeout         = 3 * time.Second
	maxOutputPerInput    = 64 // ProcessOutput iterations per ProcessInput
)

var (
	startOnce sync.Once
	startErr  error
)

// startup loads Media Foundation and calls MFStartup once per process
// (never shut down: other users of MF in the process may rely on it).
func startup() error {
	startOnce.Do(func() {
		for _, p := range []*syscall.LazyProc{procCoInitializeEx, procCoCreateInstance, procCoTaskMemFree,
			procMFStartup, procMFTEnumEx, procMFCreateMediaType, procMFCreateSample, procMFCreateMemoryBuffer} {
			if err := p.Find(); err != nil {
				startErr = err
				return
			}
		}
		r, _, _ := procMFStartup.Call(mfVersion, mfStartupLite)
		startErr = hr(r)
	})
	return startErr
}

// --- IMFAttributes (also IMFMediaType, IMFSample, IMFActivate) ---------------

func (c com) setGUID(key, val *guid) error {
	return hr(c.call(24, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(val))))
}

func (c com) setUINT32(key *guid, v uint32) error {
	return hr(c.call(21, uintptr(unsafe.Pointer(key)), uintptr(v)))
}

func (c com) setUINT64(key *guid, v uint64) error {
	// The key's address is converted in the call expression (not packed
	// into a slice) so that call's uintptrescapes covers it.
	if unsafe.Sizeof(uintptr(0)) == 8 {
		return hr(c.call(22, uintptr(unsafe.Pointer(key)), uintptr(v)))
	}
	return hr(c.call(22, uintptr(unsafe.Pointer(key)), uintptr(uint32(v)), uintptr(uint32(v>>32))))
}

func (c com) getUINT32(key *guid) (uint32, error) {
	var v uint32
	err := hr(c.call(7, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v))))
	return v, err
}

func (c com) getUINT64(key *guid) (uint64, error) {
	var v uint64
	err := hr(c.call(8, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v))))
	return v, err
}

func (c com) getGUID(key *guid) (guid, error) {
	var v guid
	err := hr(c.call(10, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v))))
	return v, err
}

// getBlob reads a blob attribute of at most max bytes.
func (c com) getBlob(key *guid, max int) ([]byte, error) {
	var n uint32
	if err := hr(c.call(14, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&n)))); err != nil {
		return nil, err
	}
	if n == 0 || int(n) > max {
		return nil, errors.New("mf: blob size out of range")
	}
	b := make([]byte, n)
	var got uint32
	if err := hr(c.call(15, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&b[0])), uintptr(n), uintptr(unsafe.Pointer(&got)))); err != nil {
		return nil, err
	}
	if got > n {
		got = n
	}
	return b[:got], nil
}

// getString reads a string attribute (at most 512 UTF-16 units).
func (c com) getString(key *guid) string {
	var p uintptr
	var n uint32
	if hr(c.call(13, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&n)))) != nil || p == 0 {
		return ""
	}
	defer procCoTaskMemFree.Call(p)
	if n > 512 {
		n = 512
	}
	u := unsafe.Slice((*uint16)(ptr(p)), n)
	return syscall.UTF16ToString(u)
}

// --- object creation ---------------------------------------------------------

func newMediaType() (com, error) {
	var t com
	r, _, _ := procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&t)))
	if err := hr(r); err != nil {
		return 0, err
	}
	return t, nil
}

func newSample() (com, error) {
	var s com
	r, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&s)))
	if err := hr(r); err != nil {
		return 0, err
	}
	return s, nil
}

func newMemoryBuffer(n int) (com, error) {
	var b com
	r, _, _ := procMFCreateMemoryBuffer.Call(uintptr(uint32(n)), uintptr(unsafe.Pointer(&b)))
	if err := hr(r); err != nil {
		return 0, err
	}
	return b, nil
}

func coCreate(clsid, iid *guid) (com, error) {
	var o com
	r, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(clsid)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&o)))
	if err := hr(r); err != nil {
		return 0, err
	}
	return o, nil
}

// --- buffers -----------------------------------------------------------------

// sampleFromBytes wraps data in a new IMFSample with one memory buffer.
func sampleFromBytes(data []byte, t, dur time.Duration) (com, error) {
	buf, err := newMemoryBuffer(len(data))
	if err != nil {
		return 0, err
	}
	defer buf.release()
	var p uintptr
	var max, cur uint32
	if err := hr(buf.call(3, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&max)), uintptr(unsafe.Pointer(&cur)))); err != nil {
		return 0, err
	}
	if int(max) < len(data) {
		buf.call(4)
		return 0, errors.New("mf: buffer smaller than requested")
	}
	copy(unsafe.Slice((*byte)(ptr(p)), len(data)), data)
	buf.call(4)
	buf.call(6, uintptr(uint32(len(data))))
	s, err := newSample()
	if err != nil {
		return 0, err
	}
	if err := hr(s.call(42, uintptr(buf))); err != nil {
		s.release()
		return 0, err
	}
	s.call(36, u64(uint64(t/100))...)
	if dur > 0 {
		s.call(38, u64(uint64(dur/100))...)
	}
	return s, nil
}

func sampleTime(s com) time.Duration {
	t, _ := sampleTimeOK(s)
	return t
}

func sampleTimeOK(s com) (time.Duration, bool) {
	var t int64
	if hr(s.call(35, uintptr(unsafe.Pointer(&t)))) != nil {
		return 0, false
	}
	return time.Duration(t) * 100, true
}

// lockedBuffer is a CPU view of a media buffer.
type lockedBuffer struct {
	buf   com
	two   bool
	data  []byte // whole locked region
	scan0 int    // offset of the first row in data
	pitch int
}

// lock locks the sample's first buffer for reading. IMF2DBuffer2 gives the
// buffer bounds; plain buffers use defaultStride.
func lockSample(s com, defaultStride int) (*lockedBuffer, error) {
	var buf com
	if err := hr(s.call(40, 0, uintptr(unsafe.Pointer(&buf)))); err != nil {
		return nil, err
	}
	if b2, err := buf.queryInterface(&IID_IMF2DBuffer2); err == nil {
		var scan0, start uintptr
		var pitch int32
		var n uint32
		err := hr(b2.call(10, lockRead, uintptr(unsafe.Pointer(&scan0)), uintptr(unsafe.Pointer(&pitch)),
			uintptr(unsafe.Pointer(&start)), uintptr(unsafe.Pointer(&n))))
		if err == nil {
			if pitch <= 0 || scan0 < start || scan0-start >= uintptr(n) {
				b2.call(4)
				b2.release()
				buf.release()
				return nil, errors.New("mf: unsupported buffer layout")
			}
			buf.release()
			return &lockedBuffer{buf: b2, two: true, data: unsafe.Slice((*byte)(ptr(start)), n),
				scan0: int(scan0 - start), pitch: int(pitch)}, nil
		}
		b2.release()
	}
	var p uintptr
	var max, cur uint32
	if err := hr(buf.call(3, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&max)), uintptr(unsafe.Pointer(&cur)))); err != nil {
		buf.release()
		return nil, err
	}
	if cur > max {
		cur = max
	}
	return &lockedBuffer{buf: buf, data: unsafe.Slice((*byte)(ptr(p)), cur), pitch: defaultStride}, nil
}

func (l *lockedBuffer) unlock() {
	if l.two {
		l.buf.call(4)
	} else {
		l.buf.call(4)
	}
	l.buf.release()
}

// --- enumeration ---------------------------------------------------------------

type regType struct{ major, sub guid }

// enumResult receives MFTEnumEx's outputs (array and count).
type enumResult struct {
	arr uintptr
	n   uint32
}

// enumMFTs lists transforms of a category (activation objects, to be
// released by the caller).
func enumMFTs(category *guid, flags uint32, in, out *regType) ([]com, error) {
	// The GUID goes by value, which takes a variable number of slots, so
	// the arguments are packed into a slice and every Go address in it is
	// an integer that uintptrescapes cannot see: pin each target (which
	// also moves the outputs to the heap) for the whole call.
	res := new(enumResult)
	var pin runtime.Pinner
	pin.Pin(res)
	pin.Pin(category)
	if in != nil {
		pin.Pin(in)
	}
	if out != nil {
		pin.Pin(out)
	}
	args := guidArg(category)
	args = append(args, uintptr(flags), uintptr(unsafe.Pointer(in)), uintptr(unsafe.Pointer(out)),
		uintptr(unsafe.Pointer(&res.arr)), uintptr(unsafe.Pointer(&res.n)))
	r, _, _ := procMFTEnumEx.Call(args...)
	pin.Unpin()
	arr, n := res.arr, res.n
	if err := hr(r); err != nil {
		return nil, err
	}
	if arr == 0 {
		return nil, nil
	}
	defer procCoTaskMemFree.Call(arr)
	if n > 256 {
		n = 256
	}
	list := unsafe.Slice((*com)(ptr(arr)), n)
	return append([]com(nil), list...), nil
}

func releaseAll(l []com) {
	for _, c := range l {
		c.release()
	}
}

// activate creates the transform behind an activation object.
func activate(a com) (com, error) {
	var t com
	if err := hr(a.call(33, uintptr(unsafe.Pointer(&IID_IMFTransform)), uintptr(unsafe.Pointer(&t)))); err != nil {
		return 0, err
	}
	return t, nil
}

// --- IMFTransform --------------------------------------------------------------

type outputStreamInfo struct{ flags, size, alignment uint32 }

type outputDataBuffer struct {
	streamID uint32
	sample   com
	status   uint32
	events   com
}

func (t com) message(m uint32, param uintptr) error { return hr(t.call(23, uintptr(m), param)) }

func (t com) outputInfo() (outputStreamInfo, error) {
	var i outputStreamInfo
	err := hr(t.call(7, 0, uintptr(unsafe.Pointer(&i))))
	return i, err
}

// findOutputType selects the first available output type with subtype sub.
func (t com) setOutputSubtype(sub *guid) (com, error) {
	for i := 0; i < 64; i++ {
		var mt com
		r := t.call(14, 0, uintptr(i), uintptr(unsafe.Pointer(&mt)))
		if err := hr(r); err != nil {
			return 0, err
		}
		g, err := mt.getGUID(&MF_MT_SUBTYPE)
		if err == nil && g == *sub {
			if err := hr(t.call(16, 0, uintptr(mt), 0)); err != nil {
				mt.release()
				return 0, err
			}
			return mt, nil
		}
		mt.release()
	}
	return 0, errors.New("mf: no matching output type")
}
