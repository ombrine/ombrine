//go:build windows

package windows

// The Windows capture backend (ptypes.CaptureBackend): device enumeration
// (Core Audio endpoints, Media Foundation video capture sources), change
// notifications (an IMMNotificationClient for audio, CM_Register_Notification
// on the camera interface classes, a 2 s poll if that fails), the privacy
// consent-store check, and the COM helpers shared by the capture files.
//
// Ids: "wasapi:<endpoint id>" for audio endpoints (inputs and outputs),
// "mf:<symbolic link>" for cameras, "win:monitor:<n>" and
// "win:window:<hwnd>" for display sources (capture_screen_windows.go).

import (
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"browser/platform/internal/ptypes"
)

var (
	capMFPlat      = syscall.NewLazyDLL("mfplat.dll")
	capMF          = syscall.NewLazyDLL("mf.dll")
	capMFReadWrite = syscall.NewLazyDLL("mfreadwrite.dll")
	capCfgMgr32    = syscall.NewLazyDLL("cfgmgr32.dll")

	capProcMFStartup                = capMFPlat.NewProc("MFStartup")
	capProcMFShutdown               = capMFPlat.NewProc("MFShutdown")
	capProcMFCreateAttributes       = capMFPlat.NewProc("MFCreateAttributes")
	capProcMFEnumDeviceSources      = capMF.NewProc("MFEnumDeviceSources")
	capProcMFCreateDeviceSource     = capMF.NewProc("MFCreateDeviceSource")
	capProcMFCreateReaderFromSource = capMFReadWrite.NewProc("MFCreateSourceReaderFromMediaSource")
	capProcCMRegisterNotification   = capCfgMgr32.NewProc("CM_Register_Notification")
	capProcCMUnregisterNotification = capCfgMgr32.NewProc("CM_Unregister_Notification")
	capProcPropVariantClear         = ole32.NewProc("PropVariantClear")
	capProcGetCurrentProcessID      = kernel32.NewProc("GetCurrentProcessId")
	capProcWaitForSingleObject      = kernel32.NewProc("WaitForSingleObject")
)

const (
	eCapture        = 1
	eCommunications = 2
	stgmRead        = 0
	vtLPWSTR        = 31
	vtBlob          = 65
	vtCLSID         = 72

	mfVersion        = 0x00020070
	mfStartupNoSock  = 0x1
	cmFilterIface    = 0 // CM_NOTIFY_FILTER_TYPE_DEVICEINTERFACE
	cmNotifyFiltSize = 416

	comTimeout = 10 * time.Second
)

// capHRError is a failed COM or Win32 call of the capture backend.
type capHRError struct {
	op string
	hr uint32
}

func (e *capHRError) Error() string { return fmt.Sprintf("capture: %s: HRESULT %#08x", e.op, e.hr) }

var errCOMTimeout = errors.New("capture: COM call timed out")

// capDebugf traces backend decisions (tests set it to t.Logf).
var capDebugf = func(format string, args ...any) {}

// captureOpenError maps a failure while opening a device.
func captureOpenError(op string, hr uintptr) error {
	e := &capHRError{op, uint32(hr)}
	switch uint32(hr) {
	case hrEAccessDenied:
		return errors.Join(ptypes.ErrCaptureDenied, e)
	case audclntEDeviceInUse, hrDeviceInUse, hrBusy, mfEHWMFTFailedStart, mfEVideoRecDevPreempt, audclntEExclusive:
		return errors.Join(ptypes.ErrDeviceBusy, e)
	case eNotFound, eFileNF, hrDeviceNotConn, hrDeviceRemoved, audclntEDeviceInvalidated, mfEVideoRecDevInvalid,
		regdbClsNReg, rpcSUnavail, rpcSCallFail, audclntEServiceNotRunning, audclntEEndpointCreateFailed, audclntEWrongEP:
		return errors.Join(ptypes.ErrDeviceNotFound, e)
	case audclntEUnsupportedFormat:
		return errors.Join(ptypes.ErrCaptureFormat, e)
	}
	// Anything else means the device could not be started
	// (NotReadableError, as Chromium reports it).
	return errors.Join(ptypes.ErrDeviceBusy, e)
}

// captureRunError maps a failure of a running capture.
func captureRunError(op string, hr uintptr) error {
	e := &capHRError{op, uint32(hr)}
	if uint32(hr) == hrEAccessDenied {
		return errors.Join(ptypes.ErrCaptureDenied, e)
	}
	return errors.Join(ptypes.ErrDeviceLost, e)
}

// comRun runs fn on a fresh locked OS thread initialised for COM (MTA) and
// waits for it at most timeout. A call that never returns (a wedged audio
// service or driver) leaks that thread but never hangs the caller.
func comRun(timeout time.Duration, fn func() error) error {
	res := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer func() {
			if r := recover(); r != nil {
				res <- fmt.Errorf("capture: panic in COM call: %v", r)
			}
		}()
		hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
		if failed(hr) && uint32(hr) != rpcEChanged {
			res <- captureOpenError("CoInitializeEx", hr)
			return
		}
		err := fn()
		if !failed(hr) {
			procCoUninitialize.Call()
		}
		res <- err
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case err := <-res:
		return err
	case <-t.C:
		return errCOMTimeout
	}
}

// readProp reads one property of a store; the caller clears pv.
func readProp(store uintptr, fmtid capGUID, pid uint32, pv *propVariant) bool {
	k := propertyKey{fmtid, pid}
	hr := comCall(store, vtPropsGetValue, uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(pv)))
	return !failed(hr)
}

// foreignBytes copies n bytes of OS memory (n bounded by the caller).
func foreignBytes(p uintptr, n int) []byte {
	if p == 0 || n <= 0 {
		return nil
	}
	return append([]byte(nil), unsafe.Slice((*byte)(ptrFromUintptr(p)), n)...)
}

// coTaskString copies and frees a CoTaskMemAlloc'd UTF-16 string.
func coTaskString(p uintptr) string {
	if p == 0 {
		return ""
	}
	s := utf16PtrToString(p, maxEndpointID)
	procCoTaskMemFree.Call(p)
	return s
}

// --- backend ---------------------------------------------------------------

// CaptureBackend is the Windows capture backend (implements
// ptypes.CaptureBackend). Use Capture to get the process-wide instance.
type CaptureBackend struct {
	watchers ptypes.Watchers

	mu       sync.Mutex
	watching bool
	stop     chan struct{}
	stopped  chan struct{}
}

var (
	captureOnce sync.Once
	captureBE   *CaptureBackend
)

// Capture returns the process-wide Windows capture backend.
func Capture() *CaptureBackend {
	captureOnce.Do(func() { captureBE = &CaptureBackend{} })
	return captureBE
}

// Devices lists audio inputs, cameras and audio outputs, the default of
// each kind first. A subsystem that is missing (no audio service, a
// Windows "N" edition without Media Foundation) contributes no devices.
func (b *CaptureBackend) Devices() ([]ptypes.DeviceInfo, error) {
	var out []ptypes.DeviceInfo
	var errs []error
	for _, flow := range []uint32{eCapture, eRender} {
		var devs []ptypes.DeviceInfo
		err := comRun(comTimeout, func() (err error) {
			devs, err = enumAudioEndpoints(flow)
			return err
		})
		if err != nil {
			errs = append(errs, err)
		}
		out = append(out, devs...)
		if flow == eCapture {
			cams, err := listCameras()
			if err != nil {
				errs = append(errs, err)
			}
			for _, c := range cams {
				out = append(out, ptypes.DeviceInfo{ID: idPrefixMF + c.link, Kind: ptypes.VideoInput, Label: c.label,
					Default: c.def})
			}
		}
	}
	if len(out) == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

// enumAudioEndpoints lists the active endpoints of a data flow (on a COM
// thread).
func enumAudioEndpoints(flow uint32) ([]ptypes.DeviceInfo, error) {
	var enum, coll uintptr
	hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&enum)))
	if failed(hr) {
		if uint32(hr) == regdbClsNReg {
			return nil, nil
		}
		return nil, captureOpenError("CoCreateInstance(MMDeviceEnumerator)", hr)
	}
	defer comRelease(&enum)
	defID := defaultEndpointID(enum, flow, eConsole)
	if hr := comCall(enum, vtEnumEnumAudioEndpoints, uintptr(flow), deviceStateActive, uintptr(unsafe.Pointer(&coll))); failed(hr) {
		return nil, captureOpenError("EnumAudioEndpoints", hr)
	}
	defer comRelease(&coll)
	var count uint32
	if hr := comCall(coll, vtCollGetCount, uintptr(unsafe.Pointer(&count))); failed(hr) {
		return nil, captureOpenError("IMMDeviceCollection::GetCount", hr)
	}
	kind := ptypes.AudioInput
	if flow == eRender {
		kind = ptypes.AudioOutput
	}
	var out []ptypes.DeviceInfo
	for i := uint32(0); i < count && len(out) < ptypes.MaxCaptureDevices; i++ {
		var dev uintptr
		if hr := comCall(coll, vtCollItem, uintptr(i), uintptr(unsafe.Pointer(&dev))); failed(hr) || dev == 0 {
			continue
		}
		d, ok := describeEndpoint(dev, kind)
		comRelease(&dev)
		if !ok {
			continue
		}
		d.Default = d.ID == idPrefixWASAPI+defID && defID != ""
		out = append(out, d)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Default && !out[j].Default })
	return out, nil
}

// defaultEndpointID returns the id of the default endpoint of flow/role
// ("" when there is none).
func defaultEndpointID(enum uintptr, flow, role uint32) string {
	var dev uintptr
	if hr := comCall(enum, vtEnumGetDefaultAudioEndpoint, uintptr(flow), uintptr(role), uintptr(unsafe.Pointer(&dev))); failed(hr) || dev == 0 {
		return ""
	}
	defer comRelease(&dev)
	return endpointID(dev)
}

func endpointID(dev uintptr) string {
	var p uintptr
	if hr := comCall(dev, vtDeviceGetID, uintptr(unsafe.Pointer(&p))); failed(hr) {
		return ""
	}
	return coTaskString(p)
}

// describeEndpoint reads an endpoint's id, friendly name, container id and
// engine format.
func describeEndpoint(dev uintptr, kind ptypes.DeviceKind) (ptypes.DeviceInfo, bool) {
	id := endpointID(dev)
	if id == "" {
		return ptypes.DeviceInfo{}, false
	}
	d := ptypes.DeviceInfo{ID: idPrefixWASAPI + id, Kind: kind}
	var store uintptr
	if hr := comCall(dev, vtDeviceOpenPropertyStore, stgmRead, uintptr(unsafe.Pointer(&store))); failed(hr) || store == 0 {
		return d, true
	}
	defer comRelease(&store)
	var pv propVariant
	if readProp(store, pkeyDeviceFriendlyName, pidDeviceFriendlyName, &pv) {
		if pv.vt == vtLPWSTR && pv.v1 != 0 {
			d.Label = ptypes.TruncateLabel(utf16PtrToString(pv.v1, maxEndpointID))
		}
		capProcPropVariantClear.Call(uintptr(unsafe.Pointer(&pv)))
	}
	pv = propVariant{}
	if readProp(store, pkeyDeviceContainerID, pidDeviceContainerID, &pv) {
		if pv.vt == vtCLSID && pv.v1 != 0 {
			if g, _ := guidFromBytes(foreignBytes(pv.v1, 16)); g != noContainerID && g != (capGUID{}) {
				d.GroupID = g.String()
			}
		}
		capProcPropVariantClear.Call(uintptr(unsafe.Pointer(&pv)))
	}
	pv = propVariant{}
	if readProp(store, pkeyAudioEngineDevFmt, pidAudioEngineDevFormat, &pv) {
		capDebugf("device format property: vt %d size %d", pv.vt, uint32(pv.v1))
		if pv.vt == vtBlob {
			n := int(uint32(pv.v1))
			if n >= waveFormatExSize-2 && n <= 4096 {
				if f, err := parseWaveFormat(foreignBytes(pv.v2, n)); err == nil {
					d.SampleRate, d.Channels = f.Rate, f.Channels
				}
			}
		}
		capProcPropVariantClear.Call(uintptr(unsafe.Pointer(&pv)))
	}
	return d, true
}

// --- cameras ---------------------------------------------------------------

type cameraEntry struct {
	link, label string
	def         bool
}

// mfStartup starts Media Foundation for the calling scope (reference
// counted by MF); false when MF is not installed.
func mfStartup() bool {
	if capProcMFStartup.Find() != nil || capProcMFEnumDeviceSources.Find() != nil {
		return false
	}
	hr, _, _ := capProcMFStartup.Call(mfVersion, mfStartupNoSock)
	return !failed(hr)
}

func mfShutdown() { capProcMFShutdown.Call() }

// listCameras enumerates the video capture sources (empty without Media
// Foundation or without cameras).
func listCameras() ([]cameraEntry, error) {
	var out []cameraEntry
	err := comRun(comTimeout, func() error {
		if !mfStartup() {
			return nil
		}
		defer mfShutdown()
		acts, err := enumVideoSources()
		if err != nil {
			return err
		}
		for i, a := range acts {
			if len(out) < ptypes.MaxCaptureDevices {
				link := mfAllocString(a, mfDevSourceSymLink)
				if link != "" {
					out = append(out, cameraEntry{link: link, label: ptypes.TruncateLabel(mfAllocString(a, mfDevSourceFriendly))})
				}
			}
			comRelease(&acts[i])
		}
		return nil
	})
	if len(out) > 0 {
		out[0].def = true
	}
	return out, err
}

// enumVideoSources returns the IMFActivate objects of the video capture
// devices; the caller releases each one.
func enumVideoSources() ([]uintptr, error) {
	var attrs uintptr
	if hr, _, _ := capProcMFCreateAttributes.Call(uintptr(unsafe.Pointer(&attrs)), 1); failed(hr) {
		return nil, captureOpenError("MFCreateAttributes", hr)
	}
	defer comRelease(&attrs)
	if hr := comCall(attrs, vtAttrSetGUID, uintptr(unsafe.Pointer(&mfDevSourceType)), uintptr(unsafe.Pointer(&mfDevSourceVidcap))); failed(hr) {
		return nil, captureOpenError("IMFAttributes::SetGUID", hr)
	}
	var arr uintptr
	var count uint32
	if hr, _, _ := capProcMFEnumDeviceSources.Call(attrs, uintptr(unsafe.Pointer(&arr)), uintptr(unsafe.Pointer(&count))); failed(hr) {
		return nil, captureOpenError("MFEnumDeviceSources", hr)
	}
	if arr == 0 {
		return nil, nil
	}
	n := int(min(count, 4096))
	acts := append([]uintptr(nil), unsafe.Slice((*uintptr)(ptrFromUintptr(arr)), n)...)
	procCoTaskMemFree.Call(arr)
	out := acts[:0]
	for _, a := range acts {
		if a != 0 {
			out = append(out, a)
		}
	}
	return out, nil
}

// mfAllocString reads a string attribute ("" when absent).
func mfAllocString(attrs uintptr, key capGUID) string {
	var p uintptr
	var n uint32
	if hr := comCall(attrs, vtAttrGetAllocatedString, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&n))); failed(hr) {
		return ""
	}
	return coTaskString(p)
}

// --- notifications -------------------------------------------------------------

// WatchDevices calls fn (on a backend goroutine) after devices were added,
// removed, or a default changed.
func (b *CaptureBackend) WatchDevices(fn func()) (cancel func()) {
	c, first := b.watchers.Add(fn)
	if first {
		b.startWatch()
	}
	return func() {
		c()
		if b.watchers.Len() == 0 {
			b.stopWatch()
		}
	}
}

// watchPoke is poked (never blocking) by the OS notification callbacks.
var watchPoke = make(chan struct{}, 1)

func poke() {
	select {
	case watchPoke <- struct{}{}:
	default:
	}
}

func (b *CaptureBackend) startWatch() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.watching {
		return
	}
	b.watching = true
	b.stop, b.stopped = make(chan struct{}), make(chan struct{})
	go b.watchLoop(b.stop, b.stopped)
}

func (b *CaptureBackend) stopWatch() {
	b.mu.Lock()
	if !b.watching || b.watchers.Len() > 0 {
		b.mu.Unlock()
		return
	}
	b.watching = false
	stop := b.stop
	b.mu.Unlock()
	// Not waiting for the loop: cancel may run inside a watcher callback,
	// on the loop's own goroutine. The loop unregisters by itself.
	close(stop)
}

func (b *CaptureBackend) watchLoop(stop, stopped chan struct{}) {
	defer close(stopped)
	// Drain a stale poke from an earlier session.
	select {
	case <-watchPoke:
	default:
	}
	audioDone := make(chan struct{})
	go watchAudio(stop, audioDone)
	cm := registerCameraNotify()
	var poll <-chan time.Time
	var lastSig string
	if cm == nil {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		poll = t.C
		lastSig = cameraSignature()
	}
	var debounce *time.Timer
	var fire <-chan time.Time
	for {
		select {
		case <-stop:
			if debounce != nil {
				debounce.Stop()
			}
			unregisterCameraNotify(cm)
			<-audioDone
			return
		case <-watchPoke:
			if debounce == nil {
				debounce = time.NewTimer(150 * time.Millisecond)
				fire = debounce.C
			}
		case <-poll:
			if s := cameraSignature(); s != lastSig {
				lastSig = s
				poke()
			}
		case <-fire:
			debounce, fire = nil, nil
			b.watchers.Notify()
		}
	}
}

func cameraSignature() string {
	cams, _ := listCameras()
	var sb strings.Builder
	for _, c := range cams {
		sb.WriteString(c.link)
		sb.WriteByte(0)
	}
	return sb.String()
}

// audioNotify is the process-wide IMMNotificationClient: a COM object in
// a Go global (its address never changes); AddRef/Release are no-ops and
// every method only pokes the watch loop.
var (
	audioNotify     struct{ vtbl *[8]uintptr }
	audioNotifyVtbl [8]uintptr
	audioNotifyOnce sync.Once
)

func initAudioNotify() {
	audioNotifyVtbl[0] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
		if ppv == 0 {
			return 0x80004003
		}
		out := (*uintptr)(ptrFromUintptr(ppv))
		if riid != 0 {
			g := *(*guid)(ptrFromUintptr(riid))
			if g == iidIUnknown || g == iidIMMNotificationClient {
				*out = this
				return sOK
			}
		}
		*out = 0
		return eNoInterface
	})
	audioNotifyVtbl[1] = syscall.NewCallback(func(this uintptr) uintptr { return 1 })
	audioNotifyVtbl[2] = syscall.NewCallback(func(this uintptr) uintptr { return 1 })
	audioNotifyVtbl[3] = syscall.NewCallback(func(this, id, state uintptr) uintptr { poke(); return sOK })
	audioNotifyVtbl[4] = syscall.NewCallback(func(this, id uintptr) uintptr { poke(); return sOK })
	audioNotifyVtbl[5] = syscall.NewCallback(func(this, id uintptr) uintptr { poke(); return sOK })
	audioNotifyVtbl[6] = syscall.NewCallback(func(this, flow, role, id uintptr) uintptr { poke(); return sOK })
	if unsafe.Sizeof(uintptr(0)) == 8 {
		audioNotifyVtbl[7] = syscall.NewCallback(func(this, id, key uintptr) uintptr { return sOK })
	} else {
		audioNotifyVtbl[7] = syscall.NewCallback(func(this, id, k1, k2, k3, k4, k5 uintptr) uintptr { return sOK })
	}
	audioNotify.vtbl = &audioNotifyVtbl
}

// watchAudio keeps the notification client registered on a COM thread
// until stop is closed.
func watchAudio(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	if failed(hr) && uint32(hr) != rpcEChanged {
		<-stop
		return
	}
	if !failed(hr) {
		defer procCoUninitialize.Call()
	}
	var enum uintptr
	if hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&enum))); failed(hr) {
		<-stop
		return
	}
	defer comRelease(&enum)
	audioNotifyOnce.Do(initAudioNotify)
	obj := uintptr(unsafe.Pointer(&audioNotify))
	if hr := comCall(enum, vtEnumRegisterNotification, obj); failed(hr) {
		<-stop
		return
	}
	<-stop
	comCall(enum, vtEnumUnregisterNotification, obj)
}

// Camera arrival/removal through CM_Register_Notification on the camera
// device interface classes (callbacks on a system thread pool thread).
var (
	cmCallbackOnce sync.Once
	cmCallback     uintptr
	cmFilters      [2][cmNotifyFiltSize]byte
)

type cmHandles []uintptr

func registerCameraNotify() cmHandles {
	if capProcCMRegisterNotification.Find() != nil {
		return nil
	}
	cmCallbackOnce.Do(func() {
		cmCallback = syscall.NewCallback(func(h, ctx, action, data, size uintptr) uintptr { poke(); return 0 })
		for i, g := range []capGUID{ksCategoryVideoCamera, ksCategoryVideo} {
			f := &cmFilters[i]
			*(*uint32)(unsafe.Pointer(&f[0])) = cmNotifyFiltSize
			*(*uint32)(unsafe.Pointer(&f[8])) = cmFilterIface
			*(*capGUID)(unsafe.Pointer(&f[16])) = g
		}
	})
	var hs cmHandles
	for i := range cmFilters {
		var h uintptr
		if r, _, _ := capProcCMRegisterNotification.Call(uintptr(unsafe.Pointer(&cmFilters[i])), 0, cmCallback,
			uintptr(unsafe.Pointer(&h))); r == 0 && h != 0 {
			hs = append(hs, h)
		}
	}
	if len(hs) == 0 {
		return nil
	}
	return hs
}

func unregisterCameraNotify(hs cmHandles) {
	for _, h := range hs {
		capProcCMUnregisterNotification.Call(h)
	}
}

// --- OS permission -------------------------------------------------------------

const consentStoreKey = `Software\Microsoft\Windows\CurrentVersion\CapabilityAccessManager\ConsentStore\`

// RequestOSCapturePermission checks the Windows privacy settings (camera
// or microphone access for the device, for apps, for desktop apps) and
// returns ErrCaptureDenied when they deny access. Windows has no prompt
// for desktop applications, so nothing is asked.
func (b *CaptureBackend) RequestOSCapturePermission(kind ptypes.DeviceKind) error {
	var name string
	switch kind {
	case ptypes.AudioInput:
		name = "microphone"
	case ptypes.VideoInput:
		name = "webcam"
	default:
		return nil
	}
	if consentStoreDenies(name) {
		return ptypes.ErrCaptureDenied
	}
	return nil
}

func consentStoreDenies(name string) bool {
	return regConsentDenied(syscall.HKEY_LOCAL_MACHINE, consentStoreKey+name) ||
		regConsentDenied(syscall.HKEY_CURRENT_USER, consentStoreKey+name) ||
		regConsentDenied(syscall.HKEY_CURRENT_USER, consentStoreKey+name+`\NonPackaged`)
}

// regConsentDenied reads the "Value" string of a consent-store key.
func regConsentDenied(root syscall.Handle, path string) bool {
	var key syscall.Handle
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	if syscall.RegOpenKeyEx(root, p, 0, syscall.KEY_READ, &key) != nil {
		return false
	}
	defer syscall.RegCloseKey(key)
	var buf [64]uint16
	n := uint32(len(buf) * 2)
	var typ uint32
	v, _ := syscall.UTF16PtrFromString("Value")
	if syscall.RegQueryValueEx(key, v, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &n) != nil || typ != syscall.REG_SZ {
		return false
	}
	return consentDenied(syscall.UTF16ToString(buf[:min(int(n/2), len(buf))]))
}

// --- dispatch ----------------------------------------------------------------------

// OpenCamera opens a camera ("" = the first one) in the native format
// closest to want.
func (b *CaptureBackend) OpenCamera(deviceID string, want ptypes.VideoFormat) (ptypes.VideoCapture, error) {
	link, ok := splitDeviceID(deviceID, idPrefixMF)
	if !ok {
		return nil, ptypes.ErrDeviceNotFound
	}
	return openCamera(link, want)
}

// OpenAudioInput opens a WASAPI capture (or loopback) stream.
func (b *CaptureBackend) OpenAudioInput(c ptypes.AudioCaptureConfig) (ptypes.AudioCapture, error) {
	c, err := ptypes.NormalizeAudioCaptureConfig(c)
	if err != nil {
		return nil, err
	}
	if _, ok := splitDeviceID(c.DeviceID, idPrefixWASAPI); !ok {
		return nil, ptypes.ErrDeviceNotFound
	}
	return openWASAPICapture(c)
}

// ScreenCapture returns the monitor and window capturer (w is not needed:
// windows of this process are never listed).
func (b *CaptureBackend) ScreenCapture(w ptypes.Window) (ptypes.ScreenCapturer, error) {
	return screenCapturer{}, nil
}
