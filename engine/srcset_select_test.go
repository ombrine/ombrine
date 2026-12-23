package engine

import (
	"bytes"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// srcset selection (HTML "update the source set"): with width descriptors
// the src attribute is not a candidate (framework image components put
// their largest variant in src), w candidates get density width/sizes,
// and the chosen candidate's density divides the natural size (layout and
// naturalWidth).
func TestSrcsetWidthDescriptorsAndDensity(t *testing.T) {
	pngOf := func(w, h int) []byte {
		var b bytes.Buffer
		png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)))
		return b.Bytes()
	}
	imgs := map[string][]byte{"/w320.png": pngOf(320, 32), "/w640.png": pngOf(640, 64), "/w3000.png": pngOf(3000, 300)}
	var mu struct {
		sync.Mutex
		reqs []string
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := imgs[r.URL.Path]; ok {
			mu.Lock()
			mu.reqs = append(mu.reqs, r.URL.Path)
			mu.Unlock()
			w.Header().Set("Content-Type", "image/png")
			w.Write(b)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body style="margin:0">
<img id=a sizes="300px" srcset="w320.png 320w, w640.png 640w, w3000.png 3000w" src="w3000.png">
<img id=b sizes="(min-width: 1200px) 33vw, 50vw" srcset="w320.png 320w, w640.png 640w, w3000.png 3000w" src="w3000.png">
<img id=c srcset="w640.png 1x, w3000.png 2x" src="w3000.png">
<img id=d srcset="w640.png 2x">
<img id=e srcset="w320.png 320w 32h, w640.png 1x 640w, w3000.png 2q">
<script>
function cur(id){return (document.getElementById(id).currentSrc||'').split('/').pop()}
function nat(id){return document.getElementById(id).naturalWidth}
function box(id){return Math.round(document.getElementById(id).getBoundingClientRect().width)}
</script>`))
	}))
	t.Cleanup(srv.Close)
	tp := newWebPage(t)
	tp.load(srv.URL + "/p")
	tp.idle()
	wantJS(t, tp, "[cur('a'),cur('b'),cur('c'),cur('d'),cur('e')]", `["w320.png","w640.png","w640.png","w640.png","w320.png"]`)
	// a: 320/(320/300) = 299 (float density, as Chromium); b: sizes 50vw
	// of 800 = 400, 640w -> 1.6; d: 640 at 2x -> 320
	wantJS(t, tp, "[nat('a'),nat('b'),nat('c'),nat('d')]", `[299,400,640,320]`)
	wantJS(t, tp, "[box('a'),box('b'),box('c'),box('d')]", `[300,400,640,320]`)
	mu.Lock()
	defer mu.Unlock()
	for _, u := range mu.reqs {
		if strings.Contains(u, "w3000") {
			t.Errorf("the 3000px src was fetched: %v", mu.reqs)
		}
	}
}
