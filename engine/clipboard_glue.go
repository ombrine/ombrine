package engine

import "sync"

// webapi.ClipboardHost and webapi.UserActivationHost: navigator.clipboard
// and execCommand('copy'/'cut') write through Config.Clipboard (the
// platform clipboard), or an in-process clipboard when the page has none
// (headless). Reads are not granted: webHost does not implement
// webapi.ClipboardReadPermitter until the UI has a permission prompt
// (engine/TODO.md), so pages cannot read what the user copied elsewhere.

// pageClipboard is the clipboard of pages without a platform clipboard.
var pageClipboard struct {
	sync.Mutex
	text string
}

func (h webHost) WriteClipboard(text string) error {
	if cb := h.ds.p.cfg.Clipboard; cb != nil {
		return cb.WriteClipboard(text)
	}
	pageClipboard.Lock()
	pageClipboard.text = text
	pageClipboard.Unlock()
	return nil
}

func (h webHost) ReadClipboard() (string, error) {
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
