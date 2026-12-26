package layout

import (
	"testing"

	"browser/html"
	"browser/resource"
	"browser/style"
)

// TestNonAtomicInlineTransformNoStackingContext verifies that transform,
// translate, rotate, scale, perspective and will-change: transform on a
// non-atomic inline box do not create a stacking context (matching
// CSS Transforms 1/2, WPT perspective-untransformable-no-stacking-context,
// and Chromium), while an atomic inline (inline-block) does.
func TestNonAtomicInlineTransformNoStackingContext(t *testing.T) {
	src := `<!doctype html><style>
body{margin:0}
#i1{transform:rotate(10deg)}
#i2{translate:10px 10px}
#i3{rotate:10deg}
#i4{scale:2}
#i5{perspective:100px}
#i6{will-change:transform}
#i7{will-change:contain}
#ib{display:inline-block;transform:rotate(10deg)}
#if{filter:blur(1px)}
</style>
<p><span id=i1>a</span><span id=i2>b</span><span id=i3>c</span><span id=i4>d</span><span id=i5>e</span><span id=i6>f</span><span id=i7>g</span><span id=ib>h</span><span id=if>i</span></p>`
	doc := html.ParseString(src, html.ParseOptions{})
	tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 400, H: 200, DPR: 1})
	if tr.err != nil {
		t.Fatal(tr.err)
	}
	tr.displayList()
	for _, id := range []string{"i1", "i2", "i3", "i4", "i5", "i6", "i7"} {
		b := tr.boxOf[doc.GetElementByID(id)]
		if b == nil {
			t.Fatalf("#%s has no box", id)
		}
		if b.sc {
			t.Errorf("#%s (non-atomic inline) established a stacking context", id)
		}
	}
	for _, id := range []string{"ib", "if"} {
		b := tr.boxOf[doc.GetElementByID(id)]
		if b == nil {
			t.Fatalf("#%s has no box", id)
		}
		if !b.sc {
			t.Errorf("#%s should establish a stacking context", id)
		}
	}
}
