package engine

import (
	"image/color"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"browser/netload"
)

const svgResSprite = `<svg xmlns="http://www.w3.org/2000/svg">
<symbol id="sq" viewBox="0 0 10 10"><rect width="10" height="10" fill="#00ff00"/></symbol>
<symbol id="im" viewBox="0 0 10 10"><image href="/i.png" width="10" height="10"/></symbol>
</svg>`

// TestSVGExternalUse: <use href="file.svg#id"> loads the same-origin
// document once and renders its symbol; cross-origin URLs, cross-origin
// redirects, non-SVG responses and data: URLs render nothing, and the
// external document loads no subresources of its own.
func TestSVGExternalUse(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Write([]byte(svgResSprite))
	}))
	t.Cleanup(other.Close)
	var mu sync.Mutex
	reqs := map[string]int{}
	page := `<!doctype html><style>body{margin:0}svg{position:absolute;top:0;width:20px;height:20px}</style>
<svg style="left:0"><use href="s.svg#sq"/></svg>
<svg style="left:30px"><use href="/s.svg#sq"/></svg>
<svg style="left:60px"><use href="` + other.URL + `/s.svg#sq"/></svg>
<svg style="left:90px"><use href="/redir.svg#sq"/></svg>
<svg style="left:120px"><use href="/html.svg#sq"/></svg>
<svg style="left:150px"><use href="data:image/svg+xml,` + url.PathEscape(svgResSprite) + `#sq"/></svg>
<svg style="left:180px"><use href="s.svg#im"/></svg>`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/s.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Write([]byte(svgResSprite))
		case "/redir.svg":
			http.Redirect(w, r, other.URL+"/s.svg", http.StatusFound)
		case "/html.svg":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(svgResSprite))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(page))
		}
	}))
	t.Cleanup(s.Close)
	// no frames before the screenshot (headless): the sprite must load
	// when the <use> is inserted, before the load event, not at paint
	tp := newTestPage(t, false, func(c *Config) { c.OnFrame = nil })
	tp.load(s.URL + "/")
	green := color.RGBA{0, 255, 0, 255}
	if got := tp.pixel(10, 10); got != green {
		t.Errorf("same-origin sprite: pixel %v, want green", got)
	}
	if got := tp.pixel(40, 10); got != green {
		t.Errorf("root-relative sprite URL: pixel %v, want green", got)
	}
	for _, x := range []int{70, 100, 130, 160, 190} {
		if got := tp.pixel(x, 10); got == green {
			t.Errorf("x=%d: refused external reference rendered", x)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if reqs["/s.svg"] != 1 {
		t.Errorf("sprite fetched %d times, want once", reqs["/s.svg"])
	}
	if reqs["/i.png"] != 0 {
		t.Error("the external document loaded a subresource")
	}
}

func TestParseSVGResourceBounds(t *testing.T) {
	u, _ := url.Parse("http://a.test/s.svg")
	mk := func(ct, body string) *netload.Response {
		return &netload.Response{URL: u, Status: 200, ContentType: ct, Body: []byte(body)}
	}
	if parseSVGResource(mk("image/svg+xml", svgResSprite)) == nil {
		t.Fatal("sprite not parsed")
	}
	for name, r := range map[string]*netload.Response{
		"html":     mk("text/html", svgResSprite),
		"not svg":  mk("application/xml", `<html xmlns="http://www.w3.org/1999/xhtml"/>`),
		"broken":   mk("image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg"><g>`),
		"too big":  mk("image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg">`+strings.Repeat(" ", maxSVGResBytes)+`</svg>`),
		"nodes":    mk("image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg">`+strings.Repeat("<g/>", maxSVGResNodes+1)+`</svg>`),
		"empty":    mk("image/svg+xml", ``),
		"nil resp": nil,
	} {
		if parseSVGResource(r) != nil {
			t.Errorf("%s: parsed", name)
		}
	}
}
