package engine

import (
	"context"
	"image"
	"math"
	"testing"
	"time"

	"browser/canvas"
	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/layout"
	"browser/resource"
	"browser/style"
)

// Whole-pipeline benchmarks on the generated stress page (~5k elements).
// Each stage is timed separately:
//
//	go test ./engine -run '^$' -bench Pipeline -benchtime 5x
//
// Parse: html.Parse. Style: computing every element style (plus ::before,
// ::after and ::marker) with a cold cache. Layout: layout.Layout with a
// warm style cache. Relayout: cold style cache plus layout (the cost of a
// relayout after a DOM mutation). PaintViewport/PaintFull: Tree.Paint of the first
// 1280x800 viewport / the whole document at DPR 1.

const benchCards = 100

// benchProvider is resource.Null plus static <canvas> bitmaps.
type benchProvider struct {
	resource.Null
	bmp *image.RGBA
}

func (p benchProvider) Canvas(n *dom.Node) *image.RGBA { return p.bmp }

func newBenchProvider() benchProvider {
	c := canvas.NewContext2D(240, 40, sharedFonts(), canvas.Options{Alpha: true})
	c.SetFillStyleString("#cde")
	c.FillRect(0, 0, 240, 40)
	c.SetFillStyleString("#357")
	c.BeginPath()
	_ = c.Arc(20, 20, 15, 0, 2*math.Pi, false)
	c.Fill(canvas.NonZero)
	c.FillText("canvas", 45, 25)
	return benchProvider{Null: resource.Null{DB: sharedFonts()}, bmp: c.Bitmap()}
}

var benchVP = layout.Viewport{W: 1280, H: 800, DPR: 1}

func benchParse(src string) *dom.Document {
	return html.ParseString(src, html.ParseOptions{URL: "http://bench.test/"})
}

func benchResolver(doc *dom.Document) *style.Resolver {
	r := style.NewResolver(doc)
	r.SetMedia(css.MediaEnv{Width: benchVP.W, Height: benchVP.H, DPR: 1})
	return r
}

// resolveAll computes the style of every element (and its common pseudo
// elements); it returns the number of elements.
func resolveAll(doc *dom.Document, r *style.Resolver) int {
	n := 0
	doc.Walk(func(x *dom.Node) bool {
		if x.Type == dom.ElementNode {
			n++
			r.Style(x)
			r.PseudoStyle(x, css.PseudoBefore)
			r.PseudoStyle(x, css.PseudoAfter)
			if x.LocalName == "li" {
				r.PseudoStyle(x, css.PseudoMarker)
			}
		}
		return true
	})
	return n
}

func TestStressPageSize(t *testing.T) {
	src := stressPage(benchCards)
	doc := benchParse(src)
	r := benchResolver(doc)
	n := resolveAll(doc, r)
	if n < 4500 || n > 7000 {
		t.Fatalf("stress page has %d elements, want ~5k", n)
	}
	tree := layout.Layout(doc, r, newBenchProvider(), benchVP)
	if _, h := tree.DocumentSize(); h < 2000 {
		t.Fatalf("document height %v", h)
	}
	t.Logf("%d bytes, %d elements", len(src), n)
}

// measured runs fn b.N times after setup, reporting cpu-ns/op.
func measured(b *testing.B, fn func()) {
	b.ResetTimer()
	c0 := cpuTime()
	for i := 0; i < b.N; i++ {
		fn()
	}
	b.StopTimer()
	b.ReportMetric(float64(cpuTime()-c0)/float64(b.N), "cpu-ns/op")
}

func BenchmarkPipeline(b *testing.B) {
	src := stressPage(benchCards)
	prov := newBenchProvider()
	b.Run("Parse", func(b *testing.B) {
		b.SetBytes(int64(len(src)))
		measured(b, func() { benchParse(src) })
	})
	b.Run("Style", func(b *testing.B) {
		doc := benchParse(src)
		r := benchResolver(doc)
		resolveAll(doc, r) // sheets parsed and indexed once
		measured(b, func() {
			r.InvalidateStyles()
			resolveAll(doc, r)
		})
	})
	b.Run("Layout", func(b *testing.B) {
		doc := benchParse(src)
		r := benchResolver(doc)
		resolveAll(doc, r)
		layout.Layout(doc, r, prov, benchVP)
		measured(b, func() { layout.Layout(doc, r, prov, benchVP) })
	})
	b.Run("Relayout", func(b *testing.B) {
		// what a DOM mutation costs: cold style cache + layout
		doc := benchParse(src)
		r := benchResolver(doc)
		layout.Layout(doc, r, prov, benchVP)
		measured(b, func() {
			r.InvalidateStyles()
			layout.Layout(doc, r, prov, benchVP)
		})
	})
	doc := benchParse(src)
	r := benchResolver(doc)
	tree := layout.Layout(doc, r, prov, benchVP)
	b.Run("PaintViewport", func(b *testing.B) {
		img := image.NewRGBA(image.Rect(0, 0, 1280, 800))
		measured(b, func() {
			fillWhite(img)
			tree.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 1280, 800))
		})
	})
	b.Run("PaintFull", func(b *testing.B) {
		_, h := tree.DocumentSize()
		img := image.NewRGBA(image.Rect(0, 0, 1280, int(math.Ceil(math.Min(h, 16384)))))
		measured(b, func() {
			fillWhite(img)
			tree.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 1280, float64(img.Rect.Dy())))
		})
	})
}

// BenchmarkPipelineEngine loads the stress page in a Page (real script
// window, fetch, parse, scripts, style, layout, first paint) end to end.
func BenchmarkPipelineEngine(b *testing.B) {
	src := stressPage(benchCards)
	u := "data:text/html;charset=utf-8," + percentEncode(src)
	for i := 0; i < b.N; i++ {
		p := NewPage(Config{Width: 1280, Height: 800, ScriptingEnabled: true, OnFrame: func(*image.RGBA, image.Rectangle) {}})
		p.Navigate(u)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		if _, err := p.Screenshot(ctx); err != nil {
			b.Fatal(err)
		}
		cancel()
		p.Close()
	}
}

func percentEncode(s string) string {
	const hex = "0123456789ABCDEF"
	out := make([]byte, 0, len(s)*3/2)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' {
			out = append(out, c)
		} else {
			out = append(out, '%', hex[c>>4], hex[c&15])
		}
	}
	return string(out)
}
