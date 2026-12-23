package svg

import (
	"bytes"
	"fmt"
	"image"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/style"
)

const styleCacheDoc = `<!DOCTYPE html>
<style id=st>.a rect { fill: rgb(0,0,255) }</style>
<style>@media (max-width: 500px) { .m { stroke: rgb(0,255,0); stroke-width: 3 } }
.h svg { color: rgb(200,100,0) } .b rect:nth-child(2n) { mask: none }</style>
<body><div id=host style="color: rgb(10,200,30); --c: rgb(250,0,250)">
<svg id=s width=120 height=60>
 <defs><mask id=m><rect width=120 height=30 fill=white /></mask></defs>
 <g id=g fill=currentColor>
  <rect class=m x=2 y=2 width=20 height=20 />
  <rect x=26 y=2 width=20 height=20 fill="red" style="fill: var(--c)" />
  <rect x=50 y=2 width=20 height=40 mask="url(#m)" />
  <circle cx=85 cy=12 r=10 stroke=currentColor fill=none stroke-width=4 />
  <use href="#u" x=0 y=30 />
 </g>
 <rect id=u x=2 y=30 width=40 height=20 fill=rgb(90,90,90) class=m />
</svg></div>`

// TestSVGStyleCacheDifferential mutates a document at random (attributes,
// classes, style attributes, sheet text, host color and custom properties,
// media, inserted and removed elements) and checks after each step that
// renders using the cross-render style cache are pixel-identical to
// renders computing every style afresh.
func TestSVGStyleCacheDifferential(t *testing.T) {
	seed := int64(1)
	if s := os.Getenv("SVG_STYLECACHE_SEED"); s != "" {
		seed, _ = strconv.ParseInt(s, 10, 64)
	}
	for _, incr := range []bool{false, true} {
		t.Run(fmt.Sprint("incremental=", incr), func(t *testing.T) { styleCacheSteps(t, seed, incr) })
	}
}

func styleCacheSteps(t *testing.T, seed int64, incr bool) {
	steps := 300
	rng := rand.New(rand.NewSource(seed))
	doc, err := html.Parse(strings.NewReader(styleCacheDoc), html.ParseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rs := style.NewResolver(doc)
	if incr {
		// as the engine does: records keep unaffected styles cached
		doc.AddObserver(rs.NoteMutation)
	}
	rs.SetMedia(css.MediaEnv{Width: 1024, Height: 768, DPR: 1})
	root := doc.GetElementByID("s")
	host := doc.GetElementByID("host")
	g := doc.GetElementByID("g")
	vp := geom.RectXYWH(0, 0, 120, 60)
	draw := func(shared bool) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 120, 60))
		c := gfx.NewCanvas(img)
		if shared {
			Render(c, root, rs, nil, vp)
		} else {
			rd := newRenderer(root, rs, nil)
			rd.renderRoot(c, root, c.Transform(), vp)
		}
		return img
	}
	color := func() string {
		return fmt.Sprintf("rgb(%d,%d,%d)", rng.Intn(256), rng.Intn(256), rng.Intn(256))
	}
	shapes := func() []*dom.Node {
		var out []*dom.Node
		for c := g.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == dom.ElementNode {
				out = append(out, c)
			}
		}
		return out
	}
	pick := func() *dom.Node {
		s := shapes()
		if len(s) == 0 {
			return g
		}
		return s[rng.Intn(len(s))]
	}
	sheets := []string{
		".a rect { fill: rgb(0,0,255) }",
		".a rect { fill: currentColor } .b circle { stroke: var(--c) }",
		"rect { fill-opacity: .5 } .a .m { fill: rgb(1,2,3) }",
		"",
		".b rect { mask: none } #g { color: rgb(0,90,200) }",
	}
	var log []string
	for step := range steps {
		var what string
		switch rng.Intn(10) {
		case 0:
			what = "host style"
			host.SetAttribute("style", "color: "+color()+"; --c: "+color())
		case 1:
			cls := []string{"", "a", "b", "a b"}[rng.Intn(4)]
			what = "g class " + cls
			g.SetAttribute("class", cls)
		case 2:
			n := pick()
			v := []string{"red", "blue", "currentColor", "none", color(), ""}[rng.Intn(6)]
			what = "fill " + n.LocalName + " " + v
			if v == "" {
				n.RemoveAttribute("fill")
			} else {
				n.SetAttribute("fill", v)
			}
		case 3:
			n := pick()
			v := []string{"", "fill: var(--c)", "stroke: " + color() + "; stroke-width: 2", "color: " + color(), "opacity: .4"}[rng.Intn(5)]
			what = "style " + n.LocalName + " " + v
			n.SetAttribute("style", v)
		case 4:
			v := sheets[rng.Intn(len(sheets))]
			what = "sheet " + v
			doc.GetElementByID("st").SetTextContent(v)
		case 5:
			n := pick()
			what = "mask " + n.LocalName
			if _, ok := n.GetAttribute("mask"); ok {
				n.RemoveAttribute("mask")
			} else {
				n.SetAttribute("mask", "url(#m)")
			}
		case 6:
			what = "host class"
			if _, ok := host.GetAttribute("class"); ok {
				host.RemoveAttribute("class")
			} else {
				host.SetAttribute("class", "h")
			}
		case 7:
			s := shapes()
			if len(s) > 2 && rng.Intn(2) == 0 {
				what = "remove"
				g.RemoveChild(s[rng.Intn(len(s))])
			} else {
				what = "append"
				r, _ := doc.CreateElementNS(dom.NamespaceSVG, "rect")
				r.SetAttribute("x", strconv.Itoa(rng.Intn(100)))
				r.SetAttribute("y", strconv.Itoa(rng.Intn(40)))
				r.SetAttribute("width", "15")
				r.SetAttribute("height", "15")
				if rng.Intn(2) == 0 {
					r.SetAttribute("class", "m")
				}
				g.AppendChild(r)
			}
		case 8:
			w := []float64{400, 1024}[rng.Intn(2)]
			what = fmt.Sprint("media ", w)
			rs.SetMedia(css.MediaEnv{Width: w, Height: 768, DPR: 1})
		case 9:
			what = "no change"
		}
		log = append(log, what)
		for round := range 2 {
			want, got := draw(false), draw(true)
			if !bytes.Equal(want.Pix, got.Pix) {
				i := 0
				for want.Pix[i] == got.Pix[i] {
					i++
				}
				if len(log) > 12 {
					log = log[len(log)-12:]
				}
				t.Fatalf("seed %d step %d round %d: pixel (%d,%d) channel %d: %d (fresh) vs %d (cached); last steps %q",
					seed, step, round, (i%want.Stride)/4, i/want.Stride, i%4, want.Pix[i], got.Pix[i], log)
			}
		}
	}
	ss := sharedStylesFor(rs)
	t.Logf("reused %d (unchanged generations) + %d (resolver style unchanged), computed %d", ss.hits, ss.rsHits, ss.misses)
	if ss.hits == 0 || incr && ss.rsHits == 0 {
		t.Error("cache never used")
	}
}

// TestSVGStyleCacheReuse checks that an unchanged document reuses the
// styles of the previous render and that a change to an inherited value
// on the host page does not.
func TestSVGStyleCacheReuse(t *testing.T) {
	doc, err := html.Parse(strings.NewReader(styleCacheDoc), html.ParseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rs := style.NewResolver(doc)
	doc.AddObserver(rs.NoteMutation)
	root := doc.GetElementByID("s")
	circle := doc.GetElementsByTagName("circle")[0]
	styleOf := func(n *dom.Node) *css.ComputedStyle {
		rd := newRenderer(root, rs, nil)
		rd.st.share()
		return rd.st.styleOf(n)
	}
	a := styleOf(circle)
	if b := styleOf(circle); b != a {
		t.Fatal("unchanged document: style recomputed")
	}
	// an unrelated change elsewhere in the document
	doc.Body().AppendChild(doc.CreateElement("p"))
	if b := styleOf(circle); b != a {
		t.Fatal("unrelated change: style recomputed")
	}
	doc.GetElementByID("host").SetAttribute("style", "color: rgb(1,2,3)")
	b := styleOf(circle)
	if b == a {
		t.Fatal("host color changed: stale style")
	}
	if b.Color != (css.Color{R: 1, G: 2, B: 3, A: 255}) {
		t.Fatalf("color %v", b.Color)
	}
}
