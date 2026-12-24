package engine

import (
	"time"
	"unicode"

	"browser/dom"
)

// TextSettle is what -dump looks at to decide that a page has settled
// after it first went idle (cmd/browser): scripts may navigate right
// after load (a redirect, a reload after a challenge) or keep building
// the page (an app mounting).
type TextSettle struct {
	URL string
	// Navigating: a navigation is pending or the document has not
	// finished loading.
	Navigating bool
	// Fetching: requests of the page are in flight.
	Fetching bool
	// Text counts the letters and digits of the document's text, shadow
	// trees included (at most maxSettleText).
	Text int
	// Timer is the time until the next timer of the document is due, -1
	// without one.
	Timer time.Duration
}

// Bounds of TextSettle's walk.
const (
	maxSettleText  = 1 << 16
	maxSettleNodes = 1 << 17
)

// TextSettle reports the state of the page for -dump's settling.
func (d *Doc) TextSettle() (s TextSettle) {
	s.Timer = -1
	ds := d.ds
	if ds == nil || ds.p == nil {
		return s
	}
	p := ds.p
	p.mu.Lock()
	s.Navigating = p.nav != nil
	p.mu.Unlock()
	s.Fetching = p.fetch.inflight.Load() > 0
	if ds.doc == nil || ds.unloaded {
		s.Navigating = true
		return s
	}
	s.URL = d.URL()
	if !ds.loadFired && !ds.aborted {
		s.Navigating = true
	}
	if ds.win != nil {
		if dl, ok := ds.win.NextTimerDeadline(); ok {
			s.Timer = max(0, time.Until(dl))
		}
	}
	root := ds.doc.Body()
	if root == nil {
		root = ds.doc.DocumentElement()
	}
	k := 0
	root.WalkShadowIncluding(func(n *dom.Node) bool {
		if k++; k > maxSettleNodes || s.Text >= maxSettleText {
			return false
		}
		switch n.Type {
		case dom.TextNode:
			for _, r := range n.Data {
				if unicode.IsLetter(r) || unicode.IsDigit(r) {
					s.Text++
				}
			}
			return false
		case dom.ElementNode:
			if n.Namespace == dom.NamespaceHTML {
				switch n.LocalName {
				case "script", "style", "noscript", "template":
					return false
				}
			}
		}
		return true
	})
	return s
}
