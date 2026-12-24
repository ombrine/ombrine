//go:build linux

package oracle

import (
	"io"
	"net/http"
	"testing"
	"time"
)

// TestDelayedResource: /oracle/delay/<ms>/<path> serves the static case
// resource /case/<path> after ms milliseconds (font-display cases), and
// refuses delays past delayMax and paths outside the corpus.
func TestDelayedResource(t *testing.T) {
	srv := NewServer(corpusDir)
	defer srv.Close()
	get := func(p string) (int, []byte, time.Duration) {
		start := time.Now()
		r, err := http.Get(srv.srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, b, time.Since(start)
	}
	_, want, _ := get("/case/fonts/wfbox.ttf")
	code, b, d := get("/oracle/delay/300/fonts/wfbox.ttf?x=1")
	if code != 200 || string(b) != string(want) || len(b) == 0 {
		t.Fatalf("delayed font: %d, %d bytes (want %d)", code, len(b), len(want))
	}
	if d < 300*time.Millisecond {
		t.Errorf("served after %v, want at least 300ms", d)
	}
	for _, p := range []string{"/oracle/delay/31000/fonts/wfbox.ttf", "/oracle/delay/-1/fonts/wfbox.ttf", "/oracle/delay/x/fonts/wfbox.ttf", "/oracle/delay/0/../go.mod", "/oracle/delay/0/fonts/webfont-basic.json"} {
		if code, _, _ := get(p); code != 404 {
			t.Errorf("%s: status %d, want 404", p, code)
		}
	}
}
