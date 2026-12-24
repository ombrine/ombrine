package windows

// Windows.Graphics.Capture interface ids, vtable slots and constants
// (portable so the tests check them on every OS). Sources: the Windows
// SDK IDL windows.graphics.capture.idl, windows.graphics.directx.direct3d11
// .interop.idl, windows.foundation.idl. WinRT interfaces derive from
// IInspectable (QueryInterface, AddRef, Release, GetIids,
// GetRuntimeClassName, GetTrustLevel): their own methods start at slot 6.

import "time"

var (
	iidIGraphicsCaptureItemInterop   = mkCapGUID(0x3628E81B, 0x3CAC, 0x4C60, 0xB7, 0xF4, 0x23, 0xCE, 0x0E, 0x0C, 0x33, 0x56)
	iidIGraphicsCaptureItem          = mkCapGUID(0x79C3F95B, 0x31F7, 0x4EC2, 0xA4, 0x64, 0x63, 0x2E, 0xF5, 0xD3, 0x07, 0x60)
	iidIGraphicsCaptureSession       = mkCapGUID(0x814E42A9, 0xF70F, 0x4AD7, 0x93, 0x9B, 0xFD, 0xDC, 0xC6, 0xEB, 0x88, 0x0D)
	iidIGraphicsCaptureSession2      = mkCapGUID(0x2C39AE40, 0x7D2E, 0x5044, 0x80, 0x4E, 0x8B, 0x67, 0x99, 0xD4, 0xCF, 0x9E)
	iidIGraphicsCaptureSession3      = mkCapGUID(0xF2CDD966, 0x22AE, 0x5EA1, 0x95, 0x96, 0x3A, 0x28, 0x93, 0x44, 0xC3, 0xBE)
	iidIGraphicsCaptureSessionStatic = mkCapGUID(0x2224A540, 0x5974, 0x49AA, 0xB2, 0x32, 0x08, 0x82, 0x53, 0x6F, 0x4C, 0xB5)
	iidIFramePoolStatics2            = mkCapGUID(0x589B103F, 0x6BBC, 0x5DF5, 0xA9, 0x91, 0x02, 0xE2, 0x8B, 0x3B, 0x66, 0xD5)
	iidIDirect3D11CaptureFramePool   = mkCapGUID(0x24EB6D22, 0x1975, 0x422E, 0x82, 0xE7, 0x78, 0x0D, 0xBD, 0x8D, 0xDF, 0x24)
	iidIDirect3D11CaptureFrame       = mkCapGUID(0xFA50C623, 0x38DA, 0x4B32, 0xAC, 0xF3, 0xFA, 0x97, 0x34, 0xAD, 0x80, 0x0E)
	iidIDirect3DDxgiInterfaceAccess  = mkCapGUID(0xA9B3D012, 0x3DF2, 0x4EE3, 0xB8, 0xD1, 0x86, 0x95, 0xF4, 0x57, 0xD3, 0xC1)
	iidIDirect3DDevice               = mkCapGUID(0xA37624AB, 0x8D5F, 0x4650, 0x9D, 0x3E, 0x9E, 0xAE, 0x3D, 0x9B, 0xC6, 0x70)
	iidIClosable                     = mkCapGUID(0x30D5A829, 0x7FA4, 0x4026, 0x83, 0xBB, 0xD7, 0x5B, 0xAE, 0x4E, 0xA9, 0x9E)
	iidIDXGIDevice                   = mkCapGUID(0x54EC77FA, 0x1377, 0x44E6, 0x8C, 0x32, 0x88, 0xFD, 0x5F, 0x44, 0xC8, 0x4C)
)

const (
	wgcClassItem      = "Windows.Graphics.Capture.GraphicsCaptureItem"
	wgcClassSession   = "Windows.Graphics.Capture.GraphicsCaptureSession"
	wgcClassFramePool = "Windows.Graphics.Capture.Direct3D11CaptureFramePool"

	// IGraphicsCaptureItemInterop (IUnknown)
	vtItemInteropCreateForWindow  = 3
	vtItemInteropCreateForMonitor = 4
	// IGraphicsCaptureItem
	vtItemGetSize = 7
	// IGraphicsCaptureSessionStatics
	vtSessionStaticsIsSupported = 6
	// IGraphicsCaptureSession
	vtSessionStartCapture = 6
	// IGraphicsCaptureSession2 / 3
	vtSession2PutCursorCapture = 7
	vtSession3PutBorderRequire = 7
	// IDirect3D11CaptureFramePoolStatics2
	vtPoolStaticsCreateFreeThreaded = 6
	// IDirect3D11CaptureFramePool
	vtPoolRecreate             = 6
	vtPoolTryGetNextFrame      = 7
	vtPoolCreateCaptureSession = 10
	// IDirect3D11CaptureFrame
	vtFrameGetSurface     = 6
	vtFrameGetContentSize = 8
	// IDirect3DDxgiInterfaceAccess (IUnknown)
	vtDxgiAccessGetInterface = 3
	// IClosable
	vtClosableClose = 6

	d3dDriverTypeHardware = 1
	pixelFormatB8G8R8A8   = 87 // DirectXPixelFormat.B8G8R8A8UIntNormalized
	wgcPoolBuffers        = 2
	wgcFirstFrameTimeout  = 3 * time.Second
)

// sizeInt32Arg packs a Windows.Graphics.SizeInt32 {Width, Height} passed
// by value: one 8-byte register (x64, arm64) or two stack slots (386),
// width first, as i64args lays it out.
func sizeInt32Arg(w, h int32) int64 { return int64(uint32(w)) | int64(h)<<32 }
