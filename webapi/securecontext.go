package webapi

import (
	"strings"

	"browser/netload"
)

// SecureContextHost is implemented by hosts that know the window's frame
// tree from the start (the engine): SecureContext reports whether the
// document and every ancestor document are potentially trustworthy (HTML
// "secure context", as in Chrome: an http frame of an http://localhost
// page is not one, nor a data: frame, nor an https frame of an http page).
// NewWindow installs the [SecureContext] interfaces before the embedder
// can link the window to its parent, so without this hook a frame is
// judged by its own URL at install time.
type SecureContextHost interface {
	SecureContext() bool
}

// windowSecureContext is secureContext for a document window: the host's
// answer, else the window and each parent window must be potentially
// trustworthy (about:blank and about:srcdoc by their creator's origin).
func (w *Window) windowSecureContext() bool {
	if sh, ok := w.host.(SecureContextHost); ok {
		return sh.SecureContext()
	}
	t := w
	for i := 0; t != nil; i++ {
		if i >= 32 || !t.selfTrustworthy() {
			return false
		}
		t = t.parentWindow()
	}
	return true
}

// selfTrustworthy reports whether the window's own document is potentially
// trustworthy, ignoring its ancestors.
func (w *Window) selfTrustworthy() bool {
	u := w.docURL()
	if strings.EqualFold(u.Scheme, "about") {
		if o := w.effOrigin(); !o.IsOpaque() {
			ou, err := netload.ParseURL(o.Serialize())
			return err == nil && netload.IsPotentiallyTrustworthy(ou)
		}
	}
	return netload.IsPotentiallyTrustworthy(u)
}
