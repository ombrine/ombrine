//go:build darwin && !ios

package darwin

// Minimal Objective-C runtime / CoreFoundation / CoreGraphics bindings
// over purego (no cgo). Every C function is bound once, lazily, with a
// typed Go signature, so a missing symbol is an error from load(), never
// a panic at package init.
//
// ABI notes:
//   - objc_msgSend must be called with the prototype of the target
//     method; purego's "args ...any" expands into ordinary (non-C-
//     variadic) arguments, which is exactly that.
//   - Struct returns: on arm64 every struct comes back from objc_msgSend
//     (NSRect is a homogeneous float aggregate returned in d0-d3; larger
//     non-HFA structs use x8, which purego handles). On amd64 structs
//     larger than 16 bytes (NSRect) are returned in memory and need
//     objc_msgSend_stret; NSPoint/NSSize/NSRange (16 bytes) come back in
//     registers from plain objc_msgSend.
//   - Geometry structs are declared flat ({X,Y,W,H float64}) rather than
//     nested; the memory layout and the ABI classification are identical
//     and purego handles flat structs most reliably.

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Geometry and range structs (CGFloat is double on 64-bit macOS).
type (
	nsPoint struct{ X, Y float64 }
	nsSize  struct{ W, H float64 }
	nsRect  struct{ X, Y, W, H float64 }
	nsRange struct{ Loc, Len uint64 }
)

// Objective-C type encodings of the structs above (as @encode produces).
const (
	encRect  = "{CGRect={CGPoint=dd}{CGSize=dd}}"
	encPoint = "{CGPoint=dd}"
	encRange = "{_NSRange=QQ}"
)

// objcSuper is struct objc_super.
type objcSuper struct {
	receiver   uintptr
	superClass uintptr
}

const (
	libObjC       = "/usr/lib/libobjc.A.dylib"
	libSystem     = "/usr/lib/libSystem.B.dylib"
	fwAppKit      = "/System/Library/Frameworks/AppKit.framework/AppKit"
	fwFoundation  = "/System/Library/Frameworks/Foundation.framework/Foundation"
	fwCoreGraphic = "/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics"
	fwCoreFound   = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
)

var (
	// objc runtime
	objc_getClass            func(name string) uintptr
	objc_getProtocol         func(name string) uintptr
	objc_allocateClassPair   func(super uintptr, name string, extra uintptr) uintptr
	objc_registerClassPair   func(cls uintptr)
	class_addMethod          func(cls, sel, imp uintptr, types string) bool
	class_addProtocol        func(cls, proto uintptr) bool
	sel_registerName         func(name string) uintptr
	sel_getName              func(sel uintptr) string
	objc_autoreleasePoolPush func() uintptr
	objc_autoreleasePoolPop  func(pool uintptr)

	send      func(obj, sel uintptr, args ...any) uintptr
	sendPtr   func(obj, sel uintptr, args ...any) unsafe.Pointer
	sendBool  func(obj, sel uintptr, args ...any) bool
	sendF64   func(obj, sel uintptr, args ...any) float64
	sendPoint func(obj, sel uintptr, args ...any) nsPoint
	sendSize  func(obj, sel uintptr, args ...any) nsSize
	sendRange func(obj, sel uintptr, args ...any) nsRange
	sendRect  func(obj, sel uintptr, args ...any) nsRect // objc_msgSend_stret on amd64
	sendSuper func(sup *objcSuper, sel uintptr, args ...any) uintptr

	// msgSendAddr is objc_msgSend, for typed registrations of methods
	// whose arguments spill to the stack (Apple arm64 packs stack
	// arguments by natural alignment, which purego only does for typed,
	// non-"...any" signatures).
	msgSendAddr uintptr

	// libdispatch / pthread (libSystem)
	dispatch_async_f func(queue, ctx, fn uintptr)
	dispatch_sync_f  func(queue, ctx, fn uintptr)
	pthread_main_np  func() int32
	mainQueue        uintptr // &_dispatch_main_q == dispatch_get_main_queue()

	// CoreFoundation
	cfRelease               func(obj uintptr)
	cfDataCreateMutable     func(alloc uintptr, capacity int) uintptr
	cfDataSetLength         func(data uintptr, length int)
	cfDataGetMutableBytePtr func(data uintptr) unsafe.Pointer

	// CoreGraphics
	cgColorSpaceCreateDeviceRGB      func() uintptr
	cgColorSpaceCreateWithName       func(name uintptr) uintptr
	cgDataProviderCreateWithCFData   func(data uintptr) uintptr
	cgImageCreate                    func(w, h, bpc, bpp, bpr uintptr, space uintptr, info uint32, provider uintptr, decode unsafe.Pointer, interpolate bool, intent int32) uintptr
	cgImageCreateWithImageInRect     func(img uintptr, r nsRect) uintptr
	cgImageRelease                   func(img uintptr)
	cgDataProviderRelease            func(p uintptr)
	cgContextSaveGState              func(ctx uintptr)
	cgContextRestoreGState           func(ctx uintptr)
	cgContextTranslateCTM            func(ctx uintptr, tx, ty float64)
	cgContextScaleCTM                func(ctx uintptr, sx, sy float64)
	cgContextDrawImage               func(ctx uintptr, r nsRect, img uintptr)
	cgContextSetInterpolationQuality func(ctx uintptr, q int32)
	cgContextSetBlendMode            func(ctx uintptr, mode int32)
	cgContextSetRGBFillColor         func(ctx uintptr, r, g, b, a float64)
	cgContextFillRect                func(ctx uintptr, r nsRect)
	cgBitmapContextCreate            func(data unsafe.Pointer, w, h, bpc, bpr uintptr, space uintptr, info uint32) uintptr
	cgBitmapContextGetData           func(ctx uintptr) unsafe.Pointer
	cgContextRelease                 func(ctx uintptr)
	cgSessionCopyCurrentDictionary   func() uintptr

	// Global constants (addresses resolved with Dlsym, then dereferenced).
	nsPasteboardTypeString uintptr // NSString *
	kCGColorSpaceSRGB      uintptr // CFStringRef

	loadOnce sync.Once
	loadErr  error
)

// load binds all symbols. It is cheap after the first call.
func load() error {
	loadOnce.Do(func() { loadErr = doLoad() })
	return loadErr
}

func doLoad() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("darwin: binding system libraries: %v", r)
		}
	}()
	open := func(path string) (uintptr, error) {
		h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			return 0, fmt.Errorf("darwin: dlopen %s: %w", path, err)
		}
		return h, nil
	}
	objc, err := open(libObjC)
	if err != nil {
		return err
	}
	sys, err := open(libSystem)
	if err != nil {
		return err
	}
	// Foundation and AppKit register their classes when loaded.
	if _, err = open(fwFoundation); err != nil {
		return err
	}
	appkit, err := open(fwAppKit)
	if err != nil {
		return err
	}
	cg, err := open(fwCoreGraphic)
	if err != nil {
		return err
	}
	cf, err := open(fwCoreFound)
	if err != nil {
		return err
	}

	var firstErr error
	bind := func(fptr any, lib uintptr, name string) {
		if firstErr != nil {
			return
		}
		sym, err := purego.Dlsym(lib, name)
		if err != nil || sym == 0 {
			firstErr = fmt.Errorf("darwin: missing symbol %s: %v", name, err)
			return
		}
		purego.RegisterFunc(fptr, sym)
	}
	sym := func(lib uintptr, name string) uintptr {
		if firstErr != nil {
			return 0
		}
		s, err := purego.Dlsym(lib, name)
		if err != nil || s == 0 {
			firstErr = fmt.Errorf("darwin: missing symbol %s: %v", name, err)
			return 0
		}
		return s
	}

	bind(&objc_getClass, objc, "objc_getClass")
	bind(&objc_getProtocol, objc, "objc_getProtocol")
	bind(&objc_allocateClassPair, objc, "objc_allocateClassPair")
	bind(&objc_registerClassPair, objc, "objc_registerClassPair")
	bind(&class_addMethod, objc, "class_addMethod")
	bind(&class_addProtocol, objc, "class_addProtocol")
	bind(&sel_registerName, objc, "sel_registerName")
	bind(&sel_getName, objc, "sel_getName")
	bind(&objc_autoreleasePoolPush, objc, "objc_autoreleasePoolPush")
	bind(&objc_autoreleasePoolPop, objc, "objc_autoreleasePoolPop")
	msg := sym(objc, "objc_msgSend")
	msgStret := msg
	if runtime.GOARCH == "amd64" {
		msgStret = sym(objc, "objc_msgSend_stret")
	}
	msgSuper := sym(objc, "objc_msgSendSuper")
	if firstErr != nil {
		return firstErr
	}
	msgSendAddr = msg
	purego.RegisterFunc(&send, msg)
	purego.RegisterFunc(&sendPtr, msg)
	purego.RegisterFunc(&sendBool, msg)
	purego.RegisterFunc(&sendF64, msg)
	purego.RegisterFunc(&sendPoint, msg)
	purego.RegisterFunc(&sendSize, msg)
	purego.RegisterFunc(&sendRange, msg)
	purego.RegisterFunc(&sendRect, msgStret)
	purego.RegisterFunc(&sendSuper, msgSuper)

	bind(&dispatch_async_f, sys, "dispatch_async_f")
	bind(&dispatch_sync_f, sys, "dispatch_sync_f")
	bind(&pthread_main_np, sys, "pthread_main_np")
	mainQueue = sym(sys, "_dispatch_main_q")

	bind(&cfRelease, cf, "CFRelease")
	bind(&cfDataCreateMutable, cf, "CFDataCreateMutable")
	bind(&cfDataSetLength, cf, "CFDataSetLength")
	bind(&cfDataGetMutableBytePtr, cf, "CFDataGetMutableBytePtr")

	bind(&cgColorSpaceCreateDeviceRGB, cg, "CGColorSpaceCreateDeviceRGB")
	bind(&cgColorSpaceCreateWithName, cg, "CGColorSpaceCreateWithName")
	bind(&cgDataProviderCreateWithCFData, cg, "CGDataProviderCreateWithCFData")
	bind(&cgImageCreate, cg, "CGImageCreate")
	bind(&cgImageCreateWithImageInRect, cg, "CGImageCreateWithImageInRect")
	bind(&cgImageRelease, cg, "CGImageRelease")
	bind(&cgDataProviderRelease, cg, "CGDataProviderRelease")
	bind(&cgContextSaveGState, cg, "CGContextSaveGState")
	bind(&cgContextRestoreGState, cg, "CGContextRestoreGState")
	bind(&cgContextTranslateCTM, cg, "CGContextTranslateCTM")
	bind(&cgContextScaleCTM, cg, "CGContextScaleCTM")
	bind(&cgContextDrawImage, cg, "CGContextDrawImage")
	bind(&cgContextSetInterpolationQuality, cg, "CGContextSetInterpolationQuality")
	bind(&cgContextSetBlendMode, cg, "CGContextSetBlendMode")
	bind(&cgContextSetRGBFillColor, cg, "CGContextSetRGBFillColor")
	bind(&cgContextFillRect, cg, "CGContextFillRect")
	bind(&cgBitmapContextCreate, cg, "CGBitmapContextCreate")
	bind(&cgBitmapContextGetData, cg, "CGBitmapContextGetData")
	bind(&cgContextRelease, cg, "CGContextRelease")
	bind(&cgSessionCopyCurrentDictionary, cg, "CGSessionCopyCurrentDictionary")
	if firstErr != nil {
		return firstErr
	}

	// Optional constants: fall back gracefully when absent.
	if p, err := purego.Dlsym(appkit, "NSPasteboardTypeString"); err == nil && p != 0 {
		nsPasteboardTypeString = deref(p)
	}
	if p, err := purego.Dlsym(cg, "kCGColorSpaceSRGB"); err == nil && p != 0 {
		kCGColorSpaceSRGB = deref(p)
	}
	return nil
}

// deref reads the pointer-sized value stored at address p (C global
// variables such as NSString * constants).
func deref(p uintptr) uintptr {
	return **(**uintptr)(unsafe.Pointer(&p))
}

// --- selectors and classes ---------------------------------------------

var (
	selMu    sync.Mutex
	selCache = map[string]uintptr{}
	clsCache = map[string]uintptr{}
)

// sel returns the selector for name (cached).
func sel(name string) uintptr {
	selMu.Lock()
	defer selMu.Unlock()
	if s, ok := selCache[name]; ok {
		return s
	}
	s := sel_registerName(name)
	selCache[name] = s
	return s
}

// class returns the class object for name (0 if not found; cached when
// found).
func class(name string) uintptr {
	selMu.Lock()
	defer selMu.Unlock()
	if c, ok := clsCache[name]; ok {
		return c
	}
	c := objc_getClass(name)
	if c != 0 {
		clsCache[name] = c
	}
	return c
}

// msg sends a message to obj by selector name.
func msg(obj uintptr, name string, args ...any) uintptr {
	return send(obj, sel(name), args...)
}

// msgBool sends a BOOL-returning message.
func msgBool(obj uintptr, name string, args ...any) bool {
	return sendBool(obj, sel(name), args...)
}

// msgF64 sends a CGFloat/double-returning message.
func msgF64(obj uintptr, name string, args ...any) float64 {
	return sendF64(obj, sel(name), args...)
}

// msgRect sends an NSRect-returning message (stret on amd64).
func msgRect(obj uintptr, name string, args ...any) nsRect {
	if obj == 0 {
		return nsRect{} // objc_msgSend_stret to nil is fine, but be explicit
	}
	return sendRect(obj, sel(name), args...)
}

// msgPoint sends an NSPoint-returning message.
func msgPoint(obj uintptr, name string, args ...any) nsPoint {
	if obj == 0 {
		return nsPoint{}
	}
	return sendPoint(obj, sel(name), args...)
}

// alloc returns [[cls alloc] init] (+1 retained).
func allocInit(cls string) uintptr {
	c := class(cls)
	if c == 0 {
		return 0
	}
	return msg(msg(c, "alloc"), "init")
}

func release(obj uintptr) {
	if obj != 0 {
		msg(obj, "release")
	}
}

// withPool runs fn inside an autorelease pool, on a locked OS thread.
//
// Autorelease pools belong to a thread: the pop must run on the thread of
// the push. A goroutine that blocks inside fn (a Keychain or XPC call, a
// channel wait) may otherwise resume on another thread, and popping
// there pops that thread's pools (or none) and crashes later in
// objc_autoreleasePoolPop (dogfood: SIGSEGV saving a password). Every
// Objective-C call made off the main thread must run inside withPool (or
// a main-thread dispatch); LockOSThread nests, so calling it on an
// already locked goroutine (the main thread, a capture worker) is fine.
func withPool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p := objc_autoreleasePoolPush()
	defer objc_autoreleasePoolPop(p)
	fn()
}

// --- strings -------------------------------------------------------------

const nsUTF8StringEncoding = 4

// maxNSStringBytes bounds strings copied out of Objective-C.
const maxNSStringBytes = 64 << 20

// nsString returns an autoreleased NSString with the UTF-8 contents of s
// (invalid UTF-8 is replaced). Must be called inside an autorelease pool.
func nsString(s string) uintptr {
	s = strings.ToValidUTF8(s, "\uFFFD")
	b := make([]byte, len(s)+1) // +1: never pass a nil pointer
	copy(b, s)
	obj := msg(class("NSString"), "alloc")
	obj = msg(obj, "initWithBytes:length:encoding:", unsafe.Pointer(&b[0]), uint64(len(s)), uint64(nsUTF8StringEncoding))
	runtime.KeepAlive(b)
	if obj == 0 {
		return 0
	}
	return msg(obj, "autorelease")
}

// goString copies an NSString (or NSAttributedString) into a Go string.
func goString(obj uintptr) string {
	if obj == 0 {
		return ""
	}
	if c := class("NSAttributedString"); c != 0 && msgBool(obj, "isKindOfClass:", c) {
		obj = msg(obj, "string")
		if obj == 0 {
			return ""
		}
	}
	n := msg(obj, "lengthOfBytesUsingEncoding:", uint64(nsUTF8StringEncoding))
	if n == 0 {
		if msg(obj, "length") == 0 {
			return ""
		}
		// Not representable in UTF-8 (e.g. an unpaired surrogate): take
		// a lossy conversion instead of dropping the whole string.
		data := msg(obj, "dataUsingEncoding:allowLossyConversion:", uint64(nsUTF8StringEncoding), true)
		if data == 0 {
			return ""
		}
		dn := msg(data, "length")
		if dn == 0 {
			return ""
		}
		if dn > maxNSStringBytes {
			dn = maxNSStringBytes
		}
		p := sendPtr(data, sel("bytes"))
		if p == nil {
			return ""
		}
		return strings.ToValidUTF8(string(unsafe.Slice((*byte)(p), dn)), "\uFFFD")
	}
	if n > maxNSStringBytes {
		n = maxNSStringBytes
	}
	p := sendPtr(obj, sel("UTF8String"))
	if p == nil {
		return ""
	}
	return strings.ToValidUTF8(string(unsafe.Slice((*byte)(p), n)), "\uFFFD")
}

// --- class construction --------------------------------------------------

// method describes an Objective-C method implemented by a Go function.
// fn's first two parameters are (self, _cmd uintptr).
type method struct {
	sel   string
	fn    any
	types string // Objective-C type encoding, e.g. "v@:@"
}

var classMu sync.Mutex

// defineClass creates and registers an Objective-C class (once per
// process: if a class with this name already exists it is returned).
func defineClass(name, super string, protocols []string, methods []method) (uintptr, error) {
	classMu.Lock()
	defer classMu.Unlock()
	if c := objc_getClass(name); c != 0 {
		return c, nil
	}
	sc := class(super)
	if sc == 0 {
		return 0, fmt.Errorf("darwin: superclass %s not found", super)
	}
	c := objc_allocateClassPair(sc, name, 0)
	if c == 0 {
		return 0, fmt.Errorf("darwin: objc_allocateClassPair(%s) failed", name)
	}
	for _, p := range protocols {
		if pr := objc_getProtocol(p); pr != 0 {
			class_addProtocol(c, pr)
		}
	}
	for _, m := range methods {
		imp := purego.NewCallback(m.fn)
		if !class_addMethod(c, sel(m.sel), imp, m.types) {
			return 0, fmt.Errorf("darwin: class_addMethod(%s, %s) failed", name, m.sel)
		}
	}
	objc_registerClassPair(c)
	return c, nil
}

// conformsTo reports whether class cls conforms to the named protocol.
func conformsTo(obj uintptr, protocol string) bool {
	p := objc_getProtocol(protocol)
	return p != 0 && msgBool(obj, "conformsToProtocol:", p)
}

// errNotLoaded is returned when the system libraries could not be bound.
var errNotLoaded = errors.New("darwin: Cocoa runtime not available")

// selName returns a selector's name.
func selName(s uintptr) string {
	if s == 0 {
		return ""
	}
	return sel_getName(s)
}
