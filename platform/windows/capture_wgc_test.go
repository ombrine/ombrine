package windows

import (
	"encoding/binary"
	"testing"
)

// Method order of the WinRT interfaces the WGC backend calls, from the
// Windows SDK IDL (windows.graphics.capture.idl, windows.foundation.idl,
// windows.graphics.directx.direct3d11.interop.idl): a wrong slot would
// call the wrong function, so the constants are checked against it.
var wgcMethods = map[string][]string{
	"IGraphicsCaptureItemInterop":         {"QueryInterface", "AddRef", "Release", "CreateForWindow", "CreateForMonitor"},
	"IGraphicsCaptureItem":                append(inspectable(), "get_DisplayName", "get_Size", "add_Closed", "remove_Closed"),
	"IGraphicsCaptureSessionStatics":      append(inspectable(), "IsSupported"),
	"IGraphicsCaptureSession":             append(inspectable(), "StartCapture"),
	"IGraphicsCaptureSession2":            append(inspectable(), "get_IsCursorCaptureEnabled", "put_IsCursorCaptureEnabled"),
	"IGraphicsCaptureSession3":            append(inspectable(), "get_IsBorderRequired", "put_IsBorderRequired"),
	"IDirect3D11CaptureFramePoolStatics2": append(inspectable(), "CreateFreeThreaded"),
	"IDirect3D11CaptureFramePool": append(inspectable(), "Recreate", "TryGetNextFrame", "add_FrameArrived",
		"remove_FrameArrived", "CreateCaptureSession", "get_DispatcherQueue"),
	"IDirect3D11CaptureFrame":      append(inspectable(), "get_Surface", "get_SystemRelativeTime", "get_ContentSize"),
	"IDirect3DDxgiInterfaceAccess": {"QueryInterface", "AddRef", "Release", "GetInterface"},
	"IClosable":                    append(inspectable(), "Close"),
}

func inspectable() []string {
	return []string{"QueryInterface", "AddRef", "Release", "GetIids", "GetRuntimeClassName", "GetTrustLevel"}
}

func TestWGCVtableSlots(t *testing.T) {
	for _, c := range []struct {
		iface, method string
		slot          int
	}{
		{"IGraphicsCaptureItemInterop", "CreateForWindow", vtItemInteropCreateForWindow},
		{"IGraphicsCaptureItemInterop", "CreateForMonitor", vtItemInteropCreateForMonitor},
		{"IGraphicsCaptureItem", "get_Size", vtItemGetSize},
		{"IGraphicsCaptureSessionStatics", "IsSupported", vtSessionStaticsIsSupported},
		{"IGraphicsCaptureSession", "StartCapture", vtSessionStartCapture},
		{"IGraphicsCaptureSession2", "put_IsCursorCaptureEnabled", vtSession2PutCursorCapture},
		{"IGraphicsCaptureSession3", "put_IsBorderRequired", vtSession3PutBorderRequire},
		{"IDirect3D11CaptureFramePoolStatics2", "CreateFreeThreaded", vtPoolStaticsCreateFreeThreaded},
		{"IDirect3D11CaptureFramePool", "Recreate", vtPoolRecreate},
		{"IDirect3D11CaptureFramePool", "TryGetNextFrame", vtPoolTryGetNextFrame},
		{"IDirect3D11CaptureFramePool", "CreateCaptureSession", vtPoolCreateCaptureSession},
		{"IDirect3D11CaptureFrame", "get_Surface", vtFrameGetSurface},
		{"IDirect3D11CaptureFrame", "get_ContentSize", vtFrameGetContentSize},
		{"IDirect3DDxgiInterfaceAccess", "GetInterface", vtDxgiAccessGetInterface},
		{"IClosable", "Close", vtClosableClose},
	} {
		idx := -1
		for i, m := range wgcMethods[c.iface] {
			if m == c.method {
				idx = i
			}
		}
		if idx != c.slot {
			t.Errorf("%s::%s: slot %d, IDL order says %d", c.iface, c.method, c.slot, idx)
		}
	}
}

func TestWGCGUIDs(t *testing.T) {
	for _, c := range []struct {
		g    capGUID
		want string
	}{
		{iidIGraphicsCaptureItemInterop, "{3628E81B-3CAC-4C60-B7F4-23CE0E0C3356}"},
		{iidIGraphicsCaptureItem, "{79C3F95B-31F7-4EC2-A464-632EF5D30760}"},
		{iidIGraphicsCaptureSession, "{814E42A9-F70F-4AD7-939B-FDDCC6EB880D}"},
		{iidIGraphicsCaptureSession2, "{2C39AE40-7D2E-5044-804E-8B6799D4CF9E}"},
		{iidIGraphicsCaptureSession3, "{F2CDD966-22AE-5EA1-9596-3A289344C3BE}"},
		{iidIGraphicsCaptureSessionStatic, "{2224A540-5974-49AA-B232-0882536F4CB5}"},
		{iidIFramePoolStatics2, "{589B103F-6BBC-5DF5-A991-02E28B3B66D5}"},
		{iidIDirect3D11CaptureFramePool, "{24EB6D22-1975-422E-82E7-780DBD8DDF24}"},
		{iidIDirect3D11CaptureFrame, "{FA50C623-38DA-4B32-ACF3-FA9734AD800E}"},
		{iidIDirect3DDxgiInterfaceAccess, "{A9B3D012-3DF2-4EE3-B8D1-8695F457D3C1}"},
		{iidIDirect3DDevice, "{A37624AB-8D5F-4650-9D3E-9EAE3D9BC670}"},
		{iidIClosable, "{30D5A829-7FA4-4026-83BB-D75BAE4EA99E}"},
		{iidIDXGIDevice, "{54EC77FA-1377-44E6-8C32-88FD5F44C84C}"},
	} {
		if s := c.g.String(); s != c.want {
			t.Errorf("GUID %s, want %s", s, c.want)
		}
	}
}

// SizeInt32 by value: the 8 bytes in memory order (Width, then Height),
// which is what one register (x64/arm64) or two stack slots (386) carry.
func TestSizeInt32Arg(t *testing.T) {
	v := sizeInt32Arg(1920, 1080)
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(v))
	if w, h := int32(binary.LittleEndian.Uint32(b[:])), int32(binary.LittleEndian.Uint32(b[4:])); w != 1920 || h != 1080 {
		t.Fatalf("SizeInt32 = %dx%d", w, h)
	}
}
