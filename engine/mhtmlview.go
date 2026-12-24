package engine

// Opening saved MHTML archives (.mhtml/.mht files, pagesave).
//
// As in Chromium, an archive renders only from a file: URL (an archive
// served over http(s) is a download) and as a static snapshot: the
// document is sandboxed (opaque origin, no forms, no script realm at all,
// so no scripts, event handlers, javascript: URLs or media loads) and every
// subresource and frame comes from the archive's parts. A request for a
// URL the archive does not hold fails: nothing goes to the network (only
// data: URLs are fetched normally). Chromium's "cid:" references are
// rewritten at load to https://mhtml.invalid/cid/... URLs that only the
// archive answers (.invalid never resolves).

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"

	"browser/netload"
	"browser/pagesave"
)

// docArchive is an opened MHTML archive shared by its document and frames.
type docArchive struct {
	a       *pagesave.Archive
	main    *pagesave.Part
	mainLoc string
	file    string // the archive's file: URL
	synth   map[string]*pagesave.Part
}

const (
	archiveCIDHost = "mhtml.invalid"
	archiveCIDPath = "/cid/"
)

var errNotInArchive = errors.New("engine: resource not in the saved archive")

type archiveKey struct{}

func withArchive(ctx context.Context, a *docArchive) context.Context {
	return context.WithValue(ctx, archiveKey{}, a)
}

// archiveOf returns the archive whose documents issue requests with ctx.
func archiveOf(ctx context.Context) *docArchive {
	if ctx == nil {
		return nil
	}
	a, _ := ctx.Value(archiveKey{}).(*docArchive)
	return a
}

// archived reports whether ds is (in) an opened archive.
func (ds *docState) archived() bool { return ds != nil && archiveOf(ds.ctx) != nil }

// archiveSandbox is the sandboxing of an archive's top-level document
// (Chromium: everything but popups, which escape the sandbox, so a link
// with target=_blank opens the live page in a normal tab).
var archiveSandbox = sandboxFlags{on: true, popups: true, popupsEscape: true}

// isMHTMLFile reports a navigation response that is an MHTML archive read
// from a local file.
func isMHTMLFile(resp *netload.Response) bool {
	if resp == nil || resp.URL == nil || !strings.EqualFold(resp.URL.Scheme, "file") {
		return false
	}
	switch strings.ToLower(path.Ext(resp.URL.Path)) {
	case ".mhtml", ".mht":
		return true
	}
	switch resp.ContentType {
	case "multipart/related", "message/rfc822", "application/x-mimearchive":
		return true
	}
	return false
}

// openArchive parses the archive of a navigation response (nil when it is
// not a usable archive: the document then shows an error page).
func openArchive(resp *netload.Response) *docArchive {
	a, err := pagesave.ParseMHTML(resp.Body, pagesave.Limits{})
	if err != nil {
		return nil
	}
	main := a.Main()
	if main == nil {
		return nil
	}
	da := &docArchive{a: a, main: main, file: resp.URL.String(), synth: map[string]*pagesave.Part{}}
	da.mainLoc = main.Location
	if da.mainLoc == "" {
		da.mainLoc = a.SnapshotLocation
	}
	// cid: references -> https://mhtml.invalid/cid/<id>
	ids := map[string]string{} // Content-ID -> synthetic URL
	for _, p := range a.Parts {
		cids := []string{p.ContentID}
		if strings.HasPrefix(strings.ToLower(p.Location), "cid:") {
			cids = append(cids, p.Location[4:])
		}
		for _, id := range cids {
			if id == "" || len(ids) >= 40000 {
				continue
			}
			if _, dup := ids[id]; dup {
				continue
			}
			s := "https://" + archiveCIDHost + archiveCIDPath + url.PathEscape(id)
			ids[id] = s
			da.synth[s] = p
		}
	}
	if len(ids) > 0 {
		// the rewritten text may grow the archive by at most a quarter
		// (and no part past the part limit): references past that stay
		// cid: and fail to load
		budget := int64(len(resp.Body)) / 4
		for _, p := range a.Parts {
			switch p.ContentType {
			case "text/html", "text/css", "image/svg+xml", "application/xhtml+xml":
				p.Data = rewriteCIDs(p.Data, ids, &budget)
			}
		}
	}
	return da
}

// maxCIDTries bounds the candidate lengths tried per cid: reference.
const maxCIDTries = 8

// rewriteCIDs replaces the cid: URLs of data (scheme in any letter case)
// whose Content-ID is in ids by their synthetic URL, the longest matching
// ID first ("cid:a b" is "a b" when both "a" and "a b" exist). growth
// bounds the bytes added (shared by all parts) and no part grows past
// pagesave's part limit.
func rewriteCIDs(data []byte, ids map[string]string, growth *int64) []byte {
	var out []byte
	last := 0
	partMax := pagesave.DefaultLimits().MaxPartBytes
	added := int64(0)
	for i := 0; i+4 <= len(data); i++ {
		if data[i]|0x20 != 'c' || data[i+1]|0x20 != 'i' || data[i+2]|0x20 != 'd' || data[i+3] != ':' {
			continue
		}
		if i > 0 && isURLSchemeByte(data[i-1]) {
			continue // "xcid:" is another scheme
		}
		// the reference ends at a quote, bracket or line break; spaces may
		// be part of an ID (tried longest first)
		end := i + 4
		for end < len(data) && end-i < 4+1024 && !cidStop(data[end]) {
			end++
		}
		cut, tries := end, 0
		repl := ""
		for cut > i+4 && tries < maxCIDTries {
			tries++
			tok := string(data[i+4 : cut])
			if u, ok := ids[tok]; ok {
				repl = u
			} else if un, err := url.PathUnescape(tok); err == nil && un != tok {
				repl = ids[un]
			}
			if repl != "" {
				break
			}
			// next candidate: up to the previous space
			j := cut - 1
			for j > i+4 && data[j] != ' ' {
				j--
			}
			cut = j
		}
		if repl == "" {
			continue
		}
		grow := int64(len(repl) - (cut - i))
		if grow > *growth || int64(len(data))+added+grow > partMax {
			break
		}
		*growth -= grow
		added += grow
		if out == nil {
			out = make([]byte, 0, len(data)+len(data)/8)
		}
		out = append(out, data[last:i]...)
		out = append(out, repl...)
		last = cut
		i = cut - 1
	}
	if out == nil {
		return data
	}
	return append(out, data[last:]...)
}

func cidStop(c byte) bool {
	switch c {
	case '"', '\'', '(', ')', '<', '>', '\n', '\r', '\t', '\f', '\\':
		return true
	}
	return false
}

func isURLSchemeByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'
}

// respond answers a request of an archived document from the archive;
// handled is false for the URLs fetched normally (data:).
func (da *docArchive) respond(u *url.URL) (resp *netload.Response, handled bool, err error) {
	if u == nil {
		return nil, true, errNotInArchive
	}
	if strings.EqualFold(u.Scheme, "data") {
		return nil, false, nil
	}
	key := netload.StripFragment(u).String()
	p := da.synth[key]
	if p == nil {
		p = da.a.Lookup(key) // never the disk, also for file: URLs
	}
	if p == nil {
		return nil, true, errNotInArchive
	}
	ct := p.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	full := ct
	if p.Charset != "" {
		full += "; charset=" + p.Charset
	}
	r := &netload.Response{URL: u, URLList: []*url.URL{u}, Status: 200, StatusText: "OK",
		Header: http.Header{"Content-Type": {full}}, Body: p.Data, ContentType: ct, Charset: strings.ToLower(p.Charset)}
	if mt, ok := netload.ParseMIMEType(full); ok {
		r.MIMEType = mt
	}
	return r, true, nil
}

// loadArchiveMain parses the archive's page into the document.
func (ds *docState) loadArchiveMain(da *docArchive) {
	m := da.main
	src, enc, err := netload.DecodeHTMLParent(m.Data, "text/html; charset="+m.Charset, "", true)
	if err != nil {
		src, enc = netload.DecodeUTF8(m.Data), "UTF-8"
	}
	ds.doc.CharacterSet = enc
	ds.loadString(src, ds.url)
}

// archiveLocalURL maps a link to the archived page itself (Chromium
// writes same-document links as absolute URLs of the original page) to
// the archive's file URL with the link's fragment, so it scrolls instead
// of leaving for the live page.
func (p *Page) archiveLocalURL(u *url.URL) *url.URL {
	ds := p.cur
	if ds == nil || u == nil || u.Fragment == "" || ds.parent != nil {
		return u
	}
	da := archiveOf(ds.ctx)
	if da == nil || da.mainLoc == "" {
		return u
	}
	loc, err := url.Parse(da.mainLoc)
	if err != nil || netload.StripFragment(loc).String() != netload.StripFragment(u).String() {
		return u
	}
	v := *ds.url
	v.Fragment, v.RawFragment = u.Fragment, u.RawFragment
	return &v
}
