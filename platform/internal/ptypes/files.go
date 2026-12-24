package ptypes

import "errors"

// Native file dialogs and file drops from other applications.

// FileFilter is one choice of a file dialog's type filter.
type FileFilter struct {
	// Name labels the choice ("Images", "PDF document"). Backends build
	// one from the patterns when it is empty.
	Name string
	// Patterns are glob patterns ("*.png", "*.tar.gz", "*"), matched
	// case-insensitively on the file name.
	Patterns []string
	// MIME are MIME types or wildcards ("image/png", "image/*") when
	// known; backends that filter by type (the XDG portal) use them,
	// others use Patterns.
	MIME []string
}

// OpenFileOptions configure an open-file dialog.
type OpenFileOptions struct {
	Title     string
	Multiple  bool // allow selecting several files
	Directory bool // choose one folder instead of files (webkitdirectory)
	// Filters are the type choices, the first one selected; backends add
	// an "All files" choice after them. Empty: all files.
	Filters []FileFilter
	Dir     string // initial folder; "" is the backend's default
}

// SaveFileOptions configure a save-file dialog.
type SaveFileOptions struct {
	Title   string
	Dir     string // initial folder; "" is the backend's default
	Name    string // suggested file name
	Filters []FileFilter
}

// FileDialoger is optionally implemented by windows that can show the
// system's file dialogs, modal to (attached to) the window.
//
// The calls do not block: reply is called exactly once, later, on any
// goroutine (never from inside the call itself), so callers must not
// hold locks reply needs. A cancelled dialog replies with no paths and a
// nil error; a non-nil error means the dialog could not be shown, and
// callers fall back to their own dialog. Paths are absolute.
type FileDialoger interface {
	OpenFileDialog(opts OpenFileOptions, reply func(paths []string, err error))
	SaveFileDialog(opts SaveFileOptions, reply func(path string, err error))
}

// PortalParenter is optionally implemented by windows that can name
// themselves to xdg-desktop-portal as the parent of its dialogs
// ("x11:<hex XID>" or "wayland:<xdg-foreign handle>"; "" when unknown).
type PortalParenter interface {
	PortalParent() string
}

// ErrNoFileDialog is the error of a file dialog that no backend can show.
var ErrNoFileDialog = errors.New("platform: no system file dialog available")

// DragKind is the phase of an external drag (DragEvent).
type DragKind uint8

const (
	DragEnter DragKind = iota // the drag entered the window
	DragOver                  // it moved over the window
	DragLeave                 // it left the window or was cancelled
	DragDrop                  // it was dropped on the window
)

func (k DragKind) String() string {
	switch k {
	case DragEnter:
		return "enter"
	case DragOver:
		return "over"
	case DragLeave:
		return "leave"
	case DragDrop:
		return "drop"
	}
	return "DragKind(?)"
}

// MaxDragFiles bounds DragEvent.Files; backends drop the rest.
const MaxDragFiles = 1000

// DragEvent reports a drag started in another application (a file
// manager, a text editor) over the window. Backends accept the drag with
// a copy operation when it offers files, URLs or text; the page decides
// what to do with the drop.
//
// Every drag delivers Enter, any number of Over, then Leave or Drop.
type DragEvent struct {
	Kind DragKind
	X, Y int // pointer position, device pixels (not meaningful for Leave)
	Mods Mods
	// HasFiles says that the drag offers local files. Files are their
	// absolute paths (at most MaxDragFiles); backends that only learn
	// them at the drop (XDND, Wayland) leave Files nil before Drop.
	HasFiles bool
	Files    []string
	// Text (text/plain) and URIs (non-file entries of text/uri-list) are
	// filled at Drop, when offered.
	Text string
	URIs []string
}

func (DragEvent) isEvent() {}
