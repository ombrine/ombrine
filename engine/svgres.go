package engine

import (
	"context"
	"net/url"
	"strings"

	"browser/dom"
	"browser/internal/secfetch"
	"browser/netload"
	"browser/svg"
	"browser/xml"
)

// External SVG resource documents: <use href="sprite.svg#icon"> (SVG 2
// §5.6, "external resources"). Browsers fetch the referenced document in
// CORS mode "same-origin" (a cross-origin URL, or a redirect leaving the
// origin, is a network error) and process it as a resource document: it is
// parsed as XML, never scripted, loads no subresources of its own (its
// elements get the restricted provider of SVG images, markSVGImageDoc) and
// is shared by every reference in the document. data: URLs are refused
// (Chromium removed them for <use>; they are not same-origin documents).

const (
	// maxSVGResDocs bounds the distinct external SVG documents per page.
	maxSVGResDocs = 64
	// maxSVGResBytes bounds one external SVG document (bytes).
	maxSVGResBytes = 8 << 20
	// maxSVGResNodes bounds the nodes of one external SVG document.
	maxSVGResNodes = 200_000
)

// svgResEntry is an external SVG resource document of a page.
type svgResEntry struct {
	state imgState
	doc   *dom.Document
}

var _ svg.ExternalDocuments = provider{}

// SVGResource implements svg.ExternalDocuments: the parsed document at u
// (absolute, without fragment), loaded once per page; ok=false while it
// loads or when it is refused or broken. Its arrival repaints the page.
func (pr provider) SVGResource(u string) (*dom.Document, bool) {
	ds := pr.ds
	if ds == nil || u == "" {
		return nil, false
	}
	if e := ds.svgRes[u]; e != nil {
		return e.doc, e.state == imgOK && e.doc != nil
	}
	e := ds.startSVGResource(u)
	return e.doc, e.state == imgOK && e.doc != nil
}

// useChanged starts loading the external document a <use> element of the
// page refers to (inserted, or href / xlink:href changed), so that it is
// there for the first paint and delays the load event as in browsers.
func (ds *docState) useChanged(n *dom.Node) {
	if n.OwnerDocument != ds.doc || ds.unloaded {
		return
	}
	h, ok := n.GetAttributeNS("", "href")
	if !ok {
		h, ok = n.GetAttributeNS(dom.NamespaceXLink, "href")
	}
	if !ok {
		return
	}
	if u, _ := svg.ExternalRef(ds.doc, h); u != "" && ds.svgRes[u] == nil {
		ds.startSVGResource(u)
	}
}

// startSVGResource starts loading the external SVG document at u.
func (ds *docState) startSVGResource(u string) *svgResEntry {
	if ds.svgRes == nil {
		ds.svgRes = map[string]*svgResEntry{}
	}
	e := &svgResEntry{state: imgBroken}
	if len(ds.svgRes) >= maxSVGResDocs {
		// not recorded: the map stays bounded, the reference renders nothing
		return e
	}
	ds.svgRes[u] = e
	pu, err := netload.ParseURL(u)
	if err != nil || ds.unloaded {
		return e
	}
	switch strings.ToLower(pu.Scheme) {
	case "http", "https":
	default:
		// data:, blob:, file: (opaque origin), about: ...: never a
		// same-origin external resource document
		return e
	}
	e.state = imgLoading
	ds.addBlocker()
	var doc *dom.Document
	hook := func(f *future) {
		// worker goroutine: parse off the loop
		defer func() {
			if r := recover(); r != nil {
				doc = nil
			}
		}()
		doc = parseSVGResource(f.resp)
	}
	fut := ds.decodeAfter(ds.fetchSameOrigin(pu, netload.DestImage), hook)
	ds.onDoneOr(fut, "networking", func() {
		ds.accountBytes(fut.resp)
		if doc != nil {
			e.state, e.doc = imgOK, doc
			// its elements never get unrestricted resources
			ds.markSVGImageDoc(doc)
			// read at paint time (svg.Render): repaint, no relayout
			ds.loadGen++
			ds.p.dirty = true
		} else {
			e.state = imgBroken
		}
		ds.removeBlocker()
	}, func() {})
	return e
}

// parseSVGResource parses a fetched external SVG resource document, or
// returns nil if the response is not a bounded, well-formed SVG document.
func parseSVGResource(resp *netload.Response) *dom.Document {
	if resp == nil || !resp.OK() || len(resp.Body) == 0 || len(resp.Body) > maxSVGResBytes {
		return nil
	}
	ct := strings.ToLower(resp.ContentType)
	switch {
	case ct == "image/svg+xml", ct == "application/xml", ct == "text/xml", strings.HasSuffix(ct, "+xml"):
	default:
		return nil // HTML, text, images...: not an SVG resource document
	}
	u := ""
	if resp.URL != nil {
		u = resp.URL.String()
	}
	doc, err := xml.ParseBytes(resp.Body, xml.Options{URL: u, ContentType: "image/svg+xml",
		Limits: xml.Limits{MaxInputSize: maxSVGResBytes, MaxNodes: maxSVGResNodes}})
	if err != nil || doc == nil {
		return nil
	}
	root := doc.DocumentElement()
	if root == nil || root.Namespace != dom.NamespaceSVG || root.LocalName != "svg" {
		return nil
	}
	return doc
}

// fetchSameOrigin fetches a subresource of ds in CORS mode "same-origin"
// (credentials same-origin): a cross-origin URL or redirect fails.
func (ds *docState) fetchSameOrigin(u *url.URL, dest netload.Destination) *future {
	key := u.String()
	if ds.resCount >= maxResourcesPerDoc || ds.resBytes >= maxBytesPerDoc {
		f := newFuture(key)
		f.resolve(nil, errResourceLimit)
		return f
	}
	if err := subresourceAllowed(ds.policyURL(), u); err != nil {
		f := newFuture(key)
		f.resolve(nil, err)
		ds.p.console("error", err.Error()+": "+redactURL(u))
		return f
	}
	ds.resCount++
	req := secfetch.Request{URL: u, Dest: dest, Mode: secfetch.SameOrigin, Origin: ds.org,
		Initiator: ds.url, TopLevel: ds.top().url, InitiatorAddressSpace: ds.addrSpace, CrossSiteAncestor: ds.crossSiteAncestor(),
		ReferrerPolicy: ds.reqRefPolicy(""), Referrer: ds.refURL(), NoReferrer: ds.refNone()} // referrer.go
	loader := ds.p.loader
	warn := ds.mixedContentObserver(u, dest)
	return ds.trackRes(ds.p.fetch.startFunc(ds.ctx, u, dest, prioFor(dest), func(ctx context.Context) (*netload.Response, error) {
		req := req
		cspSecfetch(ctx, &req) // upgrade-insecure-requests, redirect checks (csp.go)
		r, err := secfetch.Fetch(ctx, loader, req)
		if err != nil {
			warn(err)
			return nil, err
		}
		return r.Response, nil
	}, nil), dest, true)
}
