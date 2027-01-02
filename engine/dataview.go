package engine

import (
	"net/http"
	"strings"
	"sync/atomic"

	"browser/dom"
	"browser/download"
	htmlp "browser/html"
	"browser/internal/dataview"
	"browser/internal/navmime"
	"browser/netload"
	"browser/platform"
)

type dataPreview struct {
	*dataview.View
	mime, disposition string
	weight, reserved  int64
}

// Limit optional indexes across tabs. Source and Save share the received
// body, which counts toward page and back/forward cache memory either way.
const previewLimit = 256 << 20

var previewBytes atomic.Int64

func previewType(resp *netload.Response) string {
	if resp == nil {
		return ""
	}
	ct := resp.ContentType
	if isXMLDocMIME(ct) && ct != "application/xhtml+xml" && ct != "application/rss+xml" && ct != "application/atom+xml" {
		// Only the prolog and root determine whether XML has its own presentation.
		prefix := resp.Body[:min(len(resp.Body), 64<<10)]
		if !xmlRendersAsDocument(prefix, ct, netload.CharsetFromContentType(resp.ContentTypeHeader())) {
			return ct
		}
	}
	if dataview.CSV(ct) || dataview.JSON(ct) {
		return ct
	}
	return ""
}

// Replace the temporary parsing reservation with the retained index size.
// On overflow release the entire reservation and use the source view.
func (v *dataPreview) reserve(n int64) bool {
	if previewBytes.Add(n-v.reserved) > previewLimit {
		previewBytes.Add(-n)
		v.reserved = 0
		return false
	}
	v.reserved = n
	return true
}

func (ds *docState) loadPreview(resp *netload.Response, ct string) {
	ds.browserPage = true
	v := &dataPreview{mime: ct, disposition: resp.Header.Get("Content-Disposition")}
	ds.preview = v
	charset := netload.CharsetFromContentType(resp.ContentTypeHeader())
	if n := dataview.Reservation(len(resp.Body)); n > 0 && v.reserve(n) {
		v.View = dataview.Open(resp.Body, ct, charset, resp.Header, ds.p.cfg.TextMode, func() bool {
			return ds.p.closing.Load() || ds.doc.BudgetExceeded() || ds.ctx.Err() != nil
		})
		v.weight = v.Weight()
		if !v.reserve(v.weight - int64(cap(resp.Body))) {
			v.View = nil
		}
	}
	if v.View == nil {
		v.View = dataview.Source(resp.Body, ct, charset, resp.Header)
		v.weight = v.Weight()
	}
	ds.loadString(v.HTML(), ds.url)
}

func (ds *docState) previewKey(f *dom.Node, k platform.KeyEvent) bool {
	if f == nil || k.Mods.Ctrl() || k.Mods.Meta() || k.Mods.Alt() {
		return false
	}
	id := f.GetAttr("id")
	if k.Key == "Enter" && (id == "dv-filter" || id == "dv-depth") {
		return ds.previewAction(id[3:])
	}
	if s, ok := strings.CutPrefix(f.GetAttr("data-action"), "row:"); ok {
		switch k.Key {
		case "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Home", "End":
			return ds.previewAction(k.Key + ":" + s)
		}
	}
	return false
}

func (ds *docState) previewAction(action string) bool {
	v := ds.preview
	switch action {
	case "":
		return false
	case "copy", "path":
		_ = ds.sysClipWrite(v.Copy(action == "path"))
		return true
	case "save":
		if dm := ds.p.cfg.Downloads; dm != nil && !ds.downloadsBlocked() {
			req := download.Request{URL: ds.url, UserInitiated: true, Tab: ds.p, Permissions: ds.p.prefStore()}
			resp := &netload.Response{URL: ds.url, Status: 200, ContentType: v.mime, Body: v.Body}
			if v.disposition != "" {
				resp.Header = http.Header{"Content-Disposition": {v.disposition}}
			}
			if err := dm.StartResponse(req, resp, nil, nil); err != nil {
				ds.p.console("error", err.Error())
			}
		}
		return true
	}
	out := ds.doc.GetElementByID("dv-output")
	if out == nil {
		return true
	}
	value := func(id string) string {
		if n := ds.doc.GetElementByID(id); n != nil {
			return n.Value()
		}
		return ""
	}
	focus := v.Act(action, value("dv-filter"), value("dv-depth"))
	nodes, err := htmlp.ParseFragmentChecked(v.Output(), out, htmlp.ParseOptions{})
	if err == nil {
		_ = out.ReplaceChildren()
		for _, n := range nodes {
			_ = out.AppendChild(n)
		}
		if focus != "" {
			if n := ds.doc.GetElementByID(focus); n != nil {
				ds.focus(n, true)
			}
		}
	}
	return true
}

// Only the top-level navigation may preview an inline table. Frame and
// attachment handling stays on the regular download path. The rule
// lives in internal/navmime, shared with the tab-process broker.
func inlineTable(resp *netload.Response) bool { return navmime.Table(resp) }
