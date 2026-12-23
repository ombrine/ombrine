//go:build windows

package windows

import (
	"os"
	"sync"
	"unsafe"
)

// Go builds console-subsystem executables by default, so starting the
// browser from Explorer (double click, Start menu, shortcut) makes
// Windows create a console window that sits next to the browser for its
// whole life and kills it when closed. When the first window opens and
// the console belongs to this process alone (no cmd.exe/PowerShell
// shares it: the user did not start us from a terminal), the console is
// released so it disappears; output started from a terminal is kept.
// BROWSER_WIN_KEEP_CONSOLE=1 keeps it in every case.

var (
	procGetConsoleWindow      = kernel32.NewProc("GetConsoleWindow")
	procGetConsoleProcessList = kernel32.NewProc("GetConsoleProcessList")
	procFreeConsole           = kernel32.NewProc("FreeConsole")

	consoleOnce sync.Once
)

// releaseOwnConsole frees the process's console if no other process is
// attached to it (once per process).
func releaseOwnConsole() {
	consoleOnce.Do(func() {
		if os.Getenv("BROWSER_WIN_KEEP_CONSOLE") == "1" {
			return
		}
		if procGetConsoleWindow.Find() != nil || procGetConsoleProcessList.Find() != nil || procFreeConsole.Find() != nil {
			return
		}
		if hwnd, _, _ := procGetConsoleWindow.Call(); hwnd == 0 {
			return // no console (GUI subsystem build, or detached)
		}
		var pids [2]uint32
		n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
		if n != 1 {
			return // shared with a shell (or the call failed): keep it
		}
		procFreeConsole.Call()
	})
}
