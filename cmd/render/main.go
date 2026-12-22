// Command render is a headless HTML renderer: it lays out a local HTML file
// with package layout and writes a PNG. It runs no JavaScript and never
// touches the network; images and stylesheets are loaded from the
// document's directory tree only.
//
//	go run ./cmd/render -w 1024 -h 768 -o out.png file.html
package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/layout"
	"browser/resource"
	"browser/style"
	"browser/svg"
	"browser/xml"
)

// fileProvider loads images from local files (and data: URLs) through
// gfx.DecodeImage; everything else comes from resource.Null.
type fileProvider struct {
	resource.Null
	dir  string
	imgs map[string]image.Image
	docs map[string]*dom.Document
}

func (p *fileProvider) load(u string) ([]byte, error) {
	if strings.HasPrefix(u, "data:") {
		return decodeDataURL(u)
	}
	pu, err := url.Parse(u)
	if err != nil {
		return nil, err
	}
	if pu.Scheme != "" && pu.Scheme != "file" {
		return nil, errors.New("network access disabled")
	}
	path := pu.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(p.dir, path)
	}
	path = filepath.Clean(path)
	if rel, err := filepath.Rel(p.dir, path); err != nil || strings.HasPrefix(rel, "..") {
		return nil, errors.New("outside document directory")
	}
	st, err := os.Stat(path)
	if err != nil || st.Size() > 64<<20 {
		return nil, errors.New("unreadable")
	}
	return os.ReadFile(path)
}

func (p *fileProvider) Image(n *dom.Node, u string) (image.Image, bool) {
	if img, ok := p.imgs[u]; ok {
		return img, img != nil
	}
	p.imgs[u] = nil
	b, err := p.load(u)
	if err != nil {
		return nil, false
	}
	if gfx.SniffImage(b) == "svg" {
		return nil, false
	}
	img, _, err := gfx.DecodeImage(bytes.NewReader(b))
	if err != nil {
		return nil, false
	}
	p.imgs[u] = img
	return img, true
}

func (p *fileProvider) SVGImage(u string) (*dom.Document, bool) {
	if d, ok := p.docs[u]; ok {
		return d, d != nil
	}
	p.docs[u] = nil
	b, err := p.load(u)
	if err != nil || (gfx.SniffImage(b) != "svg" && !bytes.Contains(b[:min(len(b), 4096)], []byte("<svg"))) {
		return nil, false
	}
	doc, err := xml.ParseBytes(b, xml.Options{URL: u, ContentType: "image/svg+xml"})
	if err != nil {
		return nil, false
	}
	p.docs[u] = doc
	return doc, true
}

func decodeDataURL(u string) ([]byte, error) {
	comma := strings.IndexByte(u, ',')
	if comma < 0 {
		return nil, errors.New("bad data url")
	}
	meta, data := u[5:comma], u[comma+1:]
	if strings.HasSuffix(meta, ";base64") {
		data = strings.Map(func(r rune) rune {
			if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
				return -1
			}
			return r
		}, data)
		if b, err := base64.StdEncoding.DecodeString(data); err == nil {
			return b, nil
		}
		return base64.RawStdEncoding.DecodeString(strings.TrimRight(data, "="))
	}
	s, err := url.PathUnescape(data)
	if err != nil {
		return nil, err
	}
	return []byte(s), nil
}

// wireSVG connects package svg to the layout hooks.
func wireSVG() {
	layout.RenderSVG = svg.Render
	layout.SVGIntrinsicSize = svg.IntrinsicSize
	layout.SVGHitTest = svg.HitTest
	layout.RenderSVGDocument = svg.RenderDocument
	layout.InstallSVGHooks() // <foreignObject>
}

// loadLinkedSheets parses <link rel=stylesheet> files.
func loadLinkedSheets(doc *dom.Document, r *style.Resolver, p *fileProvider) {
	var walk func(n *dom.Node, depth int)
	walk = func(n *dom.Node, depth int) {
		if depth > 512 {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.IsHTMLElement("link") {
				rel, _ := c.GetAttribute("rel")
				if strings.Contains(strings.ToLower(rel), "stylesheet") {
					u := c.ResolveURLAttr("href")
					if b, err := p.load(u); err == nil {
						r.SetLinkedSheet(c, css.ParseStylesheet(string(b), u, css.OriginAuthor))
					}
				}
			}
			walk(c, depth+1)
		}
	}
	walk(doc.Root(), 0)
}

func main() {
	w := flag.Int("w", 1024, "viewport width in CSS px")
	h := flag.Int("h", 768, "viewport height in CSS px")
	out := flag.String("o", "out.png", "output PNG file")
	scale := flag.Float64("scale", 1, "device pixel ratio")
	full := flag.Bool("full", false, "render the full document height")
	scrollY := flag.Float64("scroll", 0, "viewport scroll offset (y)")
	timing := flag.Bool("t", false, "print timing")
	selID := flag.String("select", "", "highlight the contents of the element with this id as the selection")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: render [-w N] [-h N] [-scale S] [-full] -o out.png file.html\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	path := flag.Arg(0)
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	abs, _ := filepath.Abs(path)
	t0 := time.Now()
	doc := html.ParseString(string(data), html.ParseOptions{URL: (&url.URL{Scheme: "file", Path: abs}).String()})
	wireSVG()
	prov := &fileProvider{dir: filepath.Dir(abs), imgs: map[string]image.Image{}, docs: map[string]*dom.Document{}}
	prov.Null = resource.Null{}
	r := style.NewResolver(doc)
	vw, vh := float64(*w), float64(*h)
	dpr := *scale
	if !(dpr > 0) || dpr > 8 {
		dpr = 1
	}
	r.SetMedia(css.MediaEnv{Width: vw, Height: vh, DPR: dpr, NoScripting: true})
	loadLinkedSheets(doc, r, prov)
	t1 := time.Now()
	tree := layout.Layout(doc, r, prov, layout.Viewport{W: vw, H: vh, DPR: dpr})
	t2 := time.Now()
	ph := vh
	if *full {
		_, dh := tree.DocumentSize()
		ph = min(dh, 16000)
	}
	tree.SetScroll(nil, 0, *scrollY)
	if *selID != "" {
		if n := doc.GetElementByID(*selID); n != nil {
			tree.Selection = &layout.Selection{StartNode: n, StartOffset: 0, EndNode: n, EndOffset: n.ChildCount()}
		}
	}
	sx, sy := tree.ScrollPosition(nil)
	iw, ih := int(vw*dpr+0.5), int(ph*dpr+0.5)
	img := image.NewRGBA(image.Rect(0, 0, iw, ih))
	c := gfx.NewCanvas(img)
	c.FillRect(geom.RectXYWH(0, 0, float64(iw), float64(ih)), gfx.Solid{R: 255, G: 255, B: 255, A: 255})
	c.SetTransform(geom.Scale(dpr, dpr).Mul(geom.Translate(-sx, -sy)))
	tree.Paint(c, geom.RectXYWH(sx, sy, vw, ph))
	t3 := time.Now()
	f, err := os.Create(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := png.Encode(f, img); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	f.Close()
	if *timing {
		fmt.Fprintf(os.Stderr, "parse+style setup %v, layout %v, paint %v\n", t1.Sub(t0), t2.Sub(t1), t3.Sub(t2))
	}
}
