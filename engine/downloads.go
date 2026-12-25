package engine

import (
	"context"
	"net/url"
	"strings"
	"time"

	"browser/dom"
	"browser/download"
	"browser/internal/origin"
	"browser/netload"
)

// Downloads (Config.Downloads; the manager lives in package download).
//
// A navigation becomes a download, as in Chromium, when its response
// has Content-Disposition: attachment (any type but "inline") or a MIME
// type the engine cannot show (canRender); the response then continues
// on the same connection as a download (netload.Stream.ContinueAsDownload)
// and the current document stays. A hyperlink with a download attribute
// downloads its target instead of navigating when the target is same
// origin with the document, or a data: URL, or a blob: URL of the
// document's origin (blob: and data: bodies are read at once, before a
// script can revoke the blob URL); a cross-origin download attribute is
// ignored (the link navigates, and the response decides). Alt+click
// saves any http(s) link.
//
// Blocked: downloads started by a sandboxed document (or a navigation of
// a sandboxed frame) without allow-downloads. Page-initiated downloads
// (a script, a redirect or meta refresh to a file, a download attribute
// without a click) need a current user activation, one download each;
// others ask the user, whose answer is kept per site (download.Manager:
// automatic downloads). A typed URL or a bookmark that turns out to be
// a download is browser-initiated and never asks.
// Insecure downloads (http: from an https: page) are held for the
// user's confirmation by the manager.

// unsupportedText are text/* types Chromium downloads rather than shows
// (blink's kUnsupportedTextTypes).
var unsupportedText = map[string]bool{
	"text/calendar": true, "text/x-calendar": true, "text/x-vcalendar": true, "text/vcalendar": true,
	"text/vcard": true, "text/x-vcard": true, "text/directory": true, "text/ldif": true, "text/qif": true,
	"text/x-qif": true, "text/x-csv": true, "text/x-vcf": true, "text/rtf": true,
	"text/comma-separated-values": true, "text/csv": true, "text/tab-separated-values": true, "text/tsv": true,
	"text/ofx": true, "text/vnd.sun.j2me.app-descriptor": true, "text/x-ms-iqy": true, "text/x-ms-odc": true,
	"text/x-ms-rqy": true, "text/x-ms-contact": true,
}

// renderableImages are the image types the image viewer document shows
// (our decoders: imagecodec).
var renderableImages = map[string]bool{
	"image/png": true, "image/apng": true, "image/jpeg": true, "image/jpg": true, "image/pjpeg": true,
	"image/gif": true, "image/webp": true, "image/bmp": true, "image/x-bmp": true, "image/x-ms-bmp": true,
	"image/x-icon": true, "image/vnd.microsoft.icon": true, "image/avif": true, "image/svg+xml": true,
}

// canRender reports whether a navigation response of MIME type ct is
// shown as a document (doc.go loadResponse); anything else is downloaded.
func canRender(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	switch {
	case ct == "" || ct == "text/html" || isXMLDocMIME(ct):
		return true
	case isPDFMIME(ct):
		return true // the PDF viewer (pdfview.go)
	case strings.HasPrefix(ct, "image/"):
		return renderableImages[ct]
	case strings.HasPrefix(ct, "text/"):
		return !unsupportedText[ct]
	case ct == "application/json" || ct == "application/javascript" || ct == "application/x-javascript" ||
		ct == "application/ecmascript" || ct == "application/xml" || strings.HasSuffix(ct, "+json") ||
		strings.HasSuffix(ct, "+xml"):
		return true
	}
	return false
}

// mustDownload reports whether a navigation response is a download.
func mustDownload(resp *netload.Response) bool {
	if resp == nil || resp.Status < 200 || resp.Status > 299 || resp.Status == 204 || resp.Status == 205 || isMHTMLFile(resp) {
		return false
	}
	if cd := resp.Header.Values("Content-Disposition"); len(cd) > 0 && download.ParseContentDisposition(cd[0]).Attachment {
		return true
	}
	return !canRender(resp.ContentType)
}

// downloadsBlocked reports a document whose downloads are blocked by
// sandboxing.
func (ds *docState) downloadsBlocked() bool {
	return ds != nil && ds.sandbox.on && !ds.sandbox.downloads
}

const sandboxDownloadMsg = "Download is disallowed. The frame initiating or instantiating the download is sandboxed, but the flag 'allow-downloads' is not set."

// downloadActivation returns ds's activation timestamp only while ds
// currently holds transient user activation (so stale clicks or another
// frame's activation never authorize automatic downloads).
func (ds *docState) downloadActivation() time.Time {
	if ds == nil || !ds.hasTransientActivation() {
		return time.Time{}
	}
	return ds.lastActivation
}

// downloadRequest describes a download started for navigation req.
func (p *Page) downloadRequest(u *url.URL, req navRequest) download.Request {
	r := download.Request{URL: u, Method: req.method, Body: req.body, ContentType: req.contentType,
		Initiator: req.initiator, UserInitiated: req.browserInitiated(), Tab: p,
		Loader: p.loader, Permissions: p.prefStore()} // the page's profile (a container's cookies and permissions), not the manager's
	if src := req.source; src != nil {
		r.CrossSiteAncestor = src.crossSiteAncestor() // isolation.go
		top := src.top()
		r.TopLevel = top.url
		r.InitiatorAddressSpace = src.initiatorSpace()
		r.Activation = src.downloadActivation()
		r.InitiatorOrigin = src.org.Serialize()
	} else if !r.UserInitiated && p.cur != nil {
		// page-initiated without a source document (location.reload(),
		// history.go()): the tab's top-level document keys the
		// automatic-download permission (Chromium's DownloadRequestLimiter)
		r.TopLevel = p.cur.url
		r.Activation = p.cur.downloadActivation()
	}
	return r
}

// navDownload turns the pending top-level navigation nav into a
// download (loop goroutine); st is the rest of the response body.
func (p *Page) navDownload(nav *pendingNav, resp *netload.Response, st *netload.Stream) {
	p.mu.Lock()
	current := p.nav == nav
	if current {
		p.nav = nil
	}
	p.mu.Unlock()
	if !current {
		if st != nil {
			st.Close()
		}
		nav.cancel()
		return
	}
	p.setLoading(false)
	p.notifyURL(false) // back to the committed URL: nothing was navigated
	req := nav.req
	// a phishing/malware host: any redirect hop, or the page that started
	// it (contentblock_threat.go)
	threat := p.threatDownloadRefused(threatDownloadURLs(req.source, resp, nav.u)...)
	if threat || req.source.downloadsBlocked() {
		if !threat {
			p.console("error", sandboxDownloadMsg)
		}
		if st != nil {
			st.Close()
		}
		nav.cancel()
		return
	}
	if p.agentDownloadRefused(nav.u, req.method, false) { // agentapi_guard.go
		if st != nil {
			st.Close()
		}
		nav.cancel()
		return
	}
	dm := p.cfg.Downloads
	if dm == nil {
		p.console("error", "Download of "+redactURL(nav.u)+" refused: downloads are disabled")
		if st != nil {
			st.Close()
		}
		nav.cancel()
		return
	}
	emptyTab := req.openerTab && len(p.hist) == 1 && p.hist[0].initial
	if err := dm.StartResponse(p.downloadRequest(nav.u, req), resp, st, nav.cancel); err != nil {
		p.console("error", "Download of "+redactURL(nav.u)+" refused: "+err.Error())
		return
	}
	if emptyTab && p.cfg.OnDownloadInEmptyTab != nil {
		p.cfg.OnDownloadInEmptyTab() // a tab opened only for this download (Chromium closes it)
	}
}

// frameDownload saves the response of a frame navigation instead of
// showing it (commitFrame); the frame keeps its document.
func (ds *docState) frameDownload(sb sandboxFlags, req navRequest, resp *netload.Response) {
	eff := sb
	if ds.sandbox.on {
		eff = inheritSandbox(ds.sandbox, sb)
	}
	if eff.on && !eff.downloads || req.source.downloadsBlocked() {
		ds.p.console("error", sandboxDownloadMsg)
		return
	}
	reqURL, _ := netload.ParseURL(req.url)
	if ds.p.threatDownloadRefused(append(threatDownloadURLs(ds, resp, reqURL), threatDownloadURLs(req.source, nil)...)...) { // contentblock_threat.go
		return
	}
	if ds.p.cfg.Downloads == nil {
		ds.p.console("error", "Download refused: downloads are disabled")
		return
	}
	u := resp.URL
	if u == nil {
		u, _ = netload.ParseURL(req.url)
	}
	if ds.p.agentDownloadRefused(u, req.method, true) { // agentapi_guard.go
		return
	}
	r := ds.p.downloadRequest(u, req)
	if req.source == nil {
		// the frame's own navigation (its src): initiated by the parent
		r.Initiator, r.UserInitiated = ds.url, false
		r.TopLevel, r.Activation = ds.top().url, ds.downloadActivation()
		r.InitiatorAddressSpace = ds.initiatorSpace()
		r.InitiatorOrigin = ds.org.Serialize()
	}
	r.Frame = true // a nested navigation: the frame's cookie context, also on retry
	if err := ds.p.cfg.Downloads.StartResponse(r, resp, nil, nil); err != nil {
		ds.p.console("error", "Download of "+redactURL(u)+" refused: "+err.Error())
	}
}

// downloadAttr returns the download attribute of a hyperlink.
func downloadAttr(n *dom.Node) (string, bool) {
	if !n.IsHTMLElement("a") && !n.IsHTMLElement("area") {
		return "", false
	}
	return n.GetAttribute("download")
}

// linkDownload handles a hyperlink with a download attribute (or an
// Alt+click, force): it reports false when the link should navigate
// instead (a cross-origin download attribute).
func (ds *docState) linkDownload(n *dom.Node, href, name string, force bool) bool {
	dm := ds.p.cfg.Downloads
	if dm == nil {
		return false
	}
	u, err := netload.ParseURL(href)
	if err != nil || u == nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "data":
	case "blob":
		if _, ok := ds.blobURLAccess(u); !ok { // frames.go: the creator's storage identity (FF-1)
			return false
		}
	case "http", "https":
		if !force && !origin.SameOriginURL(ds.org, u) {
			return false
		}
	default:
		return false
	}
	if ds.downloadsBlocked() {
		ds.p.console("error", sandboxDownloadMsg)
		return true
	}
	if ds.p.threatDownloadRefused(threatDownloadURLs(ds, nil, u)...) { // data: and blob: too (contentblock_threat.go)
		return true
	}
	if ds.p.agentDownloadRefused(u, "", ds.parent != nil) { // agentapi_guard.go
		return true
	}
	top := ds.top()
	rel := strings.ToLower(n.GetAttr("rel"))
	// InitiatorOrigin: about:blank/srcdoc documents carry their creator's
	// origin (permission key, and the download attribute's name is
	// dropped if a redirect leaves it: download.suggestedNameAllowed)
	req := download.Request{URL: u, Initiator: ds.url, InitiatorOrigin: ds.org.Serialize(), TopLevel: top.url, InitiatorAddressSpace: ds.initiatorSpace(),
		ReferrerPolicy: ds.reqRefPolicy(elemRefPolicy(n)), NoReferrer: strings.Contains(" "+rel+" ", " noreferrer "), // referrer.go
		Suggested: name, Tab: ds.p, Activation: ds.downloadActivation(), UserInitiated: force, Frame: ds.parent != nil,
		Loader: ds.p.loader, Permissions: ds.p.prefStore(), CrossSiteAncestor: ds.crossSiteAncestor()} // the page's profile, not the manager's
	if scheme == "data" || scheme == "blob" {
		// read the body now: the page may revoke the blob URL right after
		// the click
		ctx, cancel := context.WithTimeout(ds.ctx, 10*time.Second)
		resp, err := ds.p.loader.Fetch(ctx, netload.Request{URL: u, Dest: netload.DestEmpty, Initiator: ds.url,
			TopLevel: top.url, CrossSiteAncestor: ds.crossSiteAncestor()}) // the blob's storage partition
		cancel()
		if err != nil || resp == nil {
			ds.p.console("error", "Download failed: "+redactURL(u))
			return true
		}
		err = dm.StartResponse(req, resp, nil, nil)
		if err != nil {
			ds.p.console("error", "Download refused: "+err.Error())
		}
		return true
	}
	if err := dm.Start(req); err != nil {
		ds.p.console("error", "Download of "+redactURL(u)+" refused: "+err.Error())
	}
	return true
}
