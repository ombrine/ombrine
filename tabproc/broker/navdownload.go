package broker

import (
	"browser/internal/navmime"
	"browser/netload"
)

// isDownload reports whether a navigation response is a download, not a
// document: the engine's decision, which the broker must share exactly.
// A response the engine downloads must never become a document record
// here: the tab would get that origin's authority, and the address bar
// would name it over the page still shown. The rule lives in
// internal/navmime, imported by both; engine tests compare the two
// compositions over a corpus, so neither side can gain a case the other
// lacks.
//
// top: a top-level navigation, which may preview a CSV or TSV table
// (engine inlineTable); a frame downloads it.
func isDownload(resp *netload.Response, top bool) bool {
	return navmime.Download(resp) && !(top && navmime.Table(resp))
}

// DownloadResponse is the engine-equivalent attachment decision for trusted callers.
func DownloadResponse(r *netload.Response, top bool) bool { return r != nil && isDownload(r, top) }
