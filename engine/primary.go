package engine

import (
	"sync"

	"browser/dom"
	"browser/platform"
)

// PRIMARY selection (X11/Wayland): a non-empty selection made with the
// mouse (drag, double/triple click) or the keyboard (Shift+movement,
// Ctrl+A), in page content or inside a text field, is written to
// Config.Primary when the gesture ends; a collapsed selection does not
// clear it. Middle-click over an editable text field focuses it, moves
// the caret to the pointer and pastes PRIMARY there. Selection owners may
// stall for seconds, so reads and writes never run on the event loop.

const maxPrimaryBytes = 4 << 20

// primaryWriter serializes WritePrimary calls on one goroutine; only the
// most recent pending text is written.
type primaryWriter struct {
	mu      sync.Mutex
	pending *string
	running bool
}

// writePrimary sets the PRIMARY selection to s (asynchronously).
func (p *Page) writePrimary(s string) {
	ps := p.cfg.Primary
	if ps == nil || s == "" {
		return
	}
	if len(s) > maxPrimaryBytes {
		cut := maxPrimaryBytes
		for cut > 0 && s[cut]&0xC0 == 0x80 {
			cut--
		}
		s = s[:cut]
	}
	p.plat.primLast = s
	w := &p.plat.prim
	w.mu.Lock()
	w.pending = &s
	if w.running {
		w.mu.Unlock()
		return
	}
	w.running = true
	w.mu.Unlock()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				w.mu.Lock()
				w.running = false
				w.mu.Unlock()
			}
		}()
		for {
			w.mu.Lock()
			if w.pending == nil {
				w.running = false
				w.mu.Unlock()
				return
			}
			t := *w.pending
			w.pending = nil
			w.mu.Unlock()
			_ = ps.WritePrimary(t)
		}
	}()
}

// selectionText returns the current selection of the keyboard-focused
// document: the selected part of the focused text field (never of a
// password field), else the selected page content.
func (p *Page) selectionText() string {
	ds := p.keyTarget()
	if ds == nil || ds.unloaded {
		return ""
	}
	if f := ds.in.editNode; f != nil && f == ds.doc.Focused() && isTextControl(f) {
		if f.IsHTMLElement("input") && f.InputType() == "password" {
			return ""
		}
		r := ds.syncEdit(f)
		if s0, s1 := ds.in.selection(); s0 < s1 {
			return string(r[s0:s1])
		}
		return ""
	}
	return ds.selectedText()
}

// middlePaste is a pending middle-click paste into a text field.
type middlePaste struct {
	ds *docState
	el *dom.Node
}

// middlePasteTarget returns the editable text field under a middle-button
// press (descending into frames), or nil.
func (p *Page) middlePasteTarget(e platform.MouseEvent) *middlePaste {
	if p.cfg.Primary == nil || p.cur == nil || p.cur.unloaded || p.cur.in.popup != nil {
		return nil
	}
	d := p.cur
	x, y := float64(e.X)/p.dpr, float64(e.Y)/p.dpr
	for i := 0; i < 16; i++ {
		child, r := d.frameAt(x, y)
		if child == nil {
			break
		}
		x -= r.Min.X
		y -= r.Min.Y
		d = child
	}
	n, _ := d.hit(x, y)
	f := focusableAncestor(n)
	if f == nil || !isTextControl(f) || f.IsReadOnly() || f.IsDisabled() {
		return nil
	}
	return &middlePaste{ds: d, el: f}
}

// middlePaste focuses the field, places the caret at the pointer (the
// mouse event was already handled, so the document's pointer position is
// current) and pastes PRIMARY there when the read completes.
func (p *Page) middlePaste(mp *middlePaste) {
	d, f := mp.ds, mp.el
	ps := p.cfg.Primary
	if ps == nil || d.unloaded || !d.current() || !f.IsConnected() {
		return
	}
	if d.parent != nil {
		p.focusDoc = d
	}
	if d.doc.Focused() != f {
		d.focus(f, false)
	}
	if d.in.editNode != f || d.doc.Focused() != f {
		return
	}
	if idx, ok := d.caretFromPoint(f); ok {
		d.in.caret, d.in.anchor = idx, idx
	}
	p.dirty = true
	gen := d.gen
	go func() {
		defer func() { _ = recover() }()
		text, err := ps.ReadPrimary()
		if err != nil || text == "" {
			return
		}
		if len(text) > 1<<20 {
			text = text[:1<<20]
		}
		p.postGen("user-interaction", gen, func() {
			if d.doc.Focused() != f || d.in.editNode != f || !f.IsConnected() {
				return
			}
			r := d.syncEdit(f)
			s0, s1 := d.in.selection()
			d.edit(f, r, text, "insertFromPaste", s0, s1)
		})
	}()
}
