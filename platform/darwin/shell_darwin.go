//go:build darwin && !ios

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

	"browser/internal/product"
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

// SetQuarantine marks a downloaded file as coming from the web, like
// SetQuarantineFrom without a referrer.
func SetQuarantine(path, sourceURL string) error { return SetQuarantineFrom(path, sourceURL, "") }

// SetQuarantineFrom marks a downloaded file as coming from the web, as
// Safari and Chrome do, so that Gatekeeper checks it on first open and
// can name its origin:
//
//   - [NSURL setResourceValue:forKey:NSURLQuarantinePropertiesKey] with
//     the agent name, type kLSQuarantineTypeWebDownload and the data and
//     origin URLs: LaunchServices writes com.apple.quarantine (with an
//     event UUID) and the matching LSQuarantineEvent database entry;
//   - com.apple.metadata:kMDItemWhereFroms (binary plist [source,
//     referrer]): Finder's "Where from".
//
// When the LaunchServices route fails, com.apple.quarantine is written
// directly ("0081;<time>;<agent>;", no database entry). URLs are
// sanitized (quarantineURL); empty ones (private mode) are left out.
// File systems without extended attributes are not an error.
func SetQuarantineFrom(path, sourceURL, referrerURL string) (err error) {
	if err := checkShellPath(path); err != nil {
		return err
	}
	if err := loadXattr(); err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("darwin: quarantine: %v", r)
		}
	}()
	if froms := whereFroms(sourceURL, referrerURL); len(froms) > 0 {
		if data := whereFromsPlist(froms); len(data) > 0 {
			_ = setxattr(path, "com.apple.metadata:kMDItemWhereFroms", data) // best effort
		}
	}
	if quarantineWithLaunchServices(path, quarantineURL(sourceURL), quarantineURL(referrerURL)) {
		return nil
	}
	return setxattr(path, "com.apple.quarantine", []byte(quarantineValue(product.Name, time.Now())))
}

// setxattr sets an extended attribute; ENOTSUP/EPERM (no extended
// attributes on this file system) are not errors.
func setxattr(path, name string, val []byte) error {
	if len(val) == 0 {
		return nil
	}
	runtime.LockOSThread() // errno is per thread
	defer runtime.UnlockOSThread()
	r := libcSetxattr(path, name, unsafe.Pointer(&val[0]), uintptr(len(val)), 0, 0)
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

var (
	lsOnce sync.Once
	// LaunchServices quarantine keys (CFStringRef) and Foundation's
	// NSURLQuarantinePropertiesKey; 0 when missing.
	lsAgentNameKey, lsTypeKey, lsTypeWebDownload, lsDataURLKey, lsOriginURLKey, nsURLQuarantineKey uintptr
)

func loadLaunchServices() bool {
	lsOnce.Do(func() {
		if load() != nil {
			return
		}
		global := func(lib, name string) uintptr {
			h, err := purego.Dlopen(lib, purego.RTLD_NOW|purego.RTLD_GLOBAL)
			if err != nil {
				return 0
			}
			p, err := purego.Dlsym(h, name)
			if err != nil || p == 0 {
				return 0
			}
			return deref(p)
		}
		const cs = "/System/Library/Frameworks/CoreServices.framework/CoreServices"
		lsAgentNameKey = global(cs, "kLSQuarantineAgentNameKey")
		lsTypeKey = global(cs, "kLSQuarantineTypeKey")
		lsTypeWebDownload = global(cs, "kLSQuarantineTypeWebDownload")
		lsDataURLKey = global(cs, "kLSQuarantineDataURLKey")
		lsOriginURLKey = global(cs, "kLSQuarantineOriginURLKey")
		nsURLQuarantineKey = global(fwFoundation, "NSURLQuarantinePropertiesKey")
	})
	return lsAgentNameKey != 0 && lsTypeKey != 0 && lsTypeWebDownload != 0 && nsURLQuarantineKey != 0
}

// quarantineWithLaunchServices sets the quarantine properties through
// NSURL (which also records the LSQuarantineEvent); false when that is
// not possible.
func quarantineWithLaunchServices(path, dataURL, originURL string) (ok bool) {
	if !loadLaunchServices() {
		return false
	}
	withPool(func() {
		furl := msg(class("NSURL"), "fileURLWithPath:", nsString(path))
		if furl == 0 {
			return
		}
		props := msg(class("NSMutableDictionary"), "dictionary")
		msg(props, "setObject:forKey:", nsString(product.Name), lsAgentNameKey)
		msg(props, "setObject:forKey:", lsTypeWebDownload, lsTypeKey)
		if u := msg(class("NSURL"), "URLWithString:", nsString(dataURL)); dataURL != "" && u != 0 && lsDataURLKey != 0 {
			msg(props, "setObject:forKey:", u, lsDataURLKey)
		}
		if u := msg(class("NSURL"), "URLWithString:", nsString(originURL)); originURL != "" && u != 0 && lsOriginURLKey != 0 {
			msg(props, "setObject:forKey:", u, lsOriginURLKey)
		}
		var nserr uintptr
		ok = msgBool(furl, "setResourceValue:forKey:error:", props, nsURLQuarantineKey, unsafe.Pointer(&nserr))
	})
	return ok
}

// whereFromsPlist encodes the kMDItemWhereFroms list as a binary plist.
func whereFromsPlist(froms []string) (out []byte) {
	withPool(func() {
		arr := msg(class("NSMutableArray"), "array")
		for _, f := range froms {
			msg(arr, "addObject:", nsString(f))
		}
		const nsPropertyListBinaryFormat = 200
		var nserr uintptr
		data := msg(class("NSPropertyListSerialization"), "dataWithPropertyList:format:options:error:",
			arr, uint64(nsPropertyListBinaryFormat), uint64(0), unsafe.Pointer(&nserr))
		if data == 0 {
			return
		}
		n := int(msg(data, "length"))
		if n <= 0 || n > 64<<10 {
			return
		}
		if p := sendPtr(data, sel("bytes")); p != nil {
			out = append([]byte(nil), unsafe.Slice((*byte)(p), n)...)
		}
	})
	return out
}
