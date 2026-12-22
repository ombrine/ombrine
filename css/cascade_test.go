package css

import (
	"strings"
	"testing"
)

func gp(t *testing.T, css string, root *tElem, id, prop string) string {
	t.Helper()
	return styleOf(t, css, root, id).GetPropertyValue(prop)
}

func simpleTree() *tElem {
	return E("html", "id=html",
		E("body", "id=body",
			E("div", "id=outer class=c1",
				E("p", "id=p class=c2.c3",
					E("span", "id=span"),
				),
			),
		),
	)
}

func TestCascadeOrder(t *testing.T) {
	tests := []struct {
		css, id, prop, want string
	}{
		{"p { color: red } p { color: blue }", "p", "color", "rgb(0, 0, 255)"},
		{"#p { color: red } p { color: blue }", "p", "color", "rgb(255, 0, 0)"},
		{".c2 { color: red } p { color: blue }", "p", "color", "rgb(255, 0, 0)"},
		{".c2.c3 { color: red } .c3.c2 { color: blue }", "p", "color", "rgb(0, 0, 255)"},
		{"p { color: red !important } #p { color: blue }", "p", "color", "rgb(255, 0, 0)"},
		{"p { color: red !important } #p { color: blue !important }", "p", "color", "rgb(0, 0, 255)"},
		{":where(#p) { color: red } p { color: blue }", "p", "color", "rgb(0, 0, 255)"},
		{":is(#p, a) { color: red } p.c2.c3 { color: blue }", "p", "color", "rgb(255, 0, 0)"},
		// inheritance
		{"#outer { color: red }", "span", "color", "rgb(255, 0, 0)"},
		{"#outer { border: 1px solid red }", "span", "border-top-width", "0px"},
		{"#outer { color: red } span { color: inherit }", "span", "color", "rgb(255, 0, 0)"},
		{"#outer { width: 10px } #p { width: inherit }", "p", "width", "10px"},
		{"#outer { color: red } #p { color: initial }", "p", "color", "rgb(0, 0, 0)"},
		{"#outer { color: red } #p { color: unset }", "p", "color", "rgb(255, 0, 0)"},
		{"#p { width: 5px } #p { width: unset }", "p", "width", "auto"},
		{"#p { all: unset }", "p", "display", "inline"},
		{"#outer { color: red } #p { all: initial }", "p", "color", "rgb(0, 0, 0)"},
		// revert: back to UA
		{"#p { display: inline } #p { display: revert }", "p", "display", "block"},
		{"p { margin: 0 } #p { margin-top: revert }", "p", "margin-top", "16px"},
		{"#p { color: red; color: revert }", "p", "color", "rgb(0, 0, 0)"},
		// revert-layer
		{"@layer a { #p { color: red } } @layer b { #p { color: revert-layer } }", "p", "color", "rgb(255, 0, 0)"},
		{"@layer a { #p { color: red } } #p { color: blue; color: revert-layer }", "p", "color", "rgb(255, 0, 0)"},
		// layers
		{"@layer a, b; @layer b { p { color: blue } } @layer a { #p { color: red } }", "p", "color", "rgb(0, 0, 255)"},
		{"@layer a { #p { color: red } } p { color: blue }", "p", "color", "rgb(0, 0, 255)"},
		{"@layer a { #p { color: red !important } } p { color: blue !important }", "p", "color", "rgb(255, 0, 0)"},
		{"@layer a, b; @layer a { p { color: red !important } } @layer b { p { color: blue !important } }", "p", "color", "rgb(255, 0, 0)"},
		{"@layer a { @layer x { p { color: red } } p { color: blue } }", "p", "color", "rgb(0, 0, 255)"},
		{"@layer a.x { p { color: red } } @layer a { p { color: blue } }", "p", "color", "rgb(0, 0, 255)"},
		{"@layer { p { color: red } } @layer { p { color: blue } }", "p", "color", "rgb(0, 0, 255)"},
		// inline style
		{"#p { color: red }", "span", "color", "rgb(255, 0, 0)"},
	}
	for _, tt := range tests {
		got := gp(t, tt.css, simpleTree(), tt.id, tt.prop)
		if got != tt.want {
			t.Errorf("%s\n  #%s %s = %q want %q", tt.css, tt.id, tt.prop, got, tt.want)
		}
	}
}

func TestInlineStyle(t *testing.T) {
	root := E("div", "id=a style=color:red;width:10px", E("p", "id=b"))
	css := "#a { color: blue !important; width: 99px } div { background-color: green }"
	cs := styleOf(t, css, root, "a")
	if cs.Color.B != 255 {
		t.Errorf("!important author beats normal inline: %v", cs.Color)
	}
	if cs.Width != Px(10) {
		t.Errorf("inline beats id: %v", cs.Width)
	}
	root2 := E("div", "id=a style=color:red_!important")
	cs = styleOf(t, "#a { color: blue !important }", root2, "a")
	if cs.Color.R != 255 {
		t.Errorf("important inline beats important author: %v", cs.Color)
	}
}

func TestUserOrigin(t *testing.T) {
	el := E("p", "")
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetUserSheets([]*Stylesheet{ParseStylesheet("p { color: red; background-color: lime !important }", "", OriginUser)})
	eng.SetSheets([]*Stylesheet{ParseStylesheet("p { color: blue; background-color: yellow !important }", "", OriginAuthor)})
	cs := eng.Compute(el, nil, nil, PseudoNone)
	if cs.Color.B != 255 {
		t.Errorf("author normal beats user normal")
	}
	if cs.BackgroundColor.G != 255 || cs.BackgroundColor.R != 0 {
		t.Errorf("user important beats author important: %v", cs.BackgroundColor)
	}
}

func TestUAImportantWins(t *testing.T) {
	el := E("input", "type=hidden")
	cs := styleOf(t, "input { display: block !important }", E("html", "", el), "")
	_ = cs
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet("input { display: block !important }", "", OriginAuthor)})
	cs = eng.Compute(el, nil, eng.Compute(el.parent, nil, nil, PseudoNone), PseudoNone)
	if !cs.Display.IsNone() {
		t.Errorf("UA !important beats author !important: %v", cs.Display)
	}
}

func TestUADefaults(t *testing.T) {
	root := E("html", "id=html",
		E("head", "id=head", E("title", "id=title"), E("style", "id=style")),
		E("body", "id=body",
			E("h1", "id=h1"), E("h2", "id=h2"), E("p", "id=p"), E("ul", "id=ul", E("li", "id=li", E("ul", "id=ul2"))),
			E("ol", "id=ol"), E("pre", "id=pre", E("code", "id=code")), E("table", "id=table", E("tbody", "id=tbody", E("tr", "id=tr", E("td", "id=td")))),
			E("a", "id=a"), E("b", "id=b"), E("strong", "id=strong"), E("em", "id=em"), E("blockquote", "id=bq"),
			E("div", "id=hidden hidden"), E("hr", "id=hr"), E("small", "id=small"), E("input", "id=input"),
			E("button", "id=button"), E("textarea", "id=ta"), E("select", "id=select"), E("img", "id=img"),
			E("dialog", "id=dialog"), E("details", "id=details", E("summary", "id=summary")), E("center", "id=center"),
			E("sup", "id=sup"), E("th", "id=th"), E("figure", "id=figure"), E("dd", "id=dd"),
		),
	)
	tests := []struct{ id, prop, want string }{
		{"html", "display", "block"},
		{"head", "display", "none"},
		{"title", "display", "none"},
		{"body", "margin", "8px"},
		{"body", "display", "block"},
		{"h1", "font-size", "32px"},
		{"h1", "margin-top", "21.44px"},
		{"h1", "font-weight", "700"},
		{"h2", "font-size", "24px"},
		{"p", "margin", "16px 0px"},
		{"ul", "padding-left", "40px"},
		{"ul", "list-style-type", "disc"},
		{"ul2", "list-style-type", "circle"},
		{"ul2", "margin-top", "0px"},
		{"li", "display", "list-item"},
		{"ol", "list-style-type", "decimal"},
		{"pre", "font-family", "monospace"},
		{"pre", "font-size", "13px"},
		{"pre", "white-space", "pre"},
		{"code", "font-size", "13px"},
		{"table", "display", "table"},
		{"table", "border-spacing", "2px"},
		{"tbody", "display", "table-row-group"},
		{"tr", "display", "table-row"},
		{"td", "display", "table-cell"},
		{"td", "padding", "1px"},
		{"th", "font-weight", "700"},
		{"a", "color", "rgb(0, 0, 0)"}, // not a link without StateLink
		{"b", "font-weight", "700"},
		{"strong", "font-weight", "700"},
		{"em", "font-style", "italic"},
		{"bq", "margin", "16px 40px"},
		{"hidden", "display", "none"},
		{"hr", "border-top-style", "inset"},
		{"hr", "border-top-width", "1px"},
		{"hr", "color", "rgb(128, 128, 128)"},
		{"small", "font-size", "13.333333px"},
		{"input", "display", "inline-block"},
		{"input", "font-size", "13.333333px"},
		{"button", "display", "inline-block"},
		{"ta", "font-family", "monospace"},
		{"img", "display", "inline"},
		{"dialog", "display", "none"},
		{"summary", "display", "list-item"},
		{"center", "text-align", "-webkit-center"},
		{"sup", "vertical-align", "super"},
		{"figure", "margin", "16px 40px"},
		{"dd", "margin-left", "40px"},
	}
	eng := NewEngine(DefaultUAStylesheet())
	for _, tt := range tests {
		el := root.find(tt.id)
		cs := computeChain(eng, el)
		if got := cs.GetPropertyValue(tt.prop); got != tt.want {
			t.Errorf("UA #%s %s = %q want %q", tt.id, tt.prop, got, tt.want)
		}
	}
	a := root.find("a")
	a.states[StateLink] = true
	if got := computeChain(eng, a).GetPropertyValue("color"); got != "rgb(0, 0, 238)" {
		t.Errorf("link color = %s", got)
	}
	if got := computeChain(eng, a).GetPropertyValue("text-decoration-line"); got != "underline" {
		t.Errorf("link underline = %s", got)
	}
}

func TestSVGDefaults(t *testing.T) {
	svg := SVG("svg", "", SVG("defs", "id=defs", SVG("linearGradient", "id=lg")), SVG("rect", "id=rect"), SVG("title", "id=svgtitle"))
	root := E("html", "", E("body", "", svg))
	eng := NewEngine(DefaultUAStylesheet())
	if !computeChain(eng, root.find("defs")).Display.IsNone() {
		t.Errorf("defs should be display:none")
	}
	rect := computeChain(eng, root.find("rect"))
	if rect.Display.IsNone() || rect.TransformOrigin.X != Px(0) {
		t.Errorf("rect: display %v origin %v", rect.Display, rect.TransformOrigin)
	}
	if rect.Fill.Kind != PaintColor || rect.Fill.Color != Black {
		t.Errorf("fill default: %+v", rect.Fill)
	}
	if !computeChain(eng, root.find("svgtitle")).Display.IsNone() {
		t.Errorf("svg title hidden")
	}
}

func TestComputedValues(t *testing.T) {
	tree := func() *tElem {
		return E("html", "id=html", E("body", "id=body", E("div", "id=d", E("span", "id=s", E("i", "id=i")))))
	}
	tests := []struct {
		css, id, prop, want string
	}{
		{"#d { font-size: 20px } #s { font-size: 2em }", "s", "font-size", "40px"},
		{"#d { font-size: 20px } #s { width: 2em }", "s", "width", "40px"},
		{"html { font-size: 10px } #s { width: 3rem }", "s", "width", "30px"},
		{"#d { font-size: 50% }", "d", "font-size", "8px"},
		{"#d { font-size: larger }", "d", "font-size", "19.2px"},
		{"#d { font-size: smaller }", "d", "font-size", "13.333333px"},
		{"#d { font-size: x-large }", "d", "font-size", "24px"},
		{"#d { font-size: xxx-large }", "d", "font-size", "48px"},
		{"#d { font-size: calc(10px + 1em) }", "d", "font-size", "26px"},
		{"#d { font-family: monospace }", "d", "font-size", "13px"},
		{"#d { font-family: monospace, serif }", "d", "font-size", "16px"},
		{"#d { font-family: monospace } #s { font-size: 2em }", "s", "font-size", "26px"},
		{"#d { font-family: monospace; font-size: 20px }", "s", "font-size", "20px"},
		{"#d { font: 12px/1.5 Arial }", "s", "line-height", "18px"},
		{"#d { font: 12px/1.5 Arial }", "d", "font-family", "Arial"},
		{"#d { line-height: 2em; font-size: 10px } #s { font-size: 20px }", "s", "line-height", "20px"},
		{"#d { line-height: 150% ; font-size: 10px }", "d", "line-height", "15px"},
		{"#d { font-weight: bolder }", "d", "font-weight", "700"},
		{"#d { font-weight: 300 } #s { font-weight: bolder }", "s", "font-weight", "400"},
		{"#d { font-weight: 900 } #s { font-weight: lighter }", "s", "font-weight", "700"},
		{"#d { color: red; border: 1px solid }", "d", "border-top-color", "rgb(255, 0, 0)"},
		{"#d { color: red; border: 1px solid currentColor } #s { color: blue }", "d", "border-top-color", "rgb(255, 0, 0)"},
		{"#d { color: red; text-decoration-color: currentcolor }", "d", "text-decoration-color", "rgb(255, 0, 0)"},
		{"#d { color: red; box-shadow: 1px 1px }", "d", "box-shadow", "rgb(255, 0, 0) 1px 1px 0px 0px"},
		{"#d { border-width: 5px }", "d", "border-top-width", "0px"},
		{"#d { border-width: thin; border-style: solid }", "d", "border-top-width", "1px"},
		{"#d { border-width: 0.5px; border-style: solid }", "d", "border-top-width", "1px"},
		{"#d { border-width: 2.5px; border-style: solid }", "d", "border-top-width", "2px"},
		{"#d { outline: 3px solid }", "d", "outline-width", "3px"},
		{"#d { outline-width: 3px }", "d", "outline-width", "3px"}, // not zeroed by style none (Chromium),
		{"#s { float: left }", "s", "display", "block"},
		{"#s { position: absolute }", "s", "display", "block"},
		{"#s { position: absolute; float: left }", "s", "float", "none"},
		{"#s { display: inline-flex; position: fixed }", "s", "display", "flex"},
		{"#d { display: flex }", "s", "display", "block"},
		{"#d { display: grid } #s { display: inline-table }", "s", "display", "table"},
		{"#d { display: contents }", "s", "display", "inline"},
		{"html { display: inline }", "html", "display", "block"},
		{"#d { display: inline flow-root }", "d", "display", "inline-block"},
		{"#d { display: -webkit-box }", "d", "display", "-webkit-box"},
		{"#d { overflow: hidden visible }", "d", "overflow-y", "auto"},
		{"#d { overflow-x: clip }", "d", "overflow-x", "clip"},
		{"#d { width: calc(100% - 20px) }", "d", "width", "calc(100% - 20px)"},
		{"#d { width: calc(2em + 10px); font-size: 10px }", "d", "width", "30px"},
		{"#d { margin: 0 auto }", "d", "margin-left", "auto"},
		{"#d { padding: 1px 2px 3px }", "d", "padding-left", "2px"},
		{"#d { inset: 1px 2px }", "d", "left", "2px"},
		{"#d { transform: translate(10px, 20px) rotate(45deg) }", "d", "transform", "matrix(0.707107, 0.707107, -0.707107, 0.707107, 10, 20)"},
		{"#d { opacity: 1.5 }", "d", "opacity", "1"},
		{"#d { opacity: 50% }", "d", "opacity", "0.5"},
		{"#d { z-index: 10 }", "d", "z-index", "10"},
		{"#d { flex: 2 }", "d", "flex-grow", "2"},
		{"#d { flex: 2 }", "d", "flex-basis", "0%"},
		{"#d { flex: none }", "d", "flex-shrink", "0"},
		{"#d { flex: 10em }", "d", "flex-basis", "160px"},
		{"#d { gap: 10px 20px }", "d", "column-gap", "20px"},
		{"#d { white-space: pre-wrap }", "d", "white-space", "pre-wrap"},
		{"#d { white-space: nowrap }", "s", "text-wrap-mode", "nowrap"},
		{"#d { text-decoration: underline wavy red }", "d", "text-decoration-style", "wavy"},
		{"#d { list-style: square inside }", "s", "list-style-position", "inside"},
		{"#d { background: url(img.png) no-repeat 10px 20px / 50% red }", "d", "background-color", "rgb(255, 0, 0)"},
		{"#d { background: url(img.png) no-repeat 10px 20px / 50% red }", "d", "background-image", `url("http://example.com/dir/img.png")`},
		{"#d { background: url(img.png) no-repeat 10px 20px / 50% red }", "d", "background-position-y", "20px"},
		{"#d { background: url(img.png) no-repeat 10px 20px / 50% red }", "d", "background-repeat", "no-repeat"},
		{"#d { background: linear-gradient(red, blue), url(a.png) }", "d", "background-image", `linear-gradient(rgb(255, 0, 0), rgb(0, 0, 255)), url("http://example.com/dir/a.png")`},
		{"#d { background-position: right 10px top }", "d", "background-position-x", "calc(100% - 10px)"},
		{"#d { visibility: hidden }", "i", "visibility", "hidden"},
		{"#d { letter-spacing: 0.1em; font-size: 10px }", "d", "letter-spacing", "1px"},
		{"#d { vertical-align: middle }", "d", "vertical-align", "middle"},
		{"#d { transition: opacity 1s ease-in-out 200ms }", "d", "transition-delay", "0.2s"},
		{"#d { animation: spin 2s infinite }", "d", "animation-name", "spin"},
		{"#d { animation: spin 2s infinite }", "d", "animation-iteration-count", "infinite"},
		{"#d { grid-template-columns: repeat(3, 1fr) }", "d", "grid-template-columns", "repeat(3, 1fr)"},
		{"#d { grid-area: 1 / 2 / 3 / 4 }", "d", "grid-column-end", "4"},
		{"#d { border-radius: 10px / 20px }", "d", "border-top-left-radius", "10px 20px"},
		{"#d { content: 'a' attr(title) counter(x) }", "d", "content", `"a" counter(x)`}, // attr() resolved (no title) and merged
		{"#d { width: -10px }", "d", "width", "auto"},
		{"#d { width: 10 }", "d", "width", "auto"},
		{"#d { color: rgb(0 0 0 / 0) }", "d", "color", "rgba(0, 0, 0, 0)"},
		{"#d { aspect-ratio: 16 / 9 }", "d", "aspect-ratio", "16 / 9"},
		{"#d { cursor: pointer }", "s", "cursor", "pointer"},
		{"#d { -webkit-text-fill-color: red }", "d", "-webkit-text-fill-color", "rgb(255, 0, 0)"},
		{"#d { word-wrap: break-word }", "d", "overflow-wrap", "break-word"},
		{"#d { -webkit-transform: scale(2) }", "d", "transform", "matrix(2, 0, 0, 2, 0, 0)"},
		{"#d { transform: translateX(50%) }", "d", "transform", "translateX(50%)"},
		{"#d { margin-inline-start: 5px }", "d", "margin-left", "5px"},
		{"#d { place-content: center }", "d", "justify-content", "center"},
		{"#d { width: max-content }", "d", "width", "max-content"},
		{"#d { width: fit-content(100px) }", "d", "width", "fit-content(100px)"},
		{"#d { page-break-before: always }", "d", "break-before", "page"},
		{"#d { line-height: 0 }", "d", "line-height", "0px"},
		{"#d { text-indent: 2em; font-size: 10px }", "s", "text-indent", "20px"},
	}
	for _, tt := range tests {
		got := gp(t, tt.css, tree(), tt.id, tt.prop)
		if got != tt.want {
			t.Errorf("%s\n  #%s %s = %q want %q", tt.css, tt.id, tt.prop, got, tt.want)
		}
	}
}

func TestCustomProperties(t *testing.T) {
	tree := func() *tElem {
		return E("html", "id=html", E("body", "id=body", E("div", "id=d", E("span", "id=s"))))
	}
	tests := []struct {
		css, id, prop, want string
	}{
		{":root { --c: red } #s { color: var(--c) }", "s", "color", "rgb(255, 0, 0)"},
		{"#s { color: var(--missing, blue) }", "s", "color", "rgb(0, 0, 255)"},
		{"#s { color: var(--missing, var(--also, green)) }", "s", "color", "rgb(0, 128, 0)"},
		{"#d { color: red } #s { color: blue; color: var(--missing) }", "s", "color", "rgb(255, 0, 0)"}, // invalid at computed-value time -> unset -> inherit
		{"#s { width: 5px; width: var(--missing) }", "s", "width", "auto"},
		{"#s { --a: var(--b); --b: var(--a); color: var(--a, green) }", "s", "color", "rgb(0, 128, 0)"},
		{"#s { --a: var(--a); width: var(--a, 3px) }", "s", "width", "3px"},
		{"#s { --w: 10px; --w2: calc(var(--w) * 2); width: var(--w2) }", "s", "width", "20px"},
		{"#s { --m: 1px 2px; margin: var(--m) }", "s", "margin-left", "2px"},
		{"#s { --m: 1px 2px; margin: var(--m) }", "s", "margin-bottom", "1px"},
		{"#s { margin: 1px var(--missing) }", "s", "margin-top", "0px"},
		{"#s { --x: ; width: var(--x) 4px }", "s", "width", "4px"},
		{":root { --c: green } #d { --c: initial } #s { color: var(--c, blue) }", "s", "color", "rgb(0, 0, 255)"},
		{":root { --c: green } #d { --c: inherit } #s { color: var(--c) }", "s", "color", "rgb(0, 128, 0)"},
		{"#s { --UPPER: 1px; width: var(--UPPER) }", "s", "width", "1px"},
		{"#s { --upper: 1px; width: var(--UPPER, 2px) }", "s", "width", "2px"},
		{"#s { --c: red !important; --c: blue } #s { color: var(--c) }", "s", "color", "rgb(255, 0, 0)"},
		{"#d { font-size: 10px; --f: 2em } #s { font-size: 30px; width: var(--f) }", "s", "width", "60px"},
		{"@property --len { syntax: '<length>'; inherits: false; initial-value: 7px } #s { width: var(--len) }", "s", "width", "7px"},
		{"@property --len { syntax: '<length>'; inherits: false; initial-value: 7px } #d { --len: 1px } #s { width: var(--len) }", "s", "width", "7px"},
		{"#s { width: env(safe-area-inset-left, 9px) }", "s", "width", "0px"},
		{"#s { width: env(unknown-thing, 9px) }", "s", "width", "9px"},
		{"#s { background: var(--b, red) }", "s", "background-color", "rgb(255, 0, 0)"},
	}
	for _, tt := range tests {
		got := gp(t, tt.css, tree(), tt.id, tt.prop)
		if got != tt.want {
			t.Errorf("%s\n  #%s %s = %q want %q", tt.css, tt.id, tt.prop, got, tt.want)
		}
	}
	cs := styleOf(t, "#s { --foo:  bar  baz ; }", tree(), "s")
	if got := cs.GetPropertyValue("--foo"); got != "bar  baz" { // inner whitespace kept as written (Chromium)
		t.Errorf("--foo = %q", got)
	}
}

// Exponential var() expansion ("billion laughs") must be capped.
func TestVarBillionLaughs(t *testing.T) {
	var b strings.Builder
	b.WriteString("#s { --v0: lol;")
	for i := 1; i < 40; i++ {
		prev := "var(--v" + itoa(i-1) + ")"
		b.WriteString(" --v" + itoa(i) + ": " + strings.Repeat(prev+" ", 10) + ";")
	}
	b.WriteString(" content: var(--v39); }")
	root := E("div", "id=s")
	cs := styleOf(t, b.String(), root, "s")
	if len(cs.Custom.Map()["--v39"]) > maxCustomTokens {
		t.Errorf("expansion not capped")
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for i > 0 {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}

func TestPseudoElements(t *testing.T) {
	root := E("div", "id=d")
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet(`
		#d { color: red }
		#d::before { content: "x"; color: blue }
		#d::after { width: 10px }
		#d:hover::before { color: green }
		#d::first-line { font-weight: bold }
		#d::marker { color: purple }
	`, "", OriginAuthor)})
	cs := eng.Compute(root, nil, nil, PseudoNone)
	before := eng.Compute(root, nil, cs, PseudoBefore)
	if before.Color.B != 255 || before.Content.Kind != ContentList {
		t.Errorf("::before: %v %v", before.Color, before.Content)
	}
	after := eng.Compute(root, nil, cs, PseudoAfter)
	if after.Content.Kind != ContentNone || after.Color.R != 255 {
		t.Errorf("::after without content: %v color %v", after.Content, after.Color)
	}
	root.states[StateHover] = true
	before = eng.Compute(root, nil, cs, PseudoBefore)
	if before.Color.G != 128 {
		t.Errorf("hover ::before: %v", before.Color)
	}
	if !eng.HasPseudoRules(PseudoFirstLine) || eng.HasPseudoRules(PseudoFirstLetter) {
		t.Errorf("HasPseudoRules")
	}
	if fl := eng.Compute(root, nil, cs, PseudoFirstLine); fl.FontWeight != 700 {
		t.Errorf("::first-line weight %v", fl.FontWeight)
	}
}

func TestScopeAndContainer(t *testing.T) {
	root := E("html", "", E("body", "",
		E("div", "id=card class=card", E("img", "id=img1"), E("div", "class=content", E("img", "id=img2"))),
		E("img", "id=img3"),
	))
	css := `@scope (.card) to (.content) { img { width: 10px } }
		@scope (.card) { :scope { height: 5px } }
		@container (min-width: 100px) { #img3 { width: 99px } }`
	if got := gp(t, css, root, "img1", "width"); got != "10px" {
		t.Errorf("scoped img1 = %s", got)
	}
	if got := gp(t, css, root, "img2", "width"); got != "auto" {
		t.Errorf("scope limit img2 = %s", got)
	}
	if got := gp(t, css, root, "img3", "width"); got != "auto" {
		t.Errorf("outside scope img3 = %s", got)
	}
	if got := gp(t, css, root, "card", "height"); got != "5px" {
		t.Errorf(":scope = %s", got)
	}
	eng := NewEngine(nil)
	eng.ContainerQuery = func(el Element, r *ContainerRule) bool { return true }
	eng.SetSheets([]*Stylesheet{ParseStylesheet(css, "", OriginAuthor)})
	if cs := eng.Compute(root.find("img3"), nil, nil, PseudoNone); cs.Width != Px(99) {
		t.Errorf("container hook: %v", cs.Width)
	}
}

func TestQuirksEngine(t *testing.T) {
	root := E("html", "", E("body", "", E("table", "id=t class=Foo")))
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet(".foo { width: 5px } body { font-size: 30px }", "", OriginAuthor)})
	t1 := computeChain(eng, root.find("t"))
	if t1.Width.IsAuto() == false || t1.FontSize != 30 {
		t.Errorf("standards: width %v font-size %v", t1.Width, t1.FontSize)
	}
	eng.SetQuirks(true)
	t2 := computeChain(eng, root.find("t"))
	if t2.Width != Px(5) || t2.FontSize != 16 {
		t.Errorf("quirks: width %v font-size %v", t2.Width, t2.FontSize)
	}
}

func TestColorSchemeDark(t *testing.T) {
	root := E("html", "id=html", E("body", "id=body"))
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet(":root { color-scheme: light dark } body { background-color: Canvas; border-color: light-dark(red, blue) }", "", OriginAuthor)})
	eng.SetMedia(MediaEnv{Width: 800, Height: 600, PrefersDark: true})
	cs := computeChain(eng, root.find("body"))
	if cs.Color.R < 200 || cs.BackgroundColor.R > 60 {
		t.Errorf("dark scheme: color %v bg %v", cs.Color, cs.BackgroundColor)
	}
	if cs.BorderTopColor.B != 255 {
		t.Errorf("light-dark in dark: %v", cs.BorderTopColor)
	}
	eng.SetMedia(MediaEnv{Width: 800, Height: 600})
	cs = computeChain(eng, root.find("body"))
	if cs.Color.R != 0 || cs.BackgroundColor.R != 255 || cs.BorderTopColor.R != 255 {
		t.Errorf("light scheme: color %v bg %v border %v", cs.Color, cs.BackgroundColor, cs.BorderTopColor)
	}
}

func TestKeyframesEngine(t *testing.T) {
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{ParseStylesheet(`@keyframes fade { from { opacity: 0; width: 1em } to { opacity: 1; color: red !important } }`, "", OriginAuthor)})
	kf := eng.Keyframes("fade")
	if kf == nil {
		t.Fatal("no keyframes")
	}
	el := E("div", "")
	base := eng.Compute(el, nil, nil, PseudoNone)
	s0 := eng.ApplyKeyframe(base, nil, kf.Keyframes[0])
	if s0.Opacity != 0 || s0.Width != Px(16) {
		t.Errorf("keyframe 0: opacity %v width %v", s0.Opacity, s0.Width)
	}
	s1 := eng.ApplyKeyframe(base, nil, kf.Keyframes[1])
	if s1.Color.R != 0 {
		t.Errorf("!important in keyframes is ignored")
	}
	if got := kf.Keyframes[0].Properties(); strings.Join(got, ",") != "opacity,width" {
		t.Errorf("Properties = %v", got)
	}
}

func TestFontFacesEngine(t *testing.T) {
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{ParseStylesheet(`@font-face { font-family: X; src: url(x.woff) } @media print { @font-face { font-family: Y; src: url(y.woff) } }`, "http://a/b/", OriginAuthor)})
	ff := eng.FontFaces()
	if len(ff) != 1 || ff[0].Family != "X" || ff[0].Sources[0].URL != "http://a/b/x.woff" {
		t.Errorf("font faces: %+v", ff)
	}
}

func TestComputeDoesNotMutateParent(t *testing.T) {
	root := E("div", "id=a", E("p", "id=b"))
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{ParseStylesheet("#a { color: red; --x: 1 } #b { color: blue; --x: 2 }", "", OriginAuthor)})
	pa := eng.Compute(root, nil, nil, PseudoNone)
	eng.Compute(root.kids[0], nil, pa, PseudoNone)
	if pa.Color.R != 255 || SerializeValue(pa.Custom.Map()["--x"]) != "1" {
		t.Errorf("parent mutated: %v %v", pa.Color, pa.Custom.Map())
	}
}

func TestTypedNilElement(t *testing.T) {
	var nilEl *tElem
	eng := NewEngine(DefaultUAStylesheet())
	cs := eng.Compute(nilEl, nil, nil, PseudoNone)
	if cs == nil {
		t.Errorf("nil")
	}
}

func TestBloomFilterCorrectness(t *testing.T) {
	// same results whether the ancestor filter is warm or cold
	root := testTree()
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{ParseStylesheet(".box .text { color: red } #sec div em { color: blue } .nomatch p { color: green }", "", OriginAuthor)})
	p1 := root.find("p1")
	for i := 0; i < 2; i++ {
		cs := eng.Compute(p1, nil, nil, PseudoNone)
		if cs.Color.R != 255 {
			t.Errorf("pass %d: %v", i, cs.Color)
		}
	}
	if cs := eng.Compute(root.find("em1"), nil, nil, PseudoNone); cs.Color.B != 255 {
		t.Errorf("em1: %v", cs.Color)
	}
}

func TestLogicalPropertiesFollowDirection(t *testing.T) {
	css := `p { margin-inline-start: 10px; padding-inline-end: 4px; border-inline-start: 2px solid red; inset-inline-start: 3px; border-start-end-radius: 5px }
	.rtl { direction: rtl }
	.v { writing-mode: vertical-rl }
	.order { margin-left: 1px; margin-inline-start: 7px }
	.order2 { margin-inline-start: 7px; margin-left: 1px }`
	ltr := styleOf(t, css, E("p", "id=x"), "x")
	if ltr.MarginLeft.Value != 10 || ltr.MarginRight.Value != 0 || ltr.PaddingRight.Value != 4 || ltr.BorderLeftWidth != 2 || ltr.Left.Value != 3 || ltr.BorderTopRightRadius.H.Value != 5 {
		t.Errorf("ltr: margin %v/%v padding-right %v border-left %v left %v", ltr.MarginLeft, ltr.MarginRight, ltr.PaddingRight, ltr.BorderLeftWidth, ltr.Left)
	}
	rtl := styleOf(t, css, E("p", "id=x class=rtl"), "x")
	if rtl.MarginRight.Value != 10 || rtl.MarginLeft.Value != 0 || rtl.PaddingLeft.Value != 4 || rtl.BorderRightWidth != 2 || rtl.Right.Value != 3 || rtl.BorderTopLeftRadius.H.Value != 5 {
		t.Errorf("rtl: margin %v/%v padding-left %v border-right %v right %v", rtl.MarginLeft, rtl.MarginRight, rtl.PaddingLeft, rtl.BorderRightWidth, rtl.Right)
	}
	v := styleOf(t, css, E("p", "id=x class=v"), "x")
	if v.MarginTop.Value != 10 || v.PaddingBottom.Value != 4 {
		t.Errorf("vertical-rl: margin-top %v padding-bottom %v", v.MarginTop, v.PaddingBottom)
	}
	o := styleOf(t, css, E("p", "id=x class=order"), "x")
	if o.MarginLeft.Value != 7 {
		t.Errorf("later logical declaration should win: %v", o.MarginLeft)
	}
	o2 := styleOf(t, css, E("p", "id=x class=order2"), "x")
	if o2.MarginLeft.Value != 1 {
		t.Errorf("later physical declaration should win: %v", o2.MarginLeft)
	}
	if got := LogicalToPhysical("inline-size", WritingModeVerticalLr, DirectionLtr); got != "height" {
		t.Errorf("inline-size in vertical-lr = %q", got)
	}
}

func TestFontSrcWoff2Format(t *testing.T) {
	srcs := parseFontSrc(ParseComponentValues(`url(a.woff2) format(woff2), url(b.woff2) format("woff2"), url(c.woff) format("woff")`), "http://x/")
	if len(srcs) != 3 || srcs[0].Format != "woff2" || srcs[1].Format != "woff2" {
		t.Fatalf("sources: %+v", srcs)
	}
}
