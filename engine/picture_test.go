package engine

import (
	"bytes"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/platform"
)

// HTML "relevant mutations" of an <img> in a <picture>: inserting or
// removing a <source> before the img, or changing a source's selection
// attributes, selects the img's source again; sources after the img are
// never candidates; media-conditioned sources follow viewport changes.
// currentSrc (webHost.ImageCurrentURL) is the selected URL.
func TestPictureSourceRelevantMutations(t *testing.T) {
	pngOf := func(w, h int) []byte {
		var b bytes.Buffer
		png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)))
		return b.Bytes()
	}
	small, large := pngOf(10, 10), pngOf(30, 20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/p":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!DOCTYPE html><body>
<picture id=d><img id=di alt=d></picture>
<picture id=c><img id=ci src="/small.png" alt=c></picture>
<picture id=m><img id=mi src="/small.png" alt=m></picture>`))
		case "/small.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(small)
		case "/large.png", "/large2.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(large)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	tp := newTestPage(t, false)
	tp.load(srv.URL + "/p")

	cur := func(id string) string {
		var u string
		tp.do(func(d *Doc) {
			n := d.Document().GetElementByID(id)
			u, _ = webHost{d.ds.h}.ImageCurrentURL(n)
		})
		return strings.TrimPrefix(u, srv.URL)
	}
	source := func(d *Doc, attrs ...string) *dom.Node {
		s := d.Document().CreateElement("source")
		for i := 0; i+1 < len(attrs); i += 2 {
			s.SetAttribute(attrs[i], attrs[i+1])
		}
		return s
	}
	want := func(id, u string) {
		t.Helper()
		tp.idle()
		if got := cur(id); got != u {
			t.Errorf("%s currentSrc = %q, want %q", id, got, u)
		}
	}
	want("di", "")
	want("ci", "/small.png")

	// a source appended after the img is not a candidate
	tp.do(func(d *Doc) { d.Document().GetElementByID("d").AppendChild(source(d, "srcset", "/large.png")) })
	want("di", "")
	// a source inserted before the img (lazy pattern) is selected
	tp.do(func(d *Doc) {
		p := d.Document().GetElementByID("d")
		p.InsertBefore(source(d, "srcset", "/large.png", "width", "30", "height", "20"), d.Document().GetElementByID("di"))
	})
	want("di", "/large.png")
	var nw int
	tp.do(func(d *Doc) {
		if img := d.ds.imageFor(d.Document().GetElementByID("di")); img != nil {
			nw = img.Bounds().Dx()
		}
	})
	if nw != 30 {
		t.Errorf("inserted source: image width %d, want 30", nw)
	}
	// changing the source's srcset selects again
	tp.do(func(d *Doc) {
		d.Document().GetElementByID("d").FirstChild.SetAttribute("srcset", "/large2.png")
	})
	want("di", "/large2.png")

	// a source preferred over the img's src; removing it falls back to src
	tp.do(func(d *Doc) {
		d.Document().GetElementByID("c").InsertBefore(source(d, "srcset", "/large.png"), d.Document().GetElementByID("ci"))
	})
	want("ci", "/large.png")
	tp.do(func(d *Doc) {
		p := d.Document().GetElementByID("c")
		p.RemoveChild(p.FirstChild)
	})
	want("ci", "/small.png")
	// a type attribute set to an unsupported type disqualifies the source
	tp.do(func(d *Doc) {
		d.Document().GetElementByID("c").InsertBefore(source(d, "srcset", "/large.png"), d.Document().GetElementByID("ci"))
	})
	want("ci", "/large.png")
	tp.do(func(d *Doc) { d.Document().GetElementByID("c").FirstChild.SetAttribute("type", "image/x-unknown") })
	want("ci", "/small.png")

	// moving the img out of the picture drops the sources
	var ci *dom.Node
	tp.do(func(d *Doc) {
		ci = d.Document().GetElementByID("ci")
		d.Document().GetElementByID("c").RemoveChild(ci)
		d.Document().GetElementByID("c").FirstChild.RemoveAttribute("type")
	})
	tp.do(func(d *Doc) { d.Document().Body().AppendChild(ci) })
	want("ci", "/small.png")
	// and moving it back in after the source selects the source
	tp.do(func(d *Doc) { d.Document().GetElementByID("c").AppendChild(d.Document().GetElementByID("ci")) })
	want("ci", "/large.png")

	// media-conditioned source: re-selected on viewport changes
	tp.do(func(d *Doc) {
		d.Document().GetElementByID("m").InsertBefore(source(d, "srcset", "/large.png", "media", "(max-width: 500px)"), d.Document().GetElementByID("mi"))
	})
	want("mi", "/small.png") // 800px wide
	tp.SendInput(platform.ResizeEvent{W: 400, H: 600})
	tp.waitFor("narrow viewport selects the media source", func(d *Doc) bool {
		u, _ := d.ds.imgCurrentURL(d.Document().GetElementByID("mi"))
		return strings.HasSuffix(u, "/large.png")
	})
	tp.SendInput(platform.ResizeEvent{W: 800, H: 600})
	tp.waitFor("wide viewport drops the media source", func(d *Doc) bool {
		u, _ := d.ds.imgCurrentURL(d.Document().GetElementByID("mi"))
		return strings.HasSuffix(u, "/small.png")
	})
}

// A <picture> with very many children stays bounded: inserting sources
// one by one in front of a late img does not walk every sibling each time.
func TestPictureManySourcesBounded(t *testing.T) {
	for _, before := range []bool{false, true} {
		tp := newTestPage(t, false)
		tp.load("data:text/html,<picture id=p><img id=i alt=x></picture>")
		start := time.Now()
		tp.do(func(d *Doc) {
			doc := d.Document()
			p, img := doc.GetElementByID("p"), doc.GetElementByID("i")
			for i := 0; i < 3000; i++ {
				s := doc.CreateElement("source")
				s.SetAttribute("srcset", "data:image/png;base64,AAAA")
				s.SetAttribute("media", "(max-width: 1px)")
				if before {
					p.InsertBefore(s, img)
				} else {
					p.AppendChild(s)
				}
			}
		})
		t.Logf("before=%v %v", before, time.Since(start))
		tp.idle()
	}
}

// img.currentSrc (webapi through webHost.ImageCurrentURL) is the URL of
// the selected <picture> source, also for a source script inserts before
// an img that has no src (the apple.com lazy ResponsivePicture pattern).
func TestPictureCurrentSrcScript(t *testing.T) {
	small, _ := pngDataURL(t, 10, 10)
	large, _ := pngDataURL(t, 30, 20)
	tp := newWebPage(t)
	tp.load("data:text/html,<picture id=p><img id=i alt=x></picture><picture id=c><source srcset='" + large + "'><img id=ci src='" + small + "'></picture>")
	evalJS(tp, `(function(){var s=document.createElement('source');s.srcset=`+strconv.Quote(large)+`;
		document.getElementById('p').insertBefore(s,document.getElementById('i'));return 1})()`)
	tp.idle()
	want := `[true,30,true,true]`
	got := evalJS(tp, `[document.getElementById('i').currentSrc===`+strconv.Quote(large)+`,document.getElementById('i').naturalWidth,
		document.getElementById('ci').currentSrc===`+strconv.Quote(large)+`,document.getElementById('ci').src===`+strconv.Quote(small)+`]`)
	if got != want {
		t.Errorf("currentSrc/naturalWidth = %s, want %s", got, want)
	}
}
