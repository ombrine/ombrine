//go:build windows

package platform

import (
	"image/color"
	"syscall"
	"time"
	"unsafe"
)

// Windows: SystemParametersInfoW SPI_GETHIGHCONTRAST (high contrast on:
// forced colors with the GetSysColor palette and prefers-contrast: more,
// as Chromium), SPI_GETCLIENTAREAANIMATION (off: reduced motion) and the
// Personalize EnableTransparency registry value (0: reduced
// transparency). Changes are picked up by a slow poll.

var (
	a11yUser32   = syscall.NewLazyDLL("user32.dll")
	a11yAdvapi32 = syscall.NewLazyDLL("advapi32.dll")
	procSPI      = a11yUser32.NewProc("SystemParametersInfoW")
	procSysColor = a11yUser32.NewProc("GetSysColor")
	procRegGet   = a11yAdvapi32.NewProc("RegGetValueW")
)

const (
	spiGetHighContrast        = 0x0042
	spiGetClientAreaAnimation = 0x1042
	hcfHighContrastOn         = 0x00000001
	hkeyCurrentUser           = 0x80000001
	rrfRtRegDword             = 0x00000010

	colorWindow        = 5
	colorWindowText    = 8
	colorHighlight     = 13
	colorHighlightText = 14
	colorBtnFace       = 15
	colorGrayText      = 17
	colorBtnText       = 18
	colorHotLight      = 26
)

type highContrastW struct {
	cbSize            uint32
	dwFlags           uint32
	lpszDefaultScheme uintptr
}

func sysColor(i int) color.RGBA {
	r, _, _ := procSysColor.Call(uintptr(i))
	return color.RGBA{R: uint8(r), G: uint8(r >> 8), B: uint8(r >> 16), A: 255}
}

func regDword(key, value string) (uint32, bool) {
	if procRegGet.Find() != nil {
		return 0, false
	}
	k, err := syscall.UTF16PtrFromString(key)
	if err != nil {
		return 0, false
	}
	v, err := syscall.UTF16PtrFromString(value)
	if err != nil {
		return 0, false
	}
	var data uint32
	size := uint32(4)
	r, _, _ := procRegGet.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(v)),
		rrfRtRegDword, 0, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&size)))
	return data, r == 0
}

func osAccessibilityPrefs() (AccessibilityPrefs, bool) {
	if procSPI.Find() != nil {
		return AccessibilityPrefs{}, false
	}
	var p AccessibilityPrefs
	ok := false
	hc := highContrastW{cbSize: uint32(unsafe.Sizeof(highContrastW{}))}
	if r, _, _ := procSPI.Call(spiGetHighContrast, uintptr(hc.cbSize), uintptr(unsafe.Pointer(&hc)), 0); r != 0 {
		ok = true
		if hc.dwFlags&hcfHighContrastOn != 0 {
			p.HighContrast, p.ForcedColors, p.Contrast = true, true, "more"
			link := sysColor(colorHotLight)
			p.Palette = &ForcedPalette{
				Canvas: sysColor(colorWindow), CanvasText: sysColor(colorWindowText),
				LinkText: link, VisitedText: link, ActiveText: link,
				ButtonFace: sysColor(colorBtnFace), ButtonText: sysColor(colorBtnText), ButtonBorder: sysColor(colorBtnText),
				Field: sysColor(colorWindow), FieldText: sysColor(colorWindowText),
				Highlight: sysColor(colorHighlight), HighlightText: sysColor(colorHighlightText),
				GrayText: sysColor(colorGrayText),
			}
		}
	}
	var anim int32 = 1
	if r, _, _ := procSPI.Call(spiGetClientAreaAnimation, 0, uintptr(unsafe.Pointer(&anim)), 0); r != 0 {
		ok = true
		p.ReducedMotion = anim == 0
	}
	if v, found := regDword(`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, "EnableTransparency"); found {
		p.ReducedTransparency = v == 0
	}
	return p, ok
}

func osWatchAccessibility(check func()) func() { return pollAccessibility(check, 3*time.Second) }
