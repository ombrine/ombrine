package ui

import (
	"math"
	"sync"

	"browser/a11y"
	"browser/engine"
	"browser/internal/brand"
	"browser/internal/geom"
	"browser/internal/i18n"
)

// The "Private" label of a private window: right of the shield in the
// toolbar, as Chromium's "Incognito" chip (windows.go opens private
// windows; theme.go gives them the private theme). The window title
// says it too.

// privLabelW is the toolbar width the label takes (chrome px).
const privLabelW = 86.0

// privateLabelShown reports whether the window shows the label: every
// private window (Ctrl+Shift+N, or a -private run). The slot shows the
// container of a container tab otherwise (containers.go).
func (b *Browser) privateLabelShown() bool {
	if b.cfg.Private {
		return true
	}
	_, ok := b.curContainer()
	return ok
}

// privateLabelSpace is the toolbar width the label takes (0: none): a
// container's label is as wide as its name needs (within limits, then
// the name ends with an ellipsis).
func (b *Browser) privateLabelSpace() float64 {
	if !b.privateLabelShown() {
		return 0
	}
	if !b.cfg.Private {
		if c, ok := b.curContainer(); ok {
			return b.containerLabelW(engine.ContainerName(c))
		}
	}
	return privLabelW
}

// ctrLabelCache remembers the last measured container label (the layout
// asks on every toolbar hit test and paint).
var ctrLabelCache struct {
	sync.Mutex
	name string
	w    float64
}

// containerLabelW is the toolbar slot of a container label showing name.
func (b *Browser) containerLabelW(name string) float64 {
	ctrLabelCache.Lock()
	defer ctrLabelCache.Unlock()
	if ctrLabelCache.name == name && ctrLabelCache.w > 0 {
		return ctrLabelCache.w
	}
	// slot = 3 px margins around the pill; the pill: dot (25 px) + name + 10
	w := math.Round(math.Max(70, math.Min(150, b.painter(nil).measure(clipRunes(name, 60))+41)))
	ctrLabelCache.name, ctrLabelCache.w = name, w
	return w
}

// privateLabelRect is the label, right of the star and the shield.
func (b *Browser) privateLabelRect() geom.Rect { return b.toolbarItemRect(tbPrivate) } // toolbar_layout.go

// paintPrivateLabel draws the label: a glasses glyph and "Private".
func (b *Browser) paintPrivateLabel(p *painter) {
	if !b.privateLabelShown() || !b.chromeShown() {
		return
	}
	r := b.privateLabelRect()
	if !b.cfg.Private {
		if c, ok := b.curContainer(); ok {
			b.paintContainerLabel(p, r, c) // containers.go
		}
		return
	}
	p.round(r, r.H()/2, colSurface)
	cx, cy := r.Min.X+16, r.Min.Y+r.H()/2
	// hat brim and crown over two lenses (Chromium's incognito glyph)
	p.round(geom.RectXYWH(cx-7, cy-4, 14, 1.6), 0.8, colText)
	p.round(geom.RectXYWH(cx-4.5, cy-8, 9, 4.5), 1.5, colText)
	p.strokeRound(geom.RectXYWH(cx-7, cy+0.5, 5.5, 5.5), 2.75, 1.4, colText)
	p.strokeRound(geom.RectXYWH(cx+1.5, cy+0.5, 5.5, 5.5), 2.75, 1.4, colText)
	p.line(cx-1.5, cy+3, cx+1.5, cy+3, 1.2, colText)
	p.text(i18n.T("private.label", "Private"), r.Min.X+29, p.baseline(r.Min.Y, r.H()), r.Max.X-r.Min.X-31, colText)
}

// windowTitleSuffix is appended to the window title.
func (b *Browser) windowTitleSuffix() string {
	if b.cfg.Private {
		return " — " + i18n.T("private.title_suffix", "{brand} (Private)", "brand", brand.Name)
	}
	return " — " + brand.Name
}

// privateLabelAX is the label's accessibility node (static text).
func (b *Browser) privateLabelAX() a11y.Node {
	name := i18n.T("private.ax_window", "Private window")
	if c, ok := b.curContainer(); ok && !b.cfg.Private {
		name = i18n.T("private.ax_container", "{name} container", "name", engine.ContainerName(c)) // containers.go
	}
	return a11y.Node{ID: axPrivate, Parent: axToolbar, Role: a11y.RoleStaticText, Name: name,
		NameFrom: a11y.NameFromContents, Bounds: b.dev(b.privateLabelRect()), States: a11y.StateShowing}
}
