package engine

import (
	"strings"

	"browser/dom"
	"browser/internal/i18n"
	"browser/netload"
	"browser/xml"
)

// XML documents (HTML "Parsing XML documents"): application/xhtml+xml,
// application/xml, text/xml and other +xml types (but image/svg+xml, which
// still loads as an image page) are parsed by the xml package into the
// document, running scripts as their end tags are parsed.

// isXMLDocMIME reports whether a navigation response of MIME type ct (an
// essence) makes an XML document.
func isXMLDocMIME(ct string) bool {
	switch ct {
	case "application/xhtml+xml", "application/xml", "text/xml":
		return true
	case "image/svg+xml":
		return false
	}
	return strings.HasSuffix(ct, "+xml")
}

// xmlRendersAsDocument reports whether an XML document with no
// presentation namespace would be better shown as source: a top-level
// RSS feed, say, renders as its source text (browsers show a tree view)
// unless its root element is XHTML, SVG or MathML or it has an
// xml-stylesheet processing instruction. Frames always get the document
// (scripts in the parent use it).
func xmlRendersAsDocument(body []byte, ct, charset string) bool {
	if ct == "application/xhtml+xml" {
		return true
	}
	doc, _ := xml.ParseBytes(body, xml.Options{ContentType: ct, Charset: charset})
	for c := doc.FirstChild; c != nil; c = c.NextSibling {
		switch c.Type {
		case dom.ProcessingInstructionNode:
			if c.Target == "xml-stylesheet" {
				return true
			}
		case dom.ElementNode:
			switch c.Namespace {
			case dom.NamespaceHTML, dom.NamespaceSVG, dom.NamespaceMathML:
				return true
			}
			return false
		}
	}
	return false
}

// loadXML parses resp as an XML document of MIME type ct into ds.doc in
// one task, then finishes parsing as loadString does.
func (ds *docState) loadXML(resp *netload.Response, ct string) {
	charset := netload.CharsetFromContentType(resp.Header.Get("Content-Type"))
	if ds.parent == nil && !xmlRendersAsDocument(resp.Body, ct, charset) {
		src, _ := resp.Text()
		ds.loadString(plainTextPage(lastPathSegment(ds.url), src), ds.url)
		return
	}
	ds.doc.IsHTML = false
	ds.doc.ContentType = ct
	ds.parsing = true
	body := resp.Body
	ds.post("networking", func() {
		if ds.unloaded || ds.aborted || ds.parseDone {
			return
		}
		ds.p.safely("xml parser", func() { // i18n:ignore (task name)
			_, err := xml.ParseBytes(body, xml.Options{
				ContentType: ct,
				Charset:     charset,
				Document:    ds.doc,
				OnScript:    ds.onScript,
				Abort:       func() bool { return ds.unloaded || ds.aborted || ds.doc.BudgetExceeded() },
			})
			if err != nil && err != xml.ErrAborted && !ds.unloaded {
				ds.xmlParseError(err)
			}
		})
		if ds.unloaded || ds.aborted {
			return
		}
		ds.finishParsing()
	})
}

// xmlParseError shows a well-formedness error above what was parsed, as
// Chromium does.
func (ds *docState) xmlParseError(err error) {
	d := ds.doc
	pe := d.NewElementPrefix(dom.NamespaceHTML, "", "parsererror")
	pe.SetAttribute("style", "display:block;white-space:pre-wrap;border:2px solid #c77;margin:0 0 1em;padding:1em;background:#fdd;color:#000;font:13px monospace")
	_ = pe.AppendChild(d.CreateTextNode(i18n.T("xmldoc.parse_errors", "This page contains the following errors:") + "\n" + err.Error()))
	if root := d.DocumentElement(); root != nil {
		_ = root.InsertBefore(pe, root.FirstChild)
	} else {
		_ = d.Root().AppendChild(pe)
	}
}

// parentEncoding is the encoding a frame's HTML document inherits when
// nothing else declares one: its parent document's, if same origin (HTML
// "determining the character encoding").
func (ds *docState) parentEncoding() string {
	if ds.parent == nil || ds.parent.doc == nil || !ds.parent.org.SameOrigin(ds.org) {
		return ""
	}
	return ds.parent.doc.CharacterSet
}
