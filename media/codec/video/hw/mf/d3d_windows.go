//go:build windows

package mf

import (
	"errors"
	"os"
	"unsafe"
)

const (
	d3dDriverTypeHardware   = 1
	d3d11CreateVideoSupport = 0x800
	d3d11CreateBGRASupport  = 0x20
	d3d11SDKVersion         = 7
)

// d3dDevice is a D3D11 device with video support and the DXGI device
// manager that hands it to decoder MFTs.
type d3dDevice struct {
	device  com // ID3D11Device
	ctx     com
	manager com // IMFDXGIDeviceManager
}

// testFailD3D is a test hook (BROWSER_MF_TEST_FAIL_D3D, set by the media
// helper's test-only "faild3d" argument): the probe reports DXVA decode
// profiles and newD3DDevice fails, as on an adapter whose driver lists
// profiles but cannot create a video device. Opening the hardware path
// then fails and the software path must take over.
func testFailD3D() bool { return os.Getenv("BROWSER_MF_TEST_FAIL_D3D") != "" }

func newD3DDevice() (*d3dDevice, error) {
	if testFailD3D() {
		return nil, errors.New("mf: D3D11 device creation disabled (BROWSER_MF_TEST_FAIL_D3D)")
	}
	if err := procD3D11CreateDevice.Find(); err != nil {
		return nil, err
	}
	if err := procMFCreateDXGIDeviceMgr.Find(); err != nil {
		return nil, err
	}
	d := &d3dDevice{}
	var level uint32
	r, _, _ := procD3D11CreateDevice.Call(0, d3dDriverTypeHardware, 0, d3d11CreateVideoSupport|d3d11CreateBGRASupport,
		0, 0, d3d11SDKVersion, uintptr(unsafe.Pointer(&d.device)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&d.ctx)))
	if err := hr(r); err != nil {
		return nil, err
	}
	if mt, err := d.device.queryInterface(&IID_ID3D10Multithread); err == nil {
		mt.call(5, 1) // SetMultithreadProtected(TRUE)
		mt.release()
	}
	var token uint32
	r, _, _ = procMFCreateDXGIDeviceMgr.Call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&d.manager)))
	if err := hr(r); err != nil {
		d.release()
		return nil, err
	}
	if err := hr(d.manager.call(7, uintptr(d.device), uintptr(token))); err != nil {
		d.release()
		return nil, err
	}
	return d, nil
}

func (d *d3dDevice) release() {
	d.manager.release()
	d.ctx.release()
	d.device.release()
	*d = d3dDevice{}
}

// decoderProfiles lists the DXVA decoder profiles of the default adapter.
func decoderProfiles() ([]guid, error) {
	if err := procD3D11CreateDevice.Find(); err != nil {
		return nil, err
	}
	var dev, ctx com
	var level uint32
	r, _, _ := procD3D11CreateDevice.Call(0, d3dDriverTypeHardware, 0, d3d11CreateVideoSupport,
		0, 0, d3d11SDKVersion, uintptr(unsafe.Pointer(&dev)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&ctx)))
	if err := hr(r); err != nil {
		return nil, err
	}
	defer dev.release()
	defer ctx.release()
	vd, err := dev.queryInterface(&IID_ID3D11VideoDevice)
	if err != nil {
		return nil, err
	}
	defer vd.release()
	n := int(uint32(vd.call(11)))
	if n > 256 {
		return nil, errors.New("mf: implausible decoder profile count")
	}
	var out []guid
	for i := 0; i < n; i++ {
		var g guid
		if hr(vd.call(12, uintptr(i), uintptr(unsafe.Pointer(&g)))) == nil {
			out = append(out, g)
		}
	}
	return out, nil
}
