package darwin

// File drops from Finder (no build tag: unit-tested on every OS); the
// NSDraggingDestination methods are in drop_darwin.go.

import (
	"path/filepath"
	"strings"

	"browser/platform/internal/ptypes"
)

// maxDropTextBytes bounds the text/plain of a drop.
const maxDropTextBytes = 1 << 20

// maxDropURIs bounds the non-file URLs of a drop.
const maxDropURIs = 64

// dropURL is one URL read from the dragging pasteboard.
type dropURL struct {
	File bool   // a file URL
	Path string // its path (File)
	URL  string // the absolute URL string (not File)
}

// dragEventFrom builds the DragEvent of a drop: file URLs become Files
// (absolute, cleaned, at most MaxDragFiles), other URLs URIs (at most
// maxDropURIs, length-bounded), text is truncated to maxDropTextBytes.
func dragEventFrom(kind ptypes.DragKind, x, y int, mods ptypes.Mods, hasFiles bool, urls []dropURL, text string) ptypes.DragEvent {
	e := ptypes.DragEvent{Kind: kind, X: x, Y: y, Mods: mods, HasFiles: hasFiles}
	for _, u := range urls {
		switch {
		case u.File:
			if len(e.Files) >= ptypes.MaxDragFiles || u.Path == "" || len(u.Path) > 4096 ||
				!filepath.IsAbs(u.Path) || strings.ContainsRune(u.Path, 0) {
				continue
			}
			e.Files = append(e.Files, filepath.Clean(u.Path))
		case u.URL != "" && len(u.URL) <= 8192 && len(e.URIs) < maxDropURIs:
			e.URIs = append(e.URIs, FilterText(u.URL))
		}
	}
	if len(e.Files) > 0 {
		e.HasFiles = true
	}
	if text != "" {
		e.Text = truncateUTF8(text, maxDropTextBytes)
	}
	return e
}
