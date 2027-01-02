// Package navmime holds the one navigation decision the engine and the
// tab-process broker must share exactly: whether a response is shown (a
// page, one of the viewers, a previewed table) or downloaded. The
// engine decides what its tab downloads; the broker records the same
// answer for the document the browser commits, because a response the
// engine downloads must never become a broker document record: the tab
// would get that origin's authority, and the address bar would name it
// over the page still shown. One implementation, so neither side can
// gain a case the other lacks; engine tests also compare the two
// compositions over a corpus.
package navmime

import (
	"path"
	"strings"

	"browser/download"
	"browser/internal/dataview"
	"browser/netload"
)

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

// ComicType is the comic archive type the gallery viewer shows.
const ComicType = "application/vnd.comicbook+zip"

// CanRender reports whether a navigation response of MIME type ct is
// shown as a document; anything else is downloaded.
func CanRender(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	switch {
	case ct == "" || ct == "text/html" || isXMLDocMIME(ct):
		return true
	case ct == ComicType || ct == "application/x-cbz":
		return true
	case isPDFMIME(ct):
		return true // the PDF viewer
	case strings.HasPrefix(ct, "image/"):
		return renderableImages[ct]
	case strings.HasPrefix(ct, "text/"):
		return !unsupportedText[ct]
	case dataview.JSON(ct) || ct == "application/javascript" || ct == "application/x-javascript" ||
		ct == "application/ecmascript" || ct == "application/xml" ||
		strings.HasSuffix(ct, "+xml"):
		return true
	}
	return false
}

// XMLDoc reports whether ct is a MIME type the engine renders as an XML
// document (XHTML, XML or another +xml essence; not SVG, an image).
func XMLDoc(ct string) bool { return isXMLDocMIME(ct) }

func isXMLDocMIME(ct string) bool {
	switch ct {
	case "application/xhtml+xml", "application/xml", "text/xml":
		return true
	case "image/svg+xml":
		return false
	}
	return strings.HasSuffix(ct, "+xml")
}

func isPDFMIME(ct string) bool {
	switch ct {
	case "application/pdf", "application/x-pdf", "application/acrobat", "text/pdf", "text/x-pdf":
		return true
	}
	return false
}

// UnsupportedText reports whether ct is a text/* type downloaded
// rather than shown (blink's kUnsupportedTextTypes).
func UnsupportedText(ct string) bool { return unsupportedText[ct] }

// RenderableImage reports whether ct is an image type the image viewer
// document shows.
func RenderableImage(ct string) bool { return renderableImages[ct] }

// Book returns the e-book viewer's type of r: "epub", "fb2" or "" (not a
// book). Only generic file responses fall back to the extension.
func Book(r *netload.Response) string {
	if r == nil || r.URL == nil || r.Status < 200 || r.Status >= 300 || r.Status == 204 || r.Status == 205 {
		return ""
	}
	switch r.ContentType {
	case "application/epub+zip":
		return "epub"
	case "application/x-fictionbook+xml", "application/fb2+xml", "application/x-fictionbook":
		return "fb2"
	case "", "application/octet-stream", "application/zip", "application/x-zip-compressed", "application/xml", "text/xml", "text/plain":
	default:
		return ""
	}
	switch strings.ToLower(path.Ext(r.URL.Path)) {
	case ".epub":
		return "epub"
	case ".fb2":
		return "fb2"
	}
	return ""
}

// Comic reports whether r is a comic archive the gallery viewer shows.
func Comic(r *netload.Response) bool {
	if r == nil {
		return false
	}
	switch r.ContentType {
	case ComicType, "application/x-cbz":
		return true
	case "application/zip", "application/octet-stream", "application/x-zip-compressed":
		return r.URL != nil && strings.EqualFold(path.Ext(r.URL.Path), ".cbz")
	}
	return false
}

// MHTMLFile reports whether r is an MHTML archive file the viewer shows.
func MHTMLFile(r *netload.Response) bool {
	if r == nil || r.URL == nil || !strings.EqualFold(r.URL.Scheme, "file") {
		return false
	}
	switch strings.ToLower(path.Ext(r.URL.Path)) {
	case ".mhtml", ".mht":
		return true
	}
	switch r.ContentType {
	case "multipart/related", "message/rfc822", "application/x-mimearchive":
		return true
	}
	return false
}

// Attachment reports whether r's Content-Disposition makes it an
// attachment, downloaded whatever its type.
func Attachment(r *netload.Response) bool {
	if r == nil {
		return false
	}
	cd := r.Header.Values("Content-Disposition")
	return len(cd) > 0 && download.ParseContentDisposition(cd[0]).Attachment
}

// Table reports whether a top-level response is previewed as a table
// (engine inlineTable): CSV with no attachment disposition. A frame
// downloads it.
func Table(r *netload.Response) bool {
	if r == nil || !dataview.CSV(r.ContentType) {
		return false
	}
	return !Attachment(r)
}

// Download reports whether a navigation response is a download, not a
// document (the engine's mustDownload). The caller composes the
// top-level table preview: Download(r) && !Table(r).
func Download(r *netload.Response) bool {
	if r == nil || r.Status < 200 || r.Status > 299 || r.Status == 204 || r.Status == 205 || MHTMLFile(r) {
		return false
	}
	if Attachment(r) {
		return true
	}
	return Book(r) == "" && !Comic(r) && !CanRender(r.ContentType)
}
