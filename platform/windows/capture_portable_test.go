package windows

import (
	"encoding/binary"
	"errors"
	"image"
	"math"
	"testing"
	"time"
	"unsafe"

	"browser/platform/internal/ptypes"
)

// Method order of the COM interfaces we call, from the Windows SDK headers
// (mmdeviceapi.h, audioclient.h, propsys.h, mfobjects.h, mfidl.h,
// mfreadwrite.h, dxgi.h, dxgi1_2.h, d3d11.h, audioclientactivationparams.h).
var comMethods = map[string][]string{
	"IUnknown": {"QueryInterface", "AddRef", "Release"},
	"IMMDeviceEnumerator": {"QueryInterface", "AddRef", "Release", "EnumAudioEndpoints", "GetDefaultAudioEndpoint",
		"GetDevice", "RegisterEndpointNotificationCallback", "UnregisterEndpointNotificationCallback"},
	"IMMDeviceCollection": {"QueryInterface", "AddRef", "Release", "GetCount", "Item"},
	"IMMDevice":           {"QueryInterface", "AddRef", "Release", "Activate", "OpenPropertyStore", "GetId", "GetState"},
	"IMMEndpoint":         {"QueryInterface", "AddRef", "Release", "GetDataFlow"},
	"IPropertyStore":      {"QueryInterface", "AddRef", "Release", "GetCount", "GetAt", "GetValue", "SetValue", "Commit"},
	"IAudioClient2": {"QueryInterface", "AddRef", "Release", "Initialize", "GetBufferSize", "GetStreamLatency",
		"GetCurrentPadding", "IsFormatSupported", "GetMixFormat", "GetDevicePeriod", "Start", "Stop", "Reset",
		"SetEventHandle", "GetService", "IsOffloadCapable", "SetClientProperties", "GetBufferSizeLimits"},
	"IAudioCaptureClient": {"QueryInterface", "AddRef", "Release", "GetBuffer", "ReleaseBuffer", "GetNextPacketSize"},
	"IAudioEffectsManager": {"QueryInterface", "AddRef", "Release", "RegisterAudioEffectsChangedNotificationCallback",
		"UnregisterAudioEffectsChangedNotificationCallback", "GetAudioEffects", "SetAudioEffectState"},
	"IMFSample": {"QueryInterface", "AddRef", "Release",
		"GetItem", "GetItemType", "CompareItem", "Compare", "GetUINT32", "GetUINT64", "GetDouble", "GetGUID",
		"GetStringLength", "GetString", "GetAllocatedString", "GetBlobSize", "GetBlob", "GetAllocatedBlob",
		"GetUnknown", "SetItem", "DeleteItem", "DeleteAllItems", "SetUINT32", "SetUINT64", "SetDouble", "SetGUID",
		"SetString", "SetBlob", "SetUnknown", "LockStore", "UnlockStore", "GetCount", "GetItemByIndex", "CopyAllItems",
		"GetSampleFlags", "SetSampleFlags", "GetSampleTime", "SetSampleTime", "GetSampleDuration",
		"SetSampleDuration", "GetBufferCount", "GetBufferByIndex", "ConvertToContiguousBuffer", "AddBuffer",
		"RemoveBufferByIndex", "RemoveAllBuffers", "GetTotalLength", "CopyToBuffer"},
	"IMFActivate": {"QueryInterface", "AddRef", "Release",
		"GetItem", "GetItemType", "CompareItem", "Compare", "GetUINT32", "GetUINT64", "GetDouble", "GetGUID",
		"GetStringLength", "GetString", "GetAllocatedString", "GetBlobSize", "GetBlob", "GetAllocatedBlob",
		"GetUnknown", "SetItem", "DeleteItem", "DeleteAllItems", "SetUINT32", "SetUINT64", "SetDouble", "SetGUID",
		"SetString", "SetBlob", "SetUnknown", "LockStore", "UnlockStore", "GetCount", "GetItemByIndex", "CopyAllItems",
		"ActivateObject", "ShutdownObject", "DetachObject"},
	"IMFMediaSource": {"QueryInterface", "AddRef", "Release", "GetEvent", "BeginGetEvent", "EndGetEvent", "QueueEvent",
		"GetCharacteristics", "CreatePresentationDescriptor", "Start", "Stop", "Pause", "Shutdown"},
	"IMFSourceReader": {"QueryInterface", "AddRef", "Release", "GetStreamSelection", "SetStreamSelection",
		"GetNativeMediaType", "GetCurrentMediaType", "SetCurrentMediaType", "SetCurrentPosition", "ReadSample",
		"Flush", "GetServiceForStream", "GetPresentationAttribute"},
	"IMFSourceReaderCallback": {"QueryInterface", "AddRef", "Release", "OnReadSample", "OnFlush", "OnEvent"},
	"IMFMediaBuffer":          {"QueryInterface", "AddRef", "Release", "Lock", "Unlock", "GetCurrentLength", "SetCurrentLength", "GetMaxLength"},
	"IMF2DBuffer2": {"QueryInterface", "AddRef", "Release", "Lock2D", "Unlock2D", "GetScanline0AndPitch",
		"IsContiguousFormat", "GetContiguousLength", "ContiguousCopyTo", "ContiguousCopyFrom", "Lock2DSize", "Copy2DTo"},
	"IDXGIFactory1": {"QueryInterface", "AddRef", "Release", "SetPrivateData", "SetPrivateDataInterface",
		"GetPrivateData", "GetParent", "EnumAdapters", "MakeWindowAssociation", "GetWindowAssociation",
		"CreateSwapChain", "CreateSoftwareAdapter", "EnumAdapters1", "IsCurrent"},
	"IDXGIAdapter1": {"QueryInterface", "AddRef", "Release", "SetPrivateData", "SetPrivateDataInterface",
		"GetPrivateData", "GetParent", "EnumOutputs", "GetDesc", "CheckInterfaceSupport", "GetDesc1"},
	"IDXGIOutput1": {"QueryInterface", "AddRef", "Release", "SetPrivateData", "SetPrivateDataInterface",
		"GetPrivateData", "GetParent", "GetDesc", "GetDisplayModeList", "FindClosestMatchingMode", "WaitForVBlank",
		"TakeOwnership", "ReleaseOwnership", "GetGammaControlCapabilities", "SetGammaControl", "GetGammaControl",
		"SetDisplaySurface", "GetDisplaySurfaceData", "GetFrameStatistics", "GetDisplayModeList1",
		"FindClosestMatchingMode1", "GetDisplaySurfaceData1", "DuplicateOutput"},
	"IDXGIOutput5": {"QueryInterface", "AddRef", "Release", "SetPrivateData", "SetPrivateDataInterface",
		"GetPrivateData", "GetParent", "GetDesc", "GetDisplayModeList", "FindClosestMatchingMode", "WaitForVBlank",
		"TakeOwnership", "ReleaseOwnership", "GetGammaControlCapabilities", "SetGammaControl", "GetGammaControl",
		"SetDisplaySurface", "GetDisplaySurfaceData", "GetFrameStatistics", "GetDisplayModeList1",
		"FindClosestMatchingMode1", "GetDisplaySurfaceData1", "DuplicateOutput", "SupportsOverlays",
		"CheckOverlaySupport", "CheckOverlayColorSpaceSupport", "DuplicateOutput1"},
	"IDXGIOutputDuplication": {"QueryInterface", "AddRef", "Release", "SetPrivateData", "SetPrivateDataInterface",
		"GetPrivateData", "GetParent", "GetDesc", "AcquireNextFrame", "GetFrameDirtyRects", "GetFrameMoveRects",
		"GetFramePointerShape", "MapDesktopSurface", "UnMapDesktopSurface", "ReleaseFrame"},
	"ID3D11Device": {"QueryInterface", "AddRef", "Release", "CreateBuffer", "CreateTexture1D", "CreateTexture2D",
		"CreateTexture3D", "CreateShaderResourceView", "CreateUnorderedAccessView", "CreateRenderTargetView",
		"CreateDepthStencilView", "CreateInputLayout", "CreateVertexShader", "CreateGeometryShader",
		"CreateGeometryShaderWithStreamOutput", "CreatePixelShader", "CreateHullShader", "CreateDomainShader",
		"CreateComputeShader", "CreateClassLinkage", "CreateBlendState", "CreateDepthStencilState",
		"CreateRasterizerState", "CreateSamplerState", "CreateQuery", "CreatePredicate", "CreateCounter",
		"CreateDeferredContext", "OpenSharedResource", "CheckFormatSupport", "CheckMultisampleQualityLevels",
		"CheckCounterInfo", "CheckCounter", "CheckFeatureSupport", "GetPrivateData", "SetPrivateData",
		"SetPrivateDataInterface", "GetFeatureLevel", "GetCreationFlags", "GetDeviceRemovedReason",
		"GetImmediateContext", "SetExceptionMode", "GetExceptionMode"},
	"ID3D11DeviceContext": {"QueryInterface", "AddRef", "Release", "GetDevice", "GetPrivateData", "SetPrivateData",
		"SetPrivateDataInterface", "VSSetConstantBuffers", "PSSetShaderResources", "PSSetShader", "PSSetSamplers",
		"VSSetShader", "DrawIndexed", "Draw", "Map", "Unmap", "PSSetConstantBuffers", "IASetInputLayout",
		"IASetVertexBuffers", "IASetIndexBuffer", "DrawIndexedInstanced", "DrawInstanced", "GSSetConstantBuffers",
		"GSSetShader", "IASetPrimitiveTopology", "VSSetShaderResources", "VSSetSamplers", "Begin", "End", "GetData",
		"SetPredication", "GSSetShaderResources", "GSSetSamplers", "OMSetRenderTargets",
		"OMSetRenderTargetsAndUnorderedAccessViews", "OMSetBlendState", "OMSetDepthStencilState", "SOSetTargets",
		"DrawAuto", "DrawIndexedInstancedIndirect", "DrawInstancedIndirect", "Dispatch", "DispatchIndirect",
		"RSSetState", "RSSetViewports", "RSSetScissorRects", "CopySubresourceRegion", "CopyResource"},
	"ID3D11Texture2D": {"QueryInterface", "AddRef", "Release", "GetDevice", "GetPrivateData", "SetPrivateData",
		"SetPrivateDataInterface", "GetType", "SetEvictionPriority", "GetEvictionPriority", "GetDesc"},
	"IMMNotificationClient": {"QueryInterface", "AddRef", "Release", "OnDeviceStateChanged", "OnDeviceAdded",
		"OnDeviceRemoved", "OnDefaultDeviceChanged", "OnPropertyValueChanged"},
}

func TestCaptureVtableSlots(t *testing.T) {
	for _, c := range []struct {
		iface, method string
		slot          int
	}{
		{"IUnknown", "QueryInterface", vtQueryInterface}, {"IUnknown", "AddRef", vtAddRef},
		{"IMMDeviceEnumerator", "EnumAudioEndpoints", vtEnumEnumAudioEndpoints},
		{"IMMDeviceEnumerator", "GetDefaultAudioEndpoint", 4}, {"IMMDeviceEnumerator", "GetDevice", vtEnumGetDevice},
		{"IMMDeviceEnumerator", "RegisterEndpointNotificationCallback", 6},
		{"IMMDeviceCollection", "GetCount", vtCollGetCount}, {"IMMDeviceCollection", "Item", vtCollItem},
		{"IMMDevice", "Activate", 3}, {"IMMDevice", "OpenPropertyStore", vtDeviceOpenPropertyStore},
		{"IMMDevice", "GetId", 5}, {"IMMDevice", "GetState", vtDeviceGetState},
		{"IMMEndpoint", "GetDataFlow", 3},
		{"IPropertyStore", "GetValue", vtPropsGetValue},
		{"IAudioClient2", "Initialize", 3}, {"IAudioClient2", "GetMixFormat", vtClientGetMixFormat},
		{"IAudioClient2", "GetService", 14}, {"IAudioClient2", "SetClientProperties", vtClient2SetClientProperies},
		{"IAudioCaptureClient", "GetBuffer", vtCaptureGetBuffer},
		{"IAudioCaptureClient", "ReleaseBuffer", vtCaptureReleaseBuffer},
		{"IAudioCaptureClient", "GetNextPacketSize", vtCaptureGetNextPacketSize},
		{"IAudioEffectsManager", "GetAudioEffects", vtEffectsGetAudioEffects},
		{"IMFSample", "GetUINT32", vtAttrGetUINT32}, {"IMFSample", "GetUINT64", vtAttrGetUINT64},
		{"IMFSample", "GetGUID", vtAttrGetGUID}, {"IMFSample", "GetAllocatedString", vtAttrGetAllocatedString},
		{"IMFSample", "SetUINT32", vtAttrSetUINT32}, {"IMFSample", "SetGUID", vtAttrSetGUID},
		{"IMFSample", "SetString", vtAttrSetString}, {"IMFSample", "SetUnknown", vtAttrSetUnknown},
		{"IMFSample", "GetBufferCount", vtSampleGetBufferCount},
		{"IMFSample", "GetBufferByIndex", vtSampleGetBufferByIndex},
		{"IMFSample", "ConvertToContiguousBuffer", vtSampleConvertContiguous},
		{"IMFActivate", "ActivateObject", vtActivateActivateObject},
		{"IMFActivate", "ShutdownObject", vtActivateShutdownObject},
		{"IMFMediaSource", "Shutdown", vtSourceShutdown},
		{"IMFSourceReader", "SetStreamSelection", vtReaderSetStreamSelection},
		{"IMFSourceReader", "GetNativeMediaType", vtReaderGetNativeMediaType},
		{"IMFSourceReader", "GetCurrentMediaType", vtReaderGetCurrentMediaType},
		{"IMFSourceReader", "SetCurrentMediaType", vtReaderSetCurrentMediaType},
		{"IMFSourceReader", "ReadSample", vtReaderReadSample},
		{"IMFSourceReader", "GetServiceForStream", vtReaderGetServiceForStream},
		{"IMFSourceReaderCallback", "OnReadSample", vtSourceReaderCBOnReadSample},
		{"IMFMediaBuffer", "Lock", vtMediaBufferLock}, {"IMFMediaBuffer", "Unlock", vtMediaBufferUnlock},
		{"IMFMediaBuffer", "GetCurrentLength", vtMediaBufferGetCurrentLen},
		{"IMF2DBuffer2", "Lock2D", vt2DBufferLock2D}, {"IMF2DBuffer2", "Unlock2D", vt2DBufferUnlock2D},
		{"IMF2DBuffer2", "GetContiguousLength", vt2DBufferGetContiguousLen},
		{"IMF2DBuffer2", "Lock2DSize", vt2DBuffer2Lock2DSize},
		{"IDXGIFactory1", "GetParent", vtObjectGetParent}, {"IDXGIFactory1", "EnumAdapters1", vtFactory1EnumAdapters1},
		{"IDXGIAdapter1", "EnumOutputs", vtAdapterEnumOutputs}, {"IDXGIAdapter1", "GetDesc1", vtAdapter1GetDesc1},
		{"IDXGIOutput1", "GetDesc", vtOutputGetDesc}, {"IDXGIOutput1", "DuplicateOutput", vtOutput1DuplicateOutput},
		{"IDXGIOutput5", "DuplicateOutput1", vtOutput5DuplicateOutput1},
		{"IDXGIOutputDuplication", "GetDesc", vtDuplGetDesc},
		{"IDXGIOutputDuplication", "AcquireNextFrame", vtDuplAcquireNextFrame},
		{"IDXGIOutputDuplication", "GetFramePointerShape", vtDuplGetFramePointerShape},
		{"IDXGIOutputDuplication", "ReleaseFrame", vtDuplReleaseFrame},
		{"ID3D11Device", "CreateTexture2D", vtD3DDeviceCreateTexture2D},
		{"ID3D11Device", "GetDeviceRemovedReason", vtD3DDeviceGetRemovedReason},
		{"ID3D11Device", "GetImmediateContext", vtD3DDeviceGetImmediateCtx},
		{"ID3D11DeviceContext", "Map", vtD3DContextMap}, {"ID3D11DeviceContext", "Unmap", vtD3DContextUnmap},
		{"ID3D11DeviceContext", "CopyResource", vtD3DContextCopyResource},
		{"ID3D11Texture2D", "GetDesc", vtD3DTexture2DGetDesc},
		{"IMMNotificationClient", "OnPropertyValueChanged", 7},
	} {
		ms, ok := comMethods[c.iface]
		if !ok {
			t.Fatalf("no method list for %s", c.iface)
		}
		idx := -1
		for i, m := range ms {
			if m == c.method {
				idx = i
			}
		}
		if idx != c.slot {
			t.Errorf("%s::%s: slot %d, header order says %d", c.iface, c.method, c.slot, idx)
		}
	}
}

func TestCaptureGUIDs(t *testing.T) {
	for _, c := range []struct {
		g    capGUID
		want string
	}{
		{mfSubNV12, "{3231564E-0000-0010-8000-00AA00389B71}"},
		{mfSubYUY2, "{32595559-0000-0010-8000-00AA00389B71}"},
		{mfSubMJPG, "{47504A4D-0000-0010-8000-00AA00389B71}"},
		{mfSubRGB32, "{00000016-0000-0010-8000-00AA00389B71}"},
		{mfMediaTypeVideo, "{73646976-0000-0010-8000-00AA00389B71}"},
		{ksSubtypeFloat, "{00000003-0000-0010-8000-00AA00389B71}"},
		{iidIMFSourceReaderCB, "{DEEC8D99-FA1D-4D82-84C2-2C8969944867}"},
		{capIIDUnknown, "{00000000-0000-0000-C000-000000000046}"},
	} {
		if s := c.g.String(); s != c.want {
			t.Errorf("GUID %s, want %s", s, c.want)
		}
	}
	b := make([]byte, 16)
	binary.LittleEndian.PutUint32(b, mfSubNV12.Data1)
	binary.LittleEndian.PutUint16(b[4:], mfSubNV12.Data2)
	binary.LittleEndian.PutUint16(b[6:], mfSubNV12.Data3)
	copy(b[8:], mfSubNV12.Data4[:])
	if g, ok := guidFromBytes(b); !ok || g != mfSubNV12 {
		t.Fatalf("guidFromBytes = %v %v", g, ok)
	}
	if _, ok := guidFromBytes(b[:15]); ok {
		t.Fatal("short GUID accepted")
	}
	if unsafe.Sizeof(capGUID{}) != 16 {
		t.Fatal("capGUID is not 16 bytes")
	}
}

func TestCaptureStructLayouts(t *testing.T) {
	ptr := unsafe.Sizeof(uintptr(0))
	pick := func(b64, b32 uintptr) uintptr {
		if ptr == 8 {
			return b64
		}
		return b32
	}
	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"PROPVARIANT", unsafe.Sizeof(propVariant{}), pick(24, 16)},
		{"PROPVARIANT value offset", unsafe.Offsetof(propVariant{}.v1), 8},
		{"PROPVARIANT blob pointer offset", unsafe.Offsetof(propVariant{}.v2), pick(16, 12)},
		{"PROPERTYKEY", unsafe.Sizeof(propertyKey{}), 20},
		{"MONITORINFOEXW", unsafe.Sizeof(monitorInfoEx{}), 104},
		{"CURSORINFO", unsafe.Sizeof(cursorInfo{}), pick(24, 20)},
		{"ICONINFO", unsafe.Sizeof(capIconInfo{}), pick(32, 20)},
		{"DXGI_OUTPUT_DESC", unsafe.Sizeof(dxgiOutputDesc{}), pick(96, 92)},
		{"DXGI_OUTPUT_DESC.Monitor", unsafe.Offsetof(dxgiOutputDesc{}.Monitor), 88},
		{"DXGI_OUTDUPL_FRAME_INFO", unsafe.Sizeof(dxgiFrameInfo{}), 48},
		{"DXGI_OUTDUPL_FRAME_INFO.PointerShapeBufferSize", unsafe.Offsetof(dxgiFrameInfo{}.PointerShapeBufferLen), 44},
		{"DXGI_OUTDUPL_POINTER_SHAPE_INFO", unsafe.Sizeof(dxgiPointerShapeInfo{}), 24},
		{"D3D11_TEXTURE2D_DESC", unsafe.Sizeof(d3dTexture2DDesc{}), 44},
		{"D3D11_MAPPED_SUBRESOURCE", unsafe.Sizeof(d3dMapped{}), pick(16, 12)},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d bytes, want %d", c.name, c.got, c.want)
		}
	}
}

func waveBlob(tag uint16, ch, rate, bits int, ext bool, sub capGUID, valid int) []byte {
	n := waveFormatExSize
	if ext {
		n = waveFormatExtSize
	}
	b := make([]byte, n)
	le := binary.LittleEndian
	le.PutUint16(b, tag)
	le.PutUint16(b[2:], uint16(ch))
	le.PutUint32(b[4:], uint32(rate))
	le.PutUint32(b[8:], uint32(rate*ch*bits/8))
	le.PutUint16(b[12:], uint16(ch*bits/8))
	le.PutUint16(b[14:], uint16(bits))
	if ext {
		le.PutUint16(b[16:], 22)
		le.PutUint16(b[18:], uint16(valid))
		le.PutUint32(b[20:], 3)
		le.PutUint32(b[24:], sub.Data1)
		le.PutUint16(b[28:], sub.Data2)
		le.PutUint16(b[30:], sub.Data3)
		copy(b[32:], sub.Data4[:])
	}
	return b
}

func TestParseWaveFormat(t *testing.T) {
	f, err := parseWaveFormat(encodeFloatFormat(48000, 2, 3))
	if err != nil || !f.Float || f.Bits != 32 || f.Channels != 2 || f.Rate != 48000 || f.BlockAlign != 8 || f.Mask != 3 {
		t.Fatalf("float ext = %+v %v", f, err)
	}
	f, err = parseWaveFormat(waveBlob(waveTagPCM, 2, 44100, 16, false, capGUID{}, 0))
	if err != nil || f.Float || f.Bits != 16 || f.ValidBits != 16 {
		t.Fatalf("pcm16 = %+v %v", f, err)
	}
	f, err = parseWaveFormat(waveBlob(waveTagExtensible, 6, 48000, 32, true, ksSubtypePCM, 24))
	if err != nil || f.Float || f.Bits != 32 || f.ValidBits != 24 || f.Channels != 6 {
		t.Fatalf("pcm32/24 ext = %+v %v", f, err)
	}
	bad := [][]byte{
		nil, make([]byte, 15),
		waveBlob(waveTagExtensible, 2, 48000, 32, false, capGUID{}, 0),                          // ext tag, no extension
		waveBlob(waveTagExtensible, 2, 48000, 32, true, mfSubNV12, 32),                          // unknown subformat
		waveBlob(waveTagPCM, 0, 48000, 16, false, capGUID{}, 0),                                 // no channels
		waveBlob(waveTagPCM, 2, 10, 16, false, capGUID{}, 0),                                    // rate
		waveBlob(waveTagPCM, 2, 48000, 12, false, capGUID{}, 0),                                 // bits
		waveBlob(waveTagFloat, 2, 48000, 16, false, capGUID{}, 0),                               // float16
		waveBlob(waveTagExtensible, 2, 48000, 16, true, ksSubtypePCM, 20),                       // valid > container
		waveBlob(2, 2, 48000, 16, false, capGUID{}, 0),                                          // ADPCM
		waveBlob(waveTagPCM, maxWaveChannels+1, 48000, 16, false, capGUID{}, 0),                 // channels
		append(waveBlob(waveTagPCM, 2, 48000, 16, false, capGUID{}, 0)[:12], 0, 0, 16, 0, 0, 0), // block align 0
	}
	for i, b := range bad {
		if _, err := parseWaveFormat(b); err == nil {
			t.Errorf("bad format %d accepted", i)
		}
	}
	// PCMWAVEFORMAT without cbSize is accepted.
	if _, err := parseWaveFormat(waveBlob(waveTagPCM, 1, 8000, 8, false, capGUID{}, 0)[:16]); err != nil {
		t.Errorf("PCMWAVEFORMAT: %v", err)
	}
}

func TestPCMConverter(t *testing.T) {
	// int16 stereo -> mono float.
	in := waveFormat{Bits: 16, ValidBits: 16, Channels: 2, Rate: 48000, BlockAlign: 4}
	c := newPCMConverter(in, 48000, 1)
	src := []byte{0x00, 0x40, 0x00, 0xC0, 0xFF, 0x7F, 0xFF, 0x7F} // (0.5, -0.5), (~1, ~1)
	out := c.convert(nil, src, 2)
	if len(out) != 2 || out[0] != 0 || math.Abs(float64(out[1])-1) > 1e-3 {
		t.Fatalf("mono = %v", out)
	}
	// truncated input is cut to whole frames
	if out := c.convert(nil, src[:7], 5); len(out) != 1 {
		t.Fatalf("truncated = %v", out)
	}
	// identity float path clamps and kills NaN
	fin := waveFormat{Float: true, Bits: 32, ValidBits: 32, Channels: 1, Rate: 16000, BlockAlign: 4}
	c = newPCMConverter(fin, 16000, 1)
	if !c.identity() {
		t.Fatal("not identity")
	}
	b := make([]byte, 12)
	binary.LittleEndian.PutUint32(b, math.Float32bits(2))
	binary.LittleEndian.PutUint32(b[4:], math.Float32bits(float32(math.NaN())))
	binary.LittleEndian.PutUint32(b[8:], math.Float32bits(-0.25))
	if out := c.convert(nil, b, 3); len(out) != 3 || out[0] != 1 || out[1] != 0 || out[2] != -0.25 {
		t.Fatalf("identity = %v", out)
	}
	// 24-bit and 8-bit decoding
	if v := decodeSample([]byte{0, 0, 0x80}, false); v != -1 {
		t.Fatalf("24-bit min = %v", v)
	}
	if v := decodeSample([]byte{128}, false); v != 0 {
		t.Fatalf("8-bit mid = %v", v)
	}
	// resampling 44100 -> 48000 keeps the rate over many packets
	in = waveFormat{Float: true, Bits: 32, ValidBits: 32, Channels: 2, Rate: 44100, BlockAlign: 8}
	c = newPCMConverter(in, 48000, 2)
	pkt := make([]byte, 441*8)
	for i := 0; i < 441; i++ {
		v := float32(math.Sin(2 * math.Pi * 440 * float64(i) / 44100))
		binary.LittleEndian.PutUint32(pkt[i*8:], math.Float32bits(v))
		binary.LittleEndian.PutUint32(pkt[i*8+4:], math.Float32bits(v))
	}
	total := 0
	for i := 0; i < 100; i++ {
		total += len(c.convert(nil, pkt, 441)) / 2
	}
	if total < 47990 || total > 48010 {
		t.Fatalf("resampled 1 s to %d frames", total)
	}
	if n := len(c.silence(nil, 441)) / 2; n < 478 || n > 482 {
		t.Fatalf("resampled silence = %d frames", n)
	}
	// upmix mono -> stereo
	if out := mapChannels(nil, []float32{0.5}, 2); len(out) != 2 || out[1] != 0.5 {
		t.Fatalf("upmix = %v", out)
	}
	// 5.1 -> stereo keeps front left/right
	if out := mapChannels(nil, []float32{1, 2, 3, 4, 5, 6}, 2); out[0] != 1 || out[1] != 2 {
		t.Fatalf("downmix = %v", out)
	}
}

func TestCaptureRing(t *testing.T) {
	q := newCaptureRing(2, 4)
	now := time.Unix(100, 0)
	q.Write([]float32{1, 1, 2, 2, 3}, now) // odd tail dropped
	if q.Buffered() != 2 {
		t.Fatalf("buffered %d", q.Buffered())
	}
	q.Write([]float32{3, 3, 4, 4, 5, 5, 6, 6}, now) // overflows: oldest two frames dropped
	p := make([]float32, 8)
	if n, err := q.Read(p); n != 8 || err != nil || p[0] != 3 || p[7] != 6 {
		t.Fatalf("read %v %v %v", n, err, p)
	}
	if n, at := q.Position(); n != 6 || !at.Equal(now) {
		t.Fatalf("position %d %v", n, at)
	}
	if _, err := q.Read(make([]float32, 3)); !errors.Is(err, ptypes.ErrCaptureFormat) {
		t.Fatalf("odd read: %v", err)
	}
	// A blocking read accumulates frames across writes.
	q2 := newCaptureRing(2, 16)
	done := make(chan []float32)
	go func() {
		big := make([]float32, 20)
		if _, err := q2.Read(big); err != nil {
			t.Error(err)
		}
		done <- big
	}()
	for i := 0; i < 10; i++ {
		q2.Write([]float32{float32(i), float32(i)}, now)
	}
	if big := <-done; big[0] != 0 || big[19] != 9 {
		t.Fatalf("big read %v", big)
	}
	// Close unblocks a reader and later writes are ignored.
	errc := make(chan error)
	go func() {
		_, err := q.Read(make([]float32, 2))
		errc <- err
	}()
	if !q.Close(ptypes.ErrDeviceLost) || q.Close(ptypes.ErrCaptureClosed) {
		t.Fatal("close result")
	}
	if err := <-errc; !errors.Is(err, ptypes.ErrDeviceLost) {
		t.Fatalf("read after close: %v", err)
	}
	q.Write([]float32{1, 1}, now)
	if q.Buffered() != 0 {
		t.Fatal("write after close")
	}
	select {
	case <-q.Done():
	default:
		t.Fatal("done not closed")
	}
}

func TestMFVideoFormat(t *testing.T) {
	size := uint64(1280)<<32 | 720
	rate := uint64(30000)<<32 | 1001
	f, ok := mfVideoFormat(mfSubNV12, size, rate, true)
	if !ok || f != (ptypes.VideoFormat{Width: 1280, Height: 720, FPS: 29.97, Pix: ptypes.PixNV12}) {
		t.Fatalf("NV12 = %v %v", f, ok)
	}
	if f, ok := mfVideoFormat(mfSubMJPG, size, 0, false); !ok || f.Pix != ptypes.PixMJPEG || f.FPS != 0 {
		t.Fatalf("MJPG = %v", f)
	}
	for _, c := range []struct {
		sub  capGUID
		size uint64
	}{
		{fourccGUID(fourcc("H264")), size}, {mfSubRGB24, size}, {mfSubNV12, 0},
		{mfSubNV12, uint64(9000)<<32 | 10}, {mfSubNV12, 10<<32 | 0xFFFFFFFF},
	} {
		if _, ok := mfVideoFormat(c.sub, c.size, rate, true); ok {
			t.Errorf("accepted %v %#x", c.sub, c.size)
		}
	}
	if ratioFPS(1<<32) != 0 || ratioFPS(1000<<32|1) != 0 || ratioFPS(30<<32|1) != 30 {
		t.Fatal("ratioFPS")
	}
	if mfSubtypePix(mfSubIYUV) != ptypes.PixI420 || mfSubtypePix(mfSubARGB) != ptypes.PixBGRA || mfSubtypePix(mfSubUYVY) != ptypes.PixUYVY {
		t.Fatal("subtype map")
	}
	e := dedupFormats([]mfFormatEntry{{0, f}, {1, f}, {2, ptypes.VideoFormat{Width: 1, Height: 1, Pix: ptypes.PixNV12}}})
	if len(e) != 2 || e[0].Index != 0 || e[1].Index != 2 {
		t.Fatalf("dedup %v", e)
	}
}

func TestComputeLayout(t *testing.T) {
	nv12 := ptypes.PixNV12
	l, err := computeLayout(nv12, 640, 480, 640*480*3/2, 0, 640)
	if err != nil || l.Off[1] != 640*480 || l.Stride[1] != 640 || l.Len[1] != 640*240 || l.Flip {
		t.Fatalf("NV12 = %+v %v", l, err)
	}
	if _, err := computeLayout(nv12, 640, 480, 640*480*3/2-1, 0, 640); err == nil {
		t.Fatal("short NV12 accepted")
	}
	// padded pitch, buffer ends right after the last row's pixels
	l, err = computeLayout(nv12, 638, 480, 704*480+704*239+638, 0, 704)
	if err != nil || l.Off[1] != 704*480 {
		t.Fatalf("padded NV12 = %+v %v", l, err)
	}
	l, err = computeLayout(ptypes.PixI420, 641, 3, 642*3+321*2*2, 0, 642)
	if err != nil || l.Stride[1] != 321 || l.Off[2] != 642*3+321*2 {
		t.Fatalf("I420 = %+v %v", l, err)
	}
	// bottom-up BGRA: top row is the last one in memory
	l, err = computeLayout(ptypes.PixBGRA, 4, 3, 48, 32, -16)
	if err != nil || !l.Flip || l.Off[0] != 32 || l.Stride[0] != 16 {
		t.Fatalf("bottom-up = %+v %v", l, err)
	}
	for _, c := range []struct {
		pix                   ptypes.PixelFormat
		w, h, n, scan0, pitch int
	}{
		{nv12, 640, 480, 1 << 20, 0, -640},          // negative pitch on planar
		{ptypes.PixBGRA, 4, 3, 48, 16, -16},         // bottom-up running off the start
		{ptypes.PixBGRA, 4, 3, 48, 0, 8},            // pitch below the minimum
		{ptypes.PixYUY2, 4, 3, 48, 48, 8},           // scan0 past the end
		{ptypes.PixYUY2, 4, 3, 48, -1, 8},           // negative scan0
		{ptypes.PixUnknown, 4, 3, 48, 0, 8},         // unknown format
		{ptypes.PixYUY2, 0, 3, 48, 0, 8},            // no width
		{ptypes.PixYUY2, 4, 3, 48, 0, 0},            // zero pitch
		{ptypes.PixYUY2, 4, 3, 1 << 30, 0, 1 << 30}, // huge pitch
	} {
		if _, err := computeLayout(c.pix, c.w, c.h, c.n, c.scan0, c.pitch); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	// 1080-line NV12 in a surface padded to 1088 rows
	if r := paddedRows(nv12, 1080, 1920, 1920*1088*3/2); r != 1088 {
		t.Fatalf("paddedRows = %d", r)
	}
	if r := paddedRows(nv12, 1080, 1920, 1920*1080*3/2); r != 1080 {
		t.Fatalf("paddedRows unpadded = %d", r)
	}
	l, err = computeLayoutRows(nv12, 1920, 1080, 1088, 1920*1088*3/2, 0, 1920)
	if err != nil || l.Off[1] != 1920*1088 {
		t.Fatalf("padded rows = %+v %v", l, err)
	}
	l, err = computeLayoutRows(ptypes.PixI420, 64, 30, 32, 64*32*3/2, 0, 64)
	if err != nil || l.Off[1] != 64*32 || l.Off[2] != 64*32+32*16 {
		t.Fatalf("padded I420 = %+v %v", l, err)
	}
	if _, err := computeLayoutRows(nv12, 64, 30, 29, 1<<20, 0, 64); err == nil {
		t.Fatal("rows < h accepted")
	}
	if l, err := computeLayout(ptypes.PixMJPEG, 640, 480, 1234, 0, 0); err != nil || l.Len[0] != 1234 {
		t.Fatalf("MJPEG = %+v %v", l, err)
	}
}

func TestFillFrameFlip(t *testing.T) {
	// 2x3 BGRA bottom-up: memory rows are [row2, row1, row0].
	mem := make([]byte, 3*8)
	for r := 0; r < 3; r++ {
		for i := 0; i < 8; i++ {
			mem[(2-r)*8+i] = byte(r*10 + i)
		}
	}
	l, err := computeLayout(ptypes.PixBGRA, 2, 3, len(mem), contiguousScan0(-8, 3), -8)
	if err != nil {
		t.Fatal(err)
	}
	f := &ptypes.RawFrame{Format: ptypes.VideoFormat{Width: 2, Height: 3, Pix: ptypes.PixBGRA}}
	var scratch []byte
	if err := fillFrame(f, mem, l, &scratch); err != nil {
		t.Fatal(err)
	}
	for r := 0; r < 3; r++ {
		if f.Planes[0][r*8] != byte(r*10) {
			t.Fatalf("row %d starts with %d", r, f.Planes[0][r*8])
		}
	}
	// NV12 planes point into mem.
	mem = make([]byte, 4*2+4)
	l, _ = computeLayout(ptypes.PixNV12, 4, 2, len(mem), 0, 4)
	f = &ptypes.RawFrame{Format: ptypes.VideoFormat{Width: 4, Height: 2, Pix: ptypes.PixNV12}}
	if err := fillFrame(f, mem, l, &scratch); err != nil || len(f.Planes[1]) != 4 || f.Strides[1] != 4 {
		t.Fatalf("NV12 fill %v %v", f, err)
	}
	// lock2DSpan agrees with computeLayout
	if s, n, ok := lock2DSpan(ptypes.PixNV12, 638, 480, 704); !ok || s != 0 || n != 704*480+704*239+638 {
		t.Fatalf("span NV12 = %d %d %v", s, n, ok)
	}
	if s, n, ok := lock2DSpan(ptypes.PixBGRA, 4, 3, -16); !ok || s != -32 || n != 48 {
		t.Fatalf("span bottom-up = %d %d %v", s, n, ok)
	}
	if _, _, ok := lock2DSpan(ptypes.PixMJPEG, 4, 3, 16); ok {
		t.Fatal("span MJPEG")
	}
}

func TestCaptureIDs(t *testing.T) {
	if id, ok := splitDeviceID("wasapi:{0.0.1.00000000}.{abc}", idPrefixWASAPI); !ok || id != "{0.0.1.00000000}.{abc}" {
		t.Fatal("split wasapi")
	}
	if id, ok := splitDeviceID("", idPrefixMF); !ok || id != "" {
		t.Fatal("default id")
	}
	for _, bad := range []string{"mf:x", "wasapi:", "wasapi:a\x00b", "pulse:x"} {
		if _, ok := splitDeviceID(bad, idPrefixWASAPI); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if k, n, ok := parseDisplayID("win:monitor:2"); !ok || k != ptypes.DisplayMonitor || n != 2 {
		t.Fatal("monitor id")
	}
	if k, n, ok := parseDisplayID(windowID(0x1234)); !ok || k != ptypes.DisplayWindow || n != 0x1234 {
		t.Fatal("window id")
	}
	for _, bad := range []string{"win:monitor:", "win:monitor:01", "win:window:-1", "win:window:99999999999999999999999", "x11:1", "win:monitor:1x"} {
		if _, _, ok := parseDisplayID(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if n, ok := displayNumber(`\\.\DISPLAY3`); !ok || n != 3 {
		t.Fatal("display number")
	}
	for _, bad := range []string{`\\.\DISPLAY`, `\\.\DISPLAY0`, `\\.\DISPLAYx`, `DISPLAY1`, `\\.\DISPLAY99999`} {
		if _, ok := displayNumber(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if !consentDenied("Deny") || !consentDenied(" deny ") || consentDenied("Allow") || consentDenied("") {
		t.Fatal("consentDenied")
	}
	if monitorID(1) != "win:monitor:1" || monitorTitle(1) != "Screen 1" {
		t.Fatal("monitor names")
	}
}

func TestWindowCapturable(t *testing.T) {
	ok := windowCandidate{Visible: true, Title: "Notepad", Class: "Notepad", Width: 800, Height: 600}
	if !windowCapturable(ok) {
		t.Fatal("plain window rejected")
	}
	for name, mod := range map[string]func(*windowCandidate){
		"invisible": func(c *windowCandidate) { c.Visible = false },
		"cloaked":   func(c *windowCandidate) { c.Cloaked = true },
		"ours":      func(c *windowCandidate) { c.OwnPID = true },
		"untitled":  func(c *windowCandidate) { c.Title = "  " },
		"tool":      func(c *windowCandidate) { c.ExStyle = wsExToolWindow },
		"owned":     func(c *windowCandidate) { c.Owned = true },
		"noact":     func(c *windowCandidate) { c.ExStyle = wsExNoActivate },
		"shell":     func(c *windowCandidate) { c.Class = "Progman" },
		"tiny":      func(c *windowCandidate) { c.Width = 2 },
	} {
		c := ok
		mod(&c)
		if windowCapturable(c) {
			t.Errorf("%s window accepted", name)
		}
	}
	c := ok
	c.Owned, c.ExStyle = true, wsExAppWindowC
	if !windowCapturable(c) {
		t.Error("owned app window rejected")
	}
	c = ok
	c.Width, c.Minimzed = 0, true
	if !windowCapturable(c) {
		t.Error("minimized window rejected")
	}
}

func TestDrawPointer(t *testing.T) {
	const w, h = 4, 4
	img := func() []byte {
		b := make([]byte, w*h*4)
		for i := range b {
			b[i] = 0x40
		}
		return b
	}
	// Monochrome 2x2: AND mask row0 = 1 0 (bits), XOR row0 = 0 1; row1 AND 0 0, XOR 1 0.
	mono := &pointerShape{Type: pointerMonochrome, Width: 2, Height: 4, Pitch: 1,
		Data: []byte{0x80, 0x00, 0x40, 0x80}}
	dst := img()
	drawPointer(dst, w*4, w, h, mono, 1, 1)
	px := func(b []byte, x, y int) byte { return b[(y*w+x)*4] }
	if px(dst, 1, 1) != 0x40 || px(dst, 2, 1) != 0xFF || px(dst, 1, 2) != 0xFF || px(dst, 2, 2) != 0 || px(dst, 0, 0) != 0x40 {
		t.Fatalf("mono: %v", dst)
	}
	// Colour, alpha 255 replaces; off-image parts are clipped.
	col := &pointerShape{Type: pointerColor, Width: 2, Height: 1, Pitch: 8, Data: []byte{1, 2, 3, 255, 9, 9, 9, 0}}
	dst = img()
	drawPointer(dst, w*4, w, h, col, 3, 3)
	if px(dst, 3, 3) != 1 {
		t.Fatalf("colour: %v", dst[(3*w+3)*4:])
	}
	drawPointer(dst, w*4, w, h, col, -1, -1) // fully clipped except nothing: must not panic
	// Masked colour: alpha 0 replaces, 0xFF xors.
	mc := &pointerShape{Type: pointerMaskedColor, Width: 2, Height: 1, Pitch: 8, Data: []byte{7, 7, 7, 0, 0xFF, 0xFF, 0xFF, 0xFF}}
	dst = img()
	drawPointer(dst, w*4, w, h, mc, 0, 0)
	if px(dst, 0, 0) != 7 || px(dst, 1, 0) != 0xBF {
		t.Fatalf("masked: %v", dst[:8])
	}
	// Invalid shapes are ignored.
	for _, s := range []*pointerShape{
		{Type: pointerColor, Width: 2, Height: 1, Pitch: 4, Data: make([]byte, 8)},
		{Type: pointerMonochrome, Width: 2, Height: 3, Pitch: 1, Data: make([]byte, 3)},
		{Type: 9, Width: 1, Height: 1, Pitch: 4, Data: make([]byte, 4)},
		{Type: pointerColor, Width: 2, Height: 2, Pitch: 8, Data: make([]byte, 15)},
	} {
		dst = img()
		drawPointer(dst, w*4, w, h, s, 0, 0)
		if dst[0] != 0x40 {
			t.Errorf("invalid shape %+v drawn", s)
		}
	}
}

func TestScaleBGRA(t *testing.T) {
	if w, h := thumbSize(1920, 1080, image.Pt(320, 320)); w != 320 || h != 180 {
		t.Fatalf("thumb %dx%d", w, h)
	}
	if w, h := thumbSize(100, 50, image.Pt(320, 240)); w != 100 || h != 50 {
		t.Fatalf("no upscale %dx%d", w, h)
	}
	if w, h := thumbSize(1080, 1920, image.Pt(320, 180)); w != 101 || h != 180 {
		t.Fatalf("portrait %dx%d", w, h)
	}
	src := make([]byte, 8*4*4)
	for i := 0; i < len(src); i += 4 {
		src[i], src[i+1], src[i+2] = 10, 20, 30 // B G R
	}
	img := scaleBGRA(src, 32, 8, 4, image.Pt(4, 4))
	if img == nil || img.Bounds().Dx() != 4 || img.Bounds().Dy() != 2 || img.Pix[0] != 30 || img.Pix[2] != 10 || img.Pix[3] != 255 {
		t.Fatalf("scaled %v", img)
	}
	if scaleBGRA(src[:10], 32, 8, 4, image.Pt(4, 4)) != nil {
		t.Fatal("short source accepted")
	}
}

func TestDXGIRotation(t *testing.T) {
	for r, want := range map[uint32]int{0: 0, 1: 0, 2: 270, 3: 180, 4: 90, 99: 0} {
		if got := dxgiRotation(r); got != want {
			t.Errorf("rotation %d = %d, want %d", r, got, want)
		}
	}
	if defaultChannelMask(2) != 3 || defaultChannelMask(9) != 0 {
		t.Fatal("channel mask")
	}
}
