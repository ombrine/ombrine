package webapi

import (
	"math"
	"net"
	"net/url"
	"strings"
	"time"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/js"
	"browser/netload"

	"golang.org/x/net/publicsuffix"
)

// Referrerer is an optional Host extension supplying document.referrer.
type Referrerer interface {
	Referrer() string
}

func (w *Window) installDocument() {
	d := w.DefineClass("Document", "Node", func(c *Call) js.Value {
		nd := dom.NewXMLDocument()
		nd.URL = w.doc.URL
		w.setWrapper(&nd.Node, c.This.Object())
		return js.Undefined
	}, 0)
	doc := func(c *Call) *dom.Document { return c.Doc() }
	d.Getter("implementation", func(c *Call) js.Value { return w.implementation(doc(c)) })
	d.Getter("URL", func(c *Call) js.Value { return Str(doc(c).URL) })
	d.Getter("documentURI", func(c *Call) js.Value { return Str(doc(c).URL) })
	d.Getter("compatMode", func(c *Call) js.Value {
		if doc(c).Mode == dom.Quirks {
			return Str("BackCompat")
		}
		return Str("CSS1Compat")
	})
	cs := func(c *Call) js.Value {
		s := doc(c).CharacterSet
		if s == "" {
			s = "UTF-8"
		}
		return Str(s)
	}
	d.Getter("characterSet", cs)
	d.Getter("charset", cs)
	d.Getter("inputEncoding", cs)
	d.Getter("contentType", func(c *Call) js.Value { return Str(doc(c).ContentType) })
	d.Getter("doctype", func(c *Call) js.Value { return w.Wrap(doc(c).Doctype()) })
	d.Getter("documentElement", func(c *Call) js.Value { return w.Wrap(doc(c).DocumentElement()) })
	d.Method("getElementById", 1, func(c *Call) js.Value { c.Need(1); return w.Wrap(doc(c).GetElementByID(c.Str(0))) })
	d.Method("createElement", 1, func(c *Call) js.Value {
		c.Need(1)
		n, err := doc(c).CreateElementChecked(c.Str(0))
		c.Check(err)
		if o := c.Arg(1).Object(); o != nil {
			if is := c.Get(o, "is"); !is.IsNullish() {
				n.SetAttribute("is", w.toStr(is))
			}
		}
		return w.Wrap(n)
	})
	d.Method("createElementNS", 2, func(c *Call) js.Value {
		c.Need(2)
		ns, _ := c.NullableStr(0)
		n, err := doc(c).CreateElementNS(ns, c.Str(1))
		c.Check(err)
		return w.Wrap(n)
	})
	d.Method("createDocumentFragment", 0, func(c *Call) js.Value { return w.Wrap(doc(c).CreateDocumentFragment()) })
	d.Method("createTextNode", 1, func(c *Call) js.Value { c.Need(1); return w.Wrap(doc(c).CreateTextNode(c.Str(0))) })
	d.Method("createComment", 1, func(c *Call) js.Value { c.Need(1); return w.Wrap(doc(c).CreateComment(c.Str(0))) })
	d.Method("createCDATASection", 1, func(c *Call) js.Value {
		c.Need(1)
		n, err := doc(c).CreateCDATASection(c.Str(0))
		c.Check(err)
		return w.Wrap(n)
	})
	d.Method("createProcessingInstruction", 2, func(c *Call) js.Value {
		c.Need(2)
		n, err := doc(c).CreateProcessingInstruction(c.Str(0), c.Str(1))
		c.Check(err)
		return w.Wrap(n)
	})
	d.Method("createAttribute", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.Str(0)
		if !dom.IsValidAttributeLocalName(name) {
			c.DOMError("InvalidCharacterError", "The attribute name is not valid.")
		}
		dd := doc(c)
		if dd.IsHTML {
			name = strings.ToLower(name)
		}
		return w.newDetachedAttr(dd, "", "", name)
	})
	d.Method("createAttributeNS", 2, func(c *Call) js.Value {
		c.Need(2)
		ns, _ := c.NullableStr(0)
		ns, prefix, local, err := dom.ValidateAndExtract(ns, c.Str(1), false)
		c.Check(err)
		return w.newDetachedAttr(doc(c), ns, prefix, local)
	})
	d.Method("importNode", 1, func(c *Call) js.Value {
		c.Need(1)
		deep := false
		if o := c.Arg(1).Object(); o != nil {
			deep = c.RT.ToBoolean(c.Get(o, "deep"))
		} else {
			deep = c.Bool(1)
		}
		n, err := doc(c).ImportNode(c.NodeArg(0), deep)
		c.Check(err)
		return w.Wrap(n)
	})
	d.Method("adoptNode", 1, func(c *Call) js.Value {
		c.Need(1)
		n, err := doc(c).AdoptNode(c.NodeArg(0))
		c.Check(err)
		return w.Wrap(n)
	})
	d.Method("createEvent", 1, func(c *Call) js.Value {
		c.Need(1)
		key := strings.ToLower(c.Str(0))
		iface, ok := legacyEventInterfaces[key]
		if !ok && key == "touchevent" && w.maxTouchPoints() > 0 {
			// Chromium creates a TouchEvent only where touch events are
			// enabled (feature detection: it throws on a desktop)
			iface, ok = "TouchEvent", true
		}
		if !ok {
			c.DOMError("NotSupportedError", "The provided event type ('"+c.Str(0)+"') is invalid.")
		}
		ev := &dom.Event{Interface: iface, Detail: &EventData{}}
		ev.TimeStamp = w.nowMS()
		return w.wrapEvent(ev)
	})
	d.Method("createRange", 0, func(c *Call) js.Value { return w.wrapRange(doc(c).CreateRange()) })
	d.Method("createNodeIterator", 1, func(c *Call) js.Value {
		c.Need(1)
		return w.newNodeIterator(c, doc(c))
	})
	d.Method("createTreeWalker", 1, func(c *Call) js.Value {
		c.Need(1)
		return w.newTreeWalker(c, doc(c))
	})
	w.parentNodeMixin(d)

	// HTML document extensions (on Document per the HTML spec).
	d.UnforgeableProp("location", func(c *Call) js.Value {
		if doc(c) == w.doc {
			return w.locationObj.Value()
		}
		return js.Null
	}, func(c *Call, v js.Value) {
		if doc(c) == w.doc {
			w.locationObj.Set(c.RT, "href", v)
		}
	})
	d.Prop("domain", func(c *Call) js.Value {
		u, err := netload.ParseURL(doc(c).URL)
		if err != nil || doc(c) == w.doc && w.effOrigin().IsOpaque() {
			return Str("") // an opaque origin has no effective domain
		}
		return Str(u.Hostname())
	}, func(c *Call, v js.Value) {
		w.setDocumentDomain(c, doc(c), w.toStr(v))
	})
	d.Getter("referrer", func(c *Call) js.Value {
		if r, ok := w.host.(Referrerer); ok && doc(c) == w.doc {
			return Str(r.Referrer())
		}
		return Str("")
	})
	d.Prop("cookie", func(c *Call) js.Value {
		w.checkCookieOrigin(c, doc(c), "read")
		return Str(w.getCookie(doc(c)))
	}, func(c *Call, v js.Value) {
		w.checkCookieOrigin(c, doc(c), "set")
		w.setCookie(doc(c), w.toStr(v))
	})
	d.Getter("lastModified", func(c *Call) js.Value { return Str(w.host.Now().Format("01/02/2006 15:04:05")) })
	d.Getter("readyState", func(c *Call) js.Value {
		s := doc(c).ReadyState
		if s == "" {
			s = "complete"
		}
		return Str(s)
	})
	d.Prop("title", func(c *Call) js.Value { return Str(doc(c).Title()) }, func(c *Call, v js.Value) { doc(c).SetTitle(w.toStr(v)) })
	d.Prop("dir", func(c *Call) js.Value {
		if de := doc(c).DocumentElement(); de != nil {
			v := strings.ToLower(de.GetAttr("dir"))
			if v == "ltr" || v == "rtl" || v == "auto" {
				return Str(v)
			}
		}
		return Str("")
	}, func(c *Call, v js.Value) {
		if de := doc(c).DocumentElement(); de != nil {
			de.SetAttribute("dir", w.toStr(v))
		}
	})
	// fgColor, linkColor, vlinkColor, alinkColor, bgColor (HTML obsolete
	// features): reflect the body element's attributes, [LegacyNullToEmptyString].
	for _, p := range [][2]string{{"fgColor", "text"}, {"linkColor", "link"}, {"vlinkColor", "vlink"}, {"alinkColor", "alink"}, {"bgColor", "bgcolor"}} {
		attr := p[1]
		bodyEl := func(c *Call) *dom.Node {
			if b := doc(c).Body(); b != nil && b.IsHTMLElement("body") {
				return b
			}
			return nil
		}
		d.Prop(p[0], func(c *Call) js.Value {
			if b := bodyEl(c); b != nil {
				return Str(b.GetAttr(attr))
			}
			return Str("")
		}, func(c *Call, v js.Value) {
			s := ""
			if !v.IsNull() {
				s = w.toStr(v)
			}
			if b := bodyEl(c); b != nil {
				b.SetAttribute(attr, s)
			}
		})
	}
	d.Prop("body", func(c *Call) js.Value { return w.Wrap(doc(c).Body()) }, func(c *Call, v js.Value) {
		n := w.nodeOf(v)
		if n == nil {
			c.TypeError("The provided value is not of type 'HTMLElement'.")
		}
		c.Check(doc(c).SetBody(n))
	})
	d.Getter("head", func(c *Call) js.Value { return w.Wrap(doc(c).Head()) })
	coll := func(name string, filter func(*dom.Node) bool) {
		d.Getter(name, func(c *Call) js.Value {
			dd := doc(c)
			return w.CachedCollection(&dd.Node, name, "HTMLCollection", func() *dom.Collection {
				return dom.NewCollection(&dd.Node, filter)
			})
		})
	}
	coll("images", func(n *dom.Node) bool { return n.IsHTMLElement("img") })
	coll("embeds", func(n *dom.Node) bool { return n.IsHTMLElement("embed") })
	coll("plugins", func(n *dom.Node) bool { return n.IsHTMLElement("embed") })
	coll("links", func(n *dom.Node) bool {
		return (n.IsHTMLElement("a") || n.IsHTMLElement("area")) && n.HasAttribute("href")
	})
	coll("forms", func(n *dom.Node) bool { return n.IsHTMLElement("form") })
	coll("scripts", func(n *dom.Node) bool { return n.IsHTMLElement("script") })
	coll("anchors", func(n *dom.Node) bool { return n.IsHTMLElement("a") && n.HasAttribute("name") })
	coll("applets", func(n *dom.Node) bool { return false })
	d.Method("getElementsByName", 1, func(c *Call) js.Value {
		name := c.Str(0)
		return w.staticNodeListLive(doc(c), func(n *dom.Node) bool { return n.IsHTML() && n.GetAttr("name") == name })
	})
	d.Getter("currentScript", func(c *Call) js.Value {
		if doc(c) != w.doc {
			return js.Null
		}
		return w.Wrap(w.currentScript)
	})
	d.Method("open", 0, func(c *Call) js.Value {
		if len(c.Args) >= 3 {
			return w.global.Value() // window.open-style call
		}
		dd := doc(c)
		if !dd.IsHTML {
			c.DOMError("InvalidStateError", "Only HTML documents support open().")
		}
		// ignored while the document's own parser is still loading it
		// (as for document.write); w.parser stays set after the load
		if tw := w.writeWindow(dd); tw != nil && (tw.parser == nil || dd.ReadyState != "loading") {
			tw.documentOpen(dd)
		}
		return c.This
	})
	d.Method("close", 0, func(c *Call) js.Value {
		dd := doc(c)
		if !dd.IsHTML {
			c.DOMError("InvalidStateError", "Only HTML documents support close().")
		}
		if tw := w.writeWindow(dd); tw != nil && tw.openParser != nil {
			p := tw.openParser
			tw.openParser = nil
			p.Close()
			dd.ReadyState = "complete"
			if h, ok := tw.host.(DocumentCloser); ok {
				// "the end" of the script-created parser: load events
				h.DocumentClosed()
			}
		}
		return js.Undefined
	})
	write := func(nl bool) Fn {
		return func(c *Call) js.Value {
			var b strings.Builder
			trusted := true
			for i := range c.Args {
				if s, ok := trustedOf(c.Args[i], ttHTML); ok {
					b.WriteString(s)
				} else {
					trusted = false
					b.WriteString(c.Str(i))
				}
			}
			text := b.String()
			if !trusted {
				// Trusted Types (trustedtypes.go): checked against the
				// current global (the spec says the document's)
				op := "write"
				if nl {
					op = "writeln"
				}
				text = w.ttCompliant(c, ttHTML, text, "Document "+op, ttExecErr("Document", op))
			}
			if nl {
				text += "\n"
			}
			c.Check(w.documentWrite(doc(c), text))
			return js.Undefined
		}
	}
	d.Method("write", 0, write(false))
	d.Method("writeln", 0, write(true))
	d.Getter("defaultView", func(c *Call) js.Value {
		if doc(c) == w.doc && !w.closed {
			return w.global.Value()
		}
		// a child frame's document wrapped by this window
		// (iframe.contentDocument.defaultView)
		if fh, ok := w.host.(FrameHost); ok && !w.closed {
			for _, el := range w.frameElements() {
				if fh.FrameDocument(el) == doc(c) {
					return w.frameWindowValue(el)
				}
			}
		}
		return js.Null
	})
	d.Method("hasFocus", 0, func(c *Call) js.Value { return Bool(doc(c) == w.doc) })
	d.Getter("activeElement", func(c *Call) js.Value { return w.Wrap(doc(c).ActiveElement()) })
	d.Prop("designMode", func(c *Call) js.Value { return Str("off") }, func(c *Call, v js.Value) {})
	// clipboard commands (clipboard.go) and the editing commands the
	// host runs (editcmd.go: insertText, insertHTML, delete,
	// forwardDelete, undo, redo); other commands are not implemented
	d.Method("execCommand", 1, func(c *Call) js.Value {
		c.Need(1)
		cmd := strings.ToLower(c.Str(0))
		switch cmd {
		case "copy", "cut":
			return Bool(w.execClipboardCommand(cmd))
		}
		value := ""
		if c.Has(2) && cmd == "inserthtml" {
			value = w.ttValue(c, c.Arg(2), ttHTML, false, "Document execCommand", ttExecErr("Document", "execCommand")) // trustedtypes.go
		} else if c.Has(2) {
			value = c.Str(2)
		}
		if ok, handled := w.execEditCommand(c.Str(0), value); handled {
			return Bool(ok)
		}
		return Bool(false)
	})
	d.Method("queryCommandEnabled", 1, func(c *Call) js.Value {
		c.Need(1)
		if w.editCommandSupported(c.Str(0)) {
			return Bool(w.editCommandEnabled(c.Str(0)))
		}
		v, _ := w.queryClipboardCommand(c.Str(0), true)
		return Bool(v)
	})
	d.Method("queryCommandSupported", 1, func(c *Call) js.Value {
		c.Need(1)
		if w.editCommandSupported(c.Str(0)) {
			return Bool(true)
		}
		v, _ := w.queryClipboardCommand(c.Str(0), false)
		return Bool(v)
	})
	d.Method("queryCommandState", 1, func(c *Call) js.Value { return Bool(false) })
	d.Method("queryCommandValue", 1, func(c *Call) js.Value { return Str("") })
	d.Getter("visibilityState", func(c *Call) js.Value {
		if w.hidden {
			return Str("hidden")
		}
		return Str("visible")
	})
	d.Getter("hidden", func(c *Call) js.Value { return Bool(w.hidden) })
	d.Method("elementFromPoint", 2, func(c *Call) js.Value {
		c.Need(2)
		return w.Wrap(w.elementFromPoint(c.Num(0), c.Num(1)))
	})
	d.Method("elementsFromPoint", 2, func(c *Call) js.Value {
		c.Need(2)
		var out []*dom.Node
		for n := w.elementFromPoint(c.Num(0), c.Num(1)); n != nil; n = n.ParentElement() {
			out = append(out, n)
		}
		return w.NodeArray(out)
	})
	d.Getter("scrollingElement", func(c *Call) js.Value {
		dd := doc(c)
		if dd.Mode == dom.Quirks {
			return w.Wrap(dd.Body())
		}
		return w.Wrap(dd.DocumentElement())
	})
	// [LegacyLenientSetter]: a setter that does nothing
	lenientSet := func(c *Call, v js.Value) {}
	// Chromium's XML declaration attributes: an HTML document has none,
	// and this parser keeps none for XML documents either (null/false)
	d.Getter("xmlEncoding", func(c *Call) js.Value { doc(c); return js.Null })
	d.Prop("xmlVersion", func(c *Call) js.Value { doc(c); return js.Null }, func(c *Call, v js.Value) {
		if doc(c).IsHTML {
			c.DOMError("NotSupportedError", "This document does not support XML.")
		}
	})
	d.Prop("xmlStandalone", func(c *Call) js.Value { doc(c); return Bool(false) }, func(c *Call, v js.Value) {
		if doc(c).IsHTML {
			c.DOMError("NotSupportedError", "This document does not support XML.")
		}
	})
	// pages are neither discarded and restored nor prerendered here
	d.Getter("wasDiscarded", func(c *Call) js.Value { doc(c); return Bool(false) })
	d.Getter("prerendering", func(c *Call) js.Value { doc(c); return Bool(false) })
	// SVG's Document.rootElement: the document element when it is an
	// SVG svg element
	d.Getter("rootElement", func(c *Call) js.Value {
		if de := doc(c).DocumentElement(); de != nil && de.IsSVG() && de.LocalName == "svg" {
			return w.Wrap(de)
		}
		return js.Null
	})
	// Text fragments: the FragmentDirective object (no members in
	// Chromium 156), [SameObject] per document
	fd := w.DefineClass("FragmentDirective", "", nil, 0)
	d.Getter("fragmentDirective", func(c *Call) js.Value {
		n := c.Node()
		doc(c)
		return w.cachedObject(n, "webapi.fragmentDirective", func() js.Value {
			return w.rt.NewHostObject(fd.JS, &struct{ dummy byte }{}).Value()
		})
	})
	// Fullscreen API: through the host (FullscreenHost) for the window's
	// own document
	fsHost := func(c *Call) FullscreenHost {
		if fh, ok := w.host.(FullscreenHost); ok && c.Doc() == w.doc {
			return fh
		}
		return nil
	}
	fsElement := func(c *Call) *dom.Node {
		fh := fsHost(c)
		if fh == nil {
			return nil
		}
		n := fh.FullscreenElement()
		// retargeted against the document: a shadow-tree element shows
		// as its outermost shadow host
		for i := 0; n != nil && i < 64; i++ {
			r := n.Root()
			if r == nil || r.Type != dom.DocumentFragmentNode || r.Host == nil {
				break
			}
			n = r.Host
		}
		return n
	}
	d.Prop("fullscreenEnabled", func(c *Call) js.Value {
		fh := fsHost(c)
		return Bool(fh != nil && fh.FullscreenEnabled())
	}, lenientSet)
	d.Prop("fullscreenElement", func(c *Call) js.Value {
		if n := fsElement(c); n != nil {
			return w.Wrap(n)
		}
		return js.Null
	}, lenientSet)
	d.Prop("fullscreen", func(c *Call) js.Value { return Bool(fsElement(c) != nil) }, lenientSet)
	d.Unscopable("fullscreen")
	d.Getter("pictureInPictureEnabled", func(c *Call) js.Value { return Bool(false) })
	d.Getter("pointerLockElement", func(c *Call) js.Value { return js.Null })
	d.PromiseMethod("exitFullscreen", 0, func(c *Call) js.Value {
		fh := fsHost(c)
		if fh == nil {
			return w.RejectedPromise(TypeErr("Document not active or not in fullscreen"))
		}
		if err := fh.ExitFullscreen(); err != nil {
			return w.RejectedPromise(err)
		}
		return w.ResolvedPromise(js.Undefined)
	})
	d.Method("getSelection", 0, func(c *Call) js.Value { return w.getSelection() })
	d.Getter("fonts", func(c *Call) js.Value { return w.fontFaceSet() })
	d.Getter("all", func(c *Call) js.Value { return w.allCollectionValue(c.Doc()) }) // allcollection.go
	d.Prop("adoptedStyleSheets", func(c *Call) js.Value {
		if w.adoptedSheets.IsUndefined() || w.adoptedSheets.Object() == nil {
			w.adoptedSheets = w.NewArray()
		}
		return w.adoptedSheets
	}, func(c *Call, v js.Value) {
		var sheets []*css.Stylesheet
		for _, x := range c.Sequence(v) {
			var h *sheetHost
			if o := x.Object(); o != nil {
				h, _ = o.Host().(*sheetHost)
			}
			if h == nil || !h.constructed {
				c.DOMError("NotAllowedError", "Can't adopt non-constructed stylesheets.")
			}
			sheets = append(sheets, h.sheet)
		}
		w.adoptedSheets = w.NewArray(c.Sequence(v)...)
		if r := w.host.Resolver(); r != nil {
			r.SetExtraSheets(sheets) // re-collected and diffed at the next sync
			w.host.RequestRender()
		} else {
			w.cssomChanged()
		}
	})
	d.Getter("timeline", func(c *Call) js.Value {
		o := w.rt.NewObject()
		o.DefineDataProperty("currentTime", Num(w.nowMS()), false, true, true)
		return o.Value()
	})
	d.Handlers(globalHandlerNames...)
	d.Handlers("readystatechange", "visibilitychange", "fullscreenchange", "fullscreenerror")
	w.installStorageAccess(d) // storageaccess.go

	w.DefineClass("HTMLDocument", "Document", nil, 0)
	w.DefineClass("XMLDocument", "Document", nil, 0)
}

var legacyEventInterfaces = map[string]string{
	"event": "Event", "events": "Event", "htmlevents": "Event", "svgevents": "Event",
	"uievent": "UIEvent", "uievents": "UIEvent", "mouseevent": "MouseEvent", "mouseevents": "MouseEvent",
	"keyboardevent": "KeyboardEvent", "customevent": "CustomEvent", "focusevent": "FocusEvent",
	"messageevent": "MessageEvent", "compositionevent": "CompositionEvent", "hashchangeevent": "HashChangeEvent",
	"storageevent": "StorageEvent", "dragevent": "DragEvent", "beforeunloadevent": "BeforeUnloadEvent",
	"textevent": "CompositionEvent", "errorevent": "ErrorEvent", "progressevent": "ProgressEvent",
	"popstateevent": "PopStateEvent", "pagetransitionevent": "PageTransitionEvent", "wheelevent": "WheelEvent",
	"pointerevent": "PointerEvent", "inputevent": "InputEvent",
}

// staticNodeListLive returns a NodeList computed when called.
func (w *Window) staticNodeListLive(d *dom.Document, pred func(*dom.Node) bool) js.Value {
	return w.newNodeList(w.classes["NodeList"], &nodeList{live: dom.NewCollection(&d.Node, pred)}, false)
}

func (w *Window) elementFromPoint(x, y float64) *dom.Node {
	vw, vh := w.host.Viewport()
	if x < 0 || y < 0 || x > vw || y > vh || math.IsNaN(x) || math.IsNaN(y) {
		return nil
	}
	t := w.layoutTree()
	if t == nil {
		return nil
	}
	sx, sy := w.host.Scroll()
	n, _ := t.HitTest(x+sx, y+sy)
	for n != nil && n.Type != dom.ElementNode {
		n = n.Parent
	}
	return n
}

// ---------------------------------------------------------------------------
// Cookies

func cookieURL(d *dom.Document) *url.URL {
	u, err := netload.ParseURL(d.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	return u
}

// checkCookieOrigin implements the document.cookie origin check: a
// cookie-averse document (no browsing context, non-HTTP(S) URL) reads ""
// and ignores writes; otherwise a document with an opaque effective origin
// (sandboxed without allow-same-origin) gets a SecurityError, even though
// its URL has a tuple origin.
func (w *Window) checkCookieOrigin(c *Call, d *dom.Document, op string) {
	if d != w.doc || cookieURL(d) == nil {
		return
	}
	if w.effOrigin().IsOpaque() {
		c.DOMError("SecurityError", "Failed to "+op+" the 'cookie' property on 'Document': The document is sandboxed and lacks the 'allow-same-origin' flag.")
	}
}

// crossSiteForCookies is a site for cookies that is cross-site with
// everything (the null site).
func crossSiteForCookies() *url.URL { return &url.URL{Scheme: "data", Opaque: "cross-site"} }

// siteForCookies is the "site for cookies" of the document: the top-level
// document's URL if every ancestor document is same-site with this one,
// else a site that is cross-site with everything (SameSite=Lax/Strict
// cookies are then invisible to document.cookie in cross-site frames).
// A worker has its creator's (computed when it was created: a worker has
// no parent window to walk).
func (w *Window) siteForCookies(u *url.URL) *url.URL {
	null := crossSiteForCookies()
	if w.effOrigin().IsOpaque() || w.crossSiteAncestor() {
		return null
	}
	if w.wk != nil {
		if w.wk.siteCookies == nil {
			return null
		}
		c := *w.wk.siteCookies
		return &c
	}
	site := u
	for p, i := w.parentWindow(), 0; p != nil; p, i = p.parentWindow(), i+1 {
		if i >= 32 {
			return null
		}
		po := p.effOrigin()
		if po.IsOpaque() {
			return null
		}
		pu := &url.URL{Scheme: po.Scheme(), Host: po.Host()}
		if !netload.SameSite(pu, u) {
			return null
		}
		site = pu
	}
	return site
}

func (w *Window) getCookie(d *dom.Document) string {
	u := cookieURL(d)
	ld := w.host.Loader()
	if u == nil || ld == nil || ld.Jar == nil || d != w.doc || w.effOrigin().IsOpaque() {
		return ""
	}
	if j, ok := ld.Jar.(*netload.CookieJar); ok {
		return j.DocumentCookieIn(u, w.siteForCookies(u), w.cookieTopLevel())
	}
	var parts []string
	for _, c := range ld.Jar.Cookies(u) {
		if c.HttpOnly {
			continue
		}
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}

func (w *Window) setCookie(d *dom.Document, line string) {
	u := cookieURL(d)
	ld := w.host.Loader()
	if u == nil || ld == nil || ld.Jar == nil || d != w.doc || w.effOrigin().IsOpaque() {
		return
	}
	if j, ok := ld.Jar.(*netload.CookieJar); ok {
		j.SetDocumentCookieIn(u, w.siteForCookies(u), w.cookieTopLevel(), line)
	}
}

// cookieTopLevel is the URL whose site partitions the document's
// cookies (netload cookie partitioning): the top-level document's, a
// URL with an opaque site when the top-level origin is opaque.
func (w *Window) cookieTopLevel() *url.URL {
	if w.wk == nil && w.topWindow().effOrigin().IsOpaque() {
		return crossSiteForCookies()
	}
	if u := w.topDocURL(); u != nil {
		return u
	}
	return crossSiteForCookies()
}

// ---------------------------------------------------------------------------
// document.write / open

func (w *Window) documentWrite(d *dom.Document, s string) error {
	if !d.IsHTML {
		return DOMErr("InvalidStateError", "Only HTML documents support write().")
	}
	if d != w.doc {
		// a same-origin frame's document wrapped by this window
		// (iframe.contentDocument.write)
		if tw := w.writeWindow(d); tw != nil {
			return tw.documentWrite(d, s)
		}
		return nil
	}
	if w.openParser == nil && w.parser != nil && w.parser.DocumentWrite(s) {
		return nil // written at the parser's insertion point
	}
	if w.openParser == nil {
		// no insertion point: HTML document.write steps 4.1-4.2
		if w.ignoreDestructiveWrites > 0 {
			// an async, deferred or script-inserted external script (ad
			// tags): ignored, as in Chrome (it used to wipe the document)
			w.consoleOut("warn", "Failed to execute 'write' on 'Document': It isn't possible to write into a document from an asynchronously-loaded external script unless it is explicitly opened.")
			return nil
		}
		if w.parser != nil && d.ReadyState == "loading" {
			// a timer or event handler while the page is still parsing:
			// ignored rather than aborting the load
			w.consoleOut("warn", "A call to document.write() from an asynchronously-loaded script was ignored.")
			return nil
		}
		w.documentOpen(d)
	}
	w.openParser.Write(s)
	return nil
}

// writeWindow returns the window whose document is d for document.open/
// write/close: w itself, or the window of another document wrapped by w
// (a same-origin frame's document reached through contentDocument), else
// nil.
func (w *Window) writeWindow(d *dom.Document) *Window {
	if w.closed || d == nil {
		return nil
	}
	if d == w.doc {
		return w
	}
	o, ok := d.Window.(*Window)
	if !ok || o == w || o.closed || o.doc != d {
		return nil
	}
	return o
}

// documentOpen implements a simplified document.open(): the document is
// emptied and a new parser receives subsequent writes.
func (w *Window) documentOpen(d *dom.Document) {
	if w.openParser != nil {
		return
	}
	for d.FirstChild != nil {
		d.RemoveChild(d.FirstChild)
	}
	// the document keeps its scripting flag: a sandboxed frame without
	// allow-scripts, or a page whose scripts the user blocks, must not
	// gain scripting from document.open() (NewParser sets the flag)
	w.openParser = html.NewParser(html.ParseOptions{
		Document:         d,
		URL:              d.URL,
		ScriptingEnabled: d.ScriptingEnabled,
		OnScript: func(el *dom.Node) {
			el.SetScriptAlreadyStarted(true)
			w.runParserScriptElement(el) // parser-blocking scripts run in order
		},
	})
}

// ---------------------------------------------------------------------------
// Lifecycle

// FireLifecycle fires document/window lifecycle events: "DOMContentLoaded"
// (readyState → interactive), "load" (readyState → complete, load at the
// window), "pageshow", "pagehide", "beforeunload", "unload",
// "visibilitychange" (toggles document.hidden).
func (w *Window) FireLifecycle(name string) {
	defer w.guard("FireLifecycle", w.depth)
	if w.closed || w.doc == nil {
		return
	}
	d := w.doc
	defer w.perfLifecycle(name)() // navigation timing milestones (perf_timeline.go)
	switch name {
	case "DOMContentLoaded":
		if d.ReadyState != "interactive" {
			d.ReadyState = "interactive"
			w.FireEvent(d, "readystatechange", false, false)
		}
		if w.scr != nil {
			w.onScriptletLifecycle(name)
		}
		w.FireEvent(d, "DOMContentLoaded", true, false)
	case "load":
		if d.ReadyState != "complete" {
			d.ReadyState = "complete"
			w.FireEvent(d, "readystatechange", false, false)
		}
		if w.scr != nil {
			w.onScriptletLifecycle(name)
		}
		ev := dom.NewEvent("load", false, false)
		w.DispatchTo(w, ev)
	case "pageshow", "pagehide":
		w.FireEventData(w, name, "PageTransitionEvent", false, false, &EventData{})
	case "beforeunload":
		w.FireBeforeUnload()
	case "unload":
		w.FireEvent(w, "unload", false, false)
	case "visibilitychange":
		w.hidden = !w.hidden
		w.noteHidden(w.hidden)
		w.FireEvent(d, "visibilitychange", true, false)
	default:
		w.FireEvent(w, name, false, false)
	}
}

// SetHidden sets document.visibilityState and fires visibilitychange if it
// changed.
func (w *Window) SetHidden(hidden bool) {
	if w.hidden == hidden || w.doc == nil {
		return
	}
	w.hidden = hidden
	w.noteHidden(hidden)         // timer throttling (timerthrottle.go)
	w.swClient.SetHidden(hidden) // WindowClient.visibilityState (sw_registry.go)
	w.mediaVisibility(hidden)    // media.go: no video decoding while hidden
	w.FireEvent(w.doc, "visibilitychange", true, false)
}

// FireBeforeUnload fires beforeunload; it returns false if the page asked
// to confirm leaving (preventDefault or returnValue set).
func (w *Window) FireBeforeUnload() bool {
	return w.FireEventData(w, "beforeunload", "BeforeUnloadEvent", false, true, &EventData{})
}

// ---------------------------------------------------------------------------
// DOMImplementation

type implHost struct{ doc *dom.Document }

func (w *Window) implementation(d *dom.Document) js.Value {
	return w.cachedObject(&d.Node, "webapi.implementation", func() js.Value {
		return w.rt.NewHostObject(w.classes["DOMImplementation"].JS, &implHost{d}).Value()
	})
}

func (w *Window) installImplementation() {
	im := w.DefineClass("DOMImplementation", "", nil, 0)
	im.Method("createDocumentType", 3, func(c *Call) js.Value {
		c.Need(3)
		h := HostAs[*implHost](c)
		n, err := h.doc.CreateDocumentTypeChecked(c.Str(0), c.Str(1), c.Str(2))
		c.Check(err)
		return w.Wrap(n)
	})
	im.Method("createDocument", 2, func(c *Call) js.Value {
		c.Need(2)
		ns, _ := c.NullableStr(0)
		qn := ""
		if !c.Arg(1).IsNull() {
			qn = c.Str(1)
		}
		dt := c.NullableNode(2)
		nd, err := dom.CreateXMLDocument(ns, qn, dt)
		c.Check(err)
		switch ns {
		case dom.NamespaceHTML:
			nd.ContentType = "application/xhtml+xml"
		case dom.NamespaceSVG:
			nd.ContentType = "image/svg+xml"
		default:
			nd.ContentType = "application/xml"
		}
		return w.Wrap(&nd.Node)
	})
	im.Method("createHTMLDocument", 0, func(c *Call) js.Value {
		var title *string
		if c.Has(0) {
			s := c.Str(0)
			title = &s
		}
		nd := dom.CreateHTMLDocument(title)
		nd.URL = "about:blank"
		return w.Wrap(&nd.Node)
	})
	im.Method("hasFeature", 0, func(c *Call) js.Value { return Bool(true) })
}

var _ = time.Second

// setDocumentDomain is the document.domain setter. Origins never get a
// domain here: every agent cluster is origin-keyed (Chromium's default
// since it deprecated the setter), so after the spec's checks, which
// throw as before for documents without a browsing context, opaque
// origins and values that are not a registrable domain suffix of the
// host, setting it changes nothing: same origin-domain stays same
// origin. Sites still set it in inline scripts, which must not throw.
func (w *Window) setDocumentDomain(c *Call, d *dom.Document, val string) {
	host := ""
	if d == w.doc && d.Window != nil && !w.effOrigin().IsOpaque() {
		if u, err := netload.ParseURL(d.URL); err == nil {
			host = strings.ToLower(u.Hostname())
		}
	}
	if host == "" {
		c.DOMError("SecurityError", "Assignment is forbidden for sandboxed iframes.")
	}
	nd := strings.ToLower(strings.TrimSpace(val))
	if nd == host {
		return
	}
	ok := nd != "" && net.ParseIP(host) == nil && strings.HasSuffix(host, "."+nd)
	if ok {
		if ps, _ := publicsuffix.PublicSuffix(nd); ps == nd {
			ok = false
		}
	}
	if !ok {
		c.DOMError("SecurityError", "'"+val+"' is not a suffix of '"+host+"'.")
	}
}
