package netload

import (
	"context"
	"net/http"
	"testing"
)

// Top-level navigations advertise only the codings Stream decodes
// incrementally, so documents always stream; other requests keep br and
// zstd.
func TestAcceptEncodingNavigation(t *testing.T) {
	got := map[string]string{}
	l := reviewLoader(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got[r.URL.Path] = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("x"))
	}))
	for path, d := range map[string]Destination{"/doc": DestDocument, "/frame": DestIframe, "/css": DestStyle, "/xhr": DestEmpty} {
		if _, err := l.Fetch(context.Background(), Request{URL: reviewURL(t, "http://enc.test"+path), Dest: d}); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{"/doc": "gzip, deflate", "/frame": "gzip, deflate, br, zstd",
		"/css": "gzip, deflate, br, zstd", "/xhr": "gzip, deflate, br, zstd"}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("%s: Accept-Encoding %q, want %q", p, got[p], w)
		}
	}
}
