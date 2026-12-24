package style

import (
	"fmt"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
)

// The shared initial style (whose groups every style keeping initial
// values points at) is never written: through restyles, forced dark and
// forced colors, and an animation-style override writing
// CloneSharedRare copies of resolver styles through the css setters.
func TestInitialStyleNeverWritten(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><style>
		.a { margin: 3px; padding: 1em; border: 2px solid; background: currentcolor }
		.b { width: 10px; inset: 1px; display: flex; gap: 4px; flex: 1 }
		.c { content: 'x'; counter-increment: n; transition: color 1s; outline: 1px dotted }
		.d { margin: 0; padding: 0; border: 0 none; background: none; width: auto }
		.e { all: inherit } .f { all: initial } .g { all: unset }
		.a > :nth-child(2n) { color: red; font-size: 2em; transform: rotate(3deg) }
		.c::before { content: 'b'; margin: 2px; background: blue }
		td { border: 1px solid #888; padding: 2px }
	</style><body><table>`)
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&sb, `<tr class="%c"><td class="a">x<td class="b"><i class="c">y</i><td class="%c">z</tr>`, 'a'+rune(i%7), 'a'+rune((i+3)%7))
	}
	sb.WriteString(`</table><ul class="a">`)
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&sb, `<li class="%c"><a href="#">l</a></li>`, 'a'+rune(i%7))
	}
	sb.WriteString(`</ul></body>`)
	doc := html.ParseString(sb.String(), html.ParseOptions{})
	r := NewResolver(doc)
	other := css.InitialStyle()
	other.Width, other.MarginLeft, other.BackgroundColor, other.ZIndex = css.Px(5), css.Px(6), css.Color{R: 9, A: 255}, css.ZIndex{Value: 2}
	other.FlexGrow, other.BorderTopWidth, other.Color = 2, 3, css.Color{G: 9, A: 255}
	r.Override = func(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
		out := cs.CloneSharedRare()
		for _, p := range []string{"width", "margin-left", "background-color", "z-index", "flex-grow", "border-top-width", "color", "padding-top", "outline-width"} {
			css.InterpolateProperty(p, cs, other, out, 0.5)
		}
		css.CopyProperty("height", other, out)
		return out
	}
	styleAll(doc, r)
	for _, mode := range []int{0, 1, 2} {
		r.ForcedDark, r.ForcedColors = mode == 1, mode == 2
		doc.Walk(func(n *dom.Node) bool {
			if n.Type == dom.ElementNode && n.IsHTMLElement("td") {
				n.SetAttribute("class", "c d")
			}
			return true
		})
		styleAll(doc, r)
	}
	if err := css.CheckInitialStyle(); err != nil {
		t.Fatal(err)
	}
}
