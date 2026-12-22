package engine

import (
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/internal/secfetch"
	"browser/netload"
	"browser/style"
	"browser/webapi"
)

const maxImportDepth = 5

// sheetLoad is a <link rel=stylesheet> or @import fetch.
type sheetLoad struct {
	link    *dom.Node       // for <link>
	imp     *css.ImportRule // for @import
	href    string
	fut     *future
	applied bool
	depth   int
	cors    webapi.CORSSetting // crossorigin state when the fetch started
	prov    *fetchProv         // provenance of a CORS-mode fetch (nil: no-cors)
	// provenance recorded when the response arrived (applySheet):
	// finalURL is the URL of the last redirect hop, clean reports that
	// the response was same-origin with the document's effective origin
	// across every hop (no-cors) or passed the CORS check (CORS mode)
	provKnown bool
	finalURL  string
	clean     bool
}

// maxSheetProv bounds the style sheet provenance records of a document;
// sheets beyond it have no record (cssRules access fails closed).
const maxSheetProv = 4096

// recordSheetProv records the provenance of sl's response and binds it
// to sheet, the object parsed from it.
func (ds *docState) recordSheetProv(sl *sheetLoad, sheet *css.Stylesheet) {
	if !sl.provKnown {
		sl.provKnown = true
		resp, err := sl.fut.resp, sl.fut.err
		switch {
		case err != nil || resp == nil:
			sl.clean = false
		case sl.prov != nil:
			sl.clean = sl.prov.tainting != secfetch.Opaque
		default:
			sl.clean = ds.noCORSClean(resp)
		}
		if resp != nil && resp.URL != nil {
			sl.finalURL = resp.URL.String()
		}
	}
	if sheet == nil {
		return
	}
	if ds.sheetProv == nil {
		ds.sheetProv = map[*css.Stylesheet]*sheetLoad{}
	}
	if len(ds.sheetProv) < maxSheetProv {
		ds.sheetProv[sheet] = sl
	}
}

// styleSheetOriginClean reports the provenance recorded for a style
// sheet object parsed from a fetched response (<link> or @import). It
// depends only on the sheet object, never on its owner's current state.
func (ds *docState) styleSheetOriginClean(sheet *css.Stylesheet) (clean, known bool) {
	sl := ds.sheetProv[sheet]
	if sl == nil || !sl.provKnown {
		return false, false
	}
	return sl.clean, true
}

// linkChanged (re)starts loading a <link> element's stylesheet.
func (ds *docState) linkChanged(n *dom.Node) {
	if !n.IsConnected() {
		return
	}
	rel, _ := n.GetAttribute("rel")
	relL := strings.ToLower(rel)
	if hasToken(relL, "icon") || hasToken(relL, "shortcut") {
		return // favicons are not shown
	}
	if !style.IsStylesheetLink(n) || n.HasAttribute("disabled") {
		if sl := ds.sheets[n]; sl != nil {
			delete(ds.sheets, n)
			ds.res.SetLinkedSheet(n, nil)
			if !sl.applied {
				sl.applied = true
				ds.removeBlocker()
			}
		}
		return
	}
	href := strings.TrimSpace(n.GetAttr("href"))
	if href == "" {
		return
	}
	u, err := netload.Resolve(ds.baseURL(), href)
	if err != nil {
		ds.post("networking", func() { ds.fireSimple(n, "error") })
		return
	}
	cors := webapi.CrossOriginSetting(n)
	if old := ds.sheets[n]; old != nil {
		if old.href == u.String() && old.cors == cors {
			if old.applied && n.HasAttribute("media") {
				ds.post("networking", func() { ds.reapplyMedia(old) })
			}
			return
		}
		if !old.applied {
			old.applied = true
			ds.removeBlocker()
		}
	}
	sl := &sheetLoad{link: n, href: u.String(), cors: cors}
	if cors != webapi.CORSNone {
		// <link crossorigin>: CORS request; a failed CORS check fails
		// the load (provenance decides CSSOM cssRules access)
		sl.prov = &fetchProv{}
		sl.fut = ds.fetchCORS(u, netload.DestStyle, cors, sl.prov)
	} else {
		sl.fut = ds.fetchSub(u, netload.DestStyle)
	}
	ds.sheets[n] = sl
	ds.addBlocker()
	ds.onDone(sl.fut, "networking", func() { ds.applySheet(sl) })
}

func (ds *docState) reapplyMedia(sl *sheetLoad) {
	if sl.link == nil || sl.fut == nil || sl.fut.resp == nil {
		return
	}
	sl.applied = false
	ds.addBlocker()
	ds.applySheet(sl)
}

// applySheet parses a fetched sheet and hands it to the resolver. It is
// idempotent (the parser-blocking path may apply it before the task).
func (ds *docState) applySheet(sl *sheetLoad) {
	if sl.applied || ds.unloaded {
		return
	}
	sl.applied = true
	defer ds.removeBlocker()
	resp, err := sl.fut.resp, sl.fut.err
	var sheet *css.Stylesheet
	if err == nil && resp != nil && resp.OK() {
		ds.accountBytes(resp)
		src, derr := netload.DecodeCSS(resp.Body, resp.Charset, "utf-8")
		if derr != nil {
			src = netload.DecodeUTF8(resp.Body)
		}
		sheet = css.ParseStylesheet(src, resp.URL.String(), css.OriginAuthor)
	}
	if sheet == nil && sl.imp != nil {
		sheet = css.ParseStylesheet("", sl.href, css.OriginAuthor)
	}
	ds.recordSheetProv(sl, sheet)
	if sl.link != nil {
		if ds.sheets[sl.link] != sl {
			return // superseded
		}
		// the cached layout is invalidated before load/error fires, so
		// the handlers observe the new sheet set
		if sheet == nil {
			ds.res.SetLinkedSheet(sl.link, nil)
			ds.sheetsChanged()
			ds.fireSimple(sl.link, "error")
			return
		}
		if m, ok := sl.link.GetAttribute("media"); ok && strings.TrimSpace(m) != "" {
			sheet.Media = css.ParseMediaQueryList(m)
		}
		ds.res.SetLinkedSheet(sl.link, sheet)
		ds.loadImports(sheet, sl.depth+1)
		ds.sheetsChanged()
		ds.fireSimple(sl.link, "load")
		return
	} else if sl.imp != nil {
		sl.imp.Sheet = sheet
		ds.loadImports(sheet, sl.depth+1)
		ds.res.Engine.Invalidate()
		ds.res.Invalidate()
	}
	ds.sheetsChanged()
}

// loadImports starts fetches for a sheet's @import rules.
func (ds *docState) loadImports(sheet *css.Stylesheet, depth int) {
	if sheet == nil || depth > maxImportDepth {
		return
	}
	for _, imp := range sheet.Imports {
		if imp == nil || imp.Sheet != nil || ds.imports[imp] != nil || imp.URL == "" {
			continue
		}
		u, err := netload.Resolve(ds.baseURL(), imp.URL)
		if err != nil {
			continue
		}
		sl := &sheetLoad{imp: imp, href: u.String(), depth: depth}
		sl.fut = ds.fetchSub(u, netload.DestStyle)
		ds.imports[imp] = sl
		ds.addBlocker()
		ds.onDone(sl.fut, "networking", func() { ds.applySheet(sl) })
	}
}

// styleChanged schedules a scan of <style> sheets for @import and
// @font-face rules.
func (ds *docState) styleChanged() {
	if ds.importScan {
		return
	}
	ds.importScan = true
	ds.post("dom-manipulation", func() {
		ds.importScan = false
		for _, s := range ds.res.Sheets() {
			ds.loadImports(s, 1)
		}
		ds.sheetsChanged()
	})
}

// sheetsChanged is called whenever the set of sheets changed.
func (ds *docState) sheetsChanged() {
	ds.p.dirty = true
	ds.tree = nil
	ds.sheetGen++
	if ds.fontScan {
		return
	}
	ds.fontScan = true
	ds.post("rendering", func() {
		ds.fontScan = false
		ds.loadFonts()
	})
}

// loadFonts fetches @font-face sources that were not requested yet.
func (ds *docState) loadFonts() {
	ds.res.Sheets() // syncs the engine's sheets
	for _, ff := range ds.res.Engine.FontFaces() {
		if ff == nil || ff.Family == "" || len(ff.Sources) == 0 {
			continue
		}
		key := ff.Family + "|" + ff.Sources[0].URL + "|" + ff.Sources[0].Local
		if ds.fontsSeen[key] {
			continue
		}
		ds.fontsSeen[key] = true
		if len(ds.fontsSeen) > 200 {
			return
		}
		ds.addBlocker()
		ds.loadFontSource(ff, 0)
	}
}

func fontFormatOK(f string) bool {
	switch f {
	case "", "woff", "woff2", "truetype", "opentype", "ttf", "otf", "collection":
		return true
	}
	return false
}

func (ds *docState) loadFontSource(ff *css.FontFaceRule, i int) {
	for ; i < len(ff.Sources); i++ {
		s := ff.Sources[i]
		if s.URL == "" || !fontFormatOK(s.Format) {
			continue
		}
		u, err := netload.Resolve(ds.baseURL(), s.URL)
		if err != nil {
			continue
		}
		fut := ds.fetchSub(u, netload.DestFont)
		next := i + 1
		ds.onDone(fut, "networking", func() {
			r := fut.resp
			if fut.err != nil || r == nil || !r.OK() || len(r.Body) == 0 {
				ds.loadFontSource(ff, next)
				return
			}
			ds.accountBytes(r)
			desc := text.WebFontDescriptor{
				Weight:  [2]int{int(ff.WeightMin), int(ff.WeightMax)},
				Stretch: [2]int{int(ff.StretchMin), int(ff.StretchMax)},
			}
			switch ff.Style.Kind {
			case css.FontStyleKindItalic:
				desc.Style = text.StyleItalic
			case css.FontStyleKindOblique:
				desc.Style = text.StyleOblique
			}
			for _, ur := range ff.UnicodeRange {
				desc.UnicodeRanges = append(desc.UnicodeRanges, [2]rune{ur.Lo, ur.Hi})
			}
			var aerr error
			ds.p.safely("font", func() { _, aerr = ds.p.fonts.AddWebFont(ff.Family, r.Body, desc) })
			if aerr != nil {
				ds.loadFontSource(ff, next)
				return
			}
			ds.resGen++
			ds.loadGen++
			ds.tree = nil
			ds.p.dirty = true
			ds.removeBlocker()
		})
		return
	}
	ds.removeBlocker() // no usable source
}
