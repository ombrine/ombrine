package css

import (
	"fmt"
	"strings"
	"testing"
)

func TestDeclarationBlockCssText(t *testing.T) {
	tests := []struct{ in, want string }{
		{"color: red", "color: red;"},
		{"COLOR: RED", "color: red;"},
		{"margin: 1px 2px; color: red !important; color: blue", "margin: 1px 2px; color: red !important;"},
		{"margin: 1px; margin-top: 2px", "margin: 2px 1px 1px;"},
		{"margin-top: 1px; margin-right: 1px; margin-bottom: 1px; margin-left: 1px", "margin: 1px;"},
		{"margin-top: 1px; margin-right: 1px; margin-bottom: 1px", "margin-top: 1px; margin-right: 1px; margin-bottom: 1px;"},
		{"margin: 1px; margin-top: 2px !important", "margin-right: 1px; margin-bottom: 1px; margin-left: 1px; margin-top: 2px !important;"},
		{"border: 1px solid red", "border: 1px solid red;"},
		{"border: 1px solid red; border-left-color: blue", "border-width: 1px; border-style: solid; border-color: red red red blue; border-image: none;"},
		{"border-top: 2px dotted", "border-top: 2px dotted;"},
		{"font: italic bold 12px/30px Georgia, serif", "font: italic bold 12px / 30px Georgia, serif;"},
		{"font: 12px serif; font-weight: bold", "font: bold 12px serif;"},
		{"flex: 1", "flex: 1 1 0%;"},
		{"flex: auto", "flex: 1 1 auto;"},
		{"flex: none", "flex: 0 0 auto;"},
		{"margin: var(--x)", "margin: var(--x);"},
		{"margin: var(--x); margin-top: 1px", "margin-top: 1px;"},
		{"--a: 1px; --a: 2px", "--a: 2px;"},
		{"background: red", "background: red;"},
		{"background-color: red", "background-color: red;"},
		{"overflow: hidden auto", "overflow: hidden auto;"},
		{"list-style: none", "list-style: none;"},
		{"text-decoration: underline", "text-decoration: underline;"},
		{"transition: opacity 1s", "transition: opacity 1s;"},
		{"color: red; bogus: 1; width: 10", "color: red;"},
		{"margin: inherit", "margin: inherit;"},
		{"margin: inherit; margin-top: 1px", "margin-right: inherit; margin-bottom: inherit; margin-left: inherit; margin-top: 1px;"},
		{"grid-area: a / b", "grid-area: a / b;"},
		{"gap: 1px", "gap: 1px;"},
		{"place-items: center start", "place-items: center start;"},
		{"inset: 0 auto", "inset: 0px auto;"},
		{"width: calc( 1px + 2% )", "width: calc(2% + 1px);"},
		{"word-wrap: break-word", "overflow-wrap: break-word;"},
		{"-webkit-transform: none", "transform: none;"},
	}
	for _, tt := range tests {
		b := ParseDeclarationBlock(tt.in)
		if got := b.CssText(); got != tt.want {
			t.Errorf("%q\n got  %q\n want %q", tt.in, got, tt.want)
		}
	}
}

func TestDeclarationBlockAPI(t *testing.T) {
	changes := 0
	b := ParseDeclarationBlock("color: red; margin: 1px 2px")
	b.OnChange = func() { changes++ }
	if b.GetPropertyValue("margin") != "1px 2px" || b.GetPropertyValue("margin-left") != "2px" {
		t.Errorf("get: %q %q", b.GetPropertyValue("margin"), b.GetPropertyValue("margin-left"))
	}
	if b.Length() != 5 || b.Item(0) != "color" || b.Item(1) != "margin-top" || b.Item(99) != "" {
		t.Errorf("length/item: %d %q %q", b.Length(), b.Item(0), b.Item(1))
	}
	b.SetProperty("color", "blue", "")
	if b.GetPropertyValue("color") != "blue" || b.Item(0) != "color" {
		t.Errorf("set in place")
	}
	b.SetProperty("color", "bogus-color", "")
	if b.GetPropertyValue("color") != "blue" {
		t.Errorf("invalid set should be ignored")
	}
	b.SetProperty("width", "10px", "important")
	if b.GetPropertyPriority("width") != "important" {
		t.Errorf("priority")
	}
	b.SetProperty("height", "10px", "bogus")
	if b.GetPropertyValue("height") != "" {
		t.Errorf("bad priority must be ignored")
	}
	b.SetProperty("color", "red; width: 5px", "")
	if b.GetPropertyValue("color") != "blue" {
		t.Errorf("semicolon value must be rejected")
	}
	if old := b.RemoveProperty("margin"); old != "1px 2px" {
		t.Errorf("remove returned %q", old)
	}
	if b.GetPropertyValue("margin-top") != "" {
		t.Errorf("longhands not removed")
	}
	b.SetProperty("width", "", "")
	if b.GetPropertyValue("width") != "" {
		t.Errorf("empty value removes")
	}
	b.SetProperty("--Custom", " x  y ", "")
	if b.GetPropertyValue("--Custom") != "x  y" || b.GetPropertyValue("--custom") != "" {
		t.Errorf("custom props are case-sensitive: %q", b.GetPropertyValue("--Custom"))
	}
	b.SetCssText("display: none")
	if b.CssText() != "display: none;" || b.Length() != 1 {
		t.Errorf("SetCssText: %q", b.CssText())
	}
	if changes == 0 {
		t.Errorf("OnChange never called")
	}
	decls := b.Declarations()
	if len(decls) != 1 || decls[0].Name != "display" {
		t.Errorf("Declarations: %+v", decls)
	}
}

func TestDeclarationBlockWithEngine(t *testing.T) {
	b := ParseDeclarationBlock("margin: var(--m); color: green; --m: 3px")
	el := E("div", "")
	eng := NewEngine(nil)
	cs := eng.Compute(el, b.Declarations(), nil, PseudoNone)
	if cs.MarginTop != Px(3) || cs.Color.G != 128 {
		t.Errorf("engine with block: %v %v", cs.MarginTop, cs.Color)
	}
}

func TestShorthandExpansion(t *testing.T) {
	tests := []struct {
		decl string
		want map[string]string
	}{
		{"margin: 1px 2px 3px 4px", map[string]string{"margin-top": "1px", "margin-right": "2px", "margin-bottom": "3px", "margin-left": "4px"}},
		{"padding: 1px 2px 3px", map[string]string{"padding-left": "2px", "padding-bottom": "3px"}},
		{"border: solid", map[string]string{"border-top-style": "solid", "border-top-width": "medium", "border-left-color": "currentcolor"}},
		{"border-color: red blue", map[string]string{"border-top-color": "red", "border-right-color": "blue", "border-bottom-color": "red"}},
		{"border-radius: 1px 2px / 3px", map[string]string{"border-top-left-radius": "1px 3px", "border-top-right-radius": "2px 3px", "border-bottom-right-radius": "1px 3px"}},
		{"background: url(a.png) center / contain no-repeat fixed padding-box content-box blue", map[string]string{
			"background-image": `url("a.png")`, "background-position-x": "center", "background-size": "contain",
			"background-repeat": "no-repeat", "background-attachment": "fixed", "background-origin": "padding-box",
			"background-clip": "content-box", "background-color": "blue"}},
		{"background: none, url(x) left top", map[string]string{"background-image": `none, url("x")`, "background-position-x": "0%, left"}},
		{"font: bold small-caps 1.2em/2 'Helvetica Neue', sans-serif", map[string]string{
			"font-weight": "bold", "font-variant-caps": "small-caps", "font-size": "1.2em", "line-height": "2",
			"font-family": "\"Helvetica Neue\", sans-serif", "font-style": "normal"}},
		{"font: condensed 10px a", map[string]string{"font-stretch": "condensed"}},
		{"font: 700 10px a", map[string]string{"font-weight": "700"}},
		{"flex: 2 3 10px", map[string]string{"flex-grow": "2", "flex-shrink": "3", "flex-basis": "10px"}},
		{"flex: 2 3", map[string]string{"flex-grow": "2", "flex-shrink": "3", "flex-basis": "0%"}},
		{"flex: content", map[string]string{"flex-grow": "1", "flex-basis": "content"}},
		{"flex-flow: column wrap", map[string]string{"flex-direction": "column", "flex-wrap": "wrap"}},
		{"grid-area: a", map[string]string{"grid-row-start": "a", "grid-column-start": "a", "grid-row-end": "a", "grid-column-end": "a"}},
		{"grid-area: 1 / 2", map[string]string{"grid-row-end": "auto", "grid-column-end": "auto"}},
		{"grid-row: span 2 / 5", map[string]string{"grid-row-start": "span 2", "grid-row-end": "5"}},
		{"grid: auto-flow dense 40px / 1fr 1fr", map[string]string{"grid-auto-flow": "dense", "grid-auto-rows": "40px", "grid-template-columns": "1fr 1fr"}},
		{"grid: 100px 1fr / 50px 1fr", map[string]string{"grid-template-rows": "100px 1fr", "grid-template-columns": "50px 1fr", "grid-auto-flow": "row"}},
		{"grid-template: [a] 'x' 10px [b] / auto", map[string]string{"grid-template-areas": "\"x\"", "grid-template-columns": "auto"}},
		{"list-style: none square", map[string]string{"list-style-type": "square", "list-style-image": "none"}},
		{"list-style: none", map[string]string{"list-style-type": "none", "list-style-image": "none"}},
		{"transition: opacity 1s, transform 2s ease-in 3s", map[string]string{"transition-property": "opacity, transform", "transition-duration": "1s, 2s", "transition-timing-function": "ease, ease-in", "transition-delay": "0s, 3s"}},
		{"animation: 3s ease-in 1s infinite reverse both running slidein", map[string]string{"animation-name": "slidein", "animation-iteration-count": "infinite", "animation-direction": "reverse", "animation-fill-mode": "both", "animation-delay": "1s"}},
		{"text-decoration: underline dotted red 2px", map[string]string{"text-decoration-line": "underline", "text-decoration-style": "dotted", "text-decoration-color": "red", "text-decoration-thickness": "2px"}},
		{"outline: red auto", map[string]string{"outline-color": "red", "outline-style": "auto"}},
		{"columns: 3", map[string]string{"column-count": "3", "column-width": "auto"}},
		{"column-rule: 1px dashed", map[string]string{"column-rule-style": "dashed"}},
		{"place-self: start end", map[string]string{"align-self": "start", "justify-self": "end"}},
		{"place-content: space-between", map[string]string{"align-content": "space-between", "justify-content": "space-between"}},
		{"overflow: auto", map[string]string{"overflow-x": "auto", "overflow-y": "auto"}},
		{"white-space: pre-line", map[string]string{"white-space-collapse": "preserve-breaks", "text-wrap-mode": "wrap"}},
		{"text-wrap: balance", map[string]string{"text-wrap-style": "balance"}},
		{"container: sidebar / inline-size", map[string]string{"container-name": "sidebar", "container-type": "inline-size"}},
		{"-webkit-text-stroke: 1px red", map[string]string{"-webkit-text-stroke-width": "1px", "-webkit-text-stroke-color": "red"}},
		{"border-image: url(b.png) 30 / 10px round", map[string]string{"border-image-source": `url("b.png")`, "border-image-slice": "30", "border-image-width": "10px", "border-image-repeat": "round"}},
		{"inset-inline: 1px 2px", map[string]string{"inset-inline-start": "1px", "inset-inline-end": "2px"}},
		{"margin-block: 5px", map[string]string{"margin-block-start": "5px", "margin-block-end": "5px"}},
		{"font-variant: small-caps oldstyle-nums", map[string]string{"font-variant-caps": "small-caps", "font-variant-numeric": "oldstyle-nums"}},
		{"gap: 1px", map[string]string{"row-gap": "1px", "column-gap": "1px"}},
		{"marker: url(#m)", map[string]string{"marker-start": `url("#m")`, "marker-end": `url("#m")`}},
	}
	for _, tt := range tests {
		b := ParseDeclarationBlock(tt.decl)
		if b.Length() == 0 {
			t.Errorf("%q: rejected", tt.decl)
			continue
		}
		for k, want := range tt.want {
			if got := b.GetPropertyValue(k); got != want {
				t.Errorf("%q: %s = %q want %q", tt.decl, k, got, want)
			}
		}
	}
}

func TestShorthandInvalid(t *testing.T) {
	for _, d := range []string{
		"margin: 1px 2px 3px 4px 5px", "margin: red", "border: 1px 2px", "border: solid solid",
		"background: red, blue", "background: url(a) url(b)", "font: bold", "font: 12px", "font: serif 12px",
		"flex: 1 2 3 4", "flex: none 1", "list-style: none none none", "transition: none, opacity 1s",
		"grid-area: 1 / 2 / 3 / 4 / 5", "border-radius: 1px / 2px / 3px", "overflow: hidden hidden hidden",
		"columns: 1px 2px", "place-items: a b c", "animation: 1s 2s 3s", "text-decoration: underline underline",
		"all: red", "outline: 1px 2px",
	} {
		if b := ParseDeclarationBlock(d); b.Length() != 0 {
			t.Errorf("%q should be invalid, got %q", d, b.CssText())
		}
	}
}

// The memo behind lossless reparsing of element.style must be scoped to the
// memo (one per document) and must never carry the writer's base URL.
func TestDeclMemoScopedAndBaseFree(t *testing.T) {
	const set = `background-image: url("x.png"); opacity: 0.12345678`
	mA, mB := NewDeclMemo(), NewDeclMemo()
	a := ParseDeclarationBlock(set)
	a.BaseURL = "https://writer.example/dir/"
	a.Memo = mA
	text := a.CssText()

	dump := func(ds []Declaration) string {
		var b strings.Builder
		for i := range ds {
			for _, pd := range ds[i].compiled {
				v := pd.value
				if ims, ok := v.([]*specImage); ok {
					var us []string
					for _, im := range ims {
						us = append(us, im.url)
					}
					v = us
				}
				fmt.Fprintf(&b, "%d %#v %q;", pd.id, v, pd.base)
			}
		}
		return b.String()
	}
	plain := dump(ParseDeclarations(text))
	if strings.Contains(plain, "writer.example") {
		t.Fatalf("plain parse carries a base: %s", plain)
	}
	// another document's memo never sees A's writes
	if got := dump(ParseDeclarationsMemo(text, mB)); got != plain {
		t.Errorf("other memo:\n got %s\nwant %s", got, plain)
	}
	// A's own memo answers base-free (relative url as written)
	got := dump(ParseDeclarationsMemo(text, mA))
	if strings.Contains(got, "writer.example") {
		t.Errorf("memo hit carries the writer's base URL: %s", got)
	}
	// and keeps the value as set (serialization rounds to 6 decimals)
	if !strings.Contains(got, "0.12345678") {
		t.Errorf("memo hit lost the value as set: %s", got)
	}
	if strings.Contains(plain, "0.12345678") {
		t.Errorf("test premise: serialization should be lossy: %s", plain)
	}
	// no memo: plain parse
	a2 := ParseDeclarationBlock(set)
	a2.BaseURL = "https://writer.example/dir/"
	if got := dump(ParseDeclarations(a2.CssText())); got != plain {
		t.Errorf("unscoped block leaked into ParseDeclarations:\n got %s\nwant %s", got, plain)
	}
}
