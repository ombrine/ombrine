package engine

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestMultiHeaderContentTypeStreamAndXML verifies that both streaming HTML
// navigation (loadStream) and XML navigation (loadXML) use all Content-Type
// headers per Fetch's "extract a MIME type" (last valid wins), matching
// Response.finishType.
func TestMultiHeaderContentTypeStreamAndXML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl, _ := w.(http.Flusher)
		switch r.URL.Path {
		case "/stream.html":
			w.Header().Add("Content-Type", "text/html; charset=windows-1252")
			w.Header().Add("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<!doctype html><body><p id=\"p\">caf"))
			if fl != nil {
				fl.Flush()
			}
			_, _ = w.Write([]byte("\xc3\xa9</p></body>"))
		case "/doc.xhtml":
			w.Header().Add("Content-Type", "application/xhtml+xml; charset=windows-1252")
			w.Header().Add("Content-Type", "application/xhtml+xml; charset=utf-8")
			_, _ = w.Write([]byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><p id="p">caf` + "\xc3\xa9" + `</p></body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	tp := newWebPage(t)
	tp.load(srv.URL + "/stream.html")
	tp.do(func(d *Doc) {
		if got := d.Document().CharacterSet; got != "UTF-8" {
			t.Errorf("streamed HTML CharacterSet = %q, want UTF-8", got)
		}
		p := d.Document().GetElementByID("p")
		if p == nil || p.TextContent() != "café" {
			t.Errorf("streamed HTML text = %q, want %q", p.TextContent(), "café")
		}
	})

	tp.load(srv.URL + "/doc.xhtml")
	tp.do(func(d *Doc) {
		p := d.Document().GetElementByID("p")
		if p == nil || p.TextContent() != "café" {
			t.Errorf("XHTML text = %q, want %q", p.TextContent(), "café")
		}
	})
}
