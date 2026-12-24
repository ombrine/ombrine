//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// lib is the libva function table, loaded once per process.
type lib struct {
	getDisplayDRM    func(fd int32) uintptr
	initialize       func(dpy uintptr, major, minor *int32) int32
	terminate        func(dpy uintptr) int32
	setErrorCallback func(dpy uintptr, cb, ctx uintptr) uintptr
	setInfoCallback  func(dpy uintptr, cb, ctx uintptr) uintptr
	queryVendor      func(dpy uintptr) string
	errorStr         func(status int32) string

	maxNumProfiles     func(dpy uintptr) int32
	maxNumEntrypoints  func(dpy uintptr) int32
	maxNumImageFormats func(dpy uintptr) int32
	queryProfiles      func(dpy uintptr, list *int32, n *int32) int32
	queryEntrypoints   func(dpy uintptr, profile int32, list *int32, n *int32) int32
	getConfigAttribs   func(dpy uintptr, profile, ep int32, attribs unsafe.Pointer, n int32) int32
	createConfig       func(dpy uintptr, profile, ep int32, attribs unsafe.Pointer, n int32, id *uint32) int32
	destroyConfig      func(dpy uintptr, id uint32) int32

	createSurfaces  func(dpy uintptr, format, w, h uint32, surfaces *uint32, num uint32, attribs unsafe.Pointer, nattr uint32) int32
	destroySurfaces func(dpy uintptr, surfaces *uint32, num int32) int32
	createContext   func(dpy uintptr, cfg uint32, w, h, flag int32, targets *uint32, n int32, ctx *uint32) int32
	destroyContext  func(dpy uintptr, ctx uint32) int32

	createBuffer  func(dpy uintptr, ctx uint32, typ int32, size, num uint32, data unsafe.Pointer, id *uint32) int32
	destroyBuffer func(dpy uintptr, id uint32) int32
	mapBuffer     func(dpy uintptr, id uint32, p *unsafe.Pointer) int32
	unmapBuffer   func(dpy uintptr, id uint32) int32

	beginPicture  func(dpy uintptr, ctx, surface uint32) int32
	renderPicture func(dpy uintptr, ctx uint32, bufs *uint32, n int32) int32
	endPicture    func(dpy uintptr, ctx uint32) int32
	syncSurface   func(dpy uintptr, surface uint32) int32
	syncSurface2  func(dpy uintptr, surface uint32, timeoutNS uint64) int32 // libva >= 2.9; nil if absent
	surfaceStatus func(dpy uintptr, surface uint32, status *int32) int32

	queryImageFormats func(dpy uintptr, formats unsafe.Pointer, n *int32) int32
	createImage       func(dpy uintptr, format unsafe.Pointer, w, h int32, img unsafe.Pointer) int32
	destroyImage      func(dpy uintptr, id uint32) int32
	deriveImage       func(dpy uintptr, surface uint32, img unsafe.Pointer) int32
	getImage          func(dpy uintptr, surface uint32, x, y int32, w, h uint32, image uint32) int32
	putImage          func(dpy uintptr, surface, image uint32, sx, sy int32, sw, sh uint32, dx, dy int32, dw, dh uint32) int32
}

var (
	libOnce sync.Once
	libVA   *lib
	libErr  error
)

// loadLib dlopens libva and libva-drm. A missing library or symbol is
// ErrUnavailable (wrapped with the reason), never a panic.
func loadLib() (*lib, error) {
	libOnce.Do(func() {
		libVA, libErr = openLib()
	})
	return libVA, libErr
}

func openLib() (l *lib, err error) {
	defer func() {
		// purego.RegisterFunc panics on a bad function type; that is a bug
		// in this file, but it must not take the browser down.
		if r := recover(); r != nil {
			l, err = nil, fmt.Errorf("%w: %v", ErrUnavailable, r)
		}
	}()
	va, err := purego.Dlopen("libva.so.2", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	drm, err := purego.Dlopen("libva-drm.so.2", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	l = &lib{}
	bind := func(h uintptr, fptr any, name string, optional bool) error {
		sym, err := purego.Dlsym(h, name)
		if err != nil || sym == 0 {
			if optional {
				return nil
			}
			return fmt.Errorf("%w: missing %s", ErrUnavailable, name)
		}
		purego.RegisterFunc(fptr, sym)
		return nil
	}
	type b struct {
		h        uintptr
		f        any
		name     string
		optional bool
	}
	for _, x := range []b{
		{drm, &l.getDisplayDRM, "vaGetDisplayDRM", false},
		{va, &l.initialize, "vaInitialize", false},
		{va, &l.terminate, "vaTerminate", false},
		{va, &l.setErrorCallback, "vaSetErrorCallback", true},
		{va, &l.setInfoCallback, "vaSetInfoCallback", true},
		{va, &l.queryVendor, "vaQueryVendorString", false},
		{va, &l.errorStr, "vaErrorStr", false},
		{va, &l.maxNumProfiles, "vaMaxNumProfiles", false},
		{va, &l.maxNumEntrypoints, "vaMaxNumEntrypoints", false},
		{va, &l.maxNumImageFormats, "vaMaxNumImageFormats", false},
		{va, &l.queryProfiles, "vaQueryConfigProfiles", false},
		{va, &l.queryEntrypoints, "vaQueryConfigEntrypoints", false},
		{va, &l.getConfigAttribs, "vaGetConfigAttributes", false},
		{va, &l.createConfig, "vaCreateConfig", false},
		{va, &l.destroyConfig, "vaDestroyConfig", false},
		{va, &l.createSurfaces, "vaCreateSurfaces", false},
		{va, &l.destroySurfaces, "vaDestroySurfaces", false},
		{va, &l.createContext, "vaCreateContext", false},
		{va, &l.destroyContext, "vaDestroyContext", false},
		{va, &l.createBuffer, "vaCreateBuffer", false},
		{va, &l.destroyBuffer, "vaDestroyBuffer", false},
		{va, &l.mapBuffer, "vaMapBuffer", false},
		{va, &l.unmapBuffer, "vaUnmapBuffer", false},
		{va, &l.beginPicture, "vaBeginPicture", false},
		{va, &l.renderPicture, "vaRenderPicture", false},
		{va, &l.endPicture, "vaEndPicture", false},
		{va, &l.syncSurface, "vaSyncSurface", false},
		{va, &l.syncSurface2, "vaSyncSurface2", true},
		{va, &l.surfaceStatus, "vaQuerySurfaceStatus", false},
		{va, &l.queryImageFormats, "vaQueryImageFormats", false},
		{va, &l.createImage, "vaCreateImage", false},
		{va, &l.destroyImage, "vaDestroyImage", false},
		{va, &l.deriveImage, "vaDeriveImage", false},
		{va, &l.getImage, "vaGetImage", false},
		{va, &l.putImage, "vaPutImage", false},
	} {
		if err := bind(x.h, x.f, x.name, x.optional); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// bounded truncates a driver-provided string.
func bounded(s string, max int) string {
	if len(s) > max {
		return s[:max]
	}
	return s
}

// vaError is a failed VAStatus.
type vaError struct {
	op     string
	status int32
	msg    string
}

func (e *vaError) Error() string {
	return fmt.Sprintf("vaapi: %s: %s (status %#x)", e.op, e.msg, uint32(e.status))
}

func (l *lib) check(op string, st int32) error {
	if st == statusSuccess {
		return nil
	}
	return &vaError{op: op, status: st, msg: bounded(l.errorStr(st), 256)}
}
