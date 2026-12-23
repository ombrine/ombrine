//go:build windows

package windows

import (
	"image"
	"unsafe"
)

// sizeInWorkArea gives the (not yet shown) window the outer size ow×oh,
// fitted into its monitor's work area (window thread).
func sizeInWorkArea(hwnd uintptr, ow, oh int) {
	var wr rect
	if r, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr))); r == 0 {
		procSetWindowPos.Call(hwnd, 0, 0, 0, uintptr(ow), uintptr(oh), swpNoMove|swpNoZOrder|swpNoActivate)
		return
	}
	want := image.Rect(int(wr.Left), int(wr.Top), int(wr.Left)+ow, int(wr.Top)+oh)
	got := want
	mon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNearest)
	mi := monitorInfo{}
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	if mon != 0 {
		if r, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); r != 0 {
			w := mi.RcWork
			got = fitToWork(want, image.Rect(int(w.Left), int(w.Top), int(w.Right), int(w.Bottom)))
		}
	}
	procSetWindowPos.Call(hwnd, 0, intptr(int32(got.Min.X)), intptr(int32(got.Min.Y)),
		uintptr(got.Dx()), uintptr(got.Dy()), swpNoZOrder|swpNoActivate)
}
