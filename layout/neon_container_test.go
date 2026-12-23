package layout

import (
	"testing"

	"browser/css"
	"browser/html"
	"browser/resource"
	"browser/style"
)

// Independent review (Neon) M8: a query container inside a vertical
// writing-mode root is laid out in the root's rotated logical space; its
// recorded container size must still be physical (width, height), or the
// style side swaps the axes a second time.
func TestNeonVerticalDescendantContainerSize(t *testing.T) {
	src := `<!DOCTYPE html><style>
body { margin: 0; }
.v { writing-mode: vertical-rl; width: 500px; height: 500px; }
#c { container-type: inline-size; width: 100px; height: 400px; }
#k { color: rgb(0,0,0); width: 50cqi; }
@container (inline-size >= 300px) { #k { color: rgb(255,0,0); } }
#h { container-type: inline-size; width: 300px; height: 50px; }
#hk { color: rgb(0,0,0); }
@container (width = 300px) { #hk { color: rgb(0,0,255); } }
</style><div class=v><div id=c><div id=k>hi</div></div></div><div id=h><div id=hk>x</div></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	_ = Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	c := doc.GetElementByID("c")
	// (inline-size containers record only the inline axis: the block size
	// cannot be queried)
	if sz := r.ContainerSizes()[c]; sz != [2]float64{0, 400} {
		t.Errorf("#c recorded size %v, want physical [0 400]", sz)
	}
	if sz := r.ContainerSizes()[doc.GetElementByID("h")]; sz != [2]float64{300, 0} {
		t.Errorf("#h recorded size %v, want [300 0]", sz)
	}
	ks := r.Style(doc.GetElementByID("k"))
	if ks.Color != (css.Color{R: 255, A: 255}) {
		t.Errorf("#k color %v, want red (inline-size 400 >= 300)", ks.Color)
	}
	if ks.Width != css.Px(200) {
		t.Errorf("#k width %v, want 200px (50cqi of 400)", ks.Width)
	}
	if hs := r.Style(doc.GetElementByID("hk")); hs.Color != (css.Color{B: 255, A: 255}) {
		t.Errorf("#hk color %v, want blue", hs.Color)
	}
}
