//go:build windows

package windows

import (
	"sync"
	"syscall"
	"unsafe"

	"browser/platform/internal/ptypes"
)

// System light/dark theme: the AppsUseLightTheme registry value, live
// updates from WM_SETTINGCHANGE "ImmersiveColorSet", and a dark title bar
// through DwmSetWindowAttribute(DWMWA_USE_IMMERSIVE_DARK_MODE).

const (
	wmSettingChange = 0x001A

	dwmwaUseImmersiveDarkMode       = 20
	dwmwaUseImmersiveDarkModeBefore = 19 // Windows 10 1809-1909

	personalizeKey = `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`
)

var (
	dwmapi                    = syscall.NewLazyDLL("dwmapi.dll")
	procDwmSetWindowAttribute = dwmapi.NewProc("DwmSetWindowAttribute")
)

// schemeState is the per-window color scheme state (guarded by mu).
type schemeState struct {
	mu   sync.Mutex
	cur  ptypes.ColorScheme
	read bool
	fn   func(ptypes.ColorScheme)
}

func (w *Window) schemeState() *schemeState { return &w.scheme }

// readAppsUseLightTheme reads HKCU\…\Personalize\AppsUseLightTheme:
// 0 dark, 1 light; a missing key or value (Windows before 10 1809) is no
// preference.
func readAppsUseLightTheme() ptypes.ColorScheme {
	var key syscall.Handle
	name, err := syscall.UTF16PtrFromString(personalizeKey)
	if err != nil {
		return ptypes.ColorSchemeNoPreference
	}
	if syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, name, 0, syscall.KEY_READ, &key) != nil {
		return ptypes.ColorSchemeNoPreference
	}
	defer syscall.RegCloseKey(key)
	val, _ := syscall.UTF16PtrFromString("AppsUseLightTheme")
	var typ, data uint32
	n := uint32(4)
	if syscall.RegQueryValueEx(key, val, nil, &typ, (*byte)(unsafe.Pointer(&data)), &n) != nil ||
		typ != syscall.REG_DWORD || n != 4 {
		return ptypes.ColorSchemeNoPreference
	}
	if data == 0 {
		return ptypes.ColorSchemeDark
	}
	return ptypes.ColorSchemeLight
}

// ColorScheme returns the system apps theme (platform.ColorSchemer).
func (w *Window) ColorScheme() ptypes.ColorScheme {
	s := w.schemeState()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.read {
		s.cur, s.read = readAppsUseLightTheme(), true
	}
	return s.cur
}

// SetColorSchemeHandler registers fn for system theme changes (called on
// the window thread).
func (w *Window) SetColorSchemeHandler(fn func(ptypes.ColorScheme)) {
	s := w.schemeState()
	s.mu.Lock()
	s.fn = fn
	if !s.read {
		s.cur, s.read = readAppsUseLightTheme(), true
	}
	s.mu.Unlock()
}

// onSettingChange handles WM_SETTINGCHANGE: lParam "ImmersiveColorSet"
// means the light/dark theme may have changed.
func (w *Window) onSettingChange(lp uintptr) {
	if lp == 0 || !utf16Equal(lp, "ImmersiveColorSet") {
		return
	}
	cs := readAppsUseLightTheme()
	s := w.schemeState()
	s.mu.Lock()
	if s.read && s.cur == cs {
		s.mu.Unlock()
		return
	}
	s.cur, s.read = cs, true
	fn := s.fn
	s.mu.Unlock()
	if fn != nil {
		fn(cs)
	}
}

// utf16Equal compares the NUL-terminated UTF-16 string at p with the
// ASCII string want, reading at most len(want)+1 code units.
func utf16Equal(p uintptr, want string) bool {
	u := unsafe.Slice((*uint16)(ptrFromUintptr(p)), len(want)+1)
	for i := 0; i < len(want); i++ {
		if u[i] != uint16(want[i]) {
			return false
		}
	}
	return u[len(want)] == 0
}

// SetTitleBarDark asks DWM for a dark (or light) title bar
// (platform.TitleBarThemer). Older systems ignore it.
func (w *Window) SetTitleBarDark(dark bool) {
	w.do(func() {
		if w.hwnd == 0 || procDwmSetWindowAttribute.Find() != nil {
			return
		}
		v := uint32(0)
		if dark {
			v = 1
		}
		r, _, _ := procDwmSetWindowAttribute.Call(w.hwnd, dwmwaUseImmersiveDarkMode, uintptr(unsafe.Pointer(&v)), 4)
		if r != 0 { // S_OK is 0
			procDwmSetWindowAttribute.Call(w.hwnd, dwmwaUseImmersiveDarkModeBefore, uintptr(unsafe.Pointer(&v)), 4)
		}
		// repaint the non-client area now rather than at the next
		// activation
		procSetWindowPos.Call(w.hwnd, 0, 0, 0, 0, 0,
			swpNoMove|swpNoSize|swpNoZOrder|swpNoOwnerZOrder|swpNoActivate|swpFrameChanged)
	})
}
