//go:build darwin && !ios

package darwin

// Shared runtime of the macOS capture backend: lazy bindings of
// AVFoundation, CoreMedia, CoreVideo, CoreAudio, ScreenCaptureKit and
// libdispatch over purego, Objective-C blocks built in Go, completion
// waits with timeouts, the notification observer, and the backend type
// that package platform dispatches to (CaptureBackend).
//
// Threading rules for everything called back by the OS (blocks, delegate
// methods, AudioQueue and CoreAudio callbacks): the callback never blocks
// on Go-side work. It copies what it needs, does non-blocking channel
// sends or starts a goroutine, and returns; panics are recovered so that
// nothing unwinds into Objective-C.

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"

	"browser/platform/internal/ptypes"
)

const (
	fwAVFoundation = "/System/Library/Frameworks/AVFoundation.framework/AVFoundation"
	fwCoreMedia    = "/System/Library/Frameworks/CoreMedia.framework/CoreMedia"
	fwCoreVideo    = "/System/Library/Frameworks/CoreVideo.framework/CoreVideo"
	fwCoreAudio    = "/System/Library/Frameworks/CoreAudio.framework/CoreAudio"
	fwSCK          = "/System/Library/Frameworks/ScreenCaptureKit.framework/ScreenCaptureKit"
)

var (
	// blocks (libSystem / libclosure)
	blockCopyFn          func(b unsafe.Pointer) uintptr
	blockReleaseFn       func(b uintptr)
	nsConcreteStackBlock uintptr // &_NSConcreteStackBlock

	// libdispatch
	dispatchQueueCreate func(label *byte, attr uintptr) uintptr
	dispatchRelease     func(obj uintptr)

	// CoreMedia
	cmSampleBufferGetImageBuffer       func(sb uintptr) uintptr
	cmSampleBufferGetPresentationTime  func(sb uintptr) cmTime
	cmClockGetHostTimeClock            func() uintptr
	cmClockGetTime                     func(clock uintptr) cmTime
	cmVideoFormatDescriptionGetDims    func(desc uintptr) cmVideoDimensions
	cmFormatDescriptionGetMediaSubType func(desc uintptr) uint32

	// CoreVideo
	cvPixelBufferLockBaseAddress       func(pb uintptr, flags uint64) int32
	cvPixelBufferUnlockBaseAddress     func(pb uintptr, flags uint64) int32
	cvPixelBufferGetPixelFormatType    func(pb uintptr) uint32
	cvPixelBufferIsPlanar              func(pb uintptr) bool
	cvPixelBufferGetPlaneCount         func(pb uintptr) uintptr
	cvPixelBufferGetWidth              func(pb uintptr) uintptr
	cvPixelBufferGetHeight             func(pb uintptr) uintptr
	cvPixelBufferGetBytesPerRow        func(pb uintptr) uintptr
	cvPixelBufferGetBaseAddress        func(pb uintptr) uintptr
	cvPixelBufferGetHeightOfPlane      func(pb, plane uintptr) uintptr
	cvPixelBufferGetBytesPerRowOfPlane func(pb, plane uintptr) uintptr
	cvPixelBufferGetBaseAddressOfPlane func(pb, plane uintptr) uintptr
	kCVPixelBufferPixelFormatTypeKey   uintptr // CFStringRef

	// CoreAudio
	aoGetPropertyDataSize func(obj uint32, addr *aoPropAddr, qsize uint32, q unsafe.Pointer, out *uint32) int32
	aoGetPropertyData     func(obj uint32, addr *aoPropAddr, qsize uint32, q unsafe.Pointer, io *uint32, out unsafe.Pointer) int32
	aoAddPropertyListener func(obj uint32, addr *aoPropAddr, proc, client uintptr) int32

	// AudioToolbox (the other AudioQueue functions come from audio_darwin.go)
	aqNewInput func(format unsafe.Pointer, cb, user, runLoop, mode uintptr, flags uint32, out unsafe.Pointer) int32

	// CoreGraphics (capture extras; optional ones may stay nil)
	cgPreflightScreenCaptureAccess func() bool
	cgRequestScreenCaptureAccess   func() bool
	cgImageGetWidth                func(img uintptr) uintptr
	cgImageGetHeight               func(img uintptr) uintptr
	cgDisplayCopyDisplayMode       func(id uint32) uintptr
	cgDisplayModeGetPixelWidth     func(mode uintptr) uintptr
	cgDisplayModeGetPixelHeight    func(mode uintptr) uintptr
	cgDisplayModeRelease           func(mode uintptr)
	cgWindowListCreateImage        func(r nsRect, list, window, opts uint32) uintptr // optional (gone in recent SDKs)
	cgDisplayCreateImage           func(id uint32) uintptr                           // optional

	// sendCMTime sends a CMTime-returning message (objc_msgSend_stret on
	// amd64, where 24-byte structs come back in memory).
	sendCMTime func(obj, sel uintptr, args ...any) cmTime

	// AVFoundation constants (NSString *).
	avMediaTypeVideo, avMediaTypeAudio                     uintptr
	avNoteDeviceConnected, avNoteDeviceDisconnected        uintptr
	avNoteSessionRuntimeError, avNoteSessionDidStopRunning uintptr
	avNoteRuntimeErrorKey                                  uintptr // AVCaptureSessionErrorKey
	avDeviceTypes                                          []uintptr
	sckLoaded                                              bool

	blockInvokeCB, blockCopyCB, blockDisposeCB uintptr
	micInputCB, micListenerCB, aoListenerCB    uintptr

	captureLoadOnce sync.Once
	captureLoadErr  error
)

// loadCapture binds the capture frameworks (once; a missing required
// symbol is an error, never a panic).
func loadCapture() error {
	captureLoadOnce.Do(func() { captureLoadErr = doLoadCapture() })
	return captureLoadErr
}

func doLoadCapture() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("darwin capture: binding frameworks: %v", r)
		}
	}()
	if err := load(); err != nil {
		return err
	}
	if err := loadAudio(); err != nil {
		return err
	}
	open := func(path string) (uintptr, error) {
		h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			return 0, fmt.Errorf("darwin capture: dlopen %s: %w", path, err)
		}
		return h, nil
	}
	libs := map[string]uintptr{}
	for _, p := range []string{libSystem, libObjC, fwAVFoundation, fwCoreMedia, fwCoreVideo, fwCoreAudio, fwAudioToolbox, fwCoreGraphic} {
		h, err := open(p)
		if err != nil {
			return err
		}
		libs[p] = h
	}
	var firstErr error
	bind := func(fptr any, lib, name string) {
		if firstErr != nil {
			return
		}
		sym, err := purego.Dlsym(libs[lib], name)
		if err != nil || sym == 0 {
			firstErr = fmt.Errorf("darwin capture: missing symbol %s: %v", name, err)
			return
		}
		purego.RegisterFunc(fptr, sym)
	}
	optBind := func(fptr any, lib, name string) {
		if sym, err := purego.Dlsym(libs[lib], name); err == nil && sym != 0 {
			purego.RegisterFunc(fptr, sym)
		}
	}
	constant := func(lib, name string) uintptr {
		if p, err := purego.Dlsym(libs[lib], name); err == nil && p != 0 {
			return deref(p)
		}
		return 0
	}

	bind(&blockCopyFn, libSystem, "_Block_copy")
	bind(&blockReleaseFn, libSystem, "_Block_release")
	if p, err := purego.Dlsym(libs[libSystem], "_NSConcreteStackBlock"); err == nil && p != 0 {
		nsConcreteStackBlock = p
	} else if firstErr == nil {
		firstErr = errors.New("darwin capture: missing symbol _NSConcreteStackBlock")
	}
	bind(&dispatchQueueCreate, libSystem, "dispatch_queue_create")
	bind(&dispatchRelease, libSystem, "dispatch_release")

	bind(&cmSampleBufferGetImageBuffer, fwCoreMedia, "CMSampleBufferGetImageBuffer")
	bind(&cmSampleBufferGetPresentationTime, fwCoreMedia, "CMSampleBufferGetPresentationTimeStamp")
	bind(&cmClockGetHostTimeClock, fwCoreMedia, "CMClockGetHostTimeClock")
	bind(&cmClockGetTime, fwCoreMedia, "CMClockGetTime")
	bind(&cmVideoFormatDescriptionGetDims, fwCoreMedia, "CMVideoFormatDescriptionGetDimensions")
	bind(&cmFormatDescriptionGetMediaSubType, fwCoreMedia, "CMFormatDescriptionGetMediaSubType")

	bind(&cvPixelBufferLockBaseAddress, fwCoreVideo, "CVPixelBufferLockBaseAddress")
	bind(&cvPixelBufferUnlockBaseAddress, fwCoreVideo, "CVPixelBufferUnlockBaseAddress")
	bind(&cvPixelBufferGetPixelFormatType, fwCoreVideo, "CVPixelBufferGetPixelFormatType")
	bind(&cvPixelBufferIsPlanar, fwCoreVideo, "CVPixelBufferIsPlanar")
	bind(&cvPixelBufferGetPlaneCount, fwCoreVideo, "CVPixelBufferGetPlaneCount")
	bind(&cvPixelBufferGetWidth, fwCoreVideo, "CVPixelBufferGetWidth")
	bind(&cvPixelBufferGetHeight, fwCoreVideo, "CVPixelBufferGetHeight")
	bind(&cvPixelBufferGetBytesPerRow, fwCoreVideo, "CVPixelBufferGetBytesPerRow")
	bind(&cvPixelBufferGetBaseAddress, fwCoreVideo, "CVPixelBufferGetBaseAddress")
	bind(&cvPixelBufferGetHeightOfPlane, fwCoreVideo, "CVPixelBufferGetHeightOfPlane")
	bind(&cvPixelBufferGetBytesPerRowOfPlane, fwCoreVideo, "CVPixelBufferGetBytesPerRowOfPlane")
	bind(&cvPixelBufferGetBaseAddressOfPlane, fwCoreVideo, "CVPixelBufferGetBaseAddressOfPlane")
	kCVPixelBufferPixelFormatTypeKey = constant(fwCoreVideo, "kCVPixelBufferPixelFormatTypeKey")

	bind(&aoGetPropertyDataSize, fwCoreAudio, "AudioObjectGetPropertyDataSize")
	bind(&aoGetPropertyData, fwCoreAudio, "AudioObjectGetPropertyData")
	bind(&aoAddPropertyListener, fwCoreAudio, "AudioObjectAddPropertyListener")
	bind(&aqNewInput, fwAudioToolbox, "AudioQueueNewInput")

	bind(&cgImageGetWidth, fwCoreGraphic, "CGImageGetWidth")
	bind(&cgImageGetHeight, fwCoreGraphic, "CGImageGetHeight")
	bind(&cgDisplayCopyDisplayMode, fwCoreGraphic, "CGDisplayCopyDisplayMode")
	bind(&cgDisplayModeGetPixelWidth, fwCoreGraphic, "CGDisplayModeGetPixelWidth")
	bind(&cgDisplayModeGetPixelHeight, fwCoreGraphic, "CGDisplayModeGetPixelHeight")
	bind(&cgDisplayModeRelease, fwCoreGraphic, "CGDisplayModeRelease")
	optBind(&cgPreflightScreenCaptureAccess, fwCoreGraphic, "CGPreflightScreenCaptureAccess")
	optBind(&cgRequestScreenCaptureAccess, fwCoreGraphic, "CGRequestScreenCaptureAccess")
	optBind(&cgWindowListCreateImage, fwCoreGraphic, "CGWindowListCreateImage")
	optBind(&cgDisplayCreateImage, fwCoreGraphic, "CGDisplayCreateImage")
	if firstErr != nil {
		return firstErr
	}

	msgSym, err := purego.Dlsym(libs[libObjC], "objc_msgSend")
	if err != nil || msgSym == 0 {
		return errors.New("darwin capture: missing objc_msgSend")
	}
	stret := msgSym
	if runtime.GOARCH == "amd64" {
		if stret, err = purego.Dlsym(libs[libObjC], "objc_msgSend_stret"); err != nil || stret == 0 {
			return errors.New("darwin capture: missing objc_msgSend_stret")
		}
	}
	purego.RegisterFunc(&sendCMTime, stret)

	avMediaTypeVideo = constant(fwAVFoundation, "AVMediaTypeVideo")
	avMediaTypeAudio = constant(fwAVFoundation, "AVMediaTypeAudio")
	avNoteDeviceConnected = constant(fwAVFoundation, "AVCaptureDeviceWasConnectedNotification")
	avNoteDeviceDisconnected = constant(fwAVFoundation, "AVCaptureDeviceWasDisconnectedNotification")
	avNoteSessionRuntimeError = constant(fwAVFoundation, "AVCaptureSessionRuntimeErrorNotification")
	avNoteSessionDidStopRunning = constant(fwAVFoundation, "AVCaptureSessionDidStopRunningNotification")
	avNoteRuntimeErrorKey = constant(fwAVFoundation, "AVCaptureSessionErrorKey")
	if avMediaTypeVideo == 0 || avMediaTypeAudio == 0 || kCVPixelBufferPixelFormatTypeKey == 0 {
		return errors.New("darwin capture: AVFoundation constants missing")
	}
	// Camera kinds for the discovery session: the external type was
	// renamed in macOS 14; Continuity/Desk View cameras exist from 13/14.
	for _, n := range []string{"AVCaptureDeviceTypeBuiltInWideAngleCamera", "AVCaptureDeviceTypeExternal",
		"AVCaptureDeviceTypeContinuityCamera", "AVCaptureDeviceTypeDeskViewCamera"} {
		if c := constant(fwAVFoundation, n); c != 0 {
			avDeviceTypes = append(avDeviceTypes, c)
		}
	}
	if len(avDeviceTypes) < 2 {
		if c := constant(fwAVFoundation, "AVCaptureDeviceTypeExternalUnknown"); c != 0 {
			avDeviceTypes = append(avDeviceTypes, c)
		}
	}
	if _, err := purego.Dlopen(fwSCK, purego.RTLD_NOW|purego.RTLD_GLOBAL); err == nil {
		sckLoaded = class("SCShareableContent") != 0 && class("SCStream") != 0
	}

	// Callbacks: one of each for the whole process (purego callbacks are a
	// finite, never-freed resource); user data selects the object.
	blockInvokeCB = purego.NewCallback(blockInvoke)
	blockCopyCB = purego.NewCallback(blockCopyHelper)
	blockDisposeCB = purego.NewCallback(blockDispose)
	micInputCB = purego.NewCallback(micInputCallback)
	micListenerCB = purego.NewCallback(micListenerCallback)
	aoListenerCB = purego.NewCallback(aoListenerCallback)
	return nil
}

// ---------------------------------------------------------------- blocks

var (
	blockMu    sync.Mutex
	blockFns   = map[uintptr]func(a1, a2, a3 uintptr){}
	blockNext  uintptr
	blockDescs = map[string]*blockDescriptor{}
	blockSigs  [][]byte // NUL-terminated signatures referenced by descriptors
)

// newBlock returns a heap block (+1, release it with blockReleaseFn once
// the receiving API holds its own copy) that calls fn with up to three
// pointer-sized arguments (unused ones are garbage; a BOOL is in the
// low byte). fn runs on whatever thread the API invokes the block on and
// must not block. The registry entry goes away when the last copy of the
// block is released.
func newBlock(sig string, fn func(a1, a2, a3 uintptr)) (uintptr, error) {
	if err := loadCapture(); err != nil {
		return 0, err
	}
	blockMu.Lock()
	d := blockDescs[sig]
	if d == nil {
		b := append([]byte(sig), 0)
		blockSigs = append(blockSigs, b)
		d = &blockDescriptor{size: unsafe.Sizeof(blockLiteral{}), copy: blockCopyCB, dispose: blockDisposeCB,
			signature: uintptr(unsafe.Pointer(&b[0]))}
		blockDescs[sig] = d
	}
	blockNext++
	id := blockNext
	blockFns[id] = fn
	blockMu.Unlock()
	// A stack-block literal in Go memory: _Block_copy moves it to the
	// malloc heap (refcount 1, isa _NSConcreteMallocBlock).
	lit := &blockLiteral{isa: nsConcreteStackBlock, flags: blockHasCopyDispose | blockHasSignature,
		invoke: blockInvokeCB, descriptor: uintptr(unsafe.Pointer(d)), id: id}
	b := blockCopyFn(unsafe.Pointer(lit))
	runtime.KeepAlive(lit)
	if b == 0 {
		blockMu.Lock()
		delete(blockFns, id)
		blockMu.Unlock()
		return 0, errors.New("darwin capture: _Block_copy failed")
	}
	return b, nil
}

func blockID(blk uintptr) uintptr {
	if blk == 0 {
		return 0
	}
	return *(*uintptr)(audioPtr(blk + blockIDOffset))
}

func blockInvoke(blk, a1, a2, a3 uintptr) {
	defer func() { recover() }()
	id := blockID(blk)
	blockMu.Lock()
	fn := blockFns[id]
	blockMu.Unlock()
	if fn != nil {
		fn(a1, a2, a3)
	}
}

func blockCopyHelper(dst, src uintptr) {}

func blockDispose(blk uintptr) {
	defer func() { recover() }()
	id := blockID(blk)
	blockMu.Lock()
	delete(blockFns, id)
	blockMu.Unlock()
}

// liveBlocks returns how many blocks are registered (tests).
func liveBlocks() int {
	blockMu.Lock()
	defer blockMu.Unlock()
	return len(blockFns)
}

// errCompletionTimeout is returned when an OS completion handler did not
// run in time.
var errCompletionTimeout = errors.New("darwin capture: completion handler timed out")

// awaitCompletion passes a one-shot completion block to start and waits
// up to timeout for it. onCall runs inside the block on the OS thread: it
// must copy or retain what it needs (arguments are only valid during the
// call) and return quickly. If the waiter already gave up, cleanup gets
// the late value instead (to release what onCall retained). start returns
// an error when it could not make the call; it must not keep the block
// beyond the call (the receiving API copies it).
func awaitCompletion[T any](sig string, timeout time.Duration, start func(block uintptr) error,
	onCall func(a1, a2, a3 uintptr) T, cleanup func(T)) (T, error) {
	var zero T
	ch := make(chan T, 1)
	var mu sync.Mutex
	gaveUp, fired := false, false
	blk, err := newBlock(sig, func(a1, a2, a3 uintptr) {
		mu.Lock()
		if fired {
			mu.Unlock()
			return // a misbehaving API calling twice
		}
		fired = true
		mu.Unlock()
		v := onCall(a1, a2, a3)
		mu.Lock()
		late := gaveUp
		if !late {
			ch <- v
		}
		mu.Unlock()
		if late && cleanup != nil {
			cleanup(v)
		}
	})
	if err != nil {
		return zero, err
	}
	withPool(func() { err = start(blk) }) // start sends Objective-C messages
	blockReleaseFn(blk)
	if err != nil {
		return zero, err
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case v := <-ch:
		return v, nil
	case <-t.C:
	}
	mu.Lock()
	defer mu.Unlock()
	select {
	case v := <-ch: // arrived just now
		return v, nil
	default:
	}
	gaveUp = true
	return zero, errCompletionTimeout
}

// ---------------------------------------------------------------- helpers

// capPool runs fn inside an autorelease pool on a locked OS thread
// (pools are per thread; a goroutine must not migrate between push and
// pop).
func capPool(fn func()) { withPool(fn) }

// newNSString returns a +1 retained NSString (release it).
func newNSString(s string) uintptr {
	b := make([]byte, len(s)+1)
	copy(b, s)
	obj := msg(class("NSString"), "alloc")
	obj = msg(obj, "initWithBytes:length:encoding:", unsafe.Pointer(&b[0]), uint64(len(s)), uint64(nsUTF8StringEncoding))
	runtime.KeepAlive(b)
	return obj
}

// labelString copies a bounded NSString (labels, titles, UIDs): at most
// maxUTF16 code units are converted.
func labelString(obj uintptr, maxUTF16 int) string {
	if obj == 0 {
		return ""
	}
	if n := int(msg(obj, "length")); n > maxUTF16 {
		var s string
		capPool(func() { s = goString(msg(obj, "substringToIndex:", uint64(maxUTF16))) })
		return s
	}
	return goString(obj)
}

// nsArray returns up to max elements of an NSArray (borrowed references).
func nsArray(arr uintptr, max int) []uintptr {
	if arr == 0 {
		return nil
	}
	n := int(msg(arr, "count"))
	if n < 0 {
		return nil
	}
	n = min(n, max)
	out := make([]uintptr, 0, n)
	for i := 0; i < n; i++ {
		if o := msg(arr, "objectAtIndex:", uint64(i)); o != 0 {
			out = append(out, o)
		}
	}
	return out
}

// nsError describes an NSError.
type nsError struct {
	domain string
	code   int64
	desc   string
}

func (e *nsError) Error() string {
	return fmt.Sprintf("darwin capture: %s error %d: %s", e.domain, e.code, e.desc)
}

func readNSError(e uintptr) *nsError {
	if e == 0 {
		return nil
	}
	return &nsError{domain: labelString(msg(e, "domain"), 128), code: int64(msg(e, "code")),
		desc: labelString(msg(e, "localizedDescription"), 512)}
}

func retain(obj uintptr) uintptr {
	if obj != 0 {
		msg(obj, "retain")
	}
	return obj
}

// ---------------------------------------------------------------- registries

// objRegistry maps an Objective-C object (a delegate instance) or a
// callback user-data key to its Go owner.
type objRegistry[T any] struct {
	mu sync.Mutex
	m  map[uintptr]T
}

func (r *objRegistry[T]) put(k uintptr, v T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[uintptr]T{}
	}
	r.m[k] = v
}

func (r *objRegistry[T]) get(k uintptr) (T, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.m[k]
	return v, ok
}

func (r *objRegistry[T]) del(k uintptr) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.m, k)
}

func (r *objRegistry[T]) all() []T {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]T, 0, len(r.m))
	for _, v := range r.m {
		out = append(out, v)
	}
	return out
}

// ---------------------------------------------------------------- backend

// CaptureBackend is the macOS capture backend (ptypes.CaptureBackend):
// CoreAudio devices and AudioQueue input, AVFoundation cameras,
// ScreenCaptureKit screens, TCC permission requests. Use Capture().
type CaptureBackend struct {
	watchers  ptypes.Watchers
	watchOnce sync.Once
	obsOnce   sync.Once
	obsErr    error
	changed   chan struct{} // capacity 1: a device change was reported
}

var theCapture = &CaptureBackend{changed: make(chan struct{}, 1)}

// Capture returns the process-wide macOS capture backend.
func Capture() *CaptureBackend { return theCapture }

var _ ptypes.CaptureBackend = (*CaptureBackend)(nil)

// Devices lists microphones and speakers (CoreAudio) and cameras
// (AVFoundation), the default of each kind first.
func (b *CaptureBackend) Devices() ([]ptypes.DeviceInfo, error) {
	if err := loadCapture(); err != nil {
		return nil, errors.Join(ptypes.ErrNoCapture, err)
	}
	var devs []ptypes.DeviceInfo
	devs = append(devs, audioDevices()...)
	devs = append(devs, cameraDevices()...)
	return orderDevices(devs), nil
}

// WatchDevices calls fn (on a backend goroutine) after the device list
// or a default device changed. Camera hot-plug notifications need the
// main run loop (platform.RunMain); CoreAudio's come on its own thread.
func (b *CaptureBackend) WatchDevices(fn func()) (cancel func()) {
	cancel, _ = b.watchers.Add(fn)
	if loadCapture() == nil {
		b.startWatching()
	}
	return cancel
}

// signalChange records a device change; never blocks (called from OS
// callback threads).
func (b *CaptureBackend) signalChange() {
	select {
	case b.changed <- struct{}{}:
	default:
	}
}

// startWatching installs the OS listeners (once; they stay installed)
// and the goroutine that fans changes out.
func (b *CaptureBackend) startWatching() {
	b.watchOnce.Do(func() {
		installAudioListeners()
		b.installObserver()
		go b.watchLoop()
	})
}

func (b *CaptureBackend) watchLoop() {
	for range b.changed {
		// Coalesce the burst CoreAudio and AVFoundation send for one
		// plug event.
		t := time.NewTimer(50 * time.Millisecond)
		<-t.C
		select {
		case <-b.changed:
		default:
		}
		func() {
			defer func() { recover() }()
			checkMicDevices()
			b.watchers.Notify()
		}()
	}
}

// ---------------------------------------------------------------- notifications

var observerObj uintptr // the BrowserGoCaptureObserver instance

// installObserver registers for AVFoundation device and session
// notifications (once).
func (b *CaptureBackend) installObserver() error {
	b.obsOnce.Do(func() { withPool(b.doInstallObserver) })
	return b.obsErr
}

func (b *CaptureBackend) doInstallObserver() {
	cls, err := defineClass("BrowserGoCaptureObserver", "NSObject", nil, []method{
		{selNotification.sel, captureNotification, selNotification.types},
	})
	if err != nil {
		b.obsErr = err
		return
	}
	obj := msg(msg(cls, "alloc"), "init")
	if obj == 0 {
		b.obsErr = errors.New("darwin capture: observer allocation failed")
		return
	}
	observerObj = obj
	center := msg(class("NSNotificationCenter"), "defaultCenter")
	for _, name := range []uintptr{avNoteDeviceConnected, avNoteDeviceDisconnected, avNoteSessionRuntimeError, avNoteSessionDidStopRunning} {
		if name != 0 {
			msg(center, "addObserver:selector:name:object:", obj, sel(selNotification.sel), name, uintptr(0))
		}
	}
}

func sameNSString(a, b uintptr) bool {
	return a != 0 && b != 0 && (a == b || msgBool(a, "isEqualToString:", b))
}

// captureNotification runs on the posting thread.
func captureNotification(self, cmd, note uintptr) {
	defer func() { recover() }()
	if note == 0 {
		return
	}
	name, obj := msg(note, "name"), msg(note, "object")
	switch {
	case sameNSString(name, avNoteDeviceConnected):
		theCapture.signalChange()
	case sameNSString(name, avNoteDeviceDisconnected):
		cameraGone(obj)
		theCapture.signalChange()
	case sameNSString(name, avNoteSessionRuntimeError):
		var code int64 = averrUnknown
		if info := msg(note, "userInfo"); info != 0 && avNoteRuntimeErrorKey != 0 {
			if e := msg(info, "objectForKey:", avNoteRuntimeErrorKey); e != 0 {
				code = int64(msg(e, "code"))
			}
		}
		sessionFailed(obj, avError(code, false))
	case sameNSString(name, avNoteSessionDidStopRunning):
		sessionFailed(obj, ptypes.ErrDeviceLost)
	}
}
