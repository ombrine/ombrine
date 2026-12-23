package layout

import (
	"reflect"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/resource"
	"browser/style"
)

const svgSpritePage = `<!DOCTYPE html><style>.ic{width:40px;height:40px} .blue path{fill:blue}</style>
<svg style="display:none"><defs>
<linearGradient id=g><stop id=s0 offset=0 stop-color=red /><stop offset=1 stop-color=yellow /></linearGradient>
<linearGradient id=g2 href="#g" x2="0.5" />
<marker id=m markerWidth=4 markerHeight=4 refX=2 refY=2><circle id=mc cx=2 cy=2 r=2 fill=green /></marker>
</defs>
<symbol id=icon viewBox="0 0 10 10"><path id=ip d="M1 1h8v8h-8z" fill="url(#g2)" /></symbol>
<symbol id=icon2 viewBox="0 0 10 10"><use href="#icon" /><circle id=c2 cx=5 cy=5 r=2 fill=navy /></symbol>
</svg>
<div id=d><svg class=ic id=a><use href="#icon" /></svg>
<svg class=ic id=b><use id=u href="#icon2" /></svg>
<svg class=ic id=c viewBox="0 0 10 10"><polyline points="1,1 5,9 9,1" stroke=black fill=none marker-mid="url(#m)" /></svg></div>`

// Inline SVG icons that use same-document sprites get signatures that
// stay the same while nothing changes and follow the referenced content
// (RenderSVG paints the referenced subtrees: pixels are not checked here,
// resource.Null does not render SVG).
func TestSVGSigFollowsReferences(t *testing.T) {
	vp := Viewport{W: 400, H: 300, DPR: 1}
	type mut struct {
		name    string
		f       func(doc *dom.Document)
		changes []string // the icons whose signature must change
	}
	muts := []mut{
		{"nothing", func(doc *dom.Document) {}, nil},
		{"path d", func(doc *dom.Document) { doc.GetElementByID("ip").SetAttribute("d", "M2 2h6v6h-6z") }, []string{"a", "b"}},
		{"gradient stop", func(doc *dom.Document) { doc.GetElementByID("s0").SetAttribute("stop-color", "lime") }, []string{"a", "b"}},
		{"nested use", func(doc *dom.Document) { doc.GetElementByID("c2").SetAttribute("fill", "orange") }, []string{"b"}},
		{"use target", func(doc *dom.Document) { doc.GetElementByID("u").SetAttribute("href", "#icon") }, []string{"b"}},
		{"marker", func(doc *dom.Document) { doc.GetElementByID("mc").SetAttribute("fill", "purple") }, []string{"c"}},
		{"new child", func(doc *dom.Document) {
			c, _ := doc.CreateElementNS(dom.NamespaceSVG, "circle")
			c.SetAttribute("r", "3")
			doc.GetElementByID("icon").AppendChild(c)
		}, []string{"a", "b"}},
	}
	for _, m := range muts {
		doc := html.ParseString(svgSpritePage, html.ParseOptions{})
		r := style.NewResolver(doc)
		r.SetMedia(css.MediaEnv{Width: vp.W, Height: vp.H, DPR: 1})
		doc.AddObserver(r.NoteMutation)
		tr := Layout(doc, r, resource.Null{}, vp)
		cur := tr
		doc.AddObserver(func(rec dom.MutationRecord) { cur.NoteMutation(rec) })
		// icon id -> signatures, by the x of the icon's rect
		sigs := func(tr *Tree) map[string][]uint64 {
			out := map[string][]uint64{}
			for _, v := range tr.VolatileItems() {
				if v.Sig == 0 {
					t.Errorf("%s: volatile item %v has no signature", m.name, v.Rect)
				}
				id := string(rune('a' + int(v.Rect.Min.X-6)/44))
				out[id] = append(out[id], v.Sig)
			}
			return out
		}
		s0 := sigs(tr)
		if len(s0) != 3 {
			t.Fatalf("%s: icons %v, want a, b and c", m.name, s0)
		}
		m.f(doc)
		ntr := Relayout(tr, doc, r, resource.Null{}, vp)
		s1 := sigs(ntr)
		for id, v := range s0 {
			want := false
			for _, c := range m.changes {
				want = want || c == id
			}
			if got := !reflect.DeepEqual(v, s1[id]); got != want {
				t.Errorf("%s: icon %s signature changed %v, want %v", m.name, id, got, want)
			}
		}
	}
}

func TestSVGFragment(t *testing.T) {
	for u, want := range map[string]string{
		"#a": "a", " url(#b) ": "b", `url("#c")`: "c", "url('#d')": "d",
		"": "", "#": "", "x.svg#a": "", "url(x.svg#a)": "", "url(#a) url(#b)": "", "url(#a": "",
	} {
		got, ok := svgFragment(u)
		if ok != (want != "") || got != want {
			t.Errorf("svgFragment(%q) = %q, %v; want %q", u, got, ok, want)
		}
	}
}
