package engine

import (
	"image"
	"strings"

	"browser/css"
	"browser/dom"
	htmlp "browser/html"
	"browser/internal/origin"
	"browser/webapi"
)

// The webapi glue: the engine's script window is a *webapi.Window whose
// Host is the engine's per-document host.

func init() {
	windowFactory = newWebWindow
	AdaptEvent = adaptEvent
}

type webWindow struct {
	*webapi.Window
	h *host
}

func newWebWindow(h *host) scriptWindow {
	p := h.ds.p
	w := webapi.NewWindow(webHost{h}, webapi.Options{
		TimeLimit:        p.cfg.ScriptTimeLimit,
		UserAgent:        p.loader.UserAgent,
		DevicePixelRatio: p.dpr,
	})
	ds := h.ds
	w.OnScriptInserted = func(el *dom.Node) { ds.prepareScript(el, false) }
	w.OnImageRequest = func(el *dom.Node) { ds.updateImage(el) }
	w.OnStylesheetChange = func(el *dom.Node) { ds.linkChanged(el) }
	if ds.parent != nil {
		var pw *webapi.Window
		if x, ok := ds.parent.win.(*webWindow); ok {
			pw = x.Window
		}
		w.SetFrameParent(pw, ds.frameEl)
	}
	w.SetEffectiveOrigin(ds.org)
	installFullscreenAPI(w, ds) // fullscreen.go (until webapi has host hooks)
	return &webWindow{Window: w, h: h}
}

// FrameWindow, FrameDocument and FrameOriginKey implement
// webapi.FrameHost (iframe.contentWindow/contentDocument, window.frames).
func (h webHost) FrameWindow(el *dom.Node) *webapi.Window {
	if c := h.ds.frames[el]; c != nil && !c.unloaded {
		if w, ok := c.win.(*webWindow); ok {
			return w.Window
		}
	}
	return nil
}

func (h webHost) FrameDocument(el *dom.Node) *dom.Document {
	if c := h.ds.frames[el]; c != nil && !c.unloaded {
		return c.doc
	}
	return nil
}

func (h webHost) FrameOriginKey(el *dom.Node) string {
	if c := h.ds.frames[el]; c != nil && !c.unloaded {
		return c.originKey()
	}
	return ""
}

func (w *webWindow) CanvasBitmap(n *dom.Node) *image.RGBA {
	if cb, ok := any(w.Window).(interface {
		CanvasBitmap(n *dom.Node) *image.RGBA
	}); ok {
		return cb.CanvasBitmap(n)
	}
	return nil
}

func (w *webWindow) SetParser(p *htmlp.Parser) { w.Window.SetParser(p) }

// FirePopState is used by same-document history traversal.
func (w *webWindow) FirePopStateURL(state any, newURL string) { w.Window.PopState(state, newURL) }

func (w *webWindow) FireScroll(n *dom.Node) { w.Window.FireScroll(n) }

// webHost adapts *host to webapi.Host and its optional extensions.
type webHost struct{ *host }

func (h webHost) PushState(state any, title, url string, replace bool) {
	_ = h.host.PushState(state, title, url, replace)
}

func (h webHost) Storage(session bool) webapi.Storage {
	if s := h.host.Storage(session); s != nil {
		return s
	}
	return nil // no typed nil in the interface: opaque origins have no storage
}

// StorageBucket implements webapi.StorageBucketHost: the document's
// partitioned storage bucket (IndexedDB, navigator.storage), nil for
// opaque origins.
func (h webHost) StorageBucket() webapi.StorageBucket {
	if b := h.host.StorageBucket(); b != nil {
		return b
	}
	return nil // no typed nil in the interface
}

// Origin implements webapi.OriginHost: the document's effective origin.
func (h webHost) Origin() origin.Origin { return h.ds.org }

func (h webHost) SubmitForm(s webapi.FormSubmission) {
	ds := h.ds
	if strings.EqualFold(s.Method, "post") {
		h.host.navigatePostTarget(s.Action, s.Body, s.ContentType, s.Target)
		return
	}
	ds.navigateNamed(s.Target, navRequest{url: s.Action})
}

// NavigateFrom implements webapi.CrossNavigator: a script of source's
// window navigates this document's browsing context (cross-origin
// location assignment). An unknown source fails closed.
func (h webHost) NavigateFrom(source webapi.Host, rawURL string, replace bool) {
	src, ok := source.(webHost)
	if !ok || src.host == nil {
		return
	}
	src.ds.navigateFrom(h.ds, rawURL, replace)
}

// NavigateTarget implements webapi.TargetNavigator (form GET submission
// with a target).
func (h webHost) NavigateTarget(rawURL, target string, replace bool) {
	h.ds.navigateNamed(target, navRequest{url: rawURL, replace: replace})
}

// OpenWindow implements webapi.WindowOpener (window.open): the URL is
// navigated in the named browsing context like a link with that target
// (navigation authority, javascript: rules); "_blank" and unknown names
// open a new tab through openTab (sandbox popup rules, popup blocking).
func (h webHost) OpenWindow(rawURL, target string) {
	if strings.TrimSpace(rawURL) == "" {
		rawURL = "about:blank"
	}
	if target == "" {
		target = "_blank"
	}
	h.ds.navigateNamed(target, navRequest{url: rawURL})
}

// ImageOriginClean implements webapi.ImageProvenancer from the provenance
// recorded when the element's current image was fetched.
func (h webHost) ImageOriginClean(n *dom.Node) (clean, known bool) { return h.ds.imageOriginClean(n) }

// SheetOriginClean implements webapi.SheetProvenancer.
func (h webHost) SheetOriginClean(link *dom.Node) (clean, known bool) {
	return h.ds.sheetOriginClean(link)
}

// StyleSheetOriginClean implements webapi.StyleSheetProvenancer from the
// provenance recorded for the sheet object (<link> or @import load).
func (h webHost) StyleSheetOriginClean(sheet *css.Stylesheet) (clean, known bool) {
	return h.ds.styleSheetOriginClean(sheet)
}

func (h webHost) FocusChanged(el *dom.Node) { h.ds.focusChangedByScript(el) }

// ImageState reports the request state of an <img> (img.complete,
// decode(), drawImage of broken images).
func (h webHost) ImageState(n *dom.Node) webapi.ImageState {
	switch h.ds.imageState(n) {
	case imgLoading:
		return webapi.ImageLoading
	case imgOK:
		return webapi.ImageAvailable
	case imgBroken:
		return webapi.ImageBroken
	}
	return webapi.ImageUnknown
}

// adaptEvent converts the engine's event details to webapi.EventData.
func adaptEvent(ev *dom.Event) {
	switch d := ev.Detail.(type) {
	case *MouseDetail:
		ev.Detail = &webapi.EventData{
			Detail: d.Detail, ScreenX: d.ScreenX, ScreenY: d.ScreenY, ClientX: d.ClientX, ClientY: d.ClientY,
			MovementX: d.MovementX, MovementY: d.MovementY, Button: d.Button, Buttons: d.Buttons,
			CtrlKey: d.Ctrl, ShiftKey: d.Shift, AltKey: d.Alt, MetaKey: d.Meta,
			PointerID: d.PointerID, Width: 1, Height: 1, PointerType: d.PointerType, IsPrimary: d.IsPrimary,
			DeltaX: d.DeltaX, DeltaY: d.DeltaY, DeltaZ: d.DeltaZ, DeltaMode: d.DeltaMode,
		}
		if strings.HasPrefix(ev.Type, "pointer") && d.Buttons != 0 {
			ev.Detail.(*webapi.EventData).Pressure = 0.5
		}
	case *DragDetail:
		ev.Detail = &webapi.EventData{
			Detail: d.Detail, ScreenX: d.ScreenX, ScreenY: d.ScreenY, ClientX: d.ClientX, ClientY: d.ClientY,
			Button: d.Button, Buttons: d.Buttons, CtrlKey: d.Ctrl, ShiftKey: d.Shift, AltKey: d.Alt, MetaKey: d.Meta,
			Drag: d.Data,
		}
	case *KeyDetail:
		ev.Detail = &webapi.EventData{Key: d.Key, Code: d.Code, Location: d.Location, Repeat: d.Repeat,
			CtrlKey: d.Ctrl, ShiftKey: d.Shift, AltKey: d.Alt, MetaKey: d.Meta, KeyCode: d.KeyCode, CharCode: d.CharCode,
			IsComposing: d.IsComposing}
	case *CompositionDetail:
		ev.Detail = &webapi.EventData{Data: d.Data, HasData: true}
	case *InputDetail:
		ev.Detail = &webapi.EventData{InputType: d.InputType, Data: d.Data, HasData: d.HasData, IsComposing: d.IsComposing}
	case *HashDetail:
		ev.Detail = &webapi.EventData{OldURL: d.OldURL, NewURL: d.NewURL}
	case *dom.Node:
		if ev.Interface == "SubmitEvent" {
			ev.Detail = &webapi.EventData{Submitter: d}
		}
	case nil:
		if ev.Interface == "FocusEvent" {
			ev.Detail = &webapi.EventData{}
		}
	}
}
