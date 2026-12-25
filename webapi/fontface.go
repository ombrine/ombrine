package webapi

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/internal/csp"
	"browser/internal/secfetch"
	"browser/js"
	"browser/netload"
)

// CSS Font Loading API: FontFace, FontFaceSet (document.fonts) and
// FontFaceSetLoadEvent.
//
// Faces are owned by the host (FontHost): the engine registers both the
// document's @font-face rules (CSS-connected faces) and faces created by
// script with the document's font database, loads them lazily or on
// request, and reports status changes. webapi keeps the JS side: wrapper
// identity, the loaded promises, the set's membership for script faces,
// its status, ready promise and loading events. Hosts without FontHost
// get a minimal built-in implementation (faces load and report status but
// do not render).

// FontFaceStatus is FontFace.status.
type FontFaceStatus int

// FontFace statuses.
const (
	FontFaceUnloaded FontFaceStatus = iota
	FontFaceLoading
	FontFaceLoaded
	FontFaceError
)

func (s FontFaceStatus) String() string {
	switch s {
	case FontFaceLoading:
		return "loading"
	case FontFaceLoaded:
		return "loaded"
	case FontFaceError:
		return "error"
	}
	return "unloaded"
}

// FontFaceHandle is a font face owned by the host.
type FontFaceHandle interface {
	// Rule holds the face's descriptors (read-only for webapi).
	Rule() *css.FontFaceRule
	Status() FontFaceStatus
	// CSSConnected reports whether the face comes from an @font-face rule.
	CSSConnected() bool
	// ErrorName is the DOMException name of a failed face: "SyntaxError"
	// (no valid source, unparsable data) or "NetworkError".
	ErrorName() string
}

// FontHost is the optional host extension backing the CSS Font Loading
// API. All methods are called on the event loop.
type FontHost interface {
	// CSSFontFaces returns the document's CSS-connected faces in
	// document order (the same handle for the same face across calls).
	CSSFontFaces() []FontFaceHandle
	// NewFontFace creates a face for script: rule carries the family,
	// descriptors and URL sources; data is the binary source when hasData
	// (then the face is parsed right away: loaded or error).
	NewFontFace(rule *css.FontFaceRule, data []byte, hasData bool) FontFaceHandle
	// SetFontFaceDescriptor changes descriptor name (a CSS descriptor
	// name such as "font-weight") of a face; false if value is invalid.
	SetFontFaceDescriptor(h FontFaceHandle, name, value string) bool
	// LoadFontFace starts loading an unloaded face.
	LoadFontFace(h FontFaceHandle)
	// SetFontFaceInSet adds a script face to (or removes it from) the
	// document's font face set: only faces in the set render.
	SetFontFaceInSet(h FontFaceHandle, in bool)
	// SetFontFaceObserver installs the function called (on the event
	// loop) after a face's status changed.
	SetFontFaceObserver(fn func(h FontFaceHandle))
}

// FontEnvironment is an optional FontHost extension: while
// FontsPendingOnEnvironment reports true (the document is still loading,
// so layout may still request fonts) document.fonts.ready stays pending.
// The host calls the status observer with a nil handle when it turns
// false.
type FontEnvironment interface {
	FontsPendingOnEnvironment() bool
}

// FontDescriptor converts @font-face descriptors to the font database's.
func FontDescriptor(r *css.FontFaceRule) text.WebFontDescriptor {
	var d text.WebFontDescriptor
	if r == nil {
		return d
	}
	clampW := func(v float64) int { return int(math.Round(math.Max(1, math.Min(1000, v)))) }
	d.Weight = [2]int{clampW(r.WeightMin), clampW(r.WeightMax)}
	clampS := func(v float64) int { return int(math.Round(math.Max(1, math.Min(1000, v)))) }
	d.Stretch = [2]int{clampS(r.StretchMin), clampS(r.StretchMax)}
	switch r.Style.Kind {
	case css.FontStyleKindItalic:
		d.Style = text.StyleItalic
	case css.FontStyleKindOblique:
		d.Style = text.StyleOblique
	}
	for _, ur := range r.UnicodeRange {
		d.UnicodeRanges = append(d.UnicodeRanges, [2]rune{ur.Lo, ur.Hi})
	}
	for _, f := range r.FeatureSettings {
		v := f.Value
		if !(v >= 0) {
			v = 0
		}
		d.Features = append(d.Features, text.Feature{Tag: f.Tag, Value: int(math.Min(v, 65535))})
	}
	for _, v := range r.VariationSettings {
		d.Variations = append(d.Variations, text.Variation{Tag: v.Tag, Value: v.Value})
	}
	d.SizeAdjust = r.SizeAdjust
	if r.AscentOverride >= 0 {
		d.AscentOverride = text.MetricOverride{Set: true, Value: r.AscentOverride}
	}
	if r.DescentOverride >= 0 {
		d.DescentOverride = text.MetricOverride{Set: true, Value: r.DescentOverride}
	}
	if r.LineGapOverride >= 0 {
		d.LineGapOverride = text.MetricOverride{Set: true, Value: r.LineGapOverride}
	}
	d.Block = r.Display != "swap"
	return d
}

// fontFaceCSSName maps a FontFace attribute to its descriptor name.
func fontFaceCSSName(attr string) (string, string) {
	for _, d := range css.FontFaceDescriptors {
		if d.Attr == attr {
			return d.Name, d.Default
		}
	}
	return "", ""
}

// maxScriptFontFaces bounds the faces script can create per window.
const maxScriptFontFaces = 2000

// fontSet is the host of document.fonts.
type fontSet struct {
	Target
	w       *Window
	host    FontHost
	faces   map[FontFaceHandle]*fontFaceObj
	added   []FontFaceHandle // script faces in the set, in insertion order
	loading map[FontFaceHandle]bool
	loaded  []FontFaceHandle
	failed  []FontFaceHandle
	ready   *js.Object // current ready promise
	resolve func(js.Value)
	pending bool // ready is unresolved
	loads   []*fontLoadReq
	created int
}

type fontLoadReq struct {
	faces           []FontFaceHandle
	resolve, reject func(js.Value)
}

// fontFaceObj is the host of a FontFace object.
type fontFaceObj struct {
	h       FontFaceHandle
	obj     *js.Object
	attrs   map[string]string // attribute values set by script (by attribute name)
	initErr bool              // constructor arguments invalid: status error, SyntaxError
	errMsg  string            // message of that SyntaxError, when Blink has a specific one
	binary  bool              // the source is binary data
	promise *js.Object
	resolve func(js.Value)
	reject  func(js.Value)
	settled bool
}

func (fo *fontFaceObj) status() FontFaceStatus {
	if fo.initErr {
		return FontFaceError
	}
	return fo.h.Status()
}

func (w *Window) installFonts() {
	fsc := w.DefineClass("FontFaceSet", "EventTarget", nil, 0)
	fsh := func(c *Call) *fontSet { return HostAs[*fontSet](c) }
	fsc.Getter("status", func(c *Call) js.Value {
		if fsh(c).isLoading() {
			return Str("loading")
		}
		return Str("loaded")
	})
	fsc.Getter("size", func(c *Call) js.Value { return Int(len(fsh(c).members())) })
	fsc.PromiseGetter("ready", func(c *Call) js.Value { return fsh(c).readyPromise().Value() })
	fsc.PromiseMethod("load", 1, func(c *Call) js.Value {
		c.Need(1)
		return fsh(c).load(c.Str(0), c.StrOr(1, " "))
	})
	fsc.Method("check", 1, func(c *Call) js.Value {
		c.Need(1)
		fs := fsh(c)
		q, ok := css.ParseFontQuery(c.Str(0))
		if !ok {
			c.DOMError("SyntaxError", "Failed to execute 'check' on 'FontFaceSet': Could not resolve '"+c.Str(0)+"' as a font.")
		}
		for _, h := range fs.match(q, c.StrOr(1, " ")) {
			if fs.obj(h).status() != FontFaceLoaded {
				return Bool(false)
			}
		}
		return Bool(true)
	})
	fsc.Method("add", 1, func(c *Call) js.Value {
		c.Need(1)
		fs := fsh(c)
		fo, ok := ArgHost[*fontFaceObj](c, 0)
		if !ok {
			c.TypeError("Failed to execute 'add' on 'FontFaceSet': parameter 1 is not of type 'FontFace'.")
		}
		if fo.h.CSSConnected() {
			c.DOMError("InvalidModificationError", "Failed to execute 'add' on 'FontFaceSet': Cannot add a CSS-connected FontFace.")
		}
		fs.add(fo)
		return c.This
	})
	fsc.Method("delete", 1, func(c *Call) js.Value {
		c.Need(1)
		fo, ok := ArgHost[*fontFaceObj](c, 0)
		if !ok {
			c.TypeError("Failed to execute 'delete' on 'FontFaceSet': parameter 1 is not of type 'FontFace'.")
		}
		return Bool(fsh(c).remove(fo.h))
	})
	fsc.Method("clear", 0, func(c *Call) js.Value {
		fs := fsh(c)
		for _, h := range append([]FontFaceHandle(nil), fs.added...) {
			fs.remove(h)
		}
		return js.Undefined
	})
	fsc.Method("has", 1, func(c *Call) js.Value {
		c.Need(1)
		fo, ok := ArgHost[*fontFaceObj](c, 0)
		if !ok {
			c.TypeError("Failed to execute 'has' on 'FontFaceSet': parameter 1 is not of type 'FontFace'.")
		}
		return Bool(fsh(c).has(fo.h))
	})
	fsc.Method("forEach", 1, func(c *Call) js.Value {
		fs := fsh(c)
		cb := c.Func(0)
		this := c.Arg(1)
		for _, h := range fs.members() {
			v := fs.obj(h).obj.Value()
			c.Call(cb.Value(), this, v, v, c.This)
		}
		return js.Undefined
	})
	iter := func(kind int) Fn {
		return func(c *Call) js.Value {
			fs := fsh(c)
			var pairs []js.Value
			for _, h := range fs.members() {
				v := fs.obj(h).obj.Value()
				pairs = append(pairs, w.NewArray(v, v))
			}
			return c.Call(w.helper("makeIterator"), js.Undefined, w.NewArray(pairs...), Int(kind))
		}
	}
	fsc.Method("keys", 0, iter(1))
	fsc.Method("values", 0, iter(1))
	fsc.Method("entries", 0, iter(2))
	fsc.Iterable("values")
	fsc.Handlers("loading", "loadingdone", "loadingerror")

	ev := w.DefineClass("FontFaceSetLoadEvent", "Event", func(c *Call) js.Value {
		c.Need(1)
		e := dom.NewEvent(c.Str(0), false, false)
		e.Interface = "FontFaceSetLoadEvent"
		e.TimeStamp = w.nowMS()
		d := &EventData{wrapper: c.This.Object(), wrapperW: w}
		e.Detail = d
		dict := c.Arg(1).Object()
		if !c.Arg(1).IsNullish() && dict == nil {
			c.TypeError("Failed to construct 'FontFaceSetLoadEvent': The provided value is not of type 'FontFaceSetLoadEventInit'.")
		}
		w.initEventDict(c, e, dict)
		var faces []js.Value
		if dict != nil {
			if v := c.Get(dict, "fontfaces"); v.IsObject() {
				n := int(w.toNum(c.Get(v.Object(), "length")))
				for i := 0; i < n && i < 1<<16; i++ {
					fv := c.Get(v.Object(), strconv.Itoa(i))
					if _, ok := fv.Object().Host().(*fontFaceObj); !ok || !fv.IsObject() {
						c.TypeError("Failed to construct 'FontFaceSetLoadEvent': Failed to read the 'fontfaces' property from 'FontFaceSetLoadEventInit': Failed to convert value to 'FontFace'.")
					}
					faces = append(faces, fv)
				}
			}
		}
		d.setValue("fontfaces", w.fontFrozenArray(faces))
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 1)
	ev.Getter("fontfaces", func(c *Call) js.Value {
		e := HostAs[*dom.Event](c)
		if d := eventData(e); d != nil {
			if v := d.value("fontfaces"); !v.IsUndefined() {
				return v
			}
		}
		return w.fontFrozenArray(nil)
	})

	ff := w.DefineClass("FontFace", "", func(c *Call) js.Value {
		c.Need(2)
		w.constructFontFace(c)
		return js.Undefined
	}, 2)
	ffh := func(c *Call) *fontFaceObj { return HostAs[*fontFaceObj](c) }
	ff.Prop("family", func(c *Call) js.Value { return Str(ffh(c).h.Rule().Family) }, func(c *Call, v js.Value) {
		fo := ffh(c)
		s := w.toStr(v)
		if !w.fontSetState().host.SetFontFaceDescriptor(fo.h, "font-family", s) {
			c.DOMError("SyntaxError", "Failed to set the 'family' property on 'FontFace': '"+s+"' is not a valid family name.")
		}
	})
	for _, d := range css.FontFaceDescriptors {
		attr := d.Attr
		ff.Prop(attr, func(c *Call) js.Value { return Str(ffh(c).attr(attr)) }, func(c *Call, v js.Value) {
			fo := ffh(c)
			s := w.toStr(v)
			name, _ := fontFaceCSSName(attr)
			if !w.fontSetState().host.SetFontFaceDescriptor(fo.h, name, s) {
				c.DOMError("SyntaxError", "Failed to set the '"+attr+"' property on 'FontFace': Failed to set '"+s+"' as a property value.")
			}
			if fo.attrs == nil {
				fo.attrs = map[string]string{}
			}
			fo.attrs[attr] = strings.TrimSpace(s)
		})
	}
	ff.Getter("status", func(c *Call) js.Value { return Str(ffh(c).status().String()) })
	ff.PromiseGetter("loaded", func(c *Call) js.Value { return w.fontSetState().loadedPromise(ffh(c)).Value() })
	ff.PromiseMethod("load", 0, func(c *Call) js.Value {
		fo := ffh(c)
		fs := w.fontSetState()
		if !fo.initErr && fo.h.Status() == FontFaceUnloaded {
			fs.host.LoadFontFace(fo.h)
		}
		return fs.loadedPromise(fo).Value()
	})
}

// fontFrozenArray returns a frozen JS array of vals.
func (w *Window) fontFrozenArray(vals []js.Value) js.Value {
	a := w.NewArray(vals...)
	if f := w.helper("freeze"); f.IsCallable() {
		if v, err := w.rt.Call(f, js.Undefined, a); err == nil {
			return v
		}
	}
	return a
}

// attr returns the value of a FontFace descriptor attribute.
func (fo *fontFaceObj) attr(attr string) string {
	if v, ok := fo.attrs[attr]; ok {
		return v
	}
	name, def := fontFaceCSSName(attr)
	if attr == "unicodeRange" {
		return serializeUnicodeRange(fo.h.Rule().UnicodeRange)
	}
	if v, ok := fo.h.Rule().DescriptorText(name); ok {
		return v
	}
	return def
}

// serializeUnicodeRange serializes unicode-range as Chromium does.
func serializeUnicodeRange(rs []css.UnicodeRange) string {
	if len(rs) == 0 {
		return "U+0-10FFFF"
	}
	var b strings.Builder
	for i, r := range rs {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("U+" + strings.ToUpper(strconv.FormatInt(int64(r.Lo), 16)))
		if r.Hi != r.Lo {
			b.WriteString("-" + strings.ToUpper(strconv.FormatInt(int64(r.Hi), 16)))
		}
	}
	return b.String()
}

// constructFontFace implements new FontFace(family, source, descriptors).
// Invalid arguments do not throw: the face is created with status
// "error" and its loaded promise rejects with a SyntaxError.
func (w *Window) constructFontFace(c *Call) {
	fs := w.fontSetState()
	if fs.created >= maxScriptFontFaces {
		c.DOMError("QuotaExceededError", "Failed to construct 'FontFace': too many font faces.")
	}
	fs.created++
	family := c.Str(0)
	base := ""
	if u := w.host.BaseURL(); u != nil {
		base = u.String()
	}
	rule := css.NewFontFaceRule(family, base)
	bad := strings.TrimSpace(family) == ""
	attrs := map[string]string{}
	if dict := c.Arg(2).Object(); dict != nil {
		for _, d := range css.FontFaceDescriptors {
			v := c.Get(dict, d.Attr)
			if v.IsUndefined() {
				continue
			}
			s := w.toStr(v)
			attrs[d.Attr] = strings.TrimSpace(s)
			if !css.SetFontFaceDescriptor(rule, d.Name, s) {
				bad = true
			}
		}
	} else if !c.Arg(2).IsNullish() {
		c.TypeError("Failed to construct 'FontFace': The provided value is not of type 'FontFaceDescriptors'.")
	}
	var data []byte
	hasData := false
	srcErr := ""
	src := c.Arg(1)
	if b, ok := w.bufferSource(src); ok && src.IsObject() {
		data = append([]byte(nil), b...)
		hasData = true
	} else {
		text := w.toStr(src)
		srcs := css.ParseFontSources(text, base)
		if len(srcs) == 0 {
			bad = true
			srcErr = "The source provided ('" + text + "') could not be parsed as a value list."
		}
		rule.Sources = srcs
	}
	binary := hasData
	if bad {
		rule.Sources = nil
		hasData = false
	}
	h := fs.host.NewFontFace(rule, data, hasData)
	fo := &fontFaceObj{h: h, obj: c.This.Object(), attrs: attrs, initErr: bad, errMsg: srcErr, binary: binary}
	c.This.Object().SetHost(fo)
	fs.faces[h] = fo
}

// fontSetState returns document.fonts' state, creating it on first use.
func (w *Window) fontSetState() *fontSet {
	if w.fonts == nil {
		fs := &fontSet{w: w, faces: map[FontFaceHandle]*fontFaceObj{}, loading: map[FontFaceHandle]bool{}}
		if fh, ok := w.host.(FontHost); ok {
			fs.host = fh
		} else {
			fs.host = &basicFontHost{w: w}
		}
		w.fonts = w.rt.NewHostObject(w.classes["FontFaceSet"].JS, fs)
		fs.SetJSObject(w.fonts)
		fs.host.SetFontFaceObserver(fs.observe)
	}
	return w.fonts.Host().(*fontSet)
}

func (w *Window) fontFaceSet() js.Value {
	w.fontSetState()
	return w.fonts.Value()
}

// obj returns the FontFace wrapper of h (created for CSS faces).
func (fs *fontSet) obj(h FontFaceHandle) *fontFaceObj {
	if fo := fs.faces[h]; fo != nil {
		return fo
	}
	o := fs.w.rt.NewHostObject(fs.w.classes["FontFace"].JS, nil)
	fo := &fontFaceObj{h: h, obj: o}
	o.SetHost(fo)
	fs.faces[h] = fo
	return fo
}

// members returns the faces of the set: CSS-connected faces in document
// order, then faces added by script.
func (fs *fontSet) members() []FontFaceHandle {
	out := append([]FontFaceHandle(nil), fs.host.CSSFontFaces()...)
	// forget wrappers of CSS faces that left the document
	if len(fs.faces) > 4*maxScriptFontFaces {
		keep := map[FontFaceHandle]bool{}
		for _, h := range out {
			keep[h] = true
		}
		for h, fo := range fs.faces {
			if h.CSSConnected() && !keep[h] && !fo.pendingPromise() {
				delete(fs.faces, h)
			}
		}
	}
	return append(out, fs.added...)
}

func (fo *fontFaceObj) pendingPromise() bool { return fo.promise != nil && !fo.settled }

func (fs *fontSet) has(h FontFaceHandle) bool {
	for _, m := range fs.members() {
		if m == h {
			return true
		}
	}
	return false
}

func (fs *fontSet) isLoading() bool {
	if len(fs.loading) > 0 {
		return true
	}

	for _, h := range fs.members() {
		if fs.statusOf(h) == FontFaceLoading {
			return true
		}
	}
	return false
}

// readyBlocked reports whether fonts.ready must stay pending: faces are
// loading or the set is pending on the environment.
func (fs *fontSet) readyBlocked() bool {
	if fs.isLoading() {
		return true
	}
	env, ok := fs.host.(FontEnvironment)
	return ok && env.FontsPendingOnEnvironment()
}

func (fs *fontSet) statusOf(h FontFaceHandle) FontFaceStatus {
	if fo := fs.faces[h]; fo != nil {
		return fo.status()
	}
	return h.Status()
}

func (fs *fontSet) add(fo *fontFaceObj) {
	for _, h := range fs.added {
		if h == fo.h {
			return
		}
	}
	fs.added = append(fs.added, fo.h)
	if !fo.initErr {
		fs.host.SetFontFaceInSet(fo.h, true)
	}
	if fo.status() == FontFaceLoading {
		fs.startedLoading(fo.h)
	}
}

func (fs *fontSet) remove(h FontFaceHandle) bool {
	if h.CSSConnected() {
		return false
	}
	for i, x := range fs.added {
		if x == h {
			fs.added = withoutAt(fs.added, i)
			fs.host.SetFontFaceInSet(h, false)
			if fs.loading[h] {
				delete(fs.loading, h)
				fs.maybeFinish()
			}
			return true
		}
	}
	return false
}

// readyPromise returns document.fonts.ready.
func (fs *fontSet) readyPromise() *js.Object {
	if fs.ready == nil || (!fs.pending && fs.readyBlocked()) {
		p, resolve, _ := fs.w.NewPromise()
		fs.ready, fs.resolve, fs.pending = p, resolve, true
	}
	if fs.pending && !fs.readyBlocked() {
		fs.pending = false
		fs.resolve(fs.obj0())
	}
	return fs.ready
}

func (fs *fontSet) obj0() js.Value { return fs.JSObject().Value() }

// loadedPromise returns a face's [[FontStatusPromise]] (created lazily so
// that failures nobody observes are not unhandled rejections).
func (fs *fontSet) loadedPromise(fo *fontFaceObj) *js.Object {
	if fo.promise == nil {
		fo.promise, fo.resolve, fo.reject = fs.w.NewPromise()
	}
	fs.settle(fo)
	return fo.promise
}

func (fs *fontSet) faceError(fo *fontFaceObj) js.Value {
	name := "NetworkError"
	msg := "A network error occurred."
	if fo.initErr || fo.h.ErrorName() == "SyntaxError" {
		name, msg = "SyntaxError", "Could not load the font face: invalid source or data."
		switch {
		case fo.errMsg != "":
			msg = fo.errMsg
		case fo.binary && !fo.initErr:
			msg = "Invalid font data in ArrayBuffer."
		}
	}
	return fs.w.ErrorValue(DOMErr(name, msg))
}

func (fs *fontSet) settle(fo *fontFaceObj) {
	if fo.promise == nil || fo.settled {
		return
	}
	switch fo.status() {
	case FontFaceLoaded:
		fo.settled = true
		fo.resolve(fo.obj.Value())
	case FontFaceError:
		fo.settled = true
		fo.reject(fs.faceError(fo))
	}
}

// observe is the host's status observer.
func (fs *fontSet) observe(h FontFaceHandle) {
	if fs.w.closed {
		return
	}
	if h == nil {
		// the environment stopped being pending: resolve ready unless
		// faces are still loading (then maybeFinish resolves it)
		if fs.pending && !fs.readyBlocked() {
			fs.w.host.PostTask("font-loading", func() {
				if !fs.w.closed && fs.pending && !fs.readyBlocked() {
					fs.pending = false
					fs.resolve(fs.obj0())
					fs.w.PerformMicrotaskCheckpoint()
				}
			})
		}
		return
	}
	fo := fs.faces[h]
	if fo != nil {
		fs.settle(fo)
	}
	st := h.Status()
	if fs.has(h) {
		switch st {
		case FontFaceLoading:
			fs.startedLoading(h)
		case FontFaceLoaded, FontFaceError:
			if fs.loading[h] {
				delete(fs.loading, h)
				if st == FontFaceLoaded {
					fs.loaded = append(fs.loaded, h)
				} else {
					fs.failed = append(fs.failed, h)
				}
				fs.maybeFinish()
			}
		}
	}
	fs.checkLoads()
}

// startedLoading switches the set to loading (CSS Font Loading §2.4).
func (fs *fontSet) startedLoading(h FontFaceHandle) {
	if fs.loading[h] {
		return
	}
	first := len(fs.loading) == 0
	fs.loading[h] = true
	if !first {
		return
	}
	if fs.ready == nil || !fs.pending {
		p, resolve, _ := fs.w.NewPromise()
		fs.ready, fs.resolve, fs.pending = p, resolve, true
	}
	fs.w.host.PostTask("font-loading", func() {
		if !fs.w.closed {
			fs.w.FireEventData(fs, "loading", "FontFaceSetLoadEvent", false, false, fs.loadEventData(nil))
		}
	})
}

func (fs *fontSet) loadEventData(faces []FontFaceHandle) *EventData {
	d := &EventData{}
	var vals []js.Value
	for _, h := range faces {
		vals = append(vals, fs.obj(h).obj.Value())
	}
	d.setValue("fontfaces", fs.w.fontFrozenArray(vals))
	return d
}

// maybeFinish switches the set to loaded when no face is loading.
func (fs *fontSet) maybeFinish() {
	if len(fs.loading) > 0 {
		return
	}
	loaded, failed := fs.loaded, fs.failed
	fs.loaded, fs.failed = nil, nil
	fs.w.host.PostTask("font-loading", func() {
		if fs.w.closed {
			return
		}
		fs.w.FireEventData(fs, "loadingdone", "FontFaceSetLoadEvent", false, false, fs.loadEventData(loaded))
		if len(failed) > 0 {
			fs.w.FireEventData(fs, "loadingerror", "FontFaceSetLoadEvent", false, false, fs.loadEventData(failed))
		}
		if fs.pending && !fs.readyBlocked() {
			fs.pending = false
			fs.resolve(fs.obj0())
		}
		fs.w.PerformMicrotaskCheckpoint()
	})
}

// match finds the faces of the set matching a font query for text (CSS
// Font Loading §2.6 "find the matching font faces").
func (fs *fontSet) match(q css.FontQuery, txt string) []FontFaceHandle {
	members := fs.members()
	var out []FontFaceHandle
	seen := map[FontFaceHandle]bool{}
	st := text.StyleNormal
	switch q.Style.Kind {
	case css.FontStyleKindItalic:
		st = text.StyleItalic
	case css.FontStyleKindOblique:
		st = text.StyleOblique
	}
	for _, fam := range q.Families {
		key := strings.ToLower(strings.TrimSpace(fam))
		var cands []FontFaceHandle
		var descs []text.WebFontDescriptor
		for _, h := range members {
			if fo := fs.faces[h]; fo != nil && fo.initErr {
				continue
			}
			if strings.ToLower(strings.TrimSpace(h.Rule().Family)) == key {
				cands = append(cands, h)
				descs = append(descs, FontDescriptor(h.Rule()))
			}
		}
		for _, i := range text.SelectFaces(descs, txt, int(q.Weight), st, int(q.Stretch)) {
			if !seen[cands[i]] {
				seen[cands[i]] = true
				out = append(out, cands[i])
			}
		}
	}
	return out
}

// load implements document.fonts.load(font, text).
func (fs *fontSet) load(font, txt string) js.Value {
	q, ok := css.ParseFontQuery(font)
	if !ok {
		return fs.w.RejectedPromise(DOMErr("SyntaxError", "Failed to execute 'load' on 'FontFaceSet': Could not resolve '"+font+"' as a font."))
	}
	faces := fs.match(q, txt)
	for _, h := range faces {
		if fs.statusOf(h) == FontFaceUnloaded {
			fs.host.LoadFontFace(h)
		}
	}
	p, resolve, reject := fs.w.NewPromise()
	if len(fs.loads) < 10000 {
		fs.loads = append(fs.loads, &fontLoadReq{faces: faces, resolve: resolve, reject: reject})
	} else {
		reject(fs.w.ErrorValue(DOMErr("QuotaExceededError", "too many pending font loads")))
	}
	fs.checkLoads()
	return p.Value()
}

// checkLoads settles document.fonts.load() promises whose faces finished.
func (fs *fontSet) checkLoads() {
	keep := fs.loads[:0]
	for _, r := range fs.loads {
		done, failed := true, false
		for _, h := range r.faces {
			switch fs.statusOf(h) {
			case FontFaceLoaded:
			case FontFaceError:
				failed = true
			default:
				done = false
			}
		}
		if !done {
			keep = append(keep, r)
			continue
		}
		if failed {
			r.reject(fs.w.ErrorValue(DOMErr("NetworkError", "A network error occurred.")))
			continue
		}
		var vals []js.Value
		for _, h := range r.faces {
			vals = append(vals, fs.obj(h).obj.Value())
		}
		r.resolve(fs.w.NewArray(vals...))
	}
	for i := len(keep); i < len(fs.loads); i++ {
		fs.loads[i] = nil
	}
	fs.loads = keep
}

// ---------------------------------------------------------------------------
// basicFontHost: FontHost for hosts without one (tests, tools). Faces load
// (binary data is parsed, URLs are fetched in CORS mode) and report their
// status, but nothing renders with them.

type basicFontHost struct {
	w   *Window
	obs func(FontFaceHandle)
}

type basicFace struct {
	rule   *css.FontFaceRule
	status FontFaceStatus
	err    string
	inSet  bool
}

func (f *basicFace) Rule() *css.FontFaceRule            { return f.rule }
func (f *basicFace) Status() FontFaceStatus             { return f.status }
func (f *basicFace) CSSConnected() bool                 { return false }
func (f *basicFace) ErrorName() string                  { return f.err }
func (b *basicFontHost) CSSFontFaces() []FontFaceHandle { return nil }

func (b *basicFontHost) SetFontFaceObserver(fn func(FontFaceHandle)) { b.obs = fn }

func (b *basicFontHost) NewFontFace(rule *css.FontFaceRule, data []byte, hasData bool) FontFaceHandle {
	f := &basicFace{rule: rule}
	switch {
	case hasData:
		if validFontData(data) {
			f.status = FontFaceLoaded
		} else {
			f.status, f.err = FontFaceError, "SyntaxError"
		}
	case len(rule.Sources) == 0:
		f.status, f.err = FontFaceError, "SyntaxError"
	}
	return f
}

// validFontData reports whether data parses as a font.
func validFontData(data []byte) bool {
	_, err := text.NewFontDB().NewDocumentDB().AddWebFont("x", data, text.WebFontDescriptor{})
	return err == nil
}

func (b *basicFontHost) SetFontFaceDescriptor(h FontFaceHandle, name, value string) bool {
	f, ok := h.(*basicFace)
	if !ok {
		return false
	}
	r := f.rule.Clone()
	if !css.SetFontFaceDescriptor(r, name, value) {
		return false
	}
	f.rule = r
	return true
}

func (b *basicFontHost) SetFontFaceInSet(h FontFaceHandle, in bool) {
	if f, ok := h.(*basicFace); ok {
		f.inSet = in
	}
}

func (b *basicFontHost) LoadFontFace(h FontFaceHandle) {
	f, ok := h.(*basicFace)
	if !ok || f.status != FontFaceUnloaded {
		return
	}
	f.status = FontFaceLoading
	b.notify(f)
	b.tryFrom(f, 0)
}

func (b *basicFontHost) notify(f *basicFace) {
	if b.obs != nil {
		b.obs(f)
	}
}

func (b *basicFontHost) tryFrom(f *basicFace, i int) {
	w := b.w
	for ; i < len(f.rule.Sources); i++ {
		s := f.rule.Sources[i]
		if s.URL == "" || !FontFormatSupported(s.Format, s.Tech) {
			continue
		}
		u, err := netload.ParseURL(s.URL)
		if err != nil {
			continue
		}
		if u = w.cspUpgrade(u); !w.cspAllowsRequest(csp.FontSrc, u) {
			continue // blocked by font-src (csp.go): as a failed load
		}
		next := i + 1
		org := w.effOrigin()
		req := secfetch.Request{URL: u, Dest: netload.DestFont, Mode: secfetch.CORS, Origin: org,
			Initiator: w.docURL(), TopLevel: w.topDocURL(), InitiatorAddressSpace: w.addrSpace(),
			CrossSiteAncestor: w.crossSiteAncestor(), ReferrerPolicy: w.docReferrerPolicy(),
			NoReferrer: org.IsOpaque()} // referrer.go
		cspList := w.CSPList()
		cspBase := csp.Request{Directive: csp.FontSrc}
		if !cspList.Empty() {
			cspSecfetch(&req, cspList, cspBase, w.cspPostReport)
		}
		ld := w.host.Loader()
		finish := func(ok bool) {
			w.host.PostTask("networking", func() {
				if w.closed {
					return
				}
				if ok {
					f.status = FontFaceLoaded
					b.notify(f)
					return
				}
				b.tryFrom(f, next)
			})
		}
		// through the page's request scheduler (netbudget.go); the font
		// bytes stay charged while the face holds them
		w.schedule(netHostKey(u), 0, func(t *netTicket) {
			ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
			defer cancel()
			rq := req
			rq.MaxBodySize = t.reserve
			r, err := secfetch.Fetch(ctx, ld, rq)
			if errors.Is(err, netload.ErrTooLarge) && t.retry() {
				return // again once a full-size reservation is free
			}
			cspOK := err == nil && r != nil && (cspList.Empty() || cspCheckHops(cspList, cspBase, r.URLList).Allowed)
			ok := cspOK && r.Response != nil && r.Response.OK() && validFontData(r.Response.Body)
			var body []byte
			if ok {
				body = r.Response.Body
			}
			if t.finish(body) != nil {
				ok = false
			}
			finish(ok)
		}, func(error) { finish(false) })
		return
	}
	f.status, f.err = FontFaceError, "NetworkError"
	b.notify(f)
}

// FontFormatSupported reports whether a src entry's format() and tech()
// hints name something the browser can load (unsupported entries are
// skipped without fetching them).
func FontFormatSupported(format string, tech []string) bool {
	switch strings.ToLower(format) {
	case "", "woff", "woff2", "truetype", "opentype", "collection", "ttf", "otf",
		"woff-variations", "woff2-variations", "truetype-variations", "opentype-variations":
	default:
		return false
	}
	for _, t := range tech {
		switch strings.ToLower(t) {
		case "features-opentype", "variations", "palettes", "color-colrv0", "color-colrv1", "color-cbdt", "color-sbix":
		default: // features-aat, features-graphite, color-svg, incremental
			return false
		}
	}
	return true
}
