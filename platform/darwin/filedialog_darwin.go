//go:build darwin && !ios

package darwin

// Native file dialogs: NSOpenPanel / NSSavePanel as sheets on the window
// (ptypes.FileDialoger). The panel runs on the main thread; the reply
// runs on a new goroutine once the sheet ends, or as a cancellation when
// the window closes first.

import (
	"errors"

	"browser/internal/i18n"
	"browser/platform/internal/ptypes"
)

const (
	nsModalResponseOK = 1
	sigBlockModal     = "v@?q" // void (^)(NSModalResponse)
)

var _ ptypes.FileDialoger = (*Window)(nil)

// OpenFileDialog shows an NSOpenPanel sheet (files, several files, or
// one folder).
func (w *Window) OpenFileDialog(opts ptypes.OpenFileOptions, reply func(paths []string, err error)) {
	r := onceReply(reply)
	done, ok := w.dialogs.add(func() { r(nil, nil) })
	if !ok {
		r(nil, ErrClosed)
		return
	}
	err := mainSync(func() {
		panel := msg(class("NSOpenPanel"), "openPanel")
		if panel == 0 {
			done()
			r(nil, ptypes.ErrNoFileDialog)
			return
		}
		msg(panel, "setCanChooseFiles:", !opts.Directory)
		msg(panel, "setCanChooseDirectories:", opts.Directory)
		msg(panel, "setAllowsMultipleSelection:", opts.Multiple && !opts.Directory)
		msg(panel, "setResolvesAliases:", true)
		if opts.Directory {
			msg(panel, "setCanCreateDirectories:", true)
			msg(panel, "setPrompt:", nsString(i18n.T("darwin_filedialog.upload", "Upload")))
		}
		configurePanel(panel, opts.Title, opts.Dir, opts.Filters)
		w.runPanel(panel, done, func(ok bool) {
			if !ok {
				r(nil, nil)
				return
			}
			var paths []string
			for _, u := range nsArray(msg(panel, "URLs"), ptypes.MaxDragFiles) {
				if msgBool(u, "isFileURL") {
					paths = append(paths, goString(msg(u, "path")))
				}
			}
			r(cleanDialogPaths(paths), nil)
		})
	})
	if err != nil {
		done()
		r(nil, errors.Join(ptypes.ErrNoFileDialog, err))
	}
}

// SaveFileDialog shows an NSSavePanel sheet; the panel itself asks
// before replacing an existing file.
func (w *Window) SaveFileDialog(opts ptypes.SaveFileOptions, reply func(path string, err error)) {
	r := onceReply(reply)
	done, ok := w.dialogs.add(func() { r("", nil) })
	if !ok {
		r("", ErrClosed)
		return
	}
	err := mainSync(func() {
		panel := msg(class("NSSavePanel"), "savePanel")
		if panel == 0 {
			done()
			r("", ptypes.ErrNoFileDialog)
			return
		}
		msg(panel, "setCanCreateDirectories:", true)
		msg(panel, "setExtensionHidden:", false)
		if opts.Name != "" {
			msg(panel, "setNameFieldStringValue:", nsString(truncateUTF8(FilterText(opts.Name), 1024)))
		}
		configurePanel(panel, opts.Title, opts.Dir, opts.Filters)
		w.runPanel(panel, done, func(ok bool) {
			if !ok {
				r("", nil)
				return
			}
			u := msg(panel, "URL")
			if u == 0 || !msgBool(u, "isFileURL") {
				r("", nil)
				return
			}
			p := cleanDialogPaths([]string{goString(msg(u, "path"))})
			if len(p) == 0 {
				r("", nil)
				return
			}
			r(p[0], nil)
		})
	})
	if err != nil {
		done()
		r("", errors.Join(ptypes.ErrNoFileDialog, err))
	}
}

// configurePanel sets the title, initial folder and allowed types
// (main thread, inside a pool).
func configurePanel(panel uintptr, title, dir string, filters []ptypes.FileFilter) {
	if title != "" {
		t := nsString(truncateUTF8(FilterText(title), 512))
		msg(panel, "setTitle:", t)
		msg(panel, "setMessage:", t) // sheets show the message, not the title
	}
	if dir != "" {
		if u := msg(class("NSURL"), "fileURLWithPath:isDirectory:", nsString(dir), true); u != 0 {
			msg(panel, "setDirectoryURL:", u)
		}
	}
	if exts := panelExtensions(filters); len(exts) > 0 {
		arr := msg(class("NSMutableArray"), "array")
		for _, e := range exts {
			msg(arr, "addObject:", nsString(e))
		}
		// allowedFileTypes is deprecated (macOS 12) in favour of
		// allowedContentTypes (UTType), but still honoured; extensions
		// map directly onto it.
		msg(panel, "setAllowedFileTypes:", arr)
	}
}

// runPanel shows the panel as a sheet on the window (or app-modal when
// that is not possible) and calls end(ok) on the main thread when the
// user is done. done unregisters the dialog from the window.
func (w *Window) runPanel(panel uintptr, done func(), end func(ok bool)) {
	finish := func(resp int64) {
		done()
		_ = guarded("file dialog", func() { end(resp == nsModalResponseOK) })
	}
	if w.nswin != 0 && loadCapture() == nil { // blocks live with the capture bindings
		msg(panel, "retain") // until the sheet ends
		blk, err := newBlock(sigBlockModal, func(a1, _, _ uintptr) {
			defer msg(panel, "release")
			finish(int64(a1))
		})
		if err == nil {
			msg(panel, "beginSheetModalForWindow:completionHandler:", w.nswin, blk)
			blockReleaseFn(blk)
			return
		}
		msg(panel, "release")
	}
	// Fallback: an app-modal panel (nested run loop; main-queue tasks keep
	// running in the modal mode).
	finish(int64(msg(panel, "runModal")))
}
