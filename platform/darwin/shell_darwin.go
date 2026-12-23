//go:build darwin

package darwin

// Finder / LaunchServices / quarantine helpers for downloads (used by
// platform/shell). Nothing is executed by the browser: Finder reveals the
// file, LaunchServices picks the default application (and applies
// Gatekeeper to quarantined files).

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// checkShellPath requires an absolute path without NUL bytes.
func checkShellPath(path string) error {
	if path == "" || path[0] != '/' || strings.IndexByte(path, 0) >= 0 {
		return errors.New("darwin: path must be absolute")
	}
	return nil
}

// fileURL runs fn with an autoreleased [NSURL fileURLWithPath:path] on a
// locked OS thread inside an autorelease pool. It fails without a GUI
// session or when the Cocoa runtime cannot be loaded.
func fileURL(path string, fn func(ws, url uintptr) error) (err error) {
	if err := checkShellPath(path); err != nil {
		return err
	}
	if err := load(); err != nil {
		return errors.Join(errNotLoaded, err)
	}
	if !GUIAvailable() {
		return ErrNoGUI
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("darwin: %v", r)
		}
	}()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err = errors.New("darwin: NSWorkspace unavailable")
	withPool(func() {
		wsc, urlc := class("NSWorkspace"), class("NSURL")
		if wsc == 0 || urlc == 0 {
			return
		}
		ws := msg(wsc, "sharedWorkspace")
		s := nsString(path)
		if ws == 0 || s == 0 {
			return
		}
		url := msg(urlc, "fileURLWithPath:", s)
		if url == 0 {
			err = errors.New("darwin: invalid file URL")
			return
		}
		err = fn(ws, url)
	})
	return err
}

// RevealInFinder opens a Finder window on the directory containing path
// with the file selected ([NSWorkspace activateFileViewerSelectingURLs:]).
func RevealInFinder(path string) error {
	return fileURL(path, func(ws, url uintptr) error {
		arr := msg(class("NSArray"), "arrayWithObject:", url)
		if arr == 0 {
			return errors.New("darwin: NSArray unavailable")
		}
		msg(ws, "activateFileViewerSelectingURLs:", arr)
		return nil
	})
}

// OpenWithDefaultApp opens path with its default application
// ([NSWorkspace openURL:] with a file URL); LaunchServices applies
// Gatekeeper to quarantined files.
func OpenWithDefaultApp(path string) error {
	return fileURL(path, func(ws, url uintptr) error {
		if !msgBool(ws, "openURL:", url) {
			return errors.New("darwin: LaunchServices could not open the file")
		}
		return nil
	})
}

var (
	xattrOnce     sync.Once
	xattrErr      error
	libcSetxattr  func(path, name string, value unsafe.Pointer, size uintptr, position uint32, options int32) int32
	libcErrnoAddr func() unsafe.Pointer // __error(): &errno of the calling thread
)

func loadXattr() error {
	xattrOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				xattrErr = fmt.Errorf("darwin: binding setxattr: %v", r)
			}
		}()
		h, err := purego.Dlopen(libSystem, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			xattrErr = fmt.Errorf("darwin: dlopen %s: %w", libSystem, err)
			return
		}
		purego.RegisterLibFunc(&libcSetxattr, h, "setxattr")
		purego.RegisterLibFunc(&libcErrnoAddr, h, "__error")
	})
	return xattrErr
}

// SetQuarantine sets the com.apple.quarantine extended attribute on a
// downloaded file ("0081;<unix time hex>;BrowserGo;"), so Gatekeeper
// checks it on first open. sourceURL is currently not recorded (it would
// go to the LaunchServices quarantine database). File systems without
// extended attributes are not an error.
func SetQuarantine(path, sourceURL string) (err error) {
	if err := checkShellPath(path); err != nil {
		return err
	}
	if err := loadXattr(); err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("darwin: setxattr: %v", r)
		}
	}()
	val := []byte(fmt.Sprintf("0081;%08x;BrowserGo;", time.Now().Unix()))
	runtime.LockOSThread() // errno is per thread
	defer runtime.UnlockOSThread()
	r := libcSetxattr(path, "com.apple.quarantine", unsafe.Pointer(&val[0]), uintptr(len(val)), 0, 0)
	runtime.KeepAlive(val)
	if r == 0 {
		return nil
	}
	var errno syscall.Errno
	if p := libcErrnoAddr(); p != nil {
		errno = syscall.Errno(*(*int32)(p))
	}
	if errno == syscall.ENOTSUP || errno == syscall.EPERM {
		return nil // no extended attributes here: best effort
	}
	if errno == 0 {
		return fmt.Errorf("darwin: setxattr %s failed", path)
	}
	return fmt.Errorf("darwin: setxattr %s: %w", path, errno)
}
