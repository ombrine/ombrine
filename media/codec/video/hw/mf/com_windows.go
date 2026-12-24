//go:build windows

package mf

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

func (g guid) String() string {
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", g.Data1, g.Data2, g.Data3, g.Data4[:2], g.Data4[2:])
}

var (
	// COM from combase.dll (Windows 8+; ole32.dll forwards these to it):
	// ole32 pulls in user32 and gdi32, which cannot initialise in the
	// sandboxed media helper (no window station access).
	combase = syscall.NewLazyDLL("combase.dll")
	mfplat  = syscall.NewLazyDLL("mfplat.dll")
	d3d11   = syscall.NewLazyDLL("d3d11.dll")

	procCoInitializeEx   = combase.NewProc("CoInitializeEx")
	procCoUninitialize   = combase.NewProc("CoUninitialize")
	procCoCreateInstance = combase.NewProc("CoCreateInstance")
	procCoTaskMemFree    = combase.NewProc("CoTaskMemFree")

	procMFStartup             = mfplat.NewProc("MFStartup")
	procMFTEnumEx             = mfplat.NewProc("MFTEnumEx")
	procMFCreateMediaType     = mfplat.NewProc("MFCreateMediaType")
	procMFCreateSample        = mfplat.NewProc("MFCreateSample")
	procMFCreateMemoryBuffer  = mfplat.NewProc("MFCreateMemoryBuffer")
	procMFCreateDXGIDeviceMgr = mfplat.NewProc("MFCreateDXGIDeviceManager")
	procD3D11CreateDevice     = d3d11.NewProc("D3D11CreateDevice")
)

// hresult is a failed COM call.
type hresult uint32

func (h hresult) Error() string { return fmt.Sprintf("HRESULT 0x%08x", uint32(h)) }

const (
	sOK                       = 0
	sFalse                    = 1
	eNoInterface              = 0x80004002
	mfENotAccepting           = 0xc00d36b5
	mfENoMoreTypes            = 0xc00d36b9
	mfEAttributeNotFound      = 0xc00d36e6
	mfETransformTypeNotSet    = 0xc00d6d60
	mfETransformStreamChange  = 0xc00d6d61
	mfETransformNeedMoreInput = 0xc00d6d72
)

func hr(r uintptr) error {
	if int32(r) >= 0 {
		return nil
	}
	return hresult(uint32(r))
}

func isHR(err error, code uint32) bool {
	var h hresult
	return errors.As(err, &h) && uint32(h) == code
}

// com is a COM interface pointer.
type com uintptr

// ptr converts an address returned by the OS into a pointer (vet-clean
// form of unsafe.Pointer(u) for foreign memory).
func ptr(u uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&u)) }

// call invokes vtable method i with the object as the first argument.
// Pointer arguments converted with uintptr(unsafe.Pointer(&x)) stay valid:
// uintptrescapes moves their targets to the heap and keeps them alive.
//
//go:uintptrescapes
func (c com) call(i int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(ptr(uintptr(c)))
	fn := *(*uintptr)(ptr(vtbl + uintptr(i)*unsafe.Sizeof(uintptr(0))))
	var a [16]uintptr
	a[0] = uintptr(c)
	n := copy(a[1:], args)
	r, _, _ := syscall.SyscallN(fn, a[:1+n]...)
	return r
}

func (c com) release() {
	if c != 0 {
		c.call(2)
	}
}

func (c com) addRef() { c.call(1) }

func (c com) queryInterface(iid *guid) (com, error) {
	var out com
	if err := hr(c.call(0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))); err != nil {
		return 0, err
	}
	return out, nil
}

// u64 splits a 64-bit argument for the calling convention: one register on
// 64-bit targets, low then high word on 386.
func u64(v uint64) []uintptr {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		return []uintptr{uintptr(v)}
	}
	return []uintptr{uintptr(uint32(v)), uintptr(uint32(v >> 32))}
}

// variant is a VARIANT (24 bytes on 64-bit; the 16-byte 32-bit layout is a
// prefix of it, and it is only passed by pointer).
type variant struct {
	vt  uint16
	_   [3]uint16
	val uint64
	_   uint64
}

const (
	vtBool = 11
	vtUI4  = 19
	vtUI8  = 21
)

func variantUI4(v uint32) variant { return variant{vt: vtUI4, val: uint64(v)} }
func variantBool(b bool) variant {
	if b {
		return variant{vt: vtBool, val: 0xffff}
	}
	return variant{vt: vtBool}
}

// worker runs functions on one locked OS thread initialised for the COM
// multithreaded apartment.
type worker struct {
	req   chan func()
	stuck bool
	quit  chan struct{}
}

func newWorker() (*worker, error) {
	// A missing DLL or export is an error, never a panic in Call.
	for _, p := range []*syscall.LazyProc{procCoInitializeEx, procCoUninitialize} {
		if err := p.Find(); err != nil {
			return nil, fmt.Errorf("mf: %w", err)
		}
	}
	w := &worker{req: make(chan func()), quit: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		r, _, _ := procCoInitializeEx.Call(0, 0) // COINIT_MULTITHREADED
		if int32(r) < 0 && uint32(r) != 0x80010106 /* RPC_E_CHANGED_MODE */ {
			ready <- hresult(uint32(r))
			return
		}
		ready <- nil
		for {
			select {
			case fn := <-w.req:
				fn()
			case <-w.quit:
				if int32(r) >= 0 {
					procCoUninitialize.Call()
				}
				return
			}
		}
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	return w, nil
}

var errStuck = errors.New("mf: Media Foundation call did not return in time")

// do runs fn on the worker thread and waits at most timeout.
func (w *worker) do(timeout time.Duration, fn func() error) error {
	if w.stuck {
		return errStuck
	}
	done := make(chan error, 1)
	f := func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("mf: internal error: %v", r)
			}
		}()
		done <- fn()
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case w.req <- f:
	case <-t.C:
		w.stuck = true
		return errStuck
	}
	select {
	case err := <-done:
		return err
	case <-t.C:
		// The thread is abandoned; it exits if the call ever returns.
		w.stuck = true
		return errStuck
	}
}

func (w *worker) close() {
	if !w.stuck {
		close(w.quit)
	}
}
