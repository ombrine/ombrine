package engine

import (
	"html"
	"net/url"
	"path"
	"strconv"
	"strings"

	"browser/dom"
	htmlp "browser/html"
	"browser/internal/i18n"
	"browser/internal/navmime"
	"browser/internal/textview"
	"browser/netload"
)

type textPreview = textview.View

const textPreviewStyle = textview.Style

func isTextPreview(u *url.URL, r *netload.Response) bool {
	// Error documents retain their normal navigation diagnostics.
	if r == nil || r.Status < 200 || r.Status >= 300 || u == nil || isMHTMLFile(r) || u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "file" {
		return false
	}
	ct := r.ContentType
	return ct == "application/javascript" || strings.HasPrefix(ct, "text/") && ct != "text/html" && !isXMLDocMIME(ct) && !navmime.UnsupportedText(ct)
}

func (ds *docState) loadTextPreview(resp *netload.Response) {
	ct := resp.ContentType
	lang := strings.TrimPrefix(strings.TrimPrefix(ct, "text/"), "application/")
	if ct == "text/plain" {
		lang = strings.ToLower(path.Ext(ds.url.Path))
	}
	md := lang == "markdown" || lang == "x-markdown" || lang == ".md" || lang == ".markdown"
	local := ds.url.Scheme == "file"

	body := resp.Body[:min(len(resp.Body), textview.MaxBytes)]
	src, enc := netload.DecodeTextWithName(body, resp.Charset)
	if ct == "text/css" {
		src, _ = netload.DecodeCSS(body, resp.Charset, "")
	}
	ds.doc.CharacterSet = enc
	*ds.textView = textview.New(src, lang, md, local, len(body) < len(resp.Body))
	title := lastPathSegment(ds.url)
	title = title[:min(len(title), 512)]
	ds.loadString(`<!doctype html><html lang="`+html.EscapeString(i18n.Current().Tag())+`"><title>`+html.EscapeString(title)+`</title><style>`+textPreviewStyle+`</style><body>`+ds.textView.Body(), ds.url)
}

func (ds *docState) textViewClick(n *dom.Node) bool {
	if !n.IsHTMLElement("button") {
		return false
	}
	act := n.GetAttr("data-textview")
	v := *ds.textView
	switch act {
	case "raw":
		v.Raw = !v.Raw
	case "images":
		v.Images = true
	case "wrap":
		v.NoWrap = !v.NoWrap
	case "tabs":
		v.Tabs = v.Tabs * 2
		if v.Tabs > 8 {
			v.Tabs = 2
		}
	case "line":
		if input := ds.doc.GetElementByID("line"); input != nil {
			line, err := strconv.Atoi(strings.TrimSpace(input.Value()))
			if err == nil {
				if el := ds.doc.GetElementByID("L" + strconv.Itoa(line)); el != nil {
					ds.scrollIntoView(el)
				}
			}
		}
		return true
	default:
		return false
	}
	if act == "wrap" || act == "tabs" {
		if pre := ds.doc.GetElementByID("source"); pre != nil {
			class, wrap, tabs := v.SourceControls()
			pre.SetAttribute("class", class)
			if act == "wrap" {
				n.SetTextContent(wrap)
			} else {
				n.SetTextContent(tabs)
			}
			*ds.textView = v
		}
		return true
	}
	if body := ds.doc.Body(); body != nil && htmlp.SetInnerHTML(body, v.Body()) == nil {
		*ds.textView = v
		ds.focus(ds.doc.GetElementByID("tv-raw"), true)
	}
	return true
}
