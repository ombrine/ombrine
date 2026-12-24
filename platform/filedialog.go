package platform

import "browser/platform/internal/ptypes"

// ErrNoFileDialog is the error of a file dialog that no backend can show:
// callers then use their own (in-browser) dialog.
var ErrNoFileDialog = ptypes.ErrNoFileDialog

// systemFileDialogs are the dialogs used for windows that do not
// implement FileDialoger (the XDG desktop portal on Linux/BSD, set by
// filedialog_unix.go). parent is the window's PortalParent ("" if none).
var (
	systemOpenFileDialog func(parent string, opts OpenFileOptions, reply func([]string, error))
	systemSaveFileDialog func(parent string, opts SaveFileOptions, reply func(string, error))
)

// OpenFileDialog shows the system's open-file dialog for win: the
// window's own (FileDialoger: macOS NSOpenPanel, Windows IFileOpenDialog)
// or the XDG desktop portal's FileChooser. It does not block; reply runs
// exactly once, later, on any goroutine, with the chosen absolute paths
// (none: cancelled) or ErrNoFileDialog (or another error) when no dialog
// could be shown. win may be nil.
func OpenFileDialog(win Window, opts OpenFileOptions, reply func(paths []string, err error)) {
	if fd, ok := win.(FileDialoger); ok {
		fd.OpenFileDialog(opts, reply)
		return
	}
	if systemOpenFileDialog != nil {
		systemOpenFileDialog(portalParent(win), opts, reply)
		return
	}
	go reply(nil, ErrNoFileDialog)
}

// SaveFileDialog is OpenFileDialog's counterpart for choosing where to
// save a file (macOS NSSavePanel, Windows IFileSaveDialog, portal
// SaveFile). The dialog itself asks before replacing an existing file.
func SaveFileDialog(win Window, opts SaveFileOptions, reply func(path string, err error)) {
	if fd, ok := win.(FileDialoger); ok {
		fd.SaveFileDialog(opts, reply)
		return
	}
	if systemSaveFileDialog != nil {
		systemSaveFileDialog(portalParent(win), opts, reply)
		return
	}
	go reply("", ErrNoFileDialog)
}

func portalParent(win Window) string {
	if p, ok := win.(PortalParenter); ok {
		return p.PortalParent()
	}
	return ""
}
