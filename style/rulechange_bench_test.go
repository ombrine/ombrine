package style

import (
	"fmt"
	"strings"
	"testing"

	"browser/css"
	"browser/html"
)

// BenchmarkInsertRule: a CSS-in-JS style rule insertion into a styled
// document of ~5k elements followed by a style pass over the document (a
// render), through rule-level invalidation (incremental) and through the
// former full invalidation (full).
func BenchmarkInsertRule(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><style>`)
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&sb, ".r%d .x%d { color: rgb(%d,0,0) } ", i, i%40, i%256)
	}
	sb.WriteString(`p { margin: 1px } .t span { padding: 2px }</style><body>`)
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&sb, `<div class="r%d t"><p class=x%d>a<span>b</span><em>c</em></p><span>d</span></div>`, i%500, i%40)
	}
	src := sb.String()
	for _, mode := range []string{"incremental", "full"} {
		b.Run(mode, func(b *testing.B) {
			doc := html.ParseString(src, html.ParseOptions{})
			r := newFullyTracked(doc)
			doc.Body().SetAttribute("data-t", "")
			styleAll(doc, r)
			sheet := r.Sheets()[0]
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				nr, _ := css.ParseRule(fmt.Sprintf(".css-%d { color: rgb(1,2,3); margin: %dpx }", i, i%7), sheet)
				sheet.Rules = append(sheet.Rules, nr)
				if mode == "full" || !r.NoteRulesChanged(sheet, []css.Rule{nr}) {
					doc.BumpVersion()
					r.Invalidate()
				}
				styleAll(doc, r)
			}
		})
	}
}
