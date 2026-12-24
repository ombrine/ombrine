//go:build windows

package notify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"browser/internal/brand"
)

// Toast notifications through WinRT (Windows.UI.Notifications), called
// over raw COM vtables with syscall only. An unpackaged app needs an
// AppUserModelID the shell knows: it is registered under
// HKCU\Software\Classes\AppUserModelId\<AUMID> with a DisplayName (the
// method of the Windows Community Toolkit for unpackaged apps; no Start
// menu shortcut). Clicks arrive through the toast's Activated event while
// the browser runs (no COM activator: a click on a toast left in the
// Action Center after the browser quit does nothing).
//
// All WinRT calls run on one locked OS thread initialised for the
// multithreaded apartment; events arrive on thread-pool threads through
// delegate objects allocated in the process heap (the toast keeps raw
// pointers to them).

const toastAUMID = brand.AppID

var (
	combase  = syscall.NewLazyDLL("combase.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procRoInitialize           = combase.NewProc("RoInitialize")
	procRoGetActivationFactory = combase.NewProc("RoGetActivationFactory")
	procRoActivateInstance     = combase.NewProc("RoActivateInstance")
	procWindowsCreateString    = combase.NewProc("WindowsCreateString")
	procWindowsDeleteString    = combase.NewProc("WindowsDeleteString")
	procRegCreateKeyExW        = advapi32.NewProc("RegCreateKeyExW")
	procRegSetValueExW         = advapi32.NewProc("RegSetValueExW")
	procRegCloseKey            = advapi32.NewProc("RegCloseKey")
	procGetProcessHeap         = kernel32.NewProc("GetProcessHeap")
	procHeapAlloc              = kernel32.NewProc("HeapAlloc")
	procHeapFree               = kernel32.NewProc("HeapFree")
)

type guid struct {
	D1     uint32
	D2, D3 uint16
	D4     [8]byte
}

func mkGUID(d1 uint32, d2, d3 uint16, d4 ...byte) guid {
	g := guid{D1: d1, D2: d2, D3: d3}
	copy(g.D4[:], d4)
	return g
}

var (
	iidUnknown             = mkGUID(0x00000000, 0x0000, 0x0000, 0xc0, 0, 0, 0, 0, 0, 0, 0x46)
	iidAgileObject         = mkGUID(0x94ea2b94, 0xe9cc, 0x49e0, 0xc0, 0xff, 0xee, 0x64, 0xca, 0x8f, 0x5b, 0x90)
	iidToastManagerStatics = mkGUID(0x50ac103f, 0xd235, 0x4598, 0xbb, 0xef, 0x98, 0xfe, 0x4d, 0x1a, 0x3a, 0xd4)
	iidToastFactory        = mkGUID(0x04124b20, 0x82c6, 0x4229, 0xb1, 0x09, 0xfd, 0x9e, 0xd4, 0x66, 0x2b, 0x53)
	iidXMLDocumentIO       = mkGUID(0x6cd0e74e, 0xee65, 0x4489, 0x9e, 0xbf, 0xca, 0x43, 0xe8, 0x7b, 0xa6, 0x37)
	iidXMLDocument         = mkGUID(0xf7f3a506, 0x1e87, 0x42d6, 0xbc, 0xfb, 0xb8, 0xc8, 0x09, 0xfa, 0x54, 0x94)
	// TypedEventHandler<ToastNotification, IInspectable> (Activated),
	// <ToastNotification, ToastDismissedEventArgs> (Dismissed),
	// <ToastNotification, ToastFailedEventArgs> (Failed)
	iidActivatedHandler = mkGUID(0xab54de2d, 0x97d9, 0x5528, 0xb6, 0xad, 0x10, 0x5a, 0xfe, 0x15, 0x65, 0x30)
	iidDismissedHandler = mkGUID(0x61c2402f, 0x0ed0, 0x5a18, 0xab, 0x69, 0x59, 0xf4, 0xaa, 0x99, 0xa3, 0x68)
	iidFailedHandler    = mkGUID(0x95e3e803, 0xc969, 0x5e3a, 0x97, 0x53, 0xea, 0x2a, 0xd2, 0x2a, 0x9a, 0x33)
)

// vtable slots
const (
	vtQueryInterface = 0
	vtAddRef         = 1
	vtRelease        = 2
	// IToastNotificationManagerStatics
	vtCreateToastNotifierWithID = 7
	// IToastNotifier
	vtNotifierShow = 6
	vtNotifierHide = 7
	// IToastNotificationFactory
	vtCreateToastNotification = 6
	// IToastNotification
	vtAddDismissed = 9
	vtAddActivated = 11
	vtAddFailed    = 13
	// IXmlDocumentIO
	vtLoadXML = 6

	roInitMultithreaded = 1
	hrOK                = 0
	hrNoInterface       = 0x80004002
	sFalse              = 1
	rpcEChangedMode     = 0x80010106
	hkeyCurrentUser     = 0x80000001
	keySetValue         = 0x0002
	regSZ               = 1
	heapZeroMemory      = 8
	maxToastText        = 2000 // UTF-16 units per text element
	maxLiveToasts       = 64
)

func failed(hr uintptr) bool { return int32(hr) < 0 }

func ptrFromUintptr(u uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&u))
}

// comCall invokes method idx of the COM interface obj. Pointer arguments
// must be converted with uintptr(unsafe.Pointer(p)) in the call
// expression itself: uintptrescapes then moves their targets to the heap
// and keeps them alive for the whole call.
//
//go:uintptrescapes
func comCall(obj uintptr, idx int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(ptrFromUintptr(obj))
	fn := *(*uintptr)(ptrFromUintptr(vtbl + uintptr(idx)*unsafe.Sizeof(uintptr(0))))
	var a [8]uintptr
	a[0] = obj
	n := copy(a[1:], args)
	r, _, _ := syscall.SyscallN(fn, a[:1+n]...)
	return r
}

func comRelease(obj *uintptr) {
	if *obj != 0 {
		comCall(*obj, vtRelease)
		*obj = 0
	}
}

// hstring is a WinRT string (WindowsDeleteString when done).
func hstring(s string) (uintptr, error) {
	u := utf16.Encode([]rune(s))
	if len(u) == 0 {
		return 0, nil // the empty HSTRING is NULL
	}
	var h uintptr
	hr, _, _ := procWindowsCreateString.Call(uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)), uintptr(unsafe.Pointer(&h)))
	if failed(hr) {
		return 0, fmt.Errorf("notify: WindowsCreateString: %#x", uint32(hr))
	}
	return h, nil
}

func deleteHString(h uintptr) {
	if h != 0 {
		procWindowsDeleteString.Call(h)
	}
}

func system() Backend {
	if os.Getenv("BROWSER_NOTIFY") == "none" {
		return nil
	}
	if procRoGetActivationFactory.Find() != nil || procWindowsCreateString.Find() != nil {
		return nil // before Windows 8
	}
	return &toastBackend{}
}

type toastBackend struct {
	once     sync.Once
	work     chan func()
	initErr  error
	notifier uintptr // IToastNotifier
	factory  uintptr // IToastNotificationFactory
	live     atomic.Int32
}

func (b *toastBackend) start() {
	b.work = make(chan func(), 16)
	ready := make(chan struct{})
	go func() {
		runtime.LockOSThread() // the apartment's thread for good
		hr, _, _ := procRoInitialize.Call(roInitMultithreaded)
		if failed(hr) && uint32(hr) != rpcEChangedMode {
			b.initErr = fmt.Errorf("notify: RoInitialize: %#x", uint32(hr))
		} else {
			b.initErr = b.setup()
		}
		close(ready)
		for f := range b.work {
			func() {
				defer func() { _ = recover() }()
				f()
			}()
		}
	}()
	<-ready
}

// setup registers the AUMID and creates the notifier and the toast
// factory (worker thread).
func (b *toastBackend) setup() error {
	registerAUMID(toastAUMID, brand.Name)
	statics, err := activationFactory("Windows.UI.Notifications.ToastNotificationManager", &iidToastManagerStatics)
	if err != nil {
		return err
	}
	defer comRelease(&statics)
	id, err := hstring(toastAUMID)
	if err != nil {
		return err
	}
	defer deleteHString(id)
	if hr := comCall(statics, vtCreateToastNotifierWithID, id, uintptr(unsafe.Pointer(&b.notifier))); failed(hr) || b.notifier == 0 {
		return fmt.Errorf("notify: CreateToastNotifierWithId: %#x", uint32(hr))
	}
	b.factory, err = activationFactory("Windows.UI.Notifications.ToastNotification", &iidToastFactory)
	return err
}

func activationFactory(class string, iid *guid) (uintptr, error) {
	h, err := hstring(class)
	if err != nil {
		return 0, err
	}
	defer deleteHString(h)
	var f uintptr
	hr, _, _ := procRoGetActivationFactory.Call(h, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&f)))
	if failed(hr) || f == 0 {
		return 0, fmt.Errorf("notify: RoGetActivationFactory(%s): %#x", class, uint32(hr))
	}
	return f, nil
}

// registerAUMID makes the shell know the app id (best effort: a failure
// shows as an error from Show).
func registerAUMID(aumid, name string) {
	sub, _ := syscall.UTF16PtrFromString(`Software\Classes\AppUserModelId\` + aumid)
	var key uintptr
	if r, _, _ := procRegCreateKeyExW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(sub)), 0, 0, 0, keySetValue, 0,
		uintptr(unsafe.Pointer(&key)), 0); r != 0 {
		return
	}
	defer procRegCloseKey.Call(key)
	vn, _ := syscall.UTF16PtrFromString("DisplayName")
	v, _ := syscall.UTF16FromString(name)
	procRegSetValueExW.Call(key, uintptr(unsafe.Pointer(vn)), 0, regSZ, uintptr(unsafe.Pointer(&v[0])), uintptr(len(v)*2))
}

// run executes f on the worker thread, waiting at most until ctx ends.
func (b *toastBackend) run(ctx context.Context, f func()) error {
	done := make(chan struct{})
	select {
	case b.work <- func() { f(); close(done) }:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// toastState is one shown toast.
type toastState struct {
	toast  uintptr // IToastNotification (our reference)
	closed atomic.Bool
	events func(Event)
}

func (s *toastState) fire(e Event) {
	if s.closed.Load() {
		return
	}
	if e == Closed || e == Failed {
		s.closed.Store(true)
	}
	s.events(e)
}

// Show implements Backend.
func (b *toastBackend) Show(ctx context.Context, n Notification, events func(Event)) (func(), error) {
	b.once.Do(b.start)
	if b.initErr != nil {
		return nil, errors.Join(ErrUnavailable, b.initErr)
	}
	if b.live.Load() >= maxLiveToasts {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st := &toastState{events: events}
	var err error
	if rerr := b.run(ctx, func() { err = b.show(st, toastXML(n)) }); rerr != nil {
		return nil, rerr // a late toast stays (cannot be withdrawn safely)
	}
	if err != nil {
		return nil, err
	}
	b.live.Add(1)
	var once sync.Once
	return func() {
		once.Do(func() {
			st.closed.Store(true)
			go b.run(context.Background(), func() {
				comCall(b.notifier, vtNotifierHide, st.toast)
				comRelease(&st.toast)
				b.live.Add(-1)
			})
		})
	}, nil
}

// show creates and shows the toast (worker thread).
func (b *toastBackend) show(st *toastState, xml string) error {
	doc, err := loadXML(xml)
	if err != nil {
		return err
	}
	defer comRelease(&doc)
	if hr := comCall(b.factory, vtCreateToastNotification, doc, uintptr(unsafe.Pointer(&st.toast))); failed(hr) || st.toast == 0 {
		return fmt.Errorf("notify: CreateToastNotification: %#x", uint32(hr))
	}
	var tok int64
	for _, h := range []struct {
		slot int
		iid  *guid
		fn   func()
	}{
		{vtAddActivated, &iidActivatedHandler, func() { st.fire(Clicked) }},
		{vtAddDismissed, &iidDismissedHandler, func() { st.fire(Closed) }},
		{vtAddFailed, &iidFailedHandler, func() { st.fire(Failed) }},
	} {
		d := newDelegate(h.iid, h.fn)
		if d == 0 {
			continue
		}
		comCall(st.toast, h.slot, d, uintptr(unsafe.Pointer(&tok))) // the toast takes its own reference
		comRelease(&d)
	}
	if hr := comCall(b.notifier, vtNotifierShow, st.toast); failed(hr) {
		comRelease(&st.toast)
		return fmt.Errorf("notify: IToastNotifier.Show: %#x", uint32(hr))
	}
	return nil
}

// loadXML returns an IXmlDocument holding xml.
func loadXML(xml string) (uintptr, error) {
	cls, err := hstring("Windows.Data.Xml.Dom.XmlDocument")
	if err != nil {
		return 0, err
	}
	defer deleteHString(cls)
	var insp uintptr
	if hr, _, _ := procRoActivateInstance.Call(cls, uintptr(unsafe.Pointer(&insp))); failed(hr) || insp == 0 {
		return 0, fmt.Errorf("notify: XmlDocument: %#x", uint32(hr))
	}
	defer comRelease(&insp)
	var io uintptr
	if hr := comCall(insp, vtQueryInterface, uintptr(unsafe.Pointer(&iidXMLDocumentIO)), uintptr(unsafe.Pointer(&io))); failed(hr) || io == 0 {
		return 0, fmt.Errorf("notify: IXmlDocumentIO: %#x", uint32(hr))
	}
	defer comRelease(&io)
	hs, err := hstring(xml)
	if err != nil {
		return 0, err
	}
	defer deleteHString(hs)
	if hr := comCall(io, vtLoadXML, hs); failed(hr) {
		return 0, fmt.Errorf("notify: LoadXml: %#x", uint32(hr))
	}
	var doc uintptr
	if hr := comCall(insp, vtQueryInterface, uintptr(unsafe.Pointer(&iidXMLDocument)), uintptr(unsafe.Pointer(&doc))); failed(hr) || doc == 0 {
		return 0, fmt.Errorf("notify: IXmlDocument: %#x", uint32(hr))
	}
	return doc, nil
}

// ---------------------------------------------------------------------------
// Delegates: COM objects in the process heap whose Invoke calls a Go
// function (looked up by id, so no Go pointer is handed to Windows).

type delegate struct {
	vtbl uintptr
	ref  int32
	_    int32
	id   uintptr
	iid  guid
}

var (
	delegateVtbl [4]uintptr
	delegateOnce sync.Once
	delegateMu   sync.Mutex
	delegateFns  = map[uintptr]func(){}
	delegateNext uintptr
)

func initDelegates() {
	delegateVtbl[vtQueryInterface] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
		if ppv == 0 {
			return hrNoInterface
		}
		d := (*delegate)(ptrFromUintptr(this))
		want := *(*guid)(ptrFromUintptr(riid))
		if want != iidUnknown && want != iidAgileObject && want != d.iid {
			*(*uintptr)(ptrFromUintptr(ppv)) = 0
			return hrNoInterface
		}
		atomic.AddInt32(&d.ref, 1)
		*(*uintptr)(ptrFromUintptr(ppv)) = this
		return hrOK
	})
	delegateVtbl[vtAddRef] = syscall.NewCallback(func(this uintptr) uintptr {
		d := (*delegate)(ptrFromUintptr(this))
		return uintptr(atomic.AddInt32(&d.ref, 1))
	})
	delegateVtbl[vtRelease] = syscall.NewCallback(func(this uintptr) uintptr {
		d := (*delegate)(ptrFromUintptr(this))
		n := atomic.AddInt32(&d.ref, -1)
		if n == 0 {
			delegateMu.Lock()
			delete(delegateFns, d.id)
			delegateMu.Unlock()
			heap, _, _ := procGetProcessHeap.Call()
			procHeapFree.Call(heap, 0, this)
		}
		return uintptr(max(n, 0))
	})
	delegateVtbl[3] = syscall.NewCallback(func(this, sender, args uintptr) uintptr {
		d := (*delegate)(ptrFromUintptr(this))
		delegateMu.Lock()
		fn := delegateFns[d.id]
		delegateMu.Unlock()
		if fn != nil {
			func() {
				defer func() { _ = recover() }()
				fn()
			}()
		}
		return hrOK
	})
}

// newDelegate allocates a delegate with one reference (0 on failure).
func newDelegate(iid *guid, fn func()) uintptr {
	delegateOnce.Do(initDelegates)
	heap, _, _ := procGetProcessHeap.Call()
	p, _, _ := procHeapAlloc.Call(heap, heapZeroMemory, unsafe.Sizeof(delegate{}))
	if p == 0 {
		return 0
	}
	delegateMu.Lock()
	delegateNext++
	id := delegateNext
	delegateFns[id] = fn
	delegateMu.Unlock()
	d := (*delegate)(ptrFromUintptr(p))
	d.vtbl = uintptr(unsafe.Pointer(&delegateVtbl[0]))
	d.ref = 1
	d.id = id
	d.iid = *iid
	return p
}
