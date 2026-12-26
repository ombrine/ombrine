//go:build darwin && !ios

package darwin

// AVFoundation cameras: enumeration (AVCaptureDeviceDiscoverySession,
// falling back to +devicesWithMediaType:) with their formats, and capture
// through AVCaptureSession + AVCaptureDeviceInput +
// AVCaptureVideoDataOutput. The sample-buffer delegate is a class built at
// runtime (BrowserGoCaptureDelegate) whose callback runs on the capture's
// own serial dispatch queue: it locks the CVPixelBuffer, checks every
// plane against the frame size, calls deliver, and unlocks.
//
// videoSession (also used by the ScreenCaptureKit capture) implements the
// VideoCapture life cycle: Start/Close/Done/Err, no deliver after Close,
// teardown on a goroutine (Close may come from inside deliver), Done
// closed once the OS objects are gone.

import (
	"errors"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"

	"browser/internal/brand"
	"browser/platform/internal/ptypes"
)

// Timeouts of blocking AVFoundation calls.
const (
	avfStartTimeout = 10 * time.Second
	avfStopTimeout  = 5 * time.Second
)

// ---------------------------------------------------------------- session

// videoSession is the common VideoCapture state of a camera or screen
// capture.
type videoSession struct {
	format   ptypes.VideoFormat
	done     chan struct{}
	teardown func() // releases the OS objects; runs once, on a goroutine

	mu      sync.Mutex
	started bool
	closed  bool
	err     error
	deliver func(*ptypes.RawFrame)

	frame     ptypes.RawFrame // reused; only touched on the delivery queue
	badFrames int64
}

func newVideoSession() videoSession { return videoSession{done: make(chan struct{})} }

// Start begins delivering frames (frames arriving before Start are
// dropped).
func (s *videoSession) Start(deliver func(*ptypes.RawFrame)) error {
	if deliver == nil {
		return ptypes.ErrCaptureFormat
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		if s.err != nil {
			return s.err
		}
		return ptypes.ErrCaptureClosed
	}
	if s.started {
		return ptypes.ErrCaptureStarted
	}
	s.started, s.deliver = true, deliver
	return nil
}

// Format returns the opened format (delivered frames carry their own).
func (s *videoSession) Format() ptypes.VideoFormat { return s.format }

// Done is closed once the capture ended and its OS objects are released.
func (s *videoSession) Done() <-chan struct{} { return s.done }

// Err says why the capture ended (nil while it runs).
func (s *videoSession) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close stops the capture; it returns at once (the OS teardown runs on a
// goroutine and closes Done).
func (s *videoSession) Close() error {
	s.end(ptypes.ErrCaptureClosed)
	return nil
}

// end stops the capture with err (first caller wins). Never blocks.
func (s *videoSession) end(err error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed, s.err = true, err
	td := s.teardown
	s.mu.Unlock()
	go func() {
		defer close(s.done)
		defer func() { recover() }()
		if td != nil {
			td()
		}
	}()
}

func (s *videoSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// deliverPixelBuffer runs on the delivery queue: it maps pb, validates
// the planes and calls deliver; the buffer is unlocked only after deliver
// returned.
func (s *videoSession) deliverPixelBuffer(pb uintptr, captured time.Time) {
	if pb == 0 {
		return
	}
	s.mu.Lock()
	ok, deliver := s.started && !s.closed, s.deliver
	s.mu.Unlock()
	if !ok {
		return
	}
	if cvPixelBufferLockBaseAddress(pb, kCVPixelBufferLockReadOnly) != 0 {
		return
	}
	defer cvPixelBufferUnlockBaseAddress(pb, kCVPixelBufferLockReadOnly)
	f := &s.frame
	if !fillFrame(f, pb, s.format.FPS) {
		s.badFrames++
		return
	}
	f.Captured = captured
	deliver(f)
	*f = ptypes.RawFrame{} // drop the references to CoreVideo memory
}

const kCVPixelBufferLockReadOnly = 1

// fillFrame points f at the planes of a locked CVPixelBuffer after
// checking each plane's stride and height against the frame size.
func fillFrame(f *ptypes.RawFrame, pb uintptr, fps float64) bool {
	pix := pixFromFourCC(cvPixelBufferGetPixelFormatType(pb))
	if pix == ptypes.PixUnknown || pix == ptypes.PixMJPEG {
		return false
	}
	w, h := int(cvPixelBufferGetWidth(pb)), int(cvPixelBufferGetHeight(pb))
	n := pix.Planes()
	planar := cvPixelBufferIsPlanar(pb)
	if planar && int(cvPixelBufferGetPlaneCount(pb)) != n || !planar && n != 1 {
		return false
	}
	*f = ptypes.RawFrame{Format: ptypes.VideoFormat{Width: w, Height: h, FPS: fps, Pix: pix}}
	for i := 0; i < n; i++ {
		var base, bpr, ph uintptr
		if planar {
			base = cvPixelBufferGetBaseAddressOfPlane(pb, uintptr(i))
			bpr = cvPixelBufferGetBytesPerRowOfPlane(pb, uintptr(i))
			ph = cvPixelBufferGetHeightOfPlane(pb, uintptr(i))
		} else {
			base, bpr, ph = cvPixelBufferGetBaseAddress(pb), cvPixelBufferGetBytesPerRow(pb), uintptr(h)
		}
		if base == 0 || bpr > maxPlaneStride || ph > ptypes.MaxVideoDimension {
			return false
		}
		span, ok := planeSpan(pix, i, w, h, int(bpr), int(ph))
		if !ok {
			return false
		}
		f.Planes[i] = unsafe.Slice((*byte)(audioPtr(base)), span)
		f.Strides[i] = int(bpr)
	}
	return f.Validate() == nil
}

// hostCaptureTime estimates the wall-clock capture time of a sample
// buffer from its presentation time stamp (host-clock based for cameras
// and ScreenCaptureKit).
func hostCaptureTime(sb uintptr) time.Time {
	now := time.Now()
	ps, ok1 := cmSampleBufferGetPresentationTime(sb).seconds()
	hs, ok2 := cmClockGetTime(cmClockGetHostTimeClock()).seconds()
	if ok1 && ok2 {
		if d := hs - ps; d >= 0 && d < 1 {
			return now.Add(-time.Duration(d * float64(time.Second)))
		}
	}
	return now
}

var (
	dispatchNoopOnce sync.Once
	dispatchNoopCB   uintptr
)

// drainQueue waits (bounded) until every block already on queue ran.
func drainQueue(queue uintptr, timeout time.Duration) bool {
	if queue == 0 {
		return true
	}
	dispatchNoopOnce.Do(func() { dispatchNoopCB = purego.NewCallback(func(ctx uintptr) {}) })
	return runTimeout(timeout, func() { dispatch_sync_f(queue, 0, dispatchNoopCB) })
}

// runTimeout runs fn on a goroutine and reports whether it finished in
// time (if not, it keeps running in the background).
func runTimeout(timeout time.Duration, fn func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { recover() }()
		fn()
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// ---------------------------------------------------------------- enumeration

// cameraList returns the cameras (autoreleased; call inside capPool).
func cameraList() []uintptr {
	dev := class("AVCaptureDevice")
	if dev == 0 {
		return nil
	}
	var arr uintptr
	if ds := class("AVCaptureDeviceDiscoverySession"); ds != 0 && len(avDeviceTypes) > 0 {
		types := msg(class("NSArray"), "arrayWithObjects:count:", unsafe.Pointer(&avDeviceTypes[0]), uint64(len(avDeviceTypes)))
		if types != 0 {
			if s := msg(ds, "discoverySessionWithDeviceTypes:mediaType:position:", types, avMediaTypeVideo, int64(0)); s != 0 {
				arr = msg(s, "devices")
			}
		}
	}
	if arr == 0 {
		arr = msg(dev, "devicesWithMediaType:", avMediaTypeVideo)
	}
	return nsArray(arr, ptypes.MaxCaptureDevices)
}

// readCamFormats reads a device's formats (and the borrowed format and
// frame-rate-range objects, for opening).
func readCamFormats(d uintptr) (fs []camFormat, fobjs []uintptr, robjs [][]uintptr) {
	for _, f := range nsArray(msg(d, "formats"), maxCamFormats) {
		desc := msg(f, "formatDescription")
		if desc == 0 {
			continue
		}
		dims := cmVideoFormatDescriptionGetDims(desc)
		cf := camFormat{sub: cmFormatDescriptionGetMediaSubType(desc), w: int(dims.Width), h: int(dims.Height)}
		var rs []uintptr
		for _, r := range nsArray(msg(f, "videoSupportedFrameRateRanges"), 64) {
			cf.maxFPS = append(cf.maxFPS, msgF64(r, "maxFrameRate"))
			rs = append(rs, r)
		}
		fs, fobjs, robjs = append(fs, cf), append(fobjs, f), append(robjs, rs)
	}
	return fs, fobjs, robjs
}

func cameraFacing(pos int64) string {
	switch pos {
	case 1:
		return "environment" // AVCaptureDevicePositionBack
	case 2:
		return "user" // AVCaptureDevicePositionFront
	}
	return ""
}

// cameraDevices lists the cameras for Devices().
func cameraDevices() []ptypes.DeviceInfo {
	var out []ptypes.DeviceInfo
	capPool(func() {
		defID := ""
		if def := msg(class("AVCaptureDevice"), "defaultDeviceWithMediaType:", avMediaTypeVideo); def != 0 {
			defID = labelString(msg(def, "uniqueID"), maxNativeID)
		}
		for _, d := range cameraList() {
			uid := labelString(msg(d, "uniqueID"), maxNativeID)
			if uid == "" || len(uid) > maxNativeID {
				continue
			}
			fs, _, _ := readCamFormats(d)
			out = append(out, ptypes.DeviceInfo{
				ID:      idAVF + uid,
				Kind:    ptypes.VideoInput,
				Label:   labelString(msg(d, "localizedName"), ptypes.MaxDeviceLabel),
				Default: uid == defID,
				Formats: cameraFormats(fs, ptypes.PixNV12),
				Facing:  cameraFacing(int64(msg(d, "position"))),
			})
		}
	})
	return out
}

// ---------------------------------------------------------------- capture

// avfCapture is an open camera.
type avfCapture struct {
	videoSession
	device, input, output, session, delegate, queue uintptr // retained
	locked                                          bool    // lockForConfiguration held until running
	pix                                             uint32  // pixel format requested from the output
	// openDone is closed when OpenCamera returns: release waits for it,
	// so that OpenCamera never touches released objects.
	openDone chan struct{}
}

var (
	avfDelegates objRegistry[*avfCapture] // delegate instance -> capture
	avfSessions  objRegistry[*avfCapture] // AVCaptureSession -> capture

	avfDelegateOnce sync.Once
	avfDelegateCls  uintptr
	avfDelegateErr  error
)

func avfDelegateClass() (uintptr, error) {
	avfDelegateOnce.Do(func() {
		avfDelegateCls, avfDelegateErr = defineClass("BrowserGoCaptureDelegate", "NSObject",
			[]string{"AVCaptureVideoDataOutputSampleBufferDelegate"},
			[]method{{selCaptureSample.sel, avfSampleCallback, selCaptureSample.types}})
	})
	return avfDelegateCls, avfDelegateErr
}

// avfSampleCallback runs on the capture's dispatch queue.
func avfSampleCallback(self, cmd, output, sb, conn uintptr) {
	defer func() { recover() }()
	c, ok := avfDelegates.get(self)
	if !ok || sb == 0 {
		return
	}
	c.deliverPixelBuffer(cmSampleBufferGetImageBuffer(sb), hostCaptureTime(sb))
}

// cameraGone ends the captures of a disconnected AVCaptureDevice.
func cameraGone(dev uintptr) {
	if dev == 0 {
		return
	}
	for _, c := range avfDelegates.all() {
		if c.device == dev {
			c.end(ptypes.ErrDeviceLost)
		}
	}
}

// sessionFailed ends the capture of a session that reported a runtime
// error or stopped by itself.
func sessionFailed(session uintptr, err error) {
	if c, ok := avfSessions.get(session); ok {
		c.end(err)
	}
}

// OpenCamera opens an AVFoundation camera ("" = the default) in the
// device format closest to want, requesting NV12 from the video data
// output, and starts the session (frames are dropped until Start).
func (b *CaptureBackend) OpenCamera(id string, want ptypes.VideoFormat) (ptypes.VideoCapture, error) {
	if err := loadCapture(); err != nil {
		return nil, errors.Join(ptypes.ErrNoCapture, err)
	}
	if err := b.installObserver(); err != nil {
		return nil, errors.Join(ptypes.ErrNoCapture, err)
	}
	uid := ""
	if id != "" {
		var ok bool
		if uid, ok = nativeID(id, idAVF); !ok {
			return nil, ptypes.ErrDeviceNotFound
		}
	}
	if err := tccPreflight(ptypes.VideoInput); err != nil {
		return nil, err
	}
	c := newAVFCapture()
	defer close(c.openDone)
	var err error
	capPool(func() { err = c.open(uid, want) })
	if err == nil {
		err = c.run()
	}
	if err != nil {
		c.end(err)
		return nil, err
	}
	return c, nil
}

func newAVFCapture() *avfCapture {
	c := &avfCapture{videoSession: newVideoSession(), openDone: make(chan struct{})}
	c.teardown = c.release
	return c
}

// run starts the configured session (startRunning blocks; bounded) and
// checks that it runs.
func (c *avfCapture) run() error {
	avfSessions.put(c.session, c)
	if !runTimeout(avfStartTimeout, func() { capPool(func() { msg(c.session, "startRunning") }) }) {
		return errors.Join(ptypes.ErrDeviceBusy, errors.New("darwin capture: startRunning timed out"))
	}
	running := false
	withPool(func() {
		if c.locked {
			msg(c.device, "unlockForConfiguration")
			c.locked = false
		}
		running = msgBool(c.session, "isRunning")
	})
	if !running || c.isClosed() {
		if err := c.Err(); err != nil {
			return err
		}
		return ptypes.ErrDeviceBusy
	}
	return nil
}

// open builds the session (inside an autorelease pool).
func (c *avfCapture) open(uid string, want ptypes.VideoFormat) error {
	devCls := class("AVCaptureDevice")
	var dev uintptr
	if uid == "" {
		dev = msg(devCls, "defaultDeviceWithMediaType:", avMediaTypeVideo)
	} else if s := nsString(uid); s != 0 {
		dev = msg(devCls, "deviceWithUniqueID:", s)
	}
	if dev == 0 || !msgBool(dev, "hasMediaType:", avMediaTypeVideo) {
		return ptypes.ErrDeviceNotFound
	}
	c.device = retain(dev)

	fs, fobjs, robjs := readCamFormats(dev)
	fi, ri, vf, ok := pickCameraFormat(fs, want, ptypes.PixNV12)
	if !ok {
		return ptypes.ErrCaptureFormat
	}

	var nserr uintptr
	in := msg(class("AVCaptureDeviceInput"), "deviceInputWithDevice:error:", dev, unsafe.Pointer(&nserr))
	if in == 0 {
		e := readNSError(nserr)
		if e == nil {
			return ptypes.ErrDeviceBusy
		}
		return errors.Join(avError(e.code, true), e)
	}
	c.input = retain(in)

	if err := c.build(func(avail []uint32) uint32 { return outputPixel(fs[fi].sub, avail) }); err != nil {
		return err
	}
	// The format and rate come from the device's own objects, so the
	// setters cannot throw. The lock is kept until the session runs, so
	// that startRunning does not reset the format to the session preset.
	vf.FPS = 0
	if msgBool(dev, "lockForConfiguration:", unsafe.Pointer(&nserr)) {
		c.locked = true
		msg(dev, "setActiveFormat:", fobjs[fi])
		if ri < len(robjs[fi]) {
			d := sendCMTime(robjs[fi][ri], sel("minFrameDuration"))
			if _, ok := d.seconds(); ok {
				msg(dev, "setActiveVideoMinFrameDuration:", d)
				vf.FPS = fs[fi].maxFPS[ri]
			}
		}
	} else {
		// Could not configure: the session preset decides.
		if af := msg(dev, "activeFormat"); af != 0 {
			if desc := msg(af, "formatDescription"); desc != 0 {
				dims := cmVideoFormatDescriptionGetDims(desc)
				vf.Width, vf.Height = int(dims.Width), int(dims.Height)
			}
		}
	}
	msg(c.session, "commitConfiguration")
	vf.Pix = pixFromFourCC(c.pix)
	c.format = vf
	return nil
}

// build creates the video data output (pixel format chosen by choose
// from what the output offers), the delegate and its queue, and the
// session with c.input and the output added. The session is left inside
// beginConfiguration: the caller commits.
func (c *avfCapture) build(choose func(avail []uint32) uint32) error {
	c.output = allocInit("AVCaptureVideoDataOutput")
	if c.output == 0 {
		return ptypes.ErrNoCapture
	}
	var avail []uint32
	for _, n := range nsArray(msg(c.output, "availableVideoCVPixelFormatTypes"), 64) {
		avail = append(avail, uint32(msg(n, "unsignedIntValue")))
	}
	if avail == nil {
		avail = []uint32{cvPix420v}
	}
	c.pix = choose(avail)
	if c.pix == 0 {
		return ptypes.ErrCaptureFormat
	}
	num := msg(class("NSNumber"), "numberWithUnsignedInt:", c.pix)
	settings := msg(class("NSDictionary"), "dictionaryWithObject:forKey:", num, kCVPixelBufferPixelFormatTypeKey)
	if settings == 0 {
		return ptypes.ErrCaptureFormat
	}
	msg(c.output, "setVideoSettings:", settings)
	msg(c.output, "setAlwaysDiscardsLateVideoFrames:", true)

	cls, err := avfDelegateClass()
	if err != nil {
		return errors.Join(ptypes.ErrNoCapture, err)
	}
	c.delegate = msg(msg(cls, "alloc"), "init")
	label := []byte(brand.AppID + ".camera\x00")
	c.queue = dispatchQueueCreate(&label[0], 0)
	if c.delegate == 0 || c.queue == 0 {
		return ptypes.ErrNoCapture
	}
	avfDelegates.put(c.delegate, c)
	msg(c.output, "setSampleBufferDelegate:queue:", c.delegate, c.queue)

	c.session = allocInit("AVCaptureSession")
	if c.session == 0 {
		return ptypes.ErrNoCapture
	}
	msg(c.session, "beginConfiguration")
	if !msgBool(c.session, "canAddInput:", c.input) {
		msg(c.session, "commitConfiguration")
		return ptypes.ErrDeviceBusy
	}
	msg(c.session, "addInput:", c.input)
	if !msgBool(c.session, "canAddOutput:", c.output) {
		msg(c.session, "commitConfiguration")
		return ptypes.ErrDeviceBusy
	}
	msg(c.session, "addOutput:", c.output)
	return nil
}

// release tears the session down (teardown goroutine): stop, detach the
// delegate, wait for an in-flight callback, release everything.
func (c *avfCapture) release() {
	<-c.openDone
	if c.session != 0 {
		runTimeout(avfStopTimeout, func() {
			capPool(func() {
				if msgBool(c.session, "isRunning") {
					msg(c.session, "stopRunning")
				}
			})
		})
	}
	withPool(func() {
		if c.locked && c.device != 0 {
			msg(c.device, "unlockForConfiguration")
			c.locked = false
		}
		if c.output != 0 {
			msg(c.output, "setSampleBufferDelegate:queue:", uintptr(0), uintptr(0))
		}
	})
	drainQueue(c.queue, avfStopTimeout)
	avfDelegates.del(c.delegate)
	avfSessions.del(c.session)
	withPool(func() { // -dealloc may autorelease
		for _, o := range []uintptr{c.session, c.output, c.input, c.delegate, c.device} {
			release(o)
		}
	})
	if c.queue != 0 {
		dispatchRelease(c.queue)
	}
	c.session, c.output, c.input, c.delegate, c.device, c.queue = 0, 0, 0, 0, 0, 0
}
