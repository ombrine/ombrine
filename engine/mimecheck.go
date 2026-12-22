package engine

import (
	"strings"

	"browser/dom"
	"browser/internal/secfetch"
	"browser/netload"
)

// Strict MIME type checks for style sheets and classic scripts, as in
// Chrome (CSSStyleSheetResource::CanUseSheet, AllowedByNosniff,
// ScriptResource "should block response by MIME type"). They use the
// Content-Type header of the response (data: URLs: their own MIME type;
// file: URLs: the type from the file extension), never the sniffed type.

// responseMIME returns the lower-case MIME essence of resp's
// Content-Type header ("" if absent, "invalid" if present but not a
// valid MIME type).
func responseMIME(resp *netload.Response) string {
	if resp == nil || resp.Header == nil {
		return ""
	}
	vals := resp.Header.Values("Content-Type")
	empty := true
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			empty = false
			break
		}
	}
	if empty {
		return ""
	}
	mt, ok := netload.ExtractMIMEType(vals)
	if !ok {
		return "invalid"
	}
	return strings.ToLower(mt.Essence())
}

// sheetMIMEAllowed reports whether a fetched style sheet response may be
// applied to ds:
//   - with X-Content-Type-Options: nosniff, only text/css;
//   - otherwise text/css, an empty Content-Type or
//     application/x-unknown-content-type, or any type for a response
//     that is same-origin with a document in quirks mode.
//
// It returns the essence for the console message.
func (ds *docState) sheetMIMEAllowed(resp *netload.Response) (bool, string) {
	mime := responseMIME(resp)
	if mime == "text/css" {
		return true, mime
	}
	if resp.NoSniff {
		return false, mime
	}
	if mime == "" || mime == "application/x-unknown-content-type" {
		return true, mime
	}
	if ds.doc != nil && ds.doc.Mode == dom.Quirks && ds.noCORSClean(resp) {
		return true, mime
	}
	return false, mime
}

// scriptMIMEBlocked reports whether a classic script response must not
// run: image/*, audio/*, video/* and text/csv are always blocked; with
// nosniff, anything that is not a JavaScript MIME type is blocked.
func scriptMIMEBlocked(resp *netload.Response) (bool, string) {
	mime := responseMIME(resp)
	if strings.HasPrefix(mime, "image/") || strings.HasPrefix(mime, "audio/") ||
		strings.HasPrefix(mime, "video/") || mime == "text/csv" {
		return true, mime
	}
	if resp.NoSniff && !secfetch.IsJavaScriptMIME(mime) {
		return true, mime
	}
	return false, mime
}
