package engine

import (
	"browser/css"
	"browser/dom"
	"browser/js"
	"browser/webapi"
)

// Fullscreen API (element fullscreen of the top-level document).
//
// webapi only has stubs (requestFullscreen rejects, fullscreenEnabled is
// false), so the engine replaces them on every window it creates
// (installFullscreenAPI) until webapi calls the host methods below
// (webapi/TODO.md "Requests from engine: Fullscreen"). The UI does the
// window part through Config.OnFullscreen and reports the real window
// state with Page.SetFullscreenState. While an element is fullscreen it
// gets the UA :fullscreen styles through a resolver override (dom has no
// :fullscreen state yet).

// installFullscreenAPI overrides webapi's Fullscreen API stubs on w.
func installFullscreenAPI(w *webapi.Window, ds *docState) {
	defer func() { _ = recover() }() // never break window creation
	el, doc := w.Class("Element"), w.Class("Document")
	if el == nil || doc == nil {
		return
	}
	el.Method("requestFullscreen", 0, func(c *webapi.Call) js.Value {
		n := c.Node()
		prom, resolve, reject := w.NewPromise()
		if err := ds.requestFullscreen(n); err != nil {
			reject(w.ErrorValue(err))
		} else {
			resolve(js.Undefined)
		}
		return prom.Value()
	})
	doc.Method("exitFullscreen", 0, func(c *webapi.Call) js.Value {
		prom, resolve, reject := w.NewPromise()
		if c.Doc() != ds.doc || !ds.p.exitFullscreenOf(ds) {
			reject(w.ErrorValue(webapi.TypeErr("Document not active or not in fullscreen")))
		} else {
			resolve(js.Undefined)
		}
		return prom.Value()
	})
	doc.Getter("fullscreenElement", func(c *webapi.Call) js.Value {
		if c.Doc() == ds.doc {
			if n := ds.p.fullscreenElementOf(ds); n != nil {
				return w.Wrap(n)
			}
		}
		return js.Null
	})
	doc.Getter("fullscreen", func(c *webapi.Call) js.Value {
		return js.Bool(c.Doc() == ds.doc && ds.p.fullscreenElementOf(ds) != nil)
	})
	doc.Getter("fullscreenEnabled", func(c *webapi.Call) js.Value {
		return js.Bool(c.Doc() == ds.doc && ds.fullscreenEnabled())
	})
}

// fullscreenEnabled reports whether the document may use the Fullscreen
// API: top-level documents of a page whose UI handles fullscreen.
func (ds *docState) fullscreenEnabled() bool {
	return ds.parent == nil && ds.p.cfg.OnFullscreen != nil && !ds.unloaded
}

// RequestFullscreen, ExitFullscreen and FullscreenElement are the host
// methods webapi should call instead of the engine's overrides.
func (h webHost) RequestFullscreen(el *dom.Node) error { return h.ds.requestFullscreen(el) }

func (h webHost) ExitFullscreen() error {
	if !h.ds.p.exitFullscreenOf(h.ds) {
		return webapi.TypeErr("Document not active or not in fullscreen")
	}
	return nil
}

func (h webHost) FullscreenElement() *dom.Node { return h.ds.p.fullscreenElementOf(h.ds) }

func (h webHost) FullscreenEnabled() bool { return h.ds.fullscreenEnabled() }

// requestFullscreen implements element.requestFullscreen().
func (ds *docState) requestFullscreen(n *dom.Node) error {
	p := ds.p
	switch {
	case !ds.fullscreenEnabled():
		return webapi.TypeErr("Fullscreen is not supported")
	case n == nil || n.Type != dom.ElementNode || !n.IsConnected() || n.OwnerDocument != ds.doc:
		return webapi.TypeErr("Element is not connected")
	case n.Namespace != dom.NamespaceHTML && n.Namespace != dom.NamespaceSVG && n.Namespace != dom.NamespaceMathML:
		return webapi.TypeErr("Element cannot be shown fullscreen")
	case ds != p.cur:
		return webapi.TypeErr("Document not active")
	}
	if p.plat.fsEl == n {
		return nil
	}
	// entering fullscreen (or switching the element) consumes the
	// document's transient activation; after the user left fullscreen a
	// new gesture is needed and re-entry is rate-limited (navui.go)
	if p.plat.fsEl == nil && p.fullscreenReentryBlocked() {
		p.console("error", "Failed to execute 'requestFullscreen' on 'Element': fullscreen was exited by the user too recently.")
		return webapi.TypeErr("Permissions check failed")
	}
	if !ds.consumeActivation() {
		p.console("error", "Failed to execute 'requestFullscreen' on 'Element': API can only be initiated by a user gesture.")
		return webapi.TypeErr("Permissions check failed")
	}
	p.enterFullscreen(ds, n)
	return nil
}

func (p *Page) fullscreenElementOf(ds *docState) *dom.Node {
	if p.plat.fsDoc == ds {
		return p.plat.fsEl
	}
	return nil
}

func (p *Page) enterFullscreen(ds *docState, n *dom.Node) {
	st := &p.plat
	old := st.fsEl
	if old == n {
		return
	}
	st.fsEl, st.fsDoc = n, ds
	p.installFullscreenStyle(ds)
	if old == nil && p.cfg.OnFullscreen != nil {
		p.cfg.OnFullscreen(true, ds.org.Serialize())
	}
	if old != nil && old.IsConnected() && old.OwnerDocument == ds.doc {
		ds.queueFullscreenChange(old)
	}
	ds.queueFullscreenChange(n)
}

// exitFullscreenOf implements document.exitFullscreen() for ds; false if
// ds is not in fullscreen.
func (p *Page) exitFullscreenOf(ds *docState) bool {
	if p.plat.fsEl == nil || p.plat.fsDoc != ds {
		return false
	}
	p.exitFullscreen(true)
	return true
}

// exitFullscreen leaves element fullscreen; notifyUI asks the UI to leave
// window fullscreen too (page-initiated exit, Escape, removed element).
// It returns false if no element was fullscreen.
func (p *Page) exitFullscreen(notifyUI bool) bool {
	st := &p.plat
	el, ds := st.fsEl, st.fsDoc
	if el == nil {
		return false
	}
	st.fsEl, st.fsDoc = nil, nil
	p.removeFullscreenStyle()
	if notifyUI && p.cfg.OnFullscreen != nil {
		org := "null"
		if ds != nil {
			org = ds.org.Serialize()
		}
		p.cfg.OnFullscreen(false, org)
	}
	if ds != nil && !ds.unloaded {
		if el.IsConnected() && el.OwnerDocument == ds.doc {
			ds.queueFullscreenChange(el)
		} else {
			ds.queueFullscreenChange(&ds.doc.Node)
		}
	}
	return true
}

// SetFullscreenState tells the page whether its window is fullscreen
// (after F11, Escape in the UI, or the window manager). Leaving window
// fullscreen exits element fullscreen and fires fullscreenchange;
// entering it is a no-op (a page element only becomes fullscreen through
// requestFullscreen).
func (p *Page) SetFullscreenState(on bool) {
	if on {
		return
	}
	p.post("user-interaction", func() {
		if p.exitFullscreen(false) {
			p.noteUserFullscreenExit() // the user (or the window manager) left fullscreen
		}
	})
}

// queueFullscreenChange fires fullscreenchange at target in a task (it
// bubbles and is composed, so document listeners see it).
func (ds *docState) queueFullscreenChange(target *dom.Node) {
	ds.post("dom-manipulation", func() {
		if target != &ds.doc.Node && !target.IsConnected() {
			target = &ds.doc.Node
		}
		ev := dom.NewEvent("fullscreenchange", true, false)
		ev.Composed = true
		ds.dispatch(target, ev)
	})
}

// installFullscreenStyle makes the resolver of ds apply the UA
// :fullscreen rules to the fullscreen element:
//
//	:not(:root):fullscreen { position: fixed !important; inset: 0 !important;
//	  margin: 0 !important; box-sizing: border-box !important;
//	  min-width: 0 !important; max-width: none !important; min-height: 0 !important;
//	  max-height: none !important; width: 100% !important; height: 100% !important;
//	  transform: none !important; object-fit: contain }
//
// plus the black ::backdrop, approximated by a black background when the
// element has none.
func (p *Page) installFullscreenStyle(ds *docState) {
	st := &p.plat
	if st.fsOverDoc != ds {
		p.removeFullscreenStyle()
		prev := ds.res.Override
		st.fsOverDoc, st.fsPrev = ds, prev
		ds.res.Override = func(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
			if prev != nil {
				if o := prev(n, cs); o != nil {
					cs = o
				}
			}
			if n == nil || n != st.fsEl || n == ds.doc.DocumentElement() {
				return cs
			}
			return fullscreenStyle(cs)
		}
	}
	ds.res.InvalidateStyles()
	ds.resGen++
	p.dirty = true
}

func (p *Page) removeFullscreenStyle() {
	st := &p.plat
	ds := st.fsOverDoc
	if ds == nil {
		return
	}
	ds.res.Override = st.fsPrev
	st.fsOverDoc, st.fsPrev = nil, nil
	if !ds.unloaded {
		ds.res.InvalidateStyles()
		ds.resGen++
		p.dirty = true
	}
}

func fullscreenStyle(cs *css.ComputedStyle) *css.ComputedStyle {
	c := cs.Clone()
	c.Position = css.PositionFixed
	c.Top, c.Right, c.Bottom, c.Left = css.Px(0), css.Px(0), css.Px(0), css.Px(0)
	c.MarginTop, c.MarginRight, c.MarginBottom, c.MarginLeft = css.Px(0), css.Px(0), css.Px(0), css.Px(0)
	c.BoxSizing = css.BoxSizingBorderBox
	c.MinWidth, c.MinHeight = css.Px(0), css.Px(0)
	c.MaxWidth, c.MaxHeight = css.LengthNone, css.LengthNone
	c.Width, c.Height = css.Pct(100), css.Pct(100)
	c.Transform = nil
	c.ZIndex = css.ZIndex{Value: 2147483647}
	c.ObjectFit = css.ObjectFitContain
	hasImage := false
	for _, im := range c.BackgroundImage {
		if im != nil {
			hasImage = true
		}
	}
	if c.BackgroundColor.A == 0 && !hasImage {
		c.BackgroundColor = css.Color{A: 255}
	}
	return c
}
