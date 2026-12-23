//go:build windows

package windows

// Media Foundation camera capture (ptypes.VideoCapture).
//
// Each camera owns a dedicated locked OS thread (COM MTA + MFStartup) that
// activates the device, builds an IMFSourceReader with converters
// disabled, picks one of the stream's *native* media types
// (ptypes.BestVideoFormat over NV12, YUY2, UYVY, I420/IYUV, RGB32 and
// MJPG), and reads samples. Media Foundation never converts or decodes:
// MJPG frames are decoded by platform/internal/mjpeg (pure Go) and
// delivered as I420.
//
// ReadSample runs in asynchronous mode (an IMFSourceReaderCallback built
// by hand from syscall callbacks) so that the stream thread itself only
// ever waits on events with a timeout: a camera that stops delivering for
// 5 s (10 s for the first frame) ends the capture with ErrDeviceLost, and
// Close wakes the thread at once. The callback objects live in a fixed
// array of Go globals with real reference counts, so Media Foundation may
// keep and release them whenever it likes.
//
// Frame memory comes from IMF2DBuffer2::Lock2DSize (scanline pointer,
// signed pitch and the buffer bounds), else IMF2DBuffer::Lock2D, else
// IMFMediaBuffer::Lock with the type's default stride; the layout is
// checked against the buffer (computeLayout) and bottom-up images are
// flipped into a scratch buffer.

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"browser/platform/internal/mjpeg"
	"browser/platform/internal/ptypes"
)

const (
	maxCameraSlots     = 64
	maxNativeTypes     = 1024
	cameraFirstTimeout = 10 * time.Second
	cameraStallTimeout = 5 * time.Second
	maxSampleBytes     = 256 << 20
	mf2DLockRead       = 1
)

// --- IMFSourceReaderCallback objects ---------------------------------------------

type mfCBObj struct {
	vtbl *[6]uintptr
	refs int32
	slot int32
}

var (
	mfCBMu     sync.Mutex // guards mfCBOwners; held by the callbacks while they run
	mfCBObjs   [maxCameraSlots]mfCBObj
	mfCBOwners [maxCameraSlots]*mfCamera
	mfCBVtbl   [6]uintptr
	mfCBOnce   sync.Once
)

// mfCBFrom validates a this pointer against the slot array.
func mfCBFrom(this uintptr) *mfCBObj {
	base := uintptr(unsafe.Pointer(&mfCBObjs[0]))
	sz := unsafe.Sizeof(mfCBObj{})
	if this < base || this >= base+sz*maxCameraSlots || (this-base)%sz != 0 {
		return nil
	}
	return &mfCBObjs[(this-base)/sz]
}

func initMFCallbacks() {
	mfCBVtbl[0] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
		if ppv == 0 {
			return 0x80004003
		}
		out := (*uintptr)(ptrFromUintptr(ppv))
		o := mfCBFrom(this)
		if o != nil && riid != 0 {
			g := *(*capGUID)(ptrFromUintptr(riid))
			if g == capIIDUnknown || g == iidIMFSourceReaderCB {
				atomic.AddInt32(&o.refs, 1)
				*out = this
				return sOK
			}
		}
		*out = 0
		return eNoInterface
	})
	mfCBVtbl[1] = syscall.NewCallback(func(this uintptr) uintptr {
		if o := mfCBFrom(this); o != nil {
			return uintptr(atomic.AddInt32(&o.refs, 1))
		}
		return 1
	})
	mfCBVtbl[2] = syscall.NewCallback(func(this uintptr) uintptr {
		if o := mfCBFrom(this); o != nil {
			if n := atomic.AddInt32(&o.refs, -1); n >= 0 {
				return uintptr(n)
			}
			atomic.StoreInt32(&o.refs, 0)
		}
		return 0
	})
	// OnReadSample(hrStatus, dwStreamIndex, dwStreamFlags, llTimestamp,
	// pSample): the 64-bit timestamp takes two slots on 386.
	if unsafe.Sizeof(uintptr(0)) == 8 {
		mfCBVtbl[3] = syscall.NewCallback(func(this, hr, idx, flags, ts, sample uintptr) uintptr {
			return mfOnReadSample(this, hr, flags, sample)
		})
	} else {
		mfCBVtbl[3] = syscall.NewCallback(func(this, hr, idx, flags, tsLo, tsHi, sample uintptr) uintptr {
			return mfOnReadSample(this, hr, flags, sample)
		})
	}
	mfCBVtbl[4] = syscall.NewCallback(func(this, idx uintptr) uintptr { return sOK })     // OnFlush
	mfCBVtbl[5] = syscall.NewCallback(func(this, idx, ev uintptr) uintptr { return sOK }) // OnEvent
	for i := range mfCBObjs {
		mfCBObjs[i].vtbl = &mfCBVtbl
		mfCBObjs[i].slot = int32(i)
	}
}

// mfOnReadSample hands a sample (with a reference of its own) to the
// camera thread and wakes it.
func mfOnReadSample(this, hr, flags, sample uintptr) uintptr {
	o := mfCBFrom(this)
	if o == nil {
		return sOK
	}
	mfCBMu.Lock()
	defer mfCBMu.Unlock()
	c := mfCBOwners[o.slot]
	if c == nil {
		return sOK
	}
	if c.pend.sample != 0 {
		comRelease(&c.pend.sample)
	}
	if sample != 0 {
		comCall(sample, vtAddRef)
	}
	c.pend = mfPending{got: true, hr: uint32(hr), flags: uint32(flags), sample: sample, at: time.Now()}
	if c.sampleEv != 0 {
		procSetEvent.Call(c.sampleEv)
	}
	return sOK
}

// allocCBSlot binds a free callback object to c (nil when all are taken).
func allocCBSlot(c *mfCamera) *mfCBObj {
	mfCBOnce.Do(initMFCallbacks)
	mfCBMu.Lock()
	defer mfCBMu.Unlock()
	for i := range mfCBObjs {
		if mfCBOwners[i] == nil && atomic.LoadInt32(&mfCBObjs[i].refs) == 0 {
			mfCBOwners[i] = c
			atomic.StoreInt32(&mfCBObjs[i].refs, 1)
			return &mfCBObjs[i]
		}
	}
	return nil
}

func freeCBSlot(o *mfCBObj) {
	mfCBMu.Lock()
	c := mfCBOwners[o.slot]
	mfCBOwners[o.slot] = nil
	if c != nil && c.pend.sample != 0 {
		comRelease(&c.pend.sample)
	}
	mfCBMu.Unlock()
	atomic.AddInt32(&o.refs, -1)
}

// --- camera ------------------------------------------------------------------------

type mfPending struct {
	got    bool
	hr     uint32
	flags  uint32
	sample uintptr
	at     time.Time
}

type mfCamera struct {
	link   string
	native ptypes.VideoFormat // what the device sends
	format ptypes.VideoFormat // what deliver sees (MJPEG decoded to I420)

	// guarded by mfCBMu
	pend     mfPending
	sampleEv uintptr

	mu       sync.Mutex
	started  bool
	closed   bool
	err      error
	wake     uintptr // event: Close (0 once the thread exited)
	startCh  chan func(*ptypes.RawFrame)
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

// mfReader is the COM state owned by the camera thread.
type mfReader struct {
	c       *mfCamera
	cb      *mfCBObj
	source  uintptr
	reader  uintptr
	stride  int // MF_MT_DEFAULT_STRIDE of the current type (0 = unknown)
	scratch []byte
	jpg     mjpeg.Frame
	frame   ptypes.RawFrame
	bad     int // consecutive undecodable frames
}

func openCamera(link string, want ptypes.VideoFormat) (ptypes.VideoCapture, error) {
	if capProcMFStartup.Find() != nil || capProcMFCreateReaderFromSource.Find() != nil {
		return nil, ptypes.ErrDeviceNotFound
	}
	c := &mfCamera{link: link, startCh: make(chan func(*ptypes.RawFrame), 1), stop: make(chan struct{}),
		done: make(chan struct{})}
	ready := make(chan error, 1)
	go c.run(want, ready)
	select {
	case err := <-ready:
		if err != nil {
			<-c.done
			return nil, err
		}
	case <-time.After(comTimeout):
		c.Close()
		return nil, errors.Join(ptypes.ErrDeviceBusy, errCOMTimeout)
	}
	return c, nil
}

func (c *mfCamera) run(want ptypes.VideoFormat, ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(c.done)
	r := &mfReader{c: c}
	readySent := false
	sendReady := func(err error) {
		if !readySent {
			readySent = true
			ready <- err
		}
	}
	defer func() {
		if p := recover(); p != nil {
			err := errors.Join(ptypes.ErrDeviceLost, errors.New("mf: camera thread panic"))
			sendReady(err)
			c.end(err)
		}
	}()
	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	if failed(hr) && uint32(hr) != rpcEChanged {
		sendReady(captureOpenError("CoInitializeEx", hr))
		return
	}
	if !failed(hr) {
		defer procCoUninitialize.Call()
	}
	if !mfStartup() {
		sendReady(ptypes.ErrDeviceNotFound)
		return
	}
	defer mfShutdown()
	wake, _, _ := procCreateEventW.Call(0, 0, 0, 0)
	sev, _, _ := procCreateEventW.Call(0, 0, 0, 0)
	defer func() {
		c.mu.Lock()
		c.wake = 0
		c.mu.Unlock()
		mfCBMu.Lock()
		c.sampleEv = 0
		mfCBMu.Unlock()
		if wake != 0 {
			procCloseHandle.Call(wake)
		}
		if sev != 0 {
			procCloseHandle.Call(sev)
		}
	}()
	if wake == 0 || sev == 0 {
		sendReady(errors.New("mf: CreateEvent failed"))
		return
	}
	c.mu.Lock()
	c.wake = wake
	c.mu.Unlock()
	mfCBMu.Lock()
	c.sampleEv = sev
	mfCBMu.Unlock()

	err := r.open(want)
	defer r.close()
	if err != nil {
		sendReady(err)
		return
	}
	sendReady(nil)
	var deliver func(*ptypes.RawFrame)
	select {
	case deliver = <-c.startCh:
	case <-c.stop:
		return
	}
	r.stream(deliver, [2]uintptr{sev, wake})
}

// open activates the device and selects the native type closest to want.
func (r *mfReader) open(want ptypes.VideoFormat) error {
	c := r.c
	acts, err := enumVideoSources()
	if err != nil {
		return err
	}
	var act uintptr
	for i, a := range acts {
		if act == 0 && (c.link == "" || mfAllocString(a, mfDevSourceSymLink) == c.link) {
			act = a
			continue
		}
		comRelease(&acts[i])
	}
	if act == 0 {
		return ptypes.ErrDeviceNotFound
	}
	if c.link == "" {
		c.link = mfAllocString(act, mfDevSourceSymLink)
	}
	hr := comCall(act, vtActivateActivateObject, uintptr(unsafe.Pointer(&iidIMFMediaSource)), uintptr(unsafe.Pointer(&r.source)))
	comRelease(&act)
	if failed(hr) || r.source == 0 {
		if !failed(hr) {
			hr = eNoInterface
		}
		return captureOpenError("IMFActivate::ActivateObject", hr)
	}
	r.cb = allocCBSlot(c)
	if r.cb == nil {
		return errors.Join(ptypes.ErrDeviceBusy, errors.New("mf: too many open cameras"))
	}
	var attrs uintptr
	if hr, _, _ := capProcMFCreateAttributes.Call(uintptr(unsafe.Pointer(&attrs)), 3); failed(hr) {
		return captureOpenError("MFCreateAttributes", hr)
	}
	defer comRelease(&attrs)
	comCall(attrs, vtAttrSetUnknown, uintptr(unsafe.Pointer(&mfReaderAsyncCallback)), uintptr(unsafe.Pointer(r.cb)))
	comCall(attrs, vtAttrSetUINT32, uintptr(unsafe.Pointer(&mfReadwriteDisableConv)), 1)
	comCall(attrs, vtAttrSetUINT32, uintptr(unsafe.Pointer(&mfReaderDisableDXVA)), 1)
	if hr, _, _ := capProcMFCreateReaderFromSource.Call(r.source, attrs, uintptr(unsafe.Pointer(&r.reader))); failed(hr) || r.reader == 0 {
		if !failed(hr) {
			hr = eNoInterface
		}
		return captureOpenError("MFCreateSourceReaderFromMediaSource", hr)
	}
	comCall(r.reader, vtReaderSetStreamSelection, mfSourceReaderAllStreams, 0)
	if hr := comCall(r.reader, vtReaderSetStreamSelection, mfSourceReaderFirstVideo, 1); failed(hr) {
		return captureOpenError("IMFSourceReader::SetStreamSelection", hr)
	}
	var entries []mfFormatEntry
	for i := 0; i < maxNativeTypes; i++ {
		var mt uintptr
		hr := comCall(r.reader, vtReaderGetNativeMediaType, mfSourceReaderFirstVideo, uintptr(i), uintptr(unsafe.Pointer(&mt)))
		if failed(hr) || mt == 0 {
			break
		}
		if f, ok := mediaTypeFormat(mt); ok {
			entries = append(entries, mfFormatEntry{Index: i, Format: f})
		}
		comRelease(&mt)
	}
	entries = dedupFormats(entries)
	formats := make([]ptypes.VideoFormat, len(entries))
	for i, e := range entries {
		formats[i] = e.Format
	}
	best, ok := ptypes.BestVideoFormat(formats, want)
	if !ok {
		return errors.Join(ptypes.ErrCaptureFormat, errors.New("mf: camera offers no usable native format"))
	}
	idx := -1
	for _, e := range entries {
		if e.Format == best {
			idx = e.Index
			break
		}
	}
	var mt uintptr
	if hr := comCall(r.reader, vtReaderGetNativeMediaType, mfSourceReaderFirstVideo, uintptr(idx), uintptr(unsafe.Pointer(&mt))); failed(hr) || mt == 0 {
		return captureOpenError("IMFSourceReader::GetNativeMediaType", hr)
	}
	hr = comCall(r.reader, vtReaderSetCurrentMediaType, mfSourceReaderFirstVideo, 0, mt)
	r.stride = mediaTypeStride(mt)
	comRelease(&mt)
	if failed(hr) {
		return captureOpenError("IMFSourceReader::SetCurrentMediaType", hr)
	}
	c.native = best
	c.format = deliveredFormat(best)
	return nil
}

// deliveredFormat is what a native format looks like after our decoding.
func deliveredFormat(f ptypes.VideoFormat) ptypes.VideoFormat {
	if f.Pix == ptypes.PixMJPEG {
		f.Pix = ptypes.PixI420
	}
	return f
}

// mediaTypeFormat decodes a native media type (false for anything that is
// not an uncompressed or MJPG video type we take).
func mediaTypeFormat(mt uintptr) (ptypes.VideoFormat, bool) {
	var major, sub capGUID
	if hr := comCall(mt, vtAttrGetGUID, uintptr(unsafe.Pointer(&mfMTMajorType)), uintptr(unsafe.Pointer(&major))); failed(hr) || major != mfMediaTypeVideo {
		return ptypes.VideoFormat{}, false
	}
	if hr := comCall(mt, vtAttrGetGUID, uintptr(unsafe.Pointer(&mfMTSubtype)), uintptr(unsafe.Pointer(&sub))); failed(hr) {
		return ptypes.VideoFormat{}, false
	}
	var size, rate uint64
	if hr := comCall(mt, vtAttrGetUINT64, uintptr(unsafe.Pointer(&mfMTFrameSize)), uintptr(unsafe.Pointer(&size))); failed(hr) {
		return ptypes.VideoFormat{}, false
	}
	haveRate := !failed(comCall(mt, vtAttrGetUINT64, uintptr(unsafe.Pointer(&mfMTFrameRate)), uintptr(unsafe.Pointer(&rate))))
	return mfVideoFormat(sub, size, rate, haveRate)
}

func mediaTypeStride(mt uintptr) int {
	var v uint32
	if hr := comCall(mt, vtAttrGetUINT32, uintptr(unsafe.Pointer(&mfMTDefaultStride)), uintptr(unsafe.Pointer(&v))); failed(hr) {
		return 0
	}
	s := int(int32(v))
	if s > maxFramePitch || s < -maxFramePitch {
		return 0
	}
	return s
}

// stream reads samples until Close, an error or a stall.
func (r *mfReader) stream(deliver func(*ptypes.RawFrame), handles [2]uintptr) {
	c := r.c
	if hr := comCall(r.reader, vtReaderReadSample, mfSourceReaderFirstVideo, 0, 0, 0, 0, 0); failed(hr) {
		c.end(captureRunError("IMFSourceReader::ReadSample", hr))
		return
	}
	last := time.Now()
	limit := cameraFirstTimeout
	for {
		w, _, _ := procWaitForMultipleObjects.Call(2, uintptr(unsafe.Pointer(&handles[0])), 0, 500)
		if c.isClosed() {
			return
		}
		if w == waitFailed {
			c.end(errors.Join(ptypes.ErrDeviceLost, errors.New("mf: wait failed")))
			return
		}
		mfCBMu.Lock()
		p := c.pend
		c.pend = mfPending{}
		mfCBMu.Unlock()
		if !p.got {
			if time.Since(last) > limit {
				c.end(errors.Join(ptypes.ErrDeviceLost, errors.New("mf: camera stopped delivering frames")))
				return
			}
			continue
		}
		err := r.handle(p, deliver)
		if p.sample != 0 {
			comRelease(&p.sample)
		}
		if err != nil {
			c.end(err)
			return
		}
		if p.sample != 0 || p.flags&mfReaderFlagStreamTick != 0 {
			last, limit = time.Now(), cameraStallTimeout
		}
		if hr := comCall(r.reader, vtReaderReadSample, mfSourceReaderFirstVideo, 0, 0, 0, 0, 0); failed(hr) {
			c.end(captureRunError("IMFSourceReader::ReadSample", hr))
			return
		}
	}
}

// handle processes one ReadSample completion.
func (r *mfReader) handle(p mfPending, deliver func(*ptypes.RawFrame)) error {
	c := r.c
	if failed(uintptr(p.hr)) {
		return captureRunError("IMFSourceReader::OnReadSample", uintptr(p.hr))
	}
	if p.flags&mfReaderFlagError != 0 {
		return errors.Join(ptypes.ErrDeviceLost, errors.New("mf: source reader error"))
	}
	if p.flags&mfReaderFlagEndOfStream != 0 {
		return errors.Join(ptypes.ErrDeviceLost, errors.New("mf: end of stream"))
	}
	if p.flags&(mfReaderFlagCurrentChng|mfReaderFlagNativeChange) != 0 {
		var mt uintptr
		if hr := comCall(r.reader, vtReaderGetCurrentMediaType, mfSourceReaderFirstVideo, uintptr(unsafe.Pointer(&mt))); !failed(hr) && mt != 0 {
			f, ok := mediaTypeFormat(mt)
			r.stride = mediaTypeStride(mt)
			comRelease(&mt)
			if !ok {
				return errors.Join(ptypes.ErrCaptureFormat, errors.New("mf: camera switched to an unusable format"))
			}
			c.mu.Lock()
			c.native = f
			c.mu.Unlock()
		}
	}
	if p.sample == 0 {
		return nil
	}
	c.mu.Lock()
	native := c.native
	c.mu.Unlock()
	return r.deliverSample(p.sample, native, p.at, deliver)
}

// deliverSample locks the sample's buffer, lays the frame out and calls
// deliver; frames that do not match their format are dropped.
func (r *mfReader) deliverSample(sample uintptr, nf ptypes.VideoFormat, at time.Time, deliver func(*ptypes.RawFrame)) error {
	var count uint32
	var buf uintptr
	if hr := comCall(sample, vtSampleGetBufferCount, uintptr(unsafe.Pointer(&count))); failed(hr) || count == 0 {
		return nil
	}
	var hr uintptr
	if count == 1 {
		hr = comCall(sample, vtSampleGetBufferByIndex, 0, uintptr(unsafe.Pointer(&buf)))
	} else {
		hr = comCall(sample, vtSampleConvertContiguous, uintptr(unsafe.Pointer(&buf)))
	}
	if failed(hr) || buf == 0 {
		return nil
	}
	defer comRelease(&buf)
	f := &r.frame
	*f = ptypes.RawFrame{Format: nf, Captured: at}

	if nf.Pix == ptypes.PixMJPEG {
		var p uintptr
		var maxLen, cur uint32
		if hr := comCall(buf, vtMediaBufferLock, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&cur))); failed(hr) || p == 0 {
			return nil
		}
		n := int(min(cur, maxLen, maxSampleBytes))
		err := mjpeg.DecodeI420(unsafe.Slice((*byte)(ptrFromUintptr(p)), n), nf.Width, nf.Height, &r.jpg)
		comCall(buf, vtMediaBufferUnlock)
		if err != nil {
			r.bad++
			return nil
		}
		r.bad = 0
		f.Format = deliveredFormat(nf)
		f.Planes = [3][]byte{r.jpg.Y, r.jpg.U, r.jpg.V}
		f.Strides = [3]int{r.jpg.YStride, r.jpg.CStride, r.jpg.CStride}
		if f.Validate() != nil {
			return nil
		}
		r.c.deliver(deliver, f)
		return nil
	}

	// 2D buffers: Lock2DSize gives exact bounds.
	var b2 uintptr
	if hr := comCall(buf, vtQueryInterface, uintptr(unsafe.Pointer(&iidIMF2DBuffer2)), uintptr(unsafe.Pointer(&b2))); !failed(hr) && b2 != 0 {
		defer comRelease(&b2)
		var scan0, start uintptr
		var pitch int32
		var n uint32
		if hr := comCall(b2, vt2DBuffer2Lock2DSize, mf2DLockRead, uintptr(unsafe.Pointer(&scan0)), uintptr(unsafe.Pointer(&pitch)),
			uintptr(unsafe.Pointer(&start)), uintptr(unsafe.Pointer(&n))); !failed(hr) && scan0 != 0 {
			if scan0 >= start && start != 0 && n > 0 && n <= maxSampleBytes && scan0-start < uintptr(n) {
				mem := unsafe.Slice((*byte)(ptrFromUintptr(start)), int(n))
				r.layoutAndDeliver(f, mem, int(scan0-start), int(pitch), deliver)
			}
			comCall(b2, vt2DBufferUnlock2D)
			return nil
		}
	}
	var b1 uintptr
	if hr := comCall(buf, vtQueryInterface, uintptr(unsafe.Pointer(&iidIMF2DBuffer)), uintptr(unsafe.Pointer(&b1))); !failed(hr) && b1 != 0 {
		defer comRelease(&b1)
		var scan0 uintptr
		var pitch int32
		if hr := comCall(b1, vt2DBufferLock2D, uintptr(unsafe.Pointer(&scan0)), uintptr(unsafe.Pointer(&pitch))); !failed(hr) && scan0 != 0 {
			if startOff, n, ok := lock2DSpan(nf.Pix, nf.Width, nf.Height, int(pitch)); ok && n <= maxSampleBytes {
				mem := unsafe.Slice((*byte)(ptrFromUintptr(scan0+uintptr(startOff))), n)
				r.layoutAndDeliver(f, mem, -startOff, int(pitch), deliver)
			}
			comCall(b1, vt2DBufferUnlock2D)
			return nil
		}
	}
	// Plain contiguous buffer.
	var p uintptr
	var maxLen, cur uint32
	if hr := comCall(buf, vtMediaBufferLock, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&cur))); failed(hr) || p == 0 {
		return nil
	}
	n := int(min(cur, maxLen, maxSampleBytes))
	pitch := r.stride
	if pitch == 0 {
		pitch = nf.Pix.MinStride(0, nf.Width)
	}
	if n > 0 {
		mem := unsafe.Slice((*byte)(ptrFromUintptr(p)), n)
		r.layoutAndDeliver(f, mem, contiguousScan0(pitch, nf.Height), pitch, deliver)
	}
	comCall(buf, vtMediaBufferUnlock)
	return nil
}

func (r *mfReader) layoutAndDeliver(f *ptypes.RawFrame, mem []byte, scan0, pitch int, deliver func(*ptypes.RawFrame)) {
	nf := f.Format
	rows := paddedRows(nf.Pix, nf.Height, pitch, len(mem)-scan0)
	l, err := computeLayoutRows(nf.Pix, nf.Width, nf.Height, rows, len(mem), scan0, pitch)
	if err != nil {
		r.bad++
		return
	}
	if fillFrame(f, mem, l, &r.scratch) != nil {
		r.bad++
		return
	}
	r.bad = 0
	r.c.deliver(deliver, f)
}

func (r *mfReader) close() {
	comRelease(&r.reader)
	if r.source != 0 {
		comCall(r.source, vtSourceShutdown)
		comRelease(&r.source)
	}
	if r.cb != nil {
		freeCBSlot(r.cb)
		r.cb = nil
	}
}

// --- ptypes.VideoCapture -----------------------------------------------------------

// deliver calls fn unless the capture was closed.
func (c *mfCamera) deliver(fn func(*ptypes.RawFrame), f *ptypes.RawFrame) {
	if c.isClosed() {
		return
	}
	fn(f)
}

func (c *mfCamera) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// end stops the capture with err (first caller wins) and wakes the thread.
func (c *mfCamera) end(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.err = err
	if c.wake != 0 {
		procSetEvent.Call(c.wake)
	}
	c.mu.Unlock()
	c.stopOnce.Do(func() { close(c.stop) })
}

func (c *mfCamera) Start(deliver func(*ptypes.RawFrame)) error {
	if deliver == nil {
		return ptypes.ErrCaptureFormat
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		if c.err != nil {
			return c.err
		}
		return ptypes.ErrCaptureClosed
	}
	if c.started {
		return ptypes.ErrCaptureStarted
	}
	c.started = true
	c.startCh <- deliver
	return nil
}

func (c *mfCamera) Format() ptypes.VideoFormat { return c.format }
func (c *mfCamera) Done() <-chan struct{}      { return c.done }

func (c *mfCamera) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *mfCamera) Close() error {
	c.end(ptypes.ErrCaptureClosed)
	return nil
}
