package css_test

import (
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/style"
)

// :where(:root, :host) / :is(:root, :host) match :root in a document and
// the host from its shadow tree's sheet (naver.com design tokens).
func TestWhereRootHostMatchesDocument(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>
:where(:root,:host){--brand:#03c75a}
:is(:root,:host) .a{color:red}
:host{color:red}
</style><body><p class=a id=a>x</p><div id=host></div></body>`, html.ParseOptions{})
	r := style.NewResolver(doc)
	if v, ok := r.Style(doc.DocumentElement()).Custom.Get("--brand"); !ok || v == nil {
		t.Errorf(":where(:root,:host) did not match the root element")
	}
	if c := r.Style(doc.GetElementByID("a")).Color; c != red {
		t.Errorf(":is(:root,:host) .a color %v, want red", c)
	}
	if c := r.Style(doc.Body()).Color; c == red {
		t.Errorf("a plain :host rule matched in the document")
	}

	host := doc.GetElementByID("host")
	sr, err := host.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
	if err != nil {
		t.Fatal(err)
	}
	st := doc.CreateElement("style")
	st.SetTextContent(`:where(:root,:host){color:red} :where(.in,:host) {background-color:red}`)
	sr.AppendChild(st)
	in := doc.CreateElement("span")
	in.SetAttribute("class", "in")
	sr.AppendChild(in)
	r = style.NewResolver(doc)
	r.Style(doc.DocumentElement())
	if c := r.Engine.Compute(style.Element(host), nil, nil, css.PseudoNone).Color; c != red {
		t.Errorf("host color %v, want red from :where(:root,:host) in its shadow tree", c)
	}
	if c := r.Style(in).BackgroundColor; c != red {
		t.Errorf(".in inside the shadow tree: background %v, want red", c)
	}
}

// @property with a "<length>|<percentage>" union and initial-value: 0:
// the initial value computes to 0px, so calc(var(--a) + var(--b)) is a
// valid length (observablehq.com).
func TestPropertyUnionSyntaxInitialZero(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style>
@property --a { syntax: "<length>|<percentage>"; inherits: true; initial-value: 0 }
@property --b { syntax: "<length>"; inherits: false; initial-value: 0 }
#n { position: absolute; left: 0; right: calc(var(--a) + var(--b)); width: auto }
</style><body><div id=n>x</div></body>`, html.ParseOptions{})
	r := style.NewResolver(doc)
	cs := r.Style(doc.GetElementByID("n"))
	if v, _ := cs.Custom.Get("--a"); css.SerializeValue(v) != "0px" {
		t.Errorf("--a = %q, want 0px", css.SerializeValue(v))
	}
	if got := cs.Right.String(); got != "0px" {
		t.Errorf("right = %q, want 0px", got)
	}
}
