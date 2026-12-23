package webapi

// Element APIs that are not form controls: img (Image()), script,
// template, iframe/object/embed stubs, media element stubs (Audio()),
// dialog, details toggle events and hyperlink URL decomposition.

import (
	"math"
	"strconv"
	"strings"

	"browser/dom"
	"browser/js"
	"browser/netload"
)

const (
	fkImg          = "webapi.forms.img"
	fkNoForceAsync = "webapi.forms.noForceAsync"
	fkMedia        = "webapi.forms.media"
	fkReturnValue  = "webapi.forms.returnValue"
	fkModal        = "webapi.forms.modal"
	fkTracks       = "webapi.forms.textTracks"
)

func (w *Window) installFormsMedia() {
	w.installFormsImage()
	w.installFormsScript()
	if t := w.classes["HTMLTemplateElement"]; t != nil {
		t.Getter("content", func(c *Call) js.Value {
			n := c.Node()
			if n.TemplateContent == nil {
				return js.Null
			}
			return w.Wrap(n.TemplateContent)
		})
	}
	null := func(c *Call) js.Value { return js.Null }
	for _, name := range []string{"HTMLIFrameElement", "HTMLFrameElement"} {
		if f := w.classes[name]; f != nil {
			f.Getter("contentDocument", func(c *Call) js.Value { return w.frameDocumentValue(c.Node()) })
			f.Getter("contentWindow", func(c *Call) js.Value { return w.frameWindowValue(c.Node()) })
			f.Method("getSVGDocument", 0, null)
		}
	}
	if e := w.classes["HTMLEmbedElement"]; e != nil {
		e.Method("getSVGDocument", 0, null)
	}
	w.installFormsMediaElements()
	w.installFormsDialog()
	if d := w.classes["HTMLDetailsElement"]; d != nil {
		d.Prop("open", func(c *Call) js.Value { return Bool(c.Node().HasAttribute("open")) }, func(c *Call, v js.Value) {
			n := c.Node()
			n.SetBoolAttr("open", c.RT.ToBoolean(v))
			w.formsDetailsExclusive(n)
		})
	}
	for _, name := range []string{"HTMLAnchorElement", "HTMLAreaElement"} {
		if cl := w.classes[name]; cl != nil {
			w.formsHyperlinkMixin(cl)
		}
	}
}

// ---------------------------------------------------------------------------
// img

// formsImgState tracks the image request of an img element whose source
// changed after the bindings were installed.
type formsImgState struct {
	pending, broken bool
	listening       bool
	waiters         []func(ok bool)
}

func formsImgHasSource(n *dom.Node) bool {
	if n.HasAttribute("srcset") {
		return true
	}
	src, ok := n.GetAttribute("src")
	return ok && src != ""
}

func (w *Window) formsImgStateOf(n *dom.Node, create bool) *formsImgState {
	if st, ok := n.UserData(fkImg).(*formsImgState); ok {
		return st
	}
	if !create {
		return nil
	}
	st := &formsImgState{}
	n.SetUserData(fkImg, st)
	return st
}

// formsImageRequested is called when an img element's src/srcset changes.
func (w *Window) formsImageRequested(n *dom.Node) {
	// Whether there still is a source is evaluated when complete/decode
	// are queried.
	st := w.formsImgStateOf(n, true)
	st.pending = true
	st.broken = false
	if st.listening {
		return
	}
	st.listening = true
	done := func(ok bool) Fn {
		return func(c *Call) js.Value {
			st.pending = false
			st.broken = !ok
			w.formsImgSettle(st, ok)
			return js.Undefined
		}
	}
	n.AddEventListener("load", &dom.Listener{Type: "load", Callback: w.Func("", 1, done(true))})
	n.AddEventListener("error", &dom.Listener{Type: "error", Callback: w.Func("", 1, done(false))})
}

func (w *Window) formsImgSettle(st *formsImgState, ok bool) {
	ws := st.waiters
	st.waiters = nil
	for _, f := range ws {
		f(ok)
	}
}

// imageState asks the host for the request state of an img element.
func (w *Window) imageState(n *dom.Node) ImageState {
	if is, ok := w.host.(ImageStater); ok {
		return is.ImageState(n)
	}
	return ImageUnknown
}

func (w *Window) formsImgComplete(n *dom.Node) bool {
	if !formsImgHasSource(n) {
		return true
	}
	if w.host.ImageFor(n) != nil {
		return true
	}
	switch w.imageState(n) {
	case ImageBroken, ImageAvailable:
		return true
	case ImageLoading:
		return false
	}
	if st := w.formsImgStateOf(n, false); st != nil && st.listening {
		return !st.pending
	}
	return n.OwnerDocument != nil && n.OwnerDocument.ReadyState == "complete"
}

// formsImgDim returns the img width (horiz) or height used by the IDL
// attributes: the rendered content size when rendered, else the
// attribute, else the natural size.
func (w *Window) formsImgDim(n *dom.Node, horiz bool) int {
	if n.IsConnected() {
		if r, ok := w.clientRect(n); ok {
			size := r.H()
			props := []string{"border-top-width", "border-bottom-width", "padding-top", "padding-bottom"}
			if horiz {
				size = r.W()
				props = []string{"border-left-width", "border-right-width", "padding-left", "padding-right"}
			}
			if res := w.host.Resolver(); res != nil {
				if cs := res.Style(n); cs != nil {
					for _, p := range props {
						if f, ok := parseHTMLFloat(cs.GetPropertyValue(p)); ok {
							size -= f
						}
					}
				}
			}
			if size < 0 {
				size = 0
			}
			return int(math.Round(size))
		}
	}
	attr := "height"
	if horiz {
		attr = "width"
	}
	if v, ok := n.GetAttribute(attr); ok {
		if i, ok := parseHTMLInt(v); ok && i >= 0 && i <= math.MaxInt32 {
			return int(i)
		}
	}
	nw, nh := w.formsNatural(n)
	if horiz {
		return nw
	}
	return nh
}

func (w *Window) formsNatural(n *dom.Node) (int, int) {
	img := w.host.ImageFor(n)
	if img == nil {
		return 0, 0
	}
	b := img.Bounds()
	return b.Dx(), b.Dy()
}

func (w *Window) installFormsImage() {
	im := w.classes["HTMLImageElement"]
	if im == nil {
		return
	}
	im.Getter("complete", func(c *Call) js.Value { return Bool(w.formsImgComplete(c.Node())) })
	im.Getter("naturalWidth", func(c *Call) js.Value { x, _ := w.formsNatural(c.Node()); return Int(x) })
	im.Getter("naturalHeight", func(c *Call) js.Value { _, y := w.formsNatural(c.Node()); return Int(y) })
	setDim := func(attr string) SetFn {
		return func(c *Call, v js.Value) {
			u := toUint32(w.toNum(v))
			if u > math.MaxInt32 {
				u = 0
			}
			c.Node().SetAttribute(attr, strconv.FormatUint(uint64(u), 10))
		}
	}
	im.Prop("width", func(c *Call) js.Value { return Int(w.formsImgDim(c.Node(), true)) }, setDim("width"))
	im.Prop("height", func(c *Call) js.Value { return Int(w.formsImgDim(c.Node(), false)) }, setDim("height"))
	im.Getter("currentSrc", func(c *Call) js.Value {
		n := c.Node()
		if h, ok := w.host.(ImageCurrentURLer); ok {
			// the current request's URL: the selected srcset candidate or
			// <picture> source, not the src attribute
			if u, ok := h.ImageCurrentURL(n); ok {
				return Str(u)
			}
		}
		if src, ok := n.GetAttribute("src"); ok && src != "" {
			return Str(w.reflectURL(n, "src"))
		}
		if ss := strings.TrimSpace(n.GetAttr("srcset")); ss != "" {
			first := strings.Fields(strings.SplitN(ss, ",", 2)[0])
			if len(first) > 0 {
				if u, err := w.resolveURLEnc(first[0]); err == nil {
					return Str(u.String())
				}
			}
		}
		return Str("")
	})
	pos := func(c *Call, x bool) js.Value {
		n := c.Node()
		if !n.IsConnected() {
			return Int(0)
		}
		t := w.layoutTree()
		if t == nil {
			return Int(0)
		}
		r, ok := t.BorderBox(n)
		if !ok {
			return Int(0)
		}
		if x {
			return Int(int(math.Round(r.Min.X)))
		}
		return Int(int(math.Round(r.Min.Y)))
	}
	im.Getter("x", func(c *Call) js.Value { return pos(c, true) })
	im.Getter("y", func(c *Call) js.Value { return pos(c, false) })
	im.PromiseMethod("decode", 0, func(c *Call) js.Value {
		n := c.Node()
		p, resolve, reject := w.NewPromise()
		fail := func() { reject(w.newDOMException("EncodingError", "The source image cannot be decoded.")) }
		switch {
		case !w.fullyActive():
			fail()
		case w.host.ImageFor(n) != nil:
			// settled in a task, rejecting if the document stopped being
			// fully active meanwhile (its frame was removed)
			w.host.PostTask("decode", func() {
				if w.fullyActive() {
					resolve(js.Undefined)
				} else {
					fail()
				}
				w.enter()
				w.exit() // runs the reactions, also in a closed realm
			})
		case !formsImgHasSource(n) || w.imageState(n) == ImageBroken:
			fail()
		default:
			st := w.formsImgStateOf(n, false)
			if (st == nil || !st.pending) && w.imageState(n) == ImageLoading {
				// a request the bindings did not see start (parser-created img)
				w.formsImageRequested(n)
				st = w.formsImgStateOf(n, false)
			}
			if st != nil && st.listening && st.pending {
				st.waiters = append(st.waiters, func(ok bool) {
					if ok || w.host.ImageFor(n) != nil {
						resolve(js.Undefined)
					} else {
						fail()
					}
				})
			} else {
				fail()
			}
		}
		return p.Value()
	})
	w.formsNamedConstructor("Image", im, 0, func(c *Call) js.Value {
		d := w.doc
		if d == nil {
			c.TypeError("Illegal constructor")
		}
		n := d.CreateElement("img")
		if c.Has(0) {
			n.SetAttribute("width", strconv.FormatUint(uint64(c.ULong(0)), 10))
		}
		if c.Has(1) {
			n.SetAttribute("height", strconv.FormatUint(uint64(c.ULong(1)), 10))
		}
		return w.Wrap(n)
	})
}

// ---------------------------------------------------------------------------
// script

func (w *Window) installFormsScript() {
	sc := w.classes["HTMLScriptElement"]
	if sc == nil {
		return
	}
	sc.Prop("text", func(c *Call) js.Value { return Str(c.Node().ChildTextContent()) },
		func(c *Call, v js.Value) { c.Node().SetTextContent(w.toStr(v)) })
	sc.Prop("async", func(c *Call) js.Value {
		n := c.Node()
		if n.HasAttribute("async") {
			return Bool(true)
		}
		if n.ParserInserted() || n.UserData(fkNoForceAsync) != nil {
			return Bool(false)
		}
		return Bool(true)
	}, func(c *Call, v js.Value) {
		n := c.Node()
		n.SetUserData(fkNoForceAsync, true)
		n.SetBoolAttr("async", c.RT.ToBoolean(v))
	})
	sc.Static("supports", 1, func(c *Call) js.Value {
		c.Need(1)
		t := c.Str(0)
		return Bool(t == "classic" || t == "module")
	})
}

// ---------------------------------------------------------------------------
// Media elements (no playback support: stubs with consistent state)

type formsMedia struct {
	currentTime, volume, rate, defRate float64
	muted, preservesPitch              bool
	srcObject                          js.Value
}

func formsMediaOf(n *dom.Node) *formsMedia {
	if m, ok := n.UserData(fkMedia).(*formsMedia); ok {
		return m
	}
	m := &formsMedia{volume: 1, rate: 1, defRate: 1, preservesPitch: true, muted: n.HasAttribute("muted"), srcObject: js.Null}
	n.SetUserData(fkMedia, m)
	return m
}

type formsTimeRanges struct{}

// mediaError is the host value of a MediaError.
type mediaError struct {
	code    int
	message string
}

func (w *Window) installFormsMediaElements() {
	me := w.classes["HTMLMediaElement"]
	if me == nil {
		return
	}
	tr := w.DefineClass("TimeRanges", "", nil, 0)
	tr.Getter("length", func(c *Call) js.Value { return Int(0) })
	idx := func(c *Call) js.Value {
		c.Need(1)
		c.DOMError("IndexSizeError", "The index provided ("+strconv.FormatUint(uint64(c.ULong(0)), 10)+") is greater than or equal to the maximum bound (0).")
		return js.Undefined
	}
	tr.Method("start", 1, idx)
	tr.Method("end", 1, idx)
	ranges := func(c *Call) js.Value { return w.rt.NewHostObject(tr.JS, &formsTimeRanges{}).Value() }

	var ttl *Class
	if w.classes["EventTarget"] != nil {
		ttl = w.DefineClass("TextTrackList", "EventTarget", nil, 0)
		ttl.Getter("length", func(c *Call) js.Value { return Int(0) })
		ttl.Method("getTrackById", 1, func(c *Call) js.Value { return js.Null })
		ttl.Handlers("change", "addtrack", "removetrack")
	}

	for _, k := range []struct {
		name string
		v    float64
	}{{"NETWORK_EMPTY", 0}, {"NETWORK_IDLE", 1}, {"NETWORK_LOADING", 2}, {"NETWORK_NO_SOURCE", 3},
		{"HAVE_NOTHING", 0}, {"HAVE_METADATA", 1}, {"HAVE_CURRENT_DATA", 2}, {"HAVE_FUTURE_DATA", 3}, {"HAVE_ENOUGH_DATA", 4}} {
		me.Const(k.name, k.v)
	}
	// MediaError (media.error): media never loads here, so error stays
	// null, but the interface exists (bundles reference MediaError.*
	// constants at load time)
	merr := w.DefineClass("MediaError", "", nil, 0)
	for i, k := range []string{"MEDIA_ERR_ABORTED", "MEDIA_ERR_NETWORK", "MEDIA_ERR_DECODE", "MEDIA_ERR_SRC_NOT_SUPPORTED"} {
		merr.Const(k, float64(i+1))
	}
	merr.Getter("code", func(c *Call) js.Value { return Int(HostAs[*mediaError](c).code) })
	merr.Getter("message", func(c *Call) js.Value { return Str(HostAs[*mediaError](c).message) })
	m := func(c *Call) *formsMedia { return formsMediaOf(c.Node()) }
	me.Getter("error", func(c *Call) js.Value { return js.Null })
	me.Getter("currentSrc", func(c *Call) js.Value { return Str("") })
	me.Prop("srcObject", func(c *Call) js.Value { return m(c).srcObject }, func(c *Call, v js.Value) {
		if v.IsUndefined() {
			v = js.Null
		}
		m(c).srcObject = v
	})
	me.Getter("networkState", func(c *Call) js.Value { return Int(0) })
	me.Getter("readyState", func(c *Call) js.Value { return Int(0) })
	me.Getter("seeking", func(c *Call) js.Value { return Bool(false) })
	me.Prop("currentTime", func(c *Call) js.Value { return Num(m(c).currentTime) }, func(c *Call, v js.Value) {
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("The provided double value is non-finite.")
		}
		m(c).currentTime = f
	})
	me.Method("fastSeek", 1, func(c *Call) js.Value { m(c).currentTime = c.Finite(0); return js.Undefined })
	me.Getter("duration", func(c *Call) js.Value { return Num(math.NaN()) })
	me.Method("getStartDate", 0, func(c *Call) js.Value { return w.rt.NewDate(w.host.Now()).Value() })
	me.Getter("paused", func(c *Call) js.Value { return Bool(true) })
	me.Getter("ended", func(c *Call) js.Value { return Bool(false) })
	rate := func(get func(*formsMedia) *float64) (Fn, SetFn) {
		return func(c *Call) js.Value { return Num(*get(m(c))) }, func(c *Call, v js.Value) {
			f := w.toNum(v)
			if math.IsNaN(f) || math.IsInf(f, 0) {
				c.TypeError("The provided double value is non-finite.")
			}
			*get(m(c)) = f
		}
	}
	g, s := rate(func(x *formsMedia) *float64 { return &x.rate })
	me.Prop("playbackRate", g, s)
	g, s = rate(func(x *formsMedia) *float64 { return &x.defRate })
	me.Prop("defaultPlaybackRate", g, s)
	me.Prop("preservesPitch", func(c *Call) js.Value { return Bool(m(c).preservesPitch) },
		func(c *Call, v js.Value) { m(c).preservesPitch = c.RT.ToBoolean(v) })
	me.Getter("played", ranges)
	me.Getter("seekable", ranges)
	me.Getter("buffered", ranges)
	me.Prop("volume", func(c *Call) js.Value { return Num(m(c).volume) }, func(c *Call, v js.Value) {
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("The provided double value is non-finite.")
		}
		if f < 0 || f > 1 {
			c.DOMError("IndexSizeError", "The volume provided ("+formsNum(f)+") is outside the range [0, 1].")
		}
		if m(c).volume != f {
			m(c).volume = f
			w.FireEvent(c.Node(), "volumechange", false, false)
		}
	})
	me.Prop("muted", func(c *Call) js.Value { return Bool(m(c).muted) }, func(c *Call, v js.Value) {
		b := c.RT.ToBoolean(v)
		if m(c).muted != b {
			m(c).muted = b
			w.FireEvent(c.Node(), "volumechange", false, false)
		}
	})
	me.Method("load", 0, func(c *Call) js.Value { return js.Undefined })
	me.Method("canPlayType", 1, func(c *Call) js.Value { c.Need(1); return Str("") })
	me.PromiseMethod("play", 0, func(c *Call) js.Value {
		return w.RejectedPromise(DOMErr("NotSupportedError", "The element has no supported sources."))
	})
	me.Method("pause", 0, func(c *Call) js.Value { return js.Undefined })
	me.Method("addTextTrack", 1, func(c *Call) js.Value {
		c.DOMError("NotSupportedError", "Text tracks are not supported.")
		return js.Undefined
	})
	if ttl != nil {
		me.Getter("textTracks", func(c *Call) js.Value {
			return w.cachedObject(c.Node(), fkTracks, func() js.Value {
				t := &Target{}
				o := w.rt.NewHostObject(ttl.JS, t)
				t.SetJSObject(o)
				return o.Value()
			})
		})
	}
	if v := w.classes["HTMLVideoElement"]; v != nil {
		v.Getter("videoWidth", func(c *Call) js.Value { return Int(0) })
		v.Getter("videoHeight", func(c *Call) js.Value { return Int(0) })
		v.PromiseMethod("requestPictureInPicture", 0, func(c *Call) js.Value {
			return w.RejectedPromise(DOMErr("NotSupportedError", "Picture-in-Picture is not supported."))
		})
	}
	if a := w.classes["HTMLAudioElement"]; a != nil {
		w.formsNamedConstructor("Audio", a, 0, func(c *Call) js.Value {
			d := w.doc
			if d == nil {
				c.TypeError("Illegal constructor")
			}
			n := d.CreateElement("audio")
			n.SetAttribute("preload", "auto")
			if c.Has(0) {
				n.SetAttribute("src", c.Str(0))
			}
			return w.Wrap(n)
		})
	}
}

// ---------------------------------------------------------------------------
// dialog and details

func (w *Window) installFormsDialog() {
	d := w.classes["HTMLDialogElement"]
	if d == nil {
		return
	}
	d.Prop("returnValue", func(c *Call) js.Value {
		s, _ := c.Node().UserData(fkReturnValue).(string)
		return Str(s)
	}, func(c *Call, v js.Value) { c.Node().SetUserData(fkReturnValue, w.toStr(v)) })
	d.Method("show", 0, func(c *Call) js.Value {
		n := c.Node()
		if n.HasAttribute("open") {
			if n.UserData(fkModal) != nil {
				c.DOMError("InvalidStateError", "The dialog is already open as a modal dialog, and therefore cannot be opened as a non-modal one.")
			}
			return js.Undefined
		}
		n.SetAttribute("open", "")
		w.formsDialogFocus(n)
		return js.Undefined
	})
	d.Method("showModal", 0, func(c *Call) js.Value {
		n := c.Node()
		if n.HasAttribute("open") {
			if n.UserData(fkModal) == nil {
				c.DOMError("InvalidStateError", "The dialog is already open as a non-modal dialog, and therefore cannot be opened as a modal one.")
			}
			return js.Undefined
		}
		if !n.IsConnected() {
			c.DOMError("InvalidStateError", "The element is not in a Document.")
		}
		n.SetUserData(fkModal, true)
		n.SetAttribute("open", "")
		w.formsDialogFocus(n)
		return js.Undefined
	})
	d.Method("close", 0, func(c *Call) js.Value {
		var res *string
		if c.Has(0) {
			s := c.Str(0)
			res = &s
		}
		w.formsDialogClose(c.Node(), res)
		return js.Undefined
	})
	d.Method("requestClose", 0, func(c *Call) js.Value {
		n := c.Node()
		if !n.HasAttribute("open") {
			return js.Undefined
		}
		var res *string
		if c.Has(0) {
			s := c.Str(0)
			res = &s
		}
		if w.FireEvent(n, "cancel", false, true) {
			w.formsDialogClose(n, res)
		}
		return js.Undefined
	})
}

// formsDialogFocus runs simplified dialog focusing steps.
func (w *Window) formsDialogFocus(dlg *dom.Node) {
	if !dlg.IsConnected() {
		return
	}
	var first, auto *dom.Node
	dlg.Descendants(func(x *dom.Node) bool {
		if x.Type == dom.ElementNode && x.IsFocusable() {
			if first == nil {
				first = x
			}
			if auto == nil && x.HasAttribute("autofocus") {
				auto = x
			}
		}
		return auto == nil
	})
	if auto != nil {
		w.Focus(auto)
	} else if first != nil {
		w.Focus(first)
	}
}

// formsDialogClose implements "close the dialog" with an optional result.
func (w *Window) formsDialogClose(dlg *dom.Node, result *string) {
	if !dlg.HasAttribute("open") {
		return
	}
	dlg.RemoveAttribute("open")
	dlg.SetUserData(fkModal, nil)
	if result != nil {
		dlg.SetUserData(fkReturnValue, *result)
	}
	if f := dlg.OwnerDocument.Focused(); f != nil && dlg.IsInclusiveAncestorOf(f) {
		w.Blur(f)
	}
	w.Post("dialog-close", func() { w.FireEvent(dlg, "close", false, false) })
}

// formsToggle is a pending details toggle event.
type formsToggle struct{ oldState string }

func formsOpenState(b bool) string {
	if b {
		return "open"
	}
	return "closed"
}

// formsDetailsOpenChanging is called (from the mutation record, before
// the change is applied) when a details element's open attribute is
// about to change. It queues a toggle event (coalescing pending ones:
// oldState is kept, newState is read when the task runs) and schedules
// name-group exclusivity.
func (w *Window) formsDetailsOpenChanging(el *dom.Node, wasOpen bool) {
	w.rt.EnqueueJob(func() { w.formsDetailsExclusive(el) })
	if w.fm.toggles[el] != nil {
		return
	}
	t := &formsToggle{oldState: formsOpenState(wasOpen)}
	w.fm.toggles[el] = t
	w.Post("details-toggle", func() {
		delete(w.fm.toggles, el)
		ns := formsOpenState(el.HasAttribute("open"))
		if ns == t.oldState {
			return
		}
		w.FireEventData(el, "toggle", "ToggleEvent", false, false, &EventData{OldState: t.oldState, NewState: ns})
	})
}

// formsDetailsExclusive closes the other open details elements of an open
// details element's name group.
func (w *Window) formsDetailsExclusive(el *dom.Node) {
	name := el.GetAttr("name")
	if name == "" || !el.HasAttribute("open") {
		return
	}
	var others []*dom.Node
	el.Root().Walk(func(x *dom.Node) bool {
		if x != el && x.IsHTMLElement("details") && x.GetAttr("name") == name && x.HasAttribute("open") {
			others = append(others, x)
		}
		return true
	})
	for _, x := range others {
		x.RemoveAttribute("open")
	}
}

// ---------------------------------------------------------------------------
// Hyperlink URL decomposition (HTMLHyperlinkElementUtils)

// hyperlinkURL is the element's url ("reinitialize url"): its href
// attribute parsed against the node document's base URL with the
// document's encoding; nil without href or when parsing fails. The
// record is fresh: setters may modify it.
func (w *Window) hyperlinkURL(n *dom.Node) *urlRec {
	v, ok := n.GetAttribute("href")
	if !ok {
		return nil
	}
	rec, err := netload.ResolveRecord(w.nodeDocBase(n), v, nodeDocEncoding(n))
	if err != nil {
		return nil
	}
	return rec
}

func (w *Window) formsHyperlinkMixin(cl *Class) {
	part := func(name string, get func(u *urlRec) string, set func(n *dom.Node, u *urlRec, v string)) {
		getter := func(c *Call) js.Value {
			u := w.hyperlinkURL(c.Node())
			if u == nil {
				if name == "protocol" {
					return Str(":")
				}
				return Str("")
			}
			return Str(get(u))
		}
		if set == nil {
			cl.Getter(name, getter)
			return
		}
		cl.Prop(name, getter, func(c *Call, v js.Value) {
			n := c.Node()
			u := w.hyperlinkURL(n)
			if u == nil {
				return
			}
			set(n, u, w.toStr(v))
			n.SetAttribute("href", u.String()) // "update href"
		})
	}
	part("origin", w.urlOrigin, nil)
	part("protocol", (*urlRec).Protocol, func(_ *dom.Node, u *urlRec, v string) { u.SetProtocol(v) })
	part("username", func(u *urlRec) string { return u.Username }, func(_ *dom.Node, u *urlRec, v string) { u.SetUsername(v) })
	part("password", func(u *urlRec) string { return u.Password }, func(_ *dom.Node, u *urlRec, v string) { u.SetPassword(v) })
	part("host", (*urlRec).HostPort, func(_ *dom.Node, u *urlRec, v string) { u.SetHost(v) })
	part("hostname", (*urlRec).Hostname, func(_ *dom.Node, u *urlRec, v string) { u.SetHostname(v) })
	part("port", (*urlRec).PortString, func(_ *dom.Node, u *urlRec, v string) { u.SetPort(v) })
	part("pathname", (*urlRec).PathString, func(_ *dom.Node, u *urlRec, v string) { u.SetPathname(v) })
	part("search", (*urlRec).Search, func(n *dom.Node, u *urlRec, v string) {
		u.SetSearch(v, netload.QueryEncoder(nodeDocEncoding(n)))
	})
	part("hash", (*urlRec).Hash, func(_ *dom.Node, u *urlRec, v string) { u.SetHash(v) })
	cl.Method("toString", 0, func(c *Call) js.Value { return Str(w.reflectURL(c.Node(), "href")) })
}
