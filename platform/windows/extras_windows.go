//go:build windows

package windows

import (
	"errors"
	"image"
	"unsafe"
)

const (
	wsCaption    = 0x00C00000
	wsThickFrame = 0x00040000

	smCxIcon   = 11
	smCxSmIcon = 49

	// maxIconSource bounds the source image accepted by SetIcon.
	maxIconSource = 4096
)

// --- fullscreen ---

// IsFullscreen reports whether the window is fullscreen.
func (w *Window) IsFullscreen() bool { return w.fsOn.Load() }

// SetFullscreen makes the window cover its monitor without a frame, or
// restores its previous placement and frame. A ResizeEvent follows,
// implementing platform.Fullscreener.
func (w *Window) SetFullscreen(on bool) error {
	return w.call(func() { w.setFullscreen(on) })
}

func (w *Window) setFullscreen(on bool) {
	if on == w.fsOn.Load() {
		return
	}
	hwnd := w.hwnd
	if on {
		w.fsStyle = getWindowLong(hwnd, gwlStyle)
		w.fsPlace = windowPlacement{}
		w.fsPlace.Length = uint32(unsafe.Sizeof(w.fsPlace))
		if r, _, _ := procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&w.fsPlace))); r != 0 {
			w.plc.saveFullscreen(w.fsPlace) // placement_windows.go: Placement while fullscreen
		} else {
			w.plc.saveFullscreen(windowPlacement{})
		}
		mon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNearest)
		mi := monitorInfo{}
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		if r, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); r == 0 {
			return
		}
		w.fsOn.Store(true)
		setWindowLong(hwnd, gwlStyle, w.fsStyle&^(wsCaption|wsThickFrame))
		m := mi.RcMonitor
		procSetWindowPos.Call(hwnd, 0, intptr(m.Left), intptr(m.Top), uintptr(m.Right-m.Left),
			uintptr(m.Bottom-m.Top), swpNoZOrder|swpNoOwnerZOrder|swpFrameChanged)
		return
	}
	w.fsOn.Store(false)
	setWindowLong(hwnd, gwlStyle, w.fsStyle)
	procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&w.fsPlace)))
	procSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0,
		swpNoMove|swpNoSize|swpNoZOrder|swpNoOwnerZOrder|swpNoActivate|swpFrameChanged)
}

// --- window icon ---

// SetIcon sets the window icon (title bar and taskbar), implementing
// platform.Iconer.
func (w *Window) SetIcon(img image.Image) error {
	if img == nil {
		return errors.New("windows: nil icon")
	}
	b := img.Bounds()
	if b.Empty() || b.Dx() > maxIconSource || b.Dy() > maxIconSource {
		return errors.New("windows: bad icon size")
	}
	var err error
	cerr := w.call(func() { err = w.setIcons(func(n int) []byte { return iconPixels(img, n) }) })
	if cerr != nil {
		return cerr
	}
	return err
}

func (w *Window) setDefaultIcon() {
	w.setIcons(defaultIconPixels)
}

// setIcons creates big and small icons from straight-alpha BGRA pixels
// and installs them (window thread).
func (w *Window) setIcons(pix func(n int) []byte) error {
	big, _, _ := procGetSystemMetrics.Call(smCxIcon)
	small, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	sizes := [2]int{iconSmall: clampIcon(int(small), 16), iconBig: clampIcon(int(big), 32)}
	var hs [2]uintptr
	for i, n := range sizes {
		h, err := createIcon(pix(n), n)
		if err != nil {
			for _, o := range hs {
				if o != 0 {
					procDestroyIcon.Call(o)
				}
			}
			return err
		}
		hs[i] = h
	}
	for i, h := range hs {
		sendMessage(w.hwnd, wmSetIcon, uintptr(i), h)
		if w.icons[i] != 0 {
			procDestroyIcon.Call(w.icons[i])
		}
		w.icons[i] = h
	}
	return nil
}

func clampIcon(n, def int) int {
	if n <= 0 || n > 256 {
		return def
	}
	return n
}

// createIcon builds an HICON from n×n straight-alpha BGRA pixels.
func createIcon(bgra []byte, n int) (uintptr, error) {
	bi := bitmapInfo{Header: bitmapInfoHeader{BiWidth: int32(n), BiHeight: -int32(n), BiPlanes: 1,
		BiBitCount: 32, BiCompression: biRGB}}
	bi.Header.BiSize = uint32(unsafe.Sizeof(bi.Header))
	var p unsafe.Pointer
	color, _, _ := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bi)), dibRGBColors,
		uintptr(unsafe.Pointer(&p)), 0, 0)
	if color == 0 || p == nil {
		return 0, errors.New("windows: CreateDIBSection failed for icon")
	}
	defer procDeleteObject.Call(color)
	copy(unsafe.Slice((*byte)(p), n*n*4), bgra)
	maskBits := make([]byte, ((n+15)/16*2)*n) // all zero: opaque AND mask (alpha decides)
	mask, _, _ := procCreateBitmap.Call(uintptr(n), uintptr(n), 1, 1, uintptr(unsafe.Pointer(&maskBits[0])))
	if mask == 0 {
		return 0, errors.New("windows: CreateBitmap failed for icon mask")
	}
	defer procDeleteObject.Call(mask)
	ii := iconInfo{FIcon: 1, HbmMask: mask, HbmColor: color}
	h, _, err := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	if h == 0 {
		return 0, errors.New("windows: CreateIconIndirect: " + err.Error())
	}
	return h, nil
}
