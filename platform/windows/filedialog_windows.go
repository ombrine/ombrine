//go:build windows

package windows

// Native file dialogs (ptypes.FileDialoger): IFileOpenDialog and
// IFileSaveDialog (the Vista+ common item dialogs) through raw COM
// vtables. IModalWindow::Show blocks its thread until the dialog closes,
// so each dialog runs on its own goroutine locked to an OS thread with a
// single-threaded COM apartment; the window (owner) keeps pumping its own
// messages and is disabled by the dialog while it is open, which makes the
// dialog modal to it (Chromium runs its dialogs the same way).

import (
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"browser/platform/internal/ptypes"
)

var (
	shell32 = syscall.NewLazyDLL("shell32.dll")

	procSHCreateItemFromParsingName = shell32.NewProc("SHCreateItemFromParsingName")
)

var (
	clsidFileOpenDialog = mkCapGUID(0xDC1C5A9C, 0xE88A, 0x4DDE, 0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7)
	clsidFileSaveDialog = mkCapGUID(0xC0B4E2F3, 0xBA21, 0x4773, 0x8D, 0xBA, 0x33, 0x5E, 0xC9, 0x46, 0xEB, 0x8B)
	iidIFileOpenDialog  = mkCapGUID(0xD57C7288, 0xD4AD, 0x4768, 0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60)
	iidIFileSaveDialog  = mkCapGUID(0x84BCCD23, 0x5FDE, 0x4CDB, 0xAE, 0xA4, 0xAF, 0x64, 0xB8, 0x3D, 0x78, 0xAB)
	iidIShellItem       = mkCapGUID(0x43826D1E, 0xE718, 0x42EE, 0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE)
)

const (
	fosOverwritePrompt  = 0x00000002
	fosNoChangeDir      = 0x00000008
	fosPickFolders      = 0x00000020
	fosForceFileSystem  = 0x00000040
	fosAllowMultiselect = 0x00000200
	fosPathMustExist    = 0x00000800
	fosFileMustExist    = 0x00001000

	sigdnFileSysPath     = 0x80058000
	clsctxInprocServer   = 1
	coinitDisableOLE1DDE = 0x4
)

// comdlgFilterSpec is COMDLG_FILTERSPEC.
type comdlgFilterSpec struct{ name, spec *uint16 }

// dialogsOpen counts running dialogs (bounded by maxDialogsOpen); dlgBusy
// marks windows that have one open.
var (
	dialogsOpen atomic.Int32
	dlgBusyMu   sync.Mutex
	dlgBusy     = map[*Window]bool{}
)

// OpenFileDialog shows an IFileOpenDialog owned by the window.
func (w *Window) OpenFileDialog(opts ptypes.OpenFileOptions, reply func([]string, error)) {
	w.runDialog(func(owner uintptr) ([]string, error) { return showOpenDialog(owner, opts) },
		func(p []string, err error) { reply(p, err) })
}

// SaveFileDialog shows an IFileSaveDialog owned by the window; it asks
// before replacing an existing file.
func (w *Window) SaveFileDialog(opts ptypes.SaveFileOptions, reply func(string, error)) {
	w.runDialog(func(owner uintptr) ([]string, error) {
		p, err := showSaveDialog(owner, opts)
		if p == "" {
			return nil, err
		}
		return []string{p}, err
	}, func(p []string, err error) {
		if len(p) > 0 {
			reply(p[0], err)
			return
		}
		reply("", err)
	})
}

// runDialog runs show on a new STA thread and replies once, always
// asynchronously. A window with a dialog already open gets "cancelled"
// for further requests (a second modal dialog would only be confusing).
func (w *Window) runDialog(show func(owner uintptr) ([]string, error), reply func([]string, error)) {
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed {
		go reply(nil, ErrClosed)
		return
	}
	dlgBusyMu.Lock()
	if dlgBusy[w] {
		dlgBusyMu.Unlock()
		go reply(nil, nil)
		return
	}
	if dialogsOpen.Add(1) > maxDialogsOpen {
		dialogsOpen.Add(-1)
		dlgBusyMu.Unlock()
		go reply(nil, errDialogBusy)
		return
	}
	dlgBusy[w] = true
	dlgBusyMu.Unlock()
	go func() {
		var paths []string
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					w.notePanic(r)
					paths, err = nil, ptypes.ErrNoFileDialog
				}
			}()
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
			if failed(hr) {
				_, err = dialogError("CoInitializeEx", hr)
				return
			}
			defer procCoUninitialize.Call()
			paths, err = show(w.hwnd)
		}()
		dlgBusyMu.Lock()
		delete(dlgBusy, w)
		dialogsOpen.Add(-1)
		dlgBusyMu.Unlock()
		reply(paths, err)
	}()
}

// newFileDialog creates the dialog object and applies the common
// settings: options, title, initial folder, file types.
func newFileDialog(clsid, iid *capGUID, extra uint32, title, dir string, filters []ptypes.FileFilter) (uintptr, error) {
	var dlg uintptr
	hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(clsid)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&dlg)))
	if failed(hr) || dlg == 0 {
		_, err := dialogError("CoCreateInstance", hr)
		if err == nil {
			err = ptypes.ErrNoFileDialog
		}
		return 0, err
	}
	var fos uint32
	comCall(dlg, vtFDGetOptions, uintptr(unsafe.Pointer(&fos)))
	fos |= fosForceFileSystem | fosNoChangeDir | extra
	if hr := comCall(dlg, vtFDSetOptions, uintptr(fos)); failed(hr) {
		_, err := dialogError("SetOptions", hr)
		comRelease(&dlg)
		return 0, err
	}
	if title != "" {
		t := utf16Ptr(title, 256)
		comCall(dlg, vtFDSetTitle, uintptr(unsafe.Pointer(t)))
		runtime.KeepAlive(t)
	}
	if dir != "" {
		if item := shellItemFromPath(dir); item != 0 {
			comCall(dlg, vtFDSetFolder, item)
			comRelease(&item)
		}
	}
	if extra&fosPickFolders == 0 {
		specs := buildFilterSpecs(filters)
		cs := make([]comdlgFilterSpec, len(specs))
		for i, s := range specs {
			cs[i] = comdlgFilterSpec{utf16Ptr(s.Name, maxFilterNameLen), utf16Ptr(s.Spec, maxFilterSpecLen)}
		}
		comCall(dlg, vtFDSetFileTypes, uintptr(len(cs)), uintptr(unsafe.Pointer(&cs[0])))
		comCall(dlg, vtFDSetFileTypeIndex, 1) // 1-based
		runtime.KeepAlive(cs)
	}
	return dlg, nil
}

// shellItemFromPath returns an IShellItem for an existing folder, or 0.
func shellItemFromPath(p string) uintptr {
	if p == "" || len(p) > maxDialogPathLen {
		return 0
	}
	var item uintptr
	s := utf16Ptr(p, maxDialogPathLen)
	hr, _, _ := procSHCreateItemFromParsingName.Call(uintptr(unsafe.Pointer(s)), 0,
		uintptr(unsafe.Pointer(&iidIShellItem)), uintptr(unsafe.Pointer(&item)))
	runtime.KeepAlive(s)
	if failed(hr) {
		return 0
	}
	return item
}

// shellItemPath returns an IShellItem's file-system path ("" if it has
// none, e.g. a virtual folder).
func shellItemPath(item uintptr) string {
	var p uintptr
	if hr := comCall(item, vtSIGetDisplayName, sigdnFileSysPath, uintptr(unsafe.Pointer(&p))); failed(hr) || p == 0 {
		return ""
	}
	s := utf16PtrToString(p, maxDialogPathLen)
	procCoTaskMemFree.Call(p)
	return s
}

// showModal runs IModalWindow::Show; it reports cancelled for the user
// closing the dialog.
func showModal(dlg, owner uintptr) (cancelled bool, err error) {
	hr := comCall(dlg, vtFDShow, owner)
	return dialogError("Show", hr)
}

func showOpenDialog(owner uintptr, opts ptypes.OpenFileOptions) ([]string, error) {
	extra := uint32(fosPathMustExist | fosFileMustExist)
	if opts.Directory {
		extra = fosPickFolders | fosPathMustExist
	} else if opts.Multiple {
		extra |= fosAllowMultiselect
	}
	dlg, err := newFileDialog(&clsidFileOpenDialog, &iidIFileOpenDialog, extra, opts.Title, opts.Dir, opts.Filters)
	if err != nil {
		return nil, err
	}
	defer comRelease(&dlg)
	if cancelled, err := showModal(dlg, owner); cancelled || err != nil {
		return nil, err
	}
	var out []string
	if opts.Multiple && !opts.Directory {
		var arr uintptr
		if hr := comCall(dlg, vtFODGetResults, uintptr(unsafe.Pointer(&arr))); failed(hr) || arr == 0 {
			_, err := dialogError("GetResults", hr)
			return nil, err
		}
		defer comRelease(&arr)
		var n uint32
		comCall(arr, vtSIAGetCount, uintptr(unsafe.Pointer(&n)))
		for i := uint32(0); i < n && i < maxDialogResults; i++ {
			var item uintptr
			if hr := comCall(arr, vtSIAGetItemAt, uintptr(i), uintptr(unsafe.Pointer(&item))); failed(hr) || item == 0 {
				continue
			}
			if p := shellItemPath(item); p != "" {
				out = append(out, p)
			}
			comRelease(&item)
		}
		return out, nil
	}
	var item uintptr
	if hr := comCall(dlg, vtFDGetResult, uintptr(unsafe.Pointer(&item))); failed(hr) || item == 0 {
		_, err := dialogError("GetResult", hr)
		return nil, err
	}
	defer comRelease(&item)
	if p := shellItemPath(item); p != "" {
		out = append(out, p)
	}
	return out, nil
}

func showSaveDialog(owner uintptr, opts ptypes.SaveFileOptions) (string, error) {
	dlg, err := newFileDialog(&clsidFileSaveDialog, &iidIFileSaveDialog,
		fosOverwritePrompt|fosPathMustExist, opts.Title, opts.Dir, opts.Filters)
	if err != nil {
		return "", err
	}
	defer comRelease(&dlg)
	if name := cleanDialogName(opts.Name); name != "" {
		n := utf16Ptr(name, 260)
		comCall(dlg, vtFDSetFileName, uintptr(unsafe.Pointer(n)))
		runtime.KeepAlive(n)
	}
	if ext := defaultExtension(opts); ext != "" {
		e := utf16Ptr(ext, 16)
		comCall(dlg, vtFDSetDefaultExtension, uintptr(unsafe.Pointer(e)))
		runtime.KeepAlive(e)
	}
	if cancelled, err := showModal(dlg, owner); cancelled || err != nil {
		return "", err
	}
	var item uintptr
	if hr := comCall(dlg, vtFDGetResult, uintptr(unsafe.Pointer(&item))); failed(hr) || item == 0 {
		_, err := dialogError("GetResult", hr)
		return "", err
	}
	defer comRelease(&item)
	return shellItemPath(item), nil
}
