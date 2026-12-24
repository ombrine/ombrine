//go:build windows

package windows

// Raise implements platform.Raiser: restores the window if minimized and
// asks for the foreground (granted when the process may take it, e.g.
// right after the user clicked one of its toast notifications; otherwise
// the taskbar button flashes).
func (w *Window) Raise() {
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed || w.hwnd == 0 {
		return
	}
	const swRestore = 9
	if r, _, _ := procIsIconicRaise.Call(w.hwnd); r != 0 {
		procShowWindow.Call(w.hwnd, swRestore)
	}
	procSetForegroundWindow.Call(w.hwnd)
}

var procIsIconicRaise = user32.NewProc("IsIconic")
