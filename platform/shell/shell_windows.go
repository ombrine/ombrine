//go:build windows

package shell

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

// shell32 and ole32 are KnownDLLs: always loaded from the system directory.
var (
	modShell32 = syscall.NewLazyDLL("shell32.dll")
	modOle32   = syscall.NewLazyDLL("ole32.dll")

	procShellExecuteW              = modShell32.NewProc("ShellExecuteW")
	procILCreateFromPathW          = modShell32.NewProc("ILCreateFromPathW")
	procILFree                     = modShell32.NewProc("ILFree")
	procSHOpenFolderAndSelectItems = modShell32.NewProc("SHOpenFolderAndSelectItems")
	procCoInitializeEx             = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize             = modOle32.NewProc("CoUninitialize")
)

const (
	coinitApartmentThreaded = 0x2
	coinitDisableOLE1DDE    = 0x4
	rpcEChangedMode         = 0x80010106
	swShowNormal            = 1
)

// ShowInFolder opens Explorer on the directory containing path with the
// file selected (SHOpenFolderAndSelectItems), falling back to opening the
// directory with ShellExecute.
func ShowInFolder(path string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	return runSTA(func() error {
		if err := selectInExplorer(path); err == nil {
			return nil
		}
		dir := filepath.Dir(path)
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return fmt.Errorf("shell: %s is not a directory", dir)
		}
		return shellOpen(dir)
	})
}

func selectInExplorer(path string) error {
	if procILCreateFromPathW.Find() != nil || procSHOpenFolderAndSelectItems.Find() != nil || procILFree.Find() != nil {
		return ErrUnsupported
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	pidl, _, _ := procILCreateFromPathW.Call(uintptr(unsafe.Pointer(p)))
	if pidl == 0 {
		return errors.New("shell: ILCreateFromPathW failed")
	}
	defer procILFree.Call(pidl)
	hr, _, _ := procSHOpenFolderAndSelectItems.Call(pidl, 0, 0, 0)
	if int32(hr) < 0 {
		return fmt.Errorf("shell: SHOpenFolderAndSelectItems: HRESULT %#x", uint32(hr))
	}
	return nil
}

// OpenFile opens path with its registered default handler (ShellExecute
// "open"). Executable and script types are refused as defence in depth.
func OpenFile(path string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	if err := checkOpenableWindows(path, os.Getenv("PATHEXT")); err != nil {
		return err
	}
	return runSTA(func() error { return shellOpen(path) })
}

// shellOpen runs ShellExecuteW(0, "open", target, nil, nil, SW_SHOWNORMAL).
func shellOpen(target string) error {
	if procShellExecuteW.Find() != nil {
		return ErrUnsupported
	}
	verb, _ := syscall.UTF16PtrFromString("open")
	t, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(t)), 0, 0, swShowNormal)
	if r <= 32 {
		return fmt.Errorf("shell: ShellExecute failed (code %d)", r)
	}
	return nil
}

// runSTA runs fn on a locked OS thread with COM initialized
// (apartment-threaded, as the shell requires) and waits at most
// callTimeout for it. On timeout the helper goroutine finishes on its own.
func runSTA(fn func() error) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("shell: %v", r)
			}
		}()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if procCoInitializeEx.Find() == nil {
			hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
			if int32(hr) >= 0 { // S_OK or S_FALSE: balance with CoUninitialize
				defer procCoUninitialize.Call()
			} else if uint32(hr) != rpcEChangedMode {
				done <- fmt.Errorf("shell: CoInitializeEx: HRESULT %#x", uint32(hr))
				return
			}
		}
		done <- fn()
	}()
	timer := time.NewTimer(callTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return errors.New("shell: timed out")
	}
}

// MarkFromWeb writes the Mark of the Web: a Zone.Identifier alternate
// data stream with ZoneId=3 (Internet) and, when given, ReferrerUrl and
// HostUrl. Volumes without alternate data streams (FAT) are not an error.
func MarkFromWeb(path, sourceURL, referrerURL string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errors.New("shell: not a regular file")
	}
	content := zoneIdentifier(sourceURL, referrerURL)
	name, err := syscall.UTF16PtrFromString(path + ":Zone.Identifier")
	if err != nil {
		return err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_WRITE, 0, nil, syscall.CREATE_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil // no alternate data streams on this volume: best effort
	}
	defer syscall.CloseHandle(h)
	b := []byte(content)
	for len(b) > 0 {
		n, err := syscall.Write(h, b)
		if err != nil {
			return &pathError{op: "write Zone.Identifier", path: path, err: err}
		}
		if n <= 0 {
			return errors.New("shell: short write to Zone.Identifier")
		}
		b = b[n:]
	}
	return nil
}
