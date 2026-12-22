package engine

import (
	"context"
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/gfx/text"
	"browser/netload"
)

// fontFile reads a generated test font (testdata/oracle/fonts).
func fontFile(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "testdata", "oracle", "fonts", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fontServer serves pages and fonts and records requests. Paths under
// /cors/ answer with Access-Control-Allow-Origin: *; gated paths wait
// for their gate channel to close.
type fontServer struct {
	*httptest.Server
	mu      sync.Mutex
	hits    map[string]int
	origins map[string]string
	files   map[string][]byte
	types   map[string]string
	gates   map[string]chan struct{}
	maxAge  bool
}

func newFontServer(t *testing.T) *fontServer {
	s := &fontServer{hits: map[string]int{}, origins: map[string]string{}, files: map[string][]byte{},
		types: map[string]string{}, gates: map[string]chan struct{}{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		s.mu.Lock()
		s.hits[p]++
		s.origins[p] = r.Header.Get("Origin")
		b, ok := s.files[p]
		ct := s.types[p]
		gate := s.gates[p]
		maxAge := s.maxAge
		s.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(p, "/cors/") {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		if maxAge {
			w.Header().Set("Cache-Control", "max-age=3600")
		}
		if ct == "" {
			ct = "font/ttf"
		}
		w.Header().Set("Content-Type", ct)
		w.Write(b)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *fontServer) page(path, html string) {
	s.mu.Lock()
	s.files[path] = []byte(html)
	s.types[path] = "text/html"
	s.mu.Unlock()
}

func (s *fontServer) font(path string, b []byte) {
	s.mu.Lock()
	s.files[path] = b
	s.mu.Unlock()
}

func (s *fontServer) gate(path string) chan struct{} {
	c := make(chan struct{})
	s.mu.Lock()
	s.gates[path] = c
	s.mu.Unlock()
	return c
}

func (s *fontServer) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

func (s *fontServer) origin(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.origins[path]
}

// width returns the border-box width of #id.
func (tp *testPage) width(id string) float64 {
	tp.t.Helper()
	w := -1.0
	tp.do(func(d *Doc) {
		if n := d.Document().GetElementByID(id); n != nil {
			if bb, ok := d.Layout().BorderBox(n); ok {
				w = bb.W()
			}
		}
	})
	return w
}

func (tp *testPage) height(id string) float64 {
	tp.t.Helper()
	h := -1.0
	tp.do(func(d *Doc) {
		if n := d.Document().GetElementByID(id); n != nil {
			if bb, ok := d.Layout().BorderBox(n); ok {
				h = bb.H()
			}
		}
	})
	return h
}

// inkIn counts dark pixels inside #id's border box in a snapshot.
func (tp *testPage) inkIn(id string) int {
	tp.t.Helper()
	var r image.Rectangle
	tp.do(func(d *Doc) {
		if n := d.Document().GetElementByID(id); n != nil {
			if bb, ok := d.Layout().BorderBox(n); ok {
				r = image.Rect(int(bb.Min.X), int(bb.Min.Y), int(bb.Max.X), int(bb.Max.Y))
			}
		}
	})
	img, err := tp.Snapshot(false)
	if err != nil {
		tp.t.Fatal(err)
	}
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if (image.Point{x, y}.In(img.Rect)) {
				c := img.RGBAAt(x, y)
				if c.R < 128 && c.G < 128 && c.B < 128 {
					n++
				}
			}
		}
	}
	return n
}

func near(a, b float64) bool { return a > b-0.05 && a < b+0.05 }

// shortDisplay shortens the font-display periods for a test.
func shortDisplay(t *testing.T, short, long time.Duration) {
	os, ol := fontShortLimit, fontLongLimit
	fontShortLimit, fontLongLimit = short, long
	t.Cleanup(func() { fontShortLimit, fontLongLimit = os, ol })
}

const wfHead = `<!doctype html><style>body{margin:0;font:10px Go}span{display:inline-block}`

func TestWebFontCORS(t *testing.T) {
	a := newFontServer(t)
	b := newFontServer(t)
	box := fontFile(t, "wfbox.ttf")
	a.font("/same.ttf", box)
	b.font("/cors/box.ttf", box)
	b.font("/plain/box.ttf", box)
	a.page("/p", wfHead+fmt.Sprintf(`
@font-face{font-family:Same;src:url(/same.ttf)}
@font-face{font-family:Good;src:url(%[1]s/cors/box.ttf)}
@font-face{font-family:Bad;src:url(%[1]s/plain/box.ttf)}
</style><span id=s style="font-family:Same,Go">AAAA</span><span id=g style="font-family:Good,Go">AAAA</span><span id=b style="font-family:Bad,Go">AAAA</span>`, b.URL))
	tp := newTestPage(t, false)
	tp.load(a.URL + "/p")
	if w := tp.width("s"); !near(w, 24) {
		t.Errorf("same-origin font: width %v, want 24", w)
	}
	if w := tp.width("g"); !near(w, 24) {
		t.Errorf("cross-origin font with ACAO: width %v, want 24", w)
	}
	if w := tp.width("b"); near(w, 24) {
		t.Errorf("cross-origin font without ACAO was used")
	}
	if b.count("/plain/box.ttf") != 1 {
		t.Errorf("font without ACAO fetched %d times", b.count("/plain/box.ttf"))
	}
	if o := b.origin("/cors/box.ttf"); o != a.URL {
		t.Errorf("Origin header %q, want %q", o, a.URL)
	}
}

// TestWebFontLazyUnicodeRange: only faces whose unicode-range covers text
// that is laid out are fetched (Google Fonts style subsets).
func TestWebFontLazyUnicodeRange(t *testing.T) {
	s := newFontServer(t)
	s.font("/wide.ttf", fontFile(t, "wfwide.ttf"))
	s.font("/narrow.ttf", fontFile(t, "wfnarrow.ttf"))
	s.font("/cyr.ttf", fontFile(t, "wfbox.ttf"))
	s.font("/never.ttf", fontFile(t, "wfbox.ttf"))
	s.font("/hidden.ttf", fontFile(t, "wfbox.ttf"))
	s.page("/p", wfHead+`
@font-face{font-family:Seg;src:url(/cyr.ttf);unicode-range:U+0400-045F}
@font-face{font-family:Seg;src:url(/wide.ttf);unicode-range:U+41-5A}
@font-face{font-family:Seg;src:url(/narrow.ttf);unicode-range:U+61-7A}
@font-face{font-family:Never;src:url(/never.ttf)}
@font-face{font-family:Hidden;src:url(/hidden.ttf)}
</style><span id=t style="font-family:Seg,Go">AAaa</span><span style="display:none;font-family:Hidden">x</span>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	if w := tp.width("t"); !near(w, 24) {
		t.Errorf("segmented family width %v, want 24 (2×9 + 2×3)", w)
	}
	for p, want := range map[string]int{"/wide.ttf": 1, "/narrow.ttf": 1, "/cyr.ttf": 0, "/never.ttf": 0, "/hidden.ttf": 0} {
		if got := s.count(p); got != want {
			t.Errorf("%s fetched %d times, want %d", p, got, want)
		}
	}
}

func TestWebFontLoadEventWaits(t *testing.T) {
	s := newFontServer(t)
	s.font("/box.ttf", fontFile(t, "wfbox.ttf"))
	s.page("/p", wfHead+`@font-face{font-family:Box;src:url(/box.ttf)}</style>
<span id=t style="font-family:Box">AAAA</span>
<script>addEventListener('load', function(){ console.log('load ' + Math.round(document.getElementById('t').getBoundingClientRect().width) + ' ' + document.fonts.status) });
document.fonts.ready.then(function(s){ console.log('ready ' + [...s][0].status + ' ' + (s === document.fonts)) })</script>`)
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("ready", func(d *Doc) bool { return len(tp.logs.get("log ready")) > 0 })
	// fonts.ready requested while parsing stays pending on the environment
	// until the document loaded, so it sees the face layout needed
	if got := strings.Join(tp.logs.get("log "), ","); got != "load 24 loaded,ready loaded true" {
		t.Errorf("load event / fonts.ready: %q, want the web font laid out before load and ready after it", got)
	}
}

func TestWebFontDisplay(t *testing.T) {
	shortDisplay(t, 80*time.Millisecond, 400*time.Millisecond)
	for _, c := range []struct {
		display              string
		hiddenAtStart        bool // block period at the start
		visibleAfterShort    bool
		usedWhenLate         bool // font arriving after the long limit is used
	}{
		{"auto", true, false, true},
		{"block", true, false, true},
		{"swap", false, true, true},
		{"fallback", true, true, false},
		{"optional", true, true, false},
	} {
		t.Run(c.display, func(t *testing.T) {
			s := newFontServer(t)
			s.font("/box.ttf", fontFile(t, "wfbox.ttf"))
			gate := s.gate("/box.ttf")
			s.page("/p", wfHead+`@font-face{font-family:Box;src:url(/box.ttf);font-display:`+c.display+`}</style>
<span id=t style="font-family:Box,Go;font-size:40px">AAAA</span>`)
			tp := newTestPage(t, false)
			start := time.Now()
			tp.Navigate(s.URL + "/p")
			tp.waitFor("font request", func(d *Doc) bool { return s.count("/box.ttf") > 0 })
			if time.Since(start) < 60*time.Millisecond {
				ink := tp.inkIn("t")
				if c.hiddenAtStart && ink != 0 {
					t.Errorf("text visible during the block period (%d px)", ink)
				}
				if !c.hiddenAtStart && ink == 0 {
					t.Errorf("text invisible without a block period")
				}
			}
			if w := tp.width("t"); w <= 0 || near(w, 96) {
				t.Errorf("width while loading %v: want the fallback's advances", w)
			}
			time.Sleep(150 * time.Millisecond)
			if ink := tp.inkIn("t"); (ink > 0) != c.visibleAfterShort {
				t.Errorf("after the short limit: ink %d, want visible=%v", ink, c.visibleAfterShort)
			}
			time.Sleep(400 * time.Millisecond)
			if ink := tp.inkIn("t"); ink == 0 {
				t.Errorf("after the long limit the fallback must be visible")
			}
			close(gate)
			tp.idle()
			w := tp.width("t")
			if c.usedWhenLate && !near(w, 96) {
				t.Errorf("late font not used: width %v", w)
			}
			if !c.usedWhenLate && near(w, 96) {
				t.Errorf("font arriving in the failure period was used")
			}
		})
	}
}

// TestWebFontSwapRelayout: when the font arrives during the swap period
// the page is laid out and painted again.
func TestWebFontSwapRelayout(t *testing.T) {
	s := newFontServer(t)
	s.font("/box.ttf", fontFile(t, "wfbox.ttf"))
	gate := s.gate("/box.ttf")
	s.page("/p", wfHead+`@font-face{font-family:Box;src:url(/box.ttf);font-display:swap}</style>
<span id=t style="font-family:Box,Go">AAAA</span>`)
	tp := newTestPage(t, false)
	tp.Navigate(s.URL + "/p")
	tp.waitFor("font request", func(d *Doc) bool { return s.count("/box.ttf") > 0 })
	before := tp.width("t")
	var gen uint64
	tp.do(func(d *Doc) { gen = d.ds.loadGen })
	close(gate)
	tp.waitFor("font arrival", func(d *Doc) bool { return d.ds.loadGen != gen })
	if w := tp.width("t"); !near(w, 24) || near(before, 24) {
		t.Errorf("widths before/after %v %v", before, w)
	}
}

func TestWebFontLocalAndSources(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "wfbox.ttf"), fontFile(t, "wfbox.ttf"), 0o644); err != nil {
		t.Fatal(err)
	}
	fonts := text.NewFontDB()
	fonts.SetSystemFontDirs([]string{dir})
	s := newFontServer(t)
	s.font("/box.ttf", fontFile(t, "wfbox.ttf"))
	s.font("/box.woff2", fontFile(t, "wfbox.woff2"))
	s.font("/garbage.ttf", []byte("this is not a font file at all"))
	s.page("/p", wfHead+`
@font-face{font-family:Loc;src:local("WF Box Regular"),url(/missing1.ttf)}
@font-face{font-family:LocPS;src:local(WFBox-Regular),url(/missing2.ttf)}
@font-face{font-family:NoLoc;src:local("No Such Font"),url(/box.ttf)}
@font-face{font-family:Hints;src:url(/a.svg#x) format("svg"),url(/b.eot) format("embedded-opentype"),
  url(/c.woff2) format("woff2") tech(color-SVG),url(/d.ttf) tech(features-graphite),url(/box.woff2) format("woff2") tech(variations)}
@font-face{font-family:Next;src:url(/404.ttf),url(/garbage.ttf),url(/box.ttf) format("truetype")}
</style><span id=loc style="font-family:Loc">AAAA</span><span id=ps style="font-family:LocPS">AAAA</span>
<span id=noloc style="font-family:NoLoc">AAAA</span><span id=hints style="font-family:Hints">AAAA</span>
<span id=next style="font-family:Next">AAAA</span>`)
	tp := newTestPage(t, false, func(c *Config) { c.Fonts = fonts })
	tp.load(s.URL + "/p")
	for _, id := range []string{"loc", "ps", "noloc", "hints", "next"} {
		if w := tp.width(id); !near(w, 24) {
			t.Errorf("#%s: width %v, want 24", id, w)
		}
	}
	for p, want := range map[string]int{"/missing1.ttf": 0, "/missing2.ttf": 0, "/box.ttf": 1, "/a.svg": 0, "/b.eot": 0,
		"/c.woff2": 0, "/d.ttf": 0, "/box.woff2": 1, "/404.ttf": 1, "/garbage.ttf": 1} {
		if got := s.count(p); got != want {
			t.Errorf("%s fetched %d times, want %d", p, got, want)
		}
	}
}

func TestWebFontDescriptorsLayout(t *testing.T) {
	s := newFontServer(t)
	s.font("/box.ttf", fontFile(t, "wfbox.ttf"))
	s.font("/icons.ttf", fontFile(t, "wficons.ttf"))
	s.page("/p", wfHead+`
@font-face{font-family:Plain;src:url(/box.ttf)}
@font-face{font-family:Adj;src:url(/box.ttf);size-adjust:50%;ascent-override:90%;descent-override:30%;line-gap-override:10%}
@font-face{font-family:Icons;src:url(/icons.ttf)}
@font-face{font-family:IconsNoLiga;src:url(/icons.ttf);font-feature-settings:"liga" 0}
div{font-size:20px;line-height:normal}
</style><span id=p style="font-family:Plain">AAAA</span><span id=a style="font-family:Adj">AAAA</span>
<div id=pl style="font-family:Plain">A</div><div id=al style="font-family:Adj">A</div>
<span id=i style="font-family:Icons;font-size:20px">home</span><span id=n style="font-family:IconsNoLiga;font-size:20px">home</span>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	if w := tp.width("p"); !near(w, 24) {
		t.Errorf("plain width %v", w)
	}
	if w := tp.width("a"); !near(w, 12) {
		t.Errorf("size-adjust:50%% width %v, want 12", w)
	}
	if h := tp.height("pl"); !near(h, 20) {
		t.Errorf("plain line height %v, want 20", h)
	}
	if h := tp.height("al"); !near(h, 13) {
		t.Errorf("overridden line height %v, want 13 (9 + 3 + 1)", h)
	}
	if w := tp.width("i"); !near(w, 20) {
		t.Errorf("ligature icon width %v, want 20", w)
	}
	if w := tp.width("n"); !near(w, 24) {
		t.Errorf("font-feature-settings liga 0 descriptor: width %v, want 24", w)
	}
}

// TestWebFontsPerDocument: a document's web fonts are not visible to the
// next document; the bytes come from the HTTP cache.
func TestWebFontsPerDocument(t *testing.T) {
	s := newFontServer(t)
	s.maxAge = true
	s.font("/box.ttf", fontFile(t, "wfbox.ttf"))
	s.page("/a", wfHead+`@font-face{font-family:Box;src:url(/box.ttf)}</style><span id=t style="font-family:Box,Go">AAAA</span>`)
	s.page("/b", wfHead+`</style><span id=t style="font-family:Box,Go">AAAA</span>`)
	s.page("/c", wfHead+`@font-face{font-family:Box;src:url(/box.ttf)}</style><span id=t style="font-family:Box,Go">AAAA</span>`)
	ld := netload.NewLoader()
	ld.Cache = netload.NewCache(8 << 20)
	tp := newTestPage(t, false, func(c *Config) { c.Loader = ld })
	tp.load(s.URL + "/a")
	if w := tp.width("t"); !near(w, 24) {
		t.Fatalf("doc a width %v", w)
	}
	tp.load(s.URL + "/b")
	if w := tp.width("t"); near(w, 24) {
		t.Errorf("web font of the previous document leaked into the next one")
	}
	tp.load(s.URL + "/c")
	if w := tp.width("t"); !near(w, 24) {
		t.Errorf("doc c width %v", w)
	}
	if n := s.count("/box.ttf"); n != 1 {
		t.Errorf("font fetched %d times, want 1 (HTTP cache)", n)
	}
}

// TestFontFaceAPI exercises the CSS Font Loading API against the engine.
func TestFontFaceAPI(t *testing.T) {
	s := newFontServer(t)
	s.font("/box.ttf", fontFile(t, "wfbox.ttf"))
	s.font("/wide.ttf", fontFile(t, "wfwide.ttf"))
	s.page("/p", wfHead+`@font-face{font-family:Css;src:url(/wide.ttf)}</style>
<span id=a style="font-family:Scripted,Go">AAAA</span><span id=b style="font-family:Buf,Go">AAAA</span>
<script>
var log = function(s){ console.log(s) };
log('size ' + document.fonts.size + ' css ' + [...document.fonts][0].family + ' ' + [...document.fonts][0].status);
log('check ' + document.fonts.check('10px Css'));
document.fonts.addEventListener('loadingdone', function(e){ log('loadingdone ' + e.fontfaces.map(function(f){return f.family}).join('+')) });
var f = new FontFace('Scripted', 'url(/box.ttf)', {weight: '100 900', display: 'swap'});
log('new ' + f.status + ' ' + f.weight + ' ' + f.display + ' ' + f.style);
document.fonts.add(f);
f.load().then(function(face){
  log('loaded ' + (face === f) + ' ' + f.status + ' ' + document.fonts.has(f));
  return document.fonts.load('10px Css');
}).then(function(list){
  log('css ' + list.length + ' ' + list[0].status + ' check ' + document.fonts.check('10px Css'));
  return fetch('/box.ttf').then(function(r){ return r.arrayBuffer() });
}).then(function(buf){
  var g = new FontFace('Buf', buf);
  log('buf ' + g.status);
  document.fonts.add(g);
  return document.fonts.ready;
}).then(function(){
  requestAnimationFrame(function(){
    log('widths ' + Math.round(document.getElementById('a').getBoundingClientRect().width) + ' ' + Math.round(document.getElementById('b').getBoundingClientRect().width));
    var bad = new FontFace('Bad', 'url(/nope.ttf)');
    bad.load().catch(function(e){ log('bad ' + e.name + ' ' + bad.status); });
    var syn = new FontFace('Syn', 'not a url');
    log('syn ' + syn.status);
    try { document.fonts.add([...document.fonts][0]) } catch (e) { log('add css ' + e.name) }
    log('delete ' + document.fonts.delete(f) + ' ' + document.fonts.has(f));
  });
});
</script>`)
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("script", func(d *Doc) bool { return len(tp.logs.get("log bad")) > 0 })
	got := strings.Join(tp.logs.get("log "), "\n")
	for _, want := range []string{
		"size 1 css Css unloaded",
		"check false",
		"new unloaded 100 900 swap normal",
		"loaded true loaded true",
		"css 1 loaded check true",
		"buf loaded",
		"widths 24 24",
		"bad NetworkError error",
		"syn error",
		"add css InvalidModificationError",
		"delete true false",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if !strings.Contains(got, "loadingdone") {
		t.Errorf("no loadingdone event:\n%s", got)
	}
}

func TestWebFontLimits(t *testing.T) {
	s := newFontServer(t)
	s.font("/box.ttf", fontFile(t, "wfbox.ttf"))
	var b strings.Builder
	b.WriteString(wfHead)
	for i := 0; i < maxDocFontFaces+50; i++ {
		fmt.Fprintf(&b, "@font-face{font-family:F%d;src:url(/box.ttf?%d)}", i, i)
	}
	b.WriteString(`</style><span id=t style="font-family:F1">AAAA</span>`)
	s.page("/p", b.String())
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	tp.do(func(d *Doc) {
		if n := len(d.ds.webFonts().css); n != maxDocFontFaces {
			t.Errorf("%d faces registered, cap %d", n, maxDocFontFaces)
		}
	})
	if w := tp.width("t"); !near(w, 24) {
		t.Errorf("width %v", w)
	}
	_ = context.Background
}
