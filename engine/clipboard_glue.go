package engine

import (
	"errors"
	"sync"
)

// webapi.ClipboardHost and webapi.UserActivationHost: navigator.clipboard
// and execCommand('copy'/'cut') write through Config.Clipboard (the
// platform clipboard), or an in-process clipboard when the page has none
// (headless). Reads are not granted: webHost does not implement
// webapi.ClipboardReadPermitter until the UI has a permission prompt
// (engine/TODO.md), so pages cannot read what the user copied elsewhere.
//
// This is the privileged receiver: it checks again that the calling
// document is still the active document of its browsing context (and of
// every ancestor) and is not being unloaded, so a completion that webapi
// authorized earlier cannot reach the system clipboard from a document
// that was navigated away, removed or torn down.

// pageClipboard is the clipboard of pages without a platform clipboard.
var pageClipboard struct {
	sync.Mutex
	text string
}

var errClipboardInactive = errors.New("clipboard: document is not active")

// clipboardAllowed reports whether h's document may use the clipboard.
func (h webHost) clipboardAllowed() bool {
	if h.host == nil || h.ds == nil || !h.ds.current() {
		return false
	}
	for d, i := h.ds, 0; d != nil && i < 64; d, i = d.parent, i+1 {
		if d.unloading {
			return false
		}
	}
	return true
}

func (h webHost) WriteClipboard(text string) error {
	if !h.clipboardAllowed() {
		return errClipboardInactive
	}
	if cb := h.ds.p.cfg.Clipboard; cb != nil {
		return cb.WriteClipboard(text)
	}
	pageClipboard.Lock()
	pageClipboard.text = text
	pageClipboard.Unlock()
	return nil
}

func (h webHost) ReadClipboard() (string, error) {
	if !h.clipboardAllowed() {
		return "", errClipboardInactive
	}
	if cb := h.ds.p.cfg.Clipboard; cb != nil {
		return cb.ReadClipboard()
	}
	pageClipboard.Lock()
	defer pageClipboard.Unlock()
	return pageClipboard.text, nil
}

// HasTransientActivation reports whether the document has transient user
// activation (activation.go).
func (h webHost) HasTransientActivation() bool { return h.ds.hasTransientActivation() }

// HasBeenActive implements webapi.StickyActivationStateHost
// (navigator.userActivation.hasBeenActive).
func (h webHost) HasBeenActive() bool { return h.ds.stickyActivation }
