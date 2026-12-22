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
