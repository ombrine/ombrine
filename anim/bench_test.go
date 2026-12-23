package anim

import (
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/html"
	"browser/style"
)

// Per-frame cost with many elements that declare transitions but are idle
// and a few running animations (the nytimes pattern): Update, then the
// restyle the engine does before layout (every element's style is looked
// up; only the invalidated ones are recomputed).
//
//	go test ./anim -run '^$' -bench Frame
func benchDoc(b *testing.B, idle, running int) (*dom.Document, *style.Resolver, *Timeline, []*dom.Node) {
	var sb strings.Builder
	sb.WriteString(`<style>
	.t { transition: opacity .3s, transform .3s, color .2s, background-color .2s; color: #333 }
	.t:hover { opacity: .5 }
	@keyframes spin { from { transform: rotate(0deg) } to { transform: rotate(360deg) } }
	.spin { animation: spin 1s linear infinite }
	</style><body>`)
	for i := 0; i < idle; i++ {
		sb.WriteString(`<div class=t><span>item</span></div>`)
	}
	for i := 0; i < running; i++ {
		sb.WriteString(`<div class=spin></div>`)
	}
	doc := html.ParseString(sb.String(), html.ParseOptions{})
	r := style.NewResolver(doc)
	tl := New()
	r.Override = tl.Apply
	tl.SetResolver(r)
	var all []*dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode {
			all = append(all, n)
		}
		return true
	})
	return doc, r, tl, all
}

func BenchmarkFrameIdleTransitions(b *testing.B) {
	doc, r, tl, all := benchDoc(b, 5000, 5)
	restyle := func() {
		for _, n := range all {
			r.Style(n)
		}
	}
	restyle()
	now := time.Duration(0)
	tl.Update(doc, r, now)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		now += 16 * time.Millisecond
		if tl.Update(doc, r, now) {
			r.InvalidateElements(tl.Dirty())
		}
		restyle()
	}
	b.StopTimer()
	if !tl.Running() {
		b.Fatal("animations should be running")
	}
}

// Update alone: O(running animations), independent of the idle elements.
func BenchmarkUpdateOnly(b *testing.B) {
	for _, idle := range []int{500, 5000, 50000} {
		b.Run(strings.Repeat("x", 0)+itoa(idle), func(b *testing.B) {
			doc, r, tl, all := benchDoc(b, idle, 5)
			for _, n := range all {
				r.Style(n)
			}
			now := time.Duration(0)
			tl.Update(doc, r, now)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				now += 16 * time.Millisecond
				tl.Update(doc, r, now)
			}
		})
	}
}

func itoa(i int) string {
	s := ""
	for i > 0 || s == "" {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}

// Per-frame cost of running animations that interpolate typed values
// (transform lists, colors, shadows, filters, mixed-unit lengths): the
// interpolation hot path.
//
//	go test ./anim -run '^$' -bench Interp
func BenchmarkFrameInterpolation(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<style>
	@keyframes k {
	  from { transform: translateX(0px) rotate(0deg) scale(1); color: rgb(0, 0, 0); box-shadow: 0 0 2px red; filter: blur(0px); left: 10px }
	  to { transform: translateX(100px) rotate(90deg) scale(2); color: oklch(0.7 0.1 200); box-shadow: 4px 4px 8px blue; filter: blur(4px) brightness(2); left: 20% }
	}
	@keyframes m { from { transform: rotate(10deg) translate(5px) } to { transform: scale(2) skewX(10deg) } }
	.a { position: relative; animation: k 1s linear infinite }
	.b { animation: m 1s linear infinite }
	</style><body>`)
	for i := 0; i < 300; i++ {
		sb.WriteString(`<div class=a></div><div class=b></div>`)
	}
	doc := html.ParseString(sb.String(), html.ParseOptions{})
	r := style.NewResolver(doc)
	tl := New()
	r.Override = tl.Apply
	tl.SetResolver(r)
	var all []*dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode {
			all = append(all, n)
		}
		return true
	})
	restyle := func() {
		for _, n := range all {
			r.Style(n)
		}
	}
	restyle()
	now := time.Duration(0)
	tl.Update(doc, r, now)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		now += 16 * time.Millisecond
		if tl.Update(doc, r, now) {
			r.InvalidateElements(tl.Dirty())
		}
		restyle()
	}
}

// Style changes on elements with `transition: all` (every animatable
// longhand is compared, changed ones checked for interpolability).
func BenchmarkTransitionAllStart(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<style>.t { transition: all 1s; width: 10px; color: red } .t.on { width: 20px; color: blue }</style><body>`)
	for i := 0; i < 1000; i++ {
		sb.WriteString(`<div class=t></div>`)
	}
	doc := html.ParseString(sb.String(), html.ParseOptions{})
	r := style.NewResolver(doc)
	tl := New()
	r.Override = tl.Apply
	tl.SetResolver(r)
	var all []*dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode && n.GetAttr("class") == "t" {
			all = append(all, n)
		}
		return true
	})
	for _, n := range all {
		r.Style(n)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cls := "t on"
		if i%2 == 1 {
			cls = "t"
		}
		for _, n := range all {
			n.SetAttribute("class", cls)
		}
		r.InvalidateStyles()
		for _, n := range all {
			r.Style(n)
		}
		tl.Update(doc, r, time.Duration(i+1)*time.Millisecond)
	}
}
