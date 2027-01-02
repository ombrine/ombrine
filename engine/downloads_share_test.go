package engine

import (
	"net/http"
	"net/url"
	"testing"

	"browser/internal/navmime"
	"browser/netload"
	"browser/tabproc/broker"
)

// TestBrokerSharesDownloadDecision pins the broker to the engine's
// download decision. The broker records the answer for the document the
// browser commits, so a response the engine downloads must never become
// a broker document record: the tab would get that origin's authority,
// and the address bar would name it over the page still shown. The rule
// lives in internal/navmime, but the two compositions are written here,
// against each side's own entry point (mustDownload, inlineTable,
// broker.DownloadResponse), so a case added to either side alone makes
// the corpus disagree.
func TestBrokerSharesDownloadDecision(t *testing.T) {
	t.Parallel()
	statuses := []int{200, 201, 204, 205, 206, 299, 301, 404}
	dispositions := []string{"", "attachment", "attachment; filename=a.bin", "inline; filename=a.bin", "filename=a.bin", "nonsense"}
	paths := []string{"", "/f.epub", "/f.fb2", "/f.cbz", "/f.mhtml", "/f.mht", "/f.csv", "/f.bin"}
	contentTypes := []string{
		// the renderable documents
		"", "text/html", "text/plain", "text/css", "text/xml", "application/xhtml+xml", "application/xml",
		"application/json", "application/ld+json", "application/javascript", "application/ecmascript",
		"image/png", "image/webp", "image/svg+xml", "image/avif", "image/vnd.microsoft.icon",
		"application/pdf", "application/x-pdf", "text/pdf", "application/acrobat",
		"application/vnd.comicbook+zip", "application/x-cbz",
		// the viewers that keep a download out of the record
		"application/epub+zip", "application/x-fictionbook+xml", "application/fb2+xml", "application/x-fictionbook",
		// text types the engine downloads (blink's unsupported set)
		"text/csv", "text/tab-separated-values", "text/tsv", "text/calendar", "text/x-vcard", "text/ldif",
		"text/qif", "text/rtf", "text/ofx", "text/vnd.sun.j2me.app-descriptor", "text/x-ms-odc",
		// unrenderable types
		"application/zip", "application/octet-stream", "application/x-zip-compressed", "application/x-msdownload",
		"image/tiff", "video/mp4", "audio/ogg", "application/x-shockwave-flash",
		// the MHTML archive types, only a file: URL
		"multipart/related", "message/rfc822", "application/x-mimearchive",
	}
	responses := func(test func(resp *netload.Response)) {
		for _, status := range statuses {
			for _, scheme := range []string{"https", "file", "http"} {
				for _, p := range paths {
					for _, ct := range contentTypes {
						for _, cd := range dispositions {
							h := http.Header{}
							if cd != "" {
								h.Set("Content-Disposition", cd)
							}
							resp := &netload.Response{
								Status:      status,
								ContentType: ct,
								Header:      h,
								URL:         &url.URL{Scheme: scheme, Host: "example.com", Path: p},
							}
							test(resp)
						}
					}
				}
			}
		}
	}
	check := func(resp *netload.Response) {
		if resp == nil {
			return
		}
		wantFrame := mustDownload(resp)
		wantTop := wantFrame && !inlineTable(resp)
		if got := broker.DownloadResponse(resp, false); got != wantFrame {
			t.Errorf("frame: broker.DownloadResponse(%s %q %q, false) = %v, engine = %v",
				resp.URL, resp.ContentType, resp.Header.Get("Content-Disposition"), got, wantFrame)
		}
		if got := broker.DownloadResponse(resp, true); got != wantTop {
			t.Errorf("top: broker.DownloadResponse(%s %q %q, true) = %v, engine = %v",
				resp.URL, resp.ContentType, resp.Header.Get("Content-Disposition"), got, wantTop)
		}
	}
	check(nil)
	responses(check)

	// The maps the rule is built from stay in step: every unsupported
	// text type and renderable image must keep its effect on the shared
	// decision.
	for ct := range map[string]bool{
		"text/calendar": true, "text/csv": true, "text/rtf": true, "text/ofx": true,
	} {
		if !navmime.UnsupportedText(ct) {
			t.Errorf("navmime.UnsupportedText(%q) = false", ct)
		}
		if navmime.CanRender(ct) {
			t.Errorf("navmime.CanRender(%q) = true", ct)
		}
	}
	for ct := range map[string]bool{
		"image/png": true, "image/webp": true, "image/svg+xml": true, "image/avif": true,
	} {
		if !navmime.RenderableImage(ct) || !navmime.CanRender(ct) {
			t.Errorf("renderable image %q lost", ct)
		}
	}
	if navmime.CanRender("image/tiff") || navmime.CanRender("application/zip") {
		t.Error("unrenderable type became renderable")
	}
}
