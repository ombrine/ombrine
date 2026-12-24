//go:build windows

package windows

// Windows.Graphics.Capture (WGC) monitor capture, Chromium's default on
// Windows 10 1903+: it reads the DWM composition, so it works where
// desktop duplication only returns black (indirect display drivers,
// GPU-PV virtual machines, some hybrid-GPU laptops).
//
// WinRT through plain COM vtables (no cgo, no generated projections):
// RoGetActivationFactory (combase.dll) gives the activation factories;
// IGraphicsCaptureItemInterop::CreateForMonitor makes the capture item;
// a hardware D3D11 device wrapped by CreateDirect3D11DeviceFromDXGIDevice
// backs a free-threaded Direct3D11CaptureFramePool, so frames are polled
// with TryGetNextFrame on the capture thread (no dispatcher queue, no
// event delegates to implement). Each frame's surface gives its
// ID3D11Texture2D (IDirect3DDxgiInterfaceAccess), copied into a staging
// texture and mapped like the duplication path. The capture border is
// switched off where Windows allows it (IGraphicsCaptureSession3) and the
// pointer is drawn by WGC itself (IGraphicsCaptureSession2).

import (
	"errors"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"browser/platform/internal/ptypes"
)

var (
	wgcCombase = syscall.NewLazyDLL("combase.dll")

	wgcProcRoGetActivationFactory  = wgcCombase.NewProc("RoGetActivationFactory")
	wgcProcWindowsCreateString     = wgcCombase.NewProc("WindowsCreateString")
	wgcProcWindowsDeleteString     = wgcCombase.NewProc("WindowsDeleteString")
	wgcProcCreateD3DDeviceFromDXGI = capD3D11.NewProc("CreateDirect3D11DeviceFromDXGIDevice")

	// errNoWGC: Windows.Graphics.Capture cannot be used (the caller falls
	// back to desktop duplication).
	errNoWGC = errors.New("capture: Windows.Graphics.Capture unavailable")

	// captureDisableWGC makes monitor captures skip WGC (tests).
	captureDisableWGC bool
)

// sizeInt32 is Windows.Graphics.SizeInt32.
type sizeInt32 struct{ W, H int32 }

func wgcErr(op string, hr uintptr) error {
	return errors.Join(errNoWGC, &capHRError{op, uint32(hr)})
}

// wgcFactory returns the activation factory interface iid of a runtime
// class (the caller releases it).
func wgcFactory(class string, iid *capGUID) (uintptr, error) {
	name, err := syscall.UTF16FromString(class)
	if err != nil {
		return 0, errNoWGC
	}
	var hs uintptr
	if hr, _, _ := wgcProcWindowsCreateString.Call(uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)-1), uintptr(unsafe.Pointer(&hs))); failed(hr) {
		return 0, wgcErr("WindowsCreateString", hr)
	}
	defer wgcProcWindowsDeleteString.Call(hs)
	var f uintptr
	hr, _, _ := wgcProcRoGetActivationFactory.Call(hs, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&f)))
	if failed(hr) || f == 0 {
		return 0, wgcErr("RoGetActivationFactory("+class+")", hr)
	}
	return f, nil
}

// wgcAvailable reports whether the WinRT entry points exist and
// GraphicsCaptureSession.IsSupported says yes.
func wgcAvailable() error {
	for _, p := range []*syscall.LazyProc{wgcProcRoGetActivationFactory, wgcProcWindowsCreateString,
		wgcProcWindowsDeleteString, wgcProcCreateD3DDeviceFromDXGI, capProcD3D11CreateDevice} {
		if p.Find() != nil {
			return errors.Join(errNoWGC, errors.New("capture: "+p.Name+" missing"))
		}
	}
	st, err := wgcFactory(wgcClassSession, &iidIGraphicsCaptureSessionStatic)
	if err != nil {
		return err
	}
	defer comRelease(&st)
	var ok uint8
	if hr := comCall(st, vtSessionStaticsIsSupported, uintptr(unsafe.Pointer(&ok))); failed(hr) {
		return wgcErr("GraphicsCaptureSession.IsSupported", hr)
	}
	if ok == 0 {
		return errors.Join(errNoWGC, errors.New("capture: GraphicsCaptureSession.IsSupported is false"))
	}
	return nil
}

// wgcCap is one running WGC capture.
type wgcCap struct {
	device, ctx, winrtDev, item, pool, session, staging uintptr
	poolSize                                            sizeInt32
	stW, stH                                            int // staging texture size
	cw, ch                                              int // content size of the last frame
	traced                                              int
}

// newWGCMonitor starts capturing the monitor hmon.
func newWGCMonitor(hmon uintptr, cursor bool) (*wgcCap, error) {
	if hmon == 0 {
		return nil, errNoWGC
	}
	if err := wgcAvailable(); err != nil {
		return nil, err
	}
	w := &wgcCap{}
	if err := w.init(hmon, cursor); err != nil {
		w.free()
		return nil, err
	}
	return w, nil
}

func (w *wgcCap) init(hmon uintptr, cursor bool) error {
	interop, err := wgcFactory(wgcClassItem, &iidIGraphicsCaptureItemInterop)
	if err != nil {
		return err
	}
	hr := comCall(interop, vtItemInteropCreateForMonitor, hmon, uintptr(unsafe.Pointer(&iidIGraphicsCaptureItem)), uintptr(unsafe.Pointer(&w.item)))
	comRelease(&interop)
	if failed(hr) || w.item == 0 {
		w.item = 0
		return wgcErr("IGraphicsCaptureItemInterop::CreateForMonitor", hr)
	}
	var sz sizeInt32
	if hr := comCall(w.item, vtItemGetSize, uintptr(unsafe.Pointer(&sz))); failed(hr) {
		return wgcErr("GraphicsCaptureItem.Size", hr)
	}
	if sz.W <= 0 || sz.H <= 0 || sz.W > ptypes.MaxVideoDimension || sz.H > ptypes.MaxVideoDimension {
		return errors.Join(errNoWGC, ptypes.ErrCaptureFormat)
	}
	var level uint32
	if hr, _, _ := capProcD3D11CreateDevice.Call(0, d3dDriverTypeHardware, 0, d3dCreateBGRASupport, 0, 0, d3dSDKVersion,
		uintptr(unsafe.Pointer(&w.device)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&w.ctx))); failed(hr) || w.device == 0 || w.ctx == 0 {
		return wgcErr("D3D11CreateDevice", hr)
	}
	var dxgiDev, insp uintptr
	if hr := comCall(w.device, vtQueryInterface, uintptr(unsafe.Pointer(&iidIDXGIDevice)), uintptr(unsafe.Pointer(&dxgiDev))); failed(hr) || dxgiDev == 0 {
		return wgcErr("ID3D11Device::QueryInterface(IDXGIDevice)", hr)
	}
	hr, _, _ = wgcProcCreateD3DDeviceFromDXGI.Call(dxgiDev, uintptr(unsafe.Pointer(&insp)))
	comRelease(&dxgiDev)
	if failed(hr) || insp == 0 {
		return wgcErr("CreateDirect3D11DeviceFromDXGIDevice", hr)
	}
	hr = comCall(insp, vtQueryInterface, uintptr(unsafe.Pointer(&iidIDirect3DDevice)), uintptr(unsafe.Pointer(&w.winrtDev)))
	comRelease(&insp)
	if failed(hr) || w.winrtDev == 0 {
		w.winrtDev = 0
		return wgcErr("QueryInterface(IDirect3DDevice)", hr)
	}
	statics, err := wgcFactory(wgcClassFramePool, &iidIFramePoolStatics2)
	if err != nil {
		return err
	}
	// Packed arguments hide &w.pool in an integer: pin w for the call.
	var pin runtime.Pinner
	pin.Pin(&w.pool)
	args := []uintptr{w.winrtDev, pixelFormatB8G8R8A8, wgcPoolBuffers}
	args = i64args(args, sizeInt32Arg(sz.W, sz.H))
	args = append(args, uintptr(unsafe.Pointer(&w.pool)))
	hr = comCall(statics, vtPoolStaticsCreateFreeThreaded, args...)
	pin.Unpin()
	comRelease(&statics)
	if failed(hr) || w.pool == 0 {
		w.pool = 0
		return wgcErr("Direct3D11CaptureFramePool.CreateFreeThreaded", hr)
	}
	w.poolSize = sz
	if hr := comCall(w.pool, vtPoolCreateCaptureSession, w.item, uintptr(unsafe.Pointer(&w.session))); failed(hr) || w.session == 0 {
		w.session = 0
		return wgcErr("Direct3D11CaptureFramePool.CreateCaptureSession", hr)
	}
	var s2, s3 uintptr
	if hr := comCall(w.session, vtQueryInterface, uintptr(unsafe.Pointer(&iidIGraphicsCaptureSession2)), uintptr(unsafe.Pointer(&s2))); !failed(hr) && s2 != 0 {
		on := uintptr(0)
		if cursor {
			on = 1
		}
		hr := comCall(s2, vtSession2PutCursorCapture, on)
		capDebugf("WGC IsCursorCaptureEnabled=%d: hr %#x", on, uint32(hr))
		comRelease(&s2)
	}
	if hr := comCall(w.session, vtQueryInterface, uintptr(unsafe.Pointer(&iidIGraphicsCaptureSession3)), uintptr(unsafe.Pointer(&s3))); !failed(hr) && s3 != 0 {
		// fails (and the yellow border stays) where Windows does not
		// let unpackaged applications capture borderless
		hr := comCall(s3, vtSession3PutBorderRequire, 0)
		capDebugf("WGC IsBorderRequired=false: hr %#x", uint32(hr))
		comRelease(&s3)
	}
	if hr := comCall(w.session, vtSessionStartCapture); failed(hr) {
		return wgcErr("GraphicsCaptureSession.StartCapture", hr)
	}
	return nil
}

// closeWinRT calls IClosable::Close on obj, if it implements it.
func closeWinRT(obj uintptr) {
	if obj == 0 {
		return
	}
	var cl uintptr
	if hr := comCall(obj, vtQueryInterface, uintptr(unsafe.Pointer(&iidIClosable)), uintptr(unsafe.Pointer(&cl))); !failed(hr) && cl != 0 {
		comCall(cl, vtClosableClose)
		comRelease(&cl)
	}
}

func (w *wgcCap) free() {
	closeWinRT(w.session)
	comRelease(&w.session)
	closeWinRT(w.pool)
	comRelease(&w.pool)
	comRelease(&w.item)
	comRelease(&w.winrtDev)
	comRelease(&w.staging)
	comRelease(&w.ctx)
	comRelease(&w.device)
}

// acquire takes the newest frame from the pool (dropping older ones) and
// copies it into the staging texture; fresh is false when no new frame
// arrived since the last call.
func (w *wgcCap) acquire() (fresh bool, err error) {
	var frame uintptr
	for i := 0; i < wgcPoolBuffers+2; i++ {
		var f uintptr
		if hr := comCall(w.pool, vtPoolTryGetNextFrame, uintptr(unsafe.Pointer(&f))); failed(hr) {
			if frame != 0 {
				closeWinRT(frame)
				comRelease(&frame)
			}
			return false, wgcErr("Direct3D11CaptureFramePool.TryGetNextFrame", hr)
		}
		if f == 0 {
			break
		}
		if frame != 0 {
			closeWinRT(frame)
			comRelease(&frame)
		}
		frame = f
	}
	if frame == 0 {
		return false, nil
	}
	defer func() {
		closeWinRT(frame)
		comRelease(&frame)
	}()
	var cs sizeInt32
	if hr := comCall(frame, vtFrameGetContentSize, uintptr(unsafe.Pointer(&cs))); failed(hr) {
		return false, wgcErr("Direct3D11CaptureFrame.ContentSize", hr)
	}
	var surf, access, tex uintptr
	if hr := comCall(frame, vtFrameGetSurface, uintptr(unsafe.Pointer(&surf))); failed(hr) || surf == 0 {
		return false, wgcErr("Direct3D11CaptureFrame.Surface", hr)
	}
	defer comRelease(&surf)
	if hr := comCall(surf, vtQueryInterface, uintptr(unsafe.Pointer(&iidIDirect3DDxgiInterfaceAccess)), uintptr(unsafe.Pointer(&access))); failed(hr) || access == 0 {
		return false, wgcErr("QueryInterface(IDirect3DDxgiInterfaceAccess)", hr)
	}
	defer comRelease(&access)
	if hr := comCall(access, vtDxgiAccessGetInterface, uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(unsafe.Pointer(&tex))); failed(hr) || tex == 0 {
		return false, wgcErr("IDirect3DDxgiInterfaceAccess::GetInterface(ID3D11Texture2D)", hr)
	}
	defer comRelease(&tex)
	var td d3dTexture2DDesc
	comCall(tex, vtD3DTexture2DGetDesc, uintptr(unsafe.Pointer(&td)))
	if w.traced < 3 {
		w.traced++
		capDebugf("WGC frame: content %dx%d texture %+v", cs.W, cs.H, td)
	}
	if td.Format != dxgiFormatBGRA && td.Format != dxgiFormatBGRASRGB {
		return false, errors.Join(errNoWGC, ptypes.ErrCaptureFormat)
	}
	tw, th := int(td.Width), int(td.Height)
	if tw <= 0 || th <= 0 || tw > ptypes.MaxVideoDimension || th > ptypes.MaxVideoDimension {
		return false, errors.Join(errNoWGC, ptypes.ErrCaptureFormat)
	}
	if w.staging == 0 || w.stW != tw || w.stH != th {
		comRelease(&w.staging)
		sd := d3dTexture2DDesc{Width: td.Width, Height: td.Height, MipLevels: 1, ArraySize: 1, Format: td.Format,
			SampleCount: 1, Usage: d3dUsageStaging, CPUAccessFlags: d3dCPUAccessRead}
		if hr := comCall(w.device, vtD3DDeviceCreateTexture2D, uintptr(unsafe.Pointer(&sd)), 0, uintptr(unsafe.Pointer(&w.staging))); failed(hr) || w.staging == 0 {
			w.staging = 0
			return false, wgcErr("ID3D11Device::CreateTexture2D(staging)", hr)
		}
		w.stW, w.stH = tw, th
	}
	comCall(w.ctx, vtD3DContextCopyResource, w.staging, tex)
	w.cw, w.ch = tw, th
	if cs.W > 0 && cs.H > 0 {
		w.cw, w.ch = min(int(cs.W), tw), min(int(cs.H), th)
	}
	// the monitor changed resolution: later frames come at the new size
	if cs.W > 0 && cs.H > 0 && cs.W <= ptypes.MaxVideoDimension && cs.H <= ptypes.MaxVideoDimension && cs != w.poolSize {
		args := []uintptr{w.winrtDev, pixelFormatB8G8R8A8, wgcPoolBuffers}
		args = i64args(args, sizeInt32Arg(cs.W, cs.H))
		if hr := comCall(w.pool, vtPoolRecreate, args...); failed(hr) {
			return false, wgcErr("Direct3D11CaptureFramePool.Recreate", hr)
		}
		capDebugf("WGC frame pool recreated at %dx%d", cs.W, cs.H)
		w.poolSize = cs
	}
	return true, nil
}

// mapFrame maps the staging texture and calls fn with the content area.
func (w *wgcCap) mapFrame(fn func(pix []byte, stride, width, height int)) bool {
	if w.staging == 0 || w.cw <= 0 || w.ch <= 0 {
		return false
	}
	var m d3dMapped
	if hr := comCall(w.ctx, vtD3DContextMap, w.staging, 0, d3dMapRead, 0, uintptr(unsafe.Pointer(&m))); failed(hr) || m.Data == 0 {
		capDebugf("WGC Map(staging): hr %#x", uint32(hr))
		return false
	}
	defer comCall(w.ctx, vtD3DContextUnmap, w.staging, 0)
	stride := int(m.RowPitch)
	if stride < w.stW*4 || stride > maxFramePitch {
		capDebugf("WGC Map(staging): bad row pitch %d", stride)
		return false
	}
	fn(unsafe.Slice((*byte)(ptrFromUintptr(m.Data)), stride*(w.stH-1)+w.stW*4), stride, w.cw, w.ch)
	return true
}

// runWGC captures a monitor through Windows.Graphics.Capture; errors
// wrap errNoWGC or errBlankCapture when the next path should take over.
func (c *screenCap) runWGC(deliver func(*ptypes.RawFrame)) error {
	if captureDisableWGC {
		return errors.Join(errNoWGC, errors.New("capture: WGC disabled"))
	}
	w, err := newWGCMonitor(c.mon.hmon, c.cursor)
	if err != nil {
		return err
	}
	defer w.free()
	interval := time.Duration(float64(time.Second) / c.fps)
	var last time.Time
	var probe blankProbe
	f := &ptypes.RawFrame{}
	started := time.Now()
	delivered := false
	for !c.isClosed() {
		if !delivered && time.Since(started) > wgcFirstFrameTimeout {
			return errors.Join(errNoWGC, errors.New("capture: Windows.Graphics.Capture delivered no frame"))
		}
		fresh, err := w.acquire()
		if err != nil {
			return err
		}
		now := time.Now()
		if w.staging == 0 || (!fresh && now.Sub(last) < screenRepeatInterval) {
			if !c.wait(now.Add(interval)) {
				return nil
			}
			continue
		}
		var blankErr error
		w.mapFrame(func(pix []byte, stride, width, height int) {
			if probe.probing() {
				ok, err := c.passBlank(&probe, pix, stride, width, height)
				if err != nil || !ok {
					blankErr = err
					return
				}
			}
			*f = ptypes.RawFrame{Format: ptypes.VideoFormat{Width: width, Height: height, FPS: c.fps, Pix: ptypes.PixBGRA}, Captured: now}
			f.Planes[0], f.Strides[0] = pix, stride
			c.emit(deliver, f)
			delivered = true
		})
		if blankErr != nil {
			return blankErr
		}
		last = now
		if !c.wait(now.Add(interval)) {
			return nil
		}
	}
	return nil
}
