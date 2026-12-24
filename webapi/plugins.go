package webapi

import (
	"runtime"
	"sync"

	"browser/internal/gctune"
	"browser/js"
)

// navState holds a window's navigator and screen objects that must keep
// their identity (navigator.plugins === navigator.plugins).
type navState struct {
	plugins, mimeTypes *js.Object
	languages          *js.Object
	orientation        *Target // screen.orientation (screenorientation.go)
}

// navLanguages is navigator.languages: one frozen array per realm, the
// same object on every read.
func (w *Window) navLanguages(c *Call, langs []string) js.Value {
	if w.navx.languages == nil {
		a := w.StrArray(langs)
		c.Call(w.helper("freeze"), js.Undefined, a)
		w.navx.languages = a.Object()
	}
	return w.navx.languages.Value()
}

// Stub: the plugin and MIME type lists are the standard's fixed lists
// (the PDF viewer under five names), not a list of real plugins; they
// are only shown when the host has an inline PDF viewer. No plugin can
// be loaded through them.
//
// navigator.plugins, navigator.mimeTypes and navigator.pdfViewerEnabled
// (HTML "PDF viewing support"): a browser that shows PDF navigations
// inline reports pdfViewerEnabled true and the standard's hard-coded
// lists (five plugins, two MIME types), nothing else. The interfaces are
// the real legacy platform objects, as measured in Chromium 156:
// PluginArray and Plugin have indexed and (unenumerable) named
// properties, a Plugin hands out a new MimeType object on every read
// while navigator.mimeTypes keeps its two, and every MimeType's
// enabledPlugin is the Plugin it was read from (navigator.mimeTypes: the
// first plugin). Windows only: WorkerNavigator has none of this.

// PDFViewerHost may be implemented by a Host: PDFViewerEnabled reports
// whether a navigation to a PDF is shown by a built-in viewer (false: it
// is downloaded or handed to another program). Hosts without it have no
// PDF viewer.
type PDFViewerHost interface {
	PDFViewerEnabled() bool
}

func (w *Window) pdfViewerEnabled() bool {
	h, ok := w.host.(PDFViewerHost)
	return ok && h.PDFViewerEnabled()
}

// The lists of the HTML standard (system-state.html, "PDF viewer plugin
// names" and "PDF viewer mime types").
var (
	pdfPluginNames = [...]string{"PDF Viewer", "Chrome PDF Viewer", "Chromium PDF Viewer", "Microsoft Edge PDF Viewer", "WebKit built-in PDF"}
	pdfMimeTypes   = [...]string{"application/pdf", "text/pdf"}
)

const (
	pdfPluginDescription = "Portable Document Format"
	pdfPluginFilename    = "internal-pdf-viewer"
	pdfMimeSuffixes      = "pdf"
)

type pluginObj struct {
	name string
	obj  *js.Object
}

type mimeTypeObj struct {
	typ    string
	plugin *pluginObj
}

type pluginArrayObj struct{ plugins []*pluginObj }

type mimeTypeArrayObj struct{ mimes []*js.Object }

// legacyListHooks is ListHooks with the property attributes of a WebIDL
// legacy platform object that has no setters: indexed properties are
// enumerable and read-only, named ones are neither enumerable
// ([LegacyUnenumerableNamedProperties]) nor writable.
type legacyListHooks struct{ ListHooks }

// OwnAttrs implements js.HostAttrHooks.
func (h *legacyListHooks) OwnAttrs(rt *js.Runtime, key js.PropertyKey) (writable, enumerable, configurable bool) {
	_, idx := key.Index()
	return false, idx, true
}

// SetOwn implements js.HostHooks: there is no setter. An assignment to a
// supported index or name is refused (ignored in sloppy code, a TypeError
// in strict code); other indices are ignored, other names become ordinary
// expando properties.
func (h *legacyListHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	if key.IsSymbol() {
		return false, nil
	}
	if i, ok := key.Index(); ok {
		return int(i) >= h.Length(), nil
	}
	return false, nil
}

func (w *Window) newLegacyList(cl *Class, host any, h *legacyListHooks) *js.Object {
	h.W = w
	h.proto = cl.Proto()
	return w.rt.NewExoticObject(cl.JS, host, h)
}

// installPlugins defines PluginArray, Plugin, MimeTypeArray and MimeType
// and the three Navigator attributes.
func (w *Window) installPlugins(nav *Class) {
	enabled := w.pdfViewerEnabled()
	nav.Getter("plugins", func(c *Call) js.Value { return w.navx.plugins.Value() })
	nav.Getter("mimeTypes", func(c *Call) js.Value { return w.navx.mimeTypes.Value() })
	nav.Getter("pdfViewerEnabled", func(c *Call) js.Value { return Bool(enabled) })

	// item(index) takes an unsigned long (ToUint32: item(2**32) is item(0))
	index := func(c *Call, n int) int {
		c.Need(1)
		if i := c.ULong(0); int64(i) < int64(n) {
			return int(i)
		}
		return -1
	}

	mt := w.DefineClass("MimeType", "", nil, 0)
	mh := func(c *Call) *mimeTypeObj { return HostAs[*mimeTypeObj](c) }
	mt.Getter("type", func(c *Call) js.Value { return Str(mh(c).typ) })
	mt.Getter("suffixes", func(c *Call) js.Value { mh(c); return Str(pdfMimeSuffixes) })
	mt.Getter("description", func(c *Call) js.Value { mh(c); return Str(pdfPluginDescription) })
	mt.Getter("enabledPlugin", func(c *Call) js.Value { return mh(c).plugin.obj.Value() })
	w.setToStringTag(mt.Proto(), "MimeType")
	newMime := func(typ string, p *pluginObj) *js.Object {
		return w.rt.NewHostObject(mt.JS, &mimeTypeObj{typ: typ, plugin: p})
	}
	mimeIndex := func(name string) int {
		for i, t := range pdfMimeTypes {
			if t == name {
				return i
			}
		}
		return -1
	}

	pl := w.DefineClass("Plugin", "", nil, 0)
	ph := func(c *Call) *pluginObj { return HostAs[*pluginObj](c) }
	pl.Getter("name", func(c *Call) js.Value { return Str(ph(c).name) })
	pl.Getter("filename", func(c *Call) js.Value { ph(c); return Str(pdfPluginFilename) })
	pl.Getter("description", func(c *Call) js.Value { ph(c); return Str(pdfPluginDescription) })
	pl.Getter("length", func(c *Call) js.Value { ph(c); return Int(len(pdfMimeTypes)) })
	pl.Method("item", 1, func(c *Call) js.Value {
		p := ph(c)
		if i := index(c, len(pdfMimeTypes)); i >= 0 {
			return newMime(pdfMimeTypes[i], p).Value()
		}
		return js.Null
	})
	pl.Method("namedItem", 1, func(c *Call) js.Value {
		p := ph(c)
		c.Need(1)
		if i := mimeIndex(c.Str(0)); i >= 0 {
			return newMime(pdfMimeTypes[i], p).Value()
		}
		return js.Null
	})
	w.setToStringTag(pl.Proto(), "Plugin")
	newPlugin := func(name string) *pluginObj {
		p := &pluginObj{name: name}
		p.obj = w.newLegacyList(pl, p, &legacyListHooks{ListHooks{
			Length: func() int { return len(pdfMimeTypes) },
			Item:   func(i int) js.Value { return newMime(pdfMimeTypes[i], p).Value() },
			Named: func(name string) (js.Value, bool) {
				if i := mimeIndex(name); i >= 0 {
					return newMime(pdfMimeTypes[i], p).Value(), true
				}
				return js.Undefined, false
			},
			Names: func() []string { return pdfMimeTypes[:] },
		}})
		return p
	}

	pa := w.DefineClass("PluginArray", "", nil, 0)
	pah := func(c *Call) *pluginArrayObj { return HostAs[*pluginArrayObj](c) }
	pa.Getter("length", func(c *Call) js.Value { return Int(len(pah(c).plugins)) })
	pa.Method("item", 1, func(c *Call) js.Value {
		a := pah(c)
		if i := index(c, len(a.plugins)); i >= 0 {
			return a.plugins[i].obj.Value()
		}
		return js.Null
	})
	pa.Method("namedItem", 1, func(c *Call) js.Value {
		a := pah(c)
		c.Need(1)
		if p := a.named(c.Str(0)); p != nil {
			return p.obj.Value()
		}
		return js.Null
	})
	// refresh() has nothing to rescan: the list is fixed. Chromium
	// reloads the page for refresh(true); so do we.
	pa.Method("refresh", 0, func(c *Call) js.Value {
		pah(c)
		if c.Bool(0) {
			w.host.HistoryGo(0)
		}
		return js.Undefined
	})
	w.setToStringTag(pa.Proto(), "PluginArray")

	ma := w.DefineClass("MimeTypeArray", "", nil, 0)
	mah := func(c *Call) *mimeTypeArrayObj { return HostAs[*mimeTypeArrayObj](c) }
	ma.Getter("length", func(c *Call) js.Value { return Int(len(mah(c).mimes)) })
	ma.Method("item", 1, func(c *Call) js.Value {
		a := mah(c)
		if i := index(c, len(a.mimes)); i >= 0 {
			return a.mimes[i].Value()
		}
		return js.Null
	})
	ma.Method("namedItem", 1, func(c *Call) js.Value {
		a := mah(c)
		c.Need(1)
		if i := mimeIndex(c.Str(0)); i >= 0 && i < len(a.mimes) {
			return a.mimes[i].Value()
		}
		return js.Null
	})
	w.setToStringTag(ma.Proto(), "MimeTypeArray")

	arr := &pluginArrayObj{}
	mimes := &mimeTypeArrayObj{}
	if enabled {
		for _, name := range pdfPluginNames {
			arr.plugins = append(arr.plugins, newPlugin(name))
		}
		for _, t := range pdfMimeTypes {
			mimes.mimes = append(mimes.mimes, newMime(t, arr.plugins[0]))
		}
	}
	w.navx.plugins = w.newLegacyList(pa, arr, &legacyListHooks{ListHooks{
		Length: func() int { return len(arr.plugins) },
		Item:   func(i int) js.Value { return arr.plugins[i].obj.Value() },
		Named: func(name string) (js.Value, bool) {
			if p := arr.named(name); p != nil {
				return p.obj.Value(), true
			}
			return js.Undefined, false
		},
		Names: func() []string {
			names := make([]string, len(arr.plugins))
			for i, p := range arr.plugins {
				names[i] = p.name
			}
			return names
		},
	}})
	w.navx.mimeTypes = w.newLegacyList(ma, mimes, &legacyListHooks{ListHooks{
		Length: func() int { return len(mimes.mimes) },
		Item:   func(i int) js.Value { return mimes.mimes[i].Value() },
		Named: func(name string) (js.Value, bool) {
			if i := mimeIndex(name); i >= 0 && i < len(mimes.mimes) {
				return mimes.mimes[i].Value(), true
			}
			return js.Undefined, false
		},
		Names: func() []string { return pdfMimeTypes[:len(mimes.mimes)] },
	}})
}

func (a *pluginArrayObj) named(name string) *pluginObj {
	for _, p := range a.plugins {
		if p.name == name {
			return p
		}
	}
	return nil
}

// deviceMemoryGB is navigator.deviceMemory (Device Memory API): the
// machine's RAM in GiB rounded to the nearest power of two and clamped to the
// reporting bounds, so that it says little about the device. The bounds
// are Chromium's: 2 to 32 on desktop systems (measured in Chromium 156 on
// machines with 31, 58 and 125 GB), 1 to 8 on Android. 8 when the size
// is unknown.
func deviceMemoryGB(bytes int64, mobile bool) float64 {
	lo, hi := 2.0, 32.0
	if mobile {
		lo, hi = 1, 8
	}
	if bytes <= 0 {
		return 8
	}
	mb := float64(bytes) / (1 << 20)
	// the most significant bit of the size in MiB, then the next one
	// decides the rounding (the specification's "nearest power of two")
	p := 1.0
	for p*2 <= mb {
		p *= 2
	}
	if mb-p > p*2-mb {
		p *= 2
	}
	gb := p / 1024
	if gb < lo {
		gb = lo
	}
	if gb > hi {
		gb = hi
	}
	return gb
}

var deviceMemoryOnce = sync.OnceValue(func() float64 {
	return deviceMemoryGB(gctune.PhysicalMemory(), runtime.GOOS == "android")
})

// deviceMemory is navigator.deviceMemory of this machine, in windows and
// workers.
func deviceMemory() js.Value { return Num(deviceMemoryOnce()) }
