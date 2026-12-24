package layout

import (
	"strconv"
	"testing"
)

// A word exactly as wide as its fixed-width container stays whole under
// word-break:break-word / overflow-wrap:anywhere (flex item or block,
// negative letter-spacing, fractional font sizes), and is broken once
// the container is narrower (Android dogfood: medium.com's hero, "Human"
// at 80px with letter-spacing:-0.055em is 252.97px in a 253px flex span
// with word-break:break-word; the break seen there was the fallback serif
// before the web font arrived, which Chromium breaks the same way).
func TestBreakWordExactFitStaysWhole(t *testing.T) {
	words := []string{"Human", "Wordsmith", "Typography", "stories"}
	fonts := []string{"80px serif", "37.3px serif", "31.7px sans-serif", "47.5px serif"}
	spacings := []string{"-0.055em", "-0.05em", "0.3px", "normal"}
	breaks := []string{"word-break:break-word", "overflow-wrap:anywhere"}
	displays := []string{"flex", "block"}
	for _, w := range words {
		for i, f := range fonts {
			ls := spacings[i]
			font := "font:" + f + ";line-height:1;letter-spacing:" + ls
			p := layoutHTML(t, reset+`<div><span id=m style="display:inline-block;white-space:nowrap;`+font+`">`+w+`</span></div>`, 800, 600)
			width := p.tr.BoxOf(p.doc.GetElementByID("m")).W
			for _, br := range breaks {
				for _, d := range displays {
					for _, delta := range []float64{0, -1} {
						cw := strconv.FormatFloat(width+delta, 'f', -1, 64)
						src := reset + `<div style="display:` + d + `;width:` + cw + `px;` + br + `"><h2 id=h style="margin:0;font-weight:400;` + font + `">` + w + `</h2></div>`
						q := layoutHTML(t, src, 800, 600)
						n := len(q.tr.BoxOf(q.doc.GetElementByID("h")).lines)
						if delta == 0 && n != 1 {
							t.Errorf("%q %s ls=%s %s display:%s width %spx (its own width): %d lines, want 1", w, f, ls, br, d, cw, n)
						}
						if delta < 0 && n < 2 {
							t.Errorf("%q %s ls=%s %s display:%s width %spx (1px narrower): %d lines, want >= 2", w, f, ls, br, d, cw, n)
						}
					}
				}
			}
		}
	}
}
