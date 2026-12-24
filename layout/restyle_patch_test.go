package layout

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/resource"
	"browser/style"
)

// animPaintValue returns a paint-level declaration as CSS animations and
// transitions produce them frame after frame (most keep the display list
// structure: patchDisplayList updates it in place).
func animPaintValue(rng *rand.Rand, kind int) string {
	switch kind {
	case 0:
		return fmt.Sprintf("background-position:%dpx 0", rng.Intn(400)-200)
	case 1:
		return fmt.Sprintf("opacity:%.2f", 0.1+0.8*rng.Float64())
	case 2:
		return fmt.Sprintf("transform:translate(%dpx,%dpx)", rng.Intn(40)-20, rng.Intn(10))
	case 3:
		return fmt.Sprintf("transform:rotate(%ddeg)", rng.Intn(90))
	case 4:
		return fmt.Sprintf("box-shadow:0 0 %dpx rgba(0,0,0,.5)", rng.Intn(12))
	case 5:
		return fmt.Sprintf("filter:brightness(%.2f)", 0.5+rng.Float64())
	case 6:
		return fmt.Sprintf("color:rgb(%d,0,0)", rng.Intn(256))
	case 7:
		return fmt.Sprintf("background-color:rgb(0,%d,0)", rng.Intn(256))
	case 8:
		return fmt.Sprintf("outline:%dpx solid blue", rng.Intn(4))
	case 9:
		return fmt.Sprintf("text-shadow:%dpx 1px red", rng.Intn(5))
	default:
		return []string{"opacity:1", "visibility:hidden", "visibility:visible", "transform:none", "filter:none", "mix-blend-mode:multiply"}[rng.Intn(6)]
	}
}

// skeletonPage is a page with animated placeholders (the amazon.fr
// product page's skeleton loaders) between ordinary content.
func skeletonPage() string {
	var b bytes.Buffer
	b.WriteString(`<!doctype html><style>
body{font:13px sans-serif;margin:8px}
.ske{height:14px;margin:4px 0;border-radius:4px;background:linear-gradient(90deg,#eee,#ddd,#eee);background-size:400px 100%}
.fade{opacity:.5}.mv{transform:translate(2px,0)}.sh{box-shadow:0 0 3px #000}
.fix{position:fixed;top:0;right:0;width:80px;height:20px;background:#ffc}
.sticky{position:sticky;top:0;background:#eef}
</style><div class="fix">fixed</div><div class="sticky">sticky header</div>`)
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&b, `<div class="card" id="c%d"><div class="ske"></div><div class="ske fade" style="width:%d%%"></div>`+
			`<p class="mv">Text %d <b class="sh">bold</b> <span class="fade">faded</span></p><ul><li>item</li></ul></div>`, i, 40+i*5, i)
	}
	return b.String()
}

// absposPage has absolutely positioned boxes inside and outside their
// containing blocks' subtrees (badges in relative cards, boxes escaping
// to the initial containing block from inside clipped and transformed
// containers), under elements whose paint-level styles change.
func absposPage() string {
	var b bytes.Buffer
	b.WriteString(`<!doctype html><style>
body{font:13px sans-serif;margin:8px}
.card{position:relative;margin:6px;padding:6px;border:1px solid #999}
.badge{position:absolute;top:2px;right:2px;background:#fc0}
.esc{position:absolute;left:300px;width:40px;height:10px;background:#0c9}
.clip{overflow:hidden;height:30px}
.tr{transform:translate(1px,1px)}
</style>`)
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&b, `<div class="card"><span class="badge">%d</span><div class="clip"><p>text %d <i class="esc"></i></p></div>`+
			`<div class="tr"><b>bold <span class="esc" style="top:%dpx"></span></b></div></div>`, i, i, 20*i)
	}
	return b.String()
}

// TestRestylePaintPatch applies animation-like paint-level changes and
// checks the tree RestylePaint updates in place (display list patched or
// rebuilt) against a from-scratch layout: boxes, display items (with
// effects, ink margins and world matrices) and pixels.
func TestRestylePaintPatch(t *testing.T) {
	seeds := 6
	if s := os.Getenv("LAYOUT_PATCH_SEEDS"); s != "" {
		seeds, _ = strconv.Atoi(s)
	}
	base, _ := strconv.ParseInt(os.Getenv("LAYOUT_INCR_SEED"), 10, 64)
	pages := map[string]string{"skeleton": skeletonPage(), "cards": cardsPage(30), "abspos": absposPage()}
	rng := rand.New(rand.NewSource(11))
	for i := 0; i < 6; i++ {
		pages[fmt.Sprintf("random%d", i)] = randomDoc(rng)
	}
	names := make([]string, 0, len(pages))
	for n := range pages {
		names = append(names, n)
	}
	sort.Strings(names)
	patched, steps := 0, 0 // steps: paint-only steps checked
	for _, name := range names {
		for s := 0; s < seeds; s++ {
			p, n, d := runRestylePatch(pages[name], base+int64(s)*7919+int64(len(name)), 12)
			patched += p
			steps += n
			if d != "" {
				t.Errorf("%s seed %d: %s", name, s, d)
			}
		}
	}
	t.Logf("%d paint-only steps, %d with the display list patched in place (%d relayouts, %d rebuilt)", steps, patched, patchStats[0], patchStats[1])
	if steps > 50 && patched == 0 {
		t.Error("the display list was never patched in place")
	}
}

var patchStats [2]int

func runRestylePatch(src string, seed int64, steps int) (patched, done int, fail string) {
	rng := rand.New(rand.NewSource(seed))
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	vp := Viewport{W: 400, H: 300, DPR: 1}
	r.SetMedia(css.MediaEnv{Width: vp.W, Height: vp.H, DPR: 1})
	doc.AddObserver(r.NoteMutation)
	res := resource.Null{}
	tr := Layout(doc, r, res, vp)
	if tr.err != nil {
		return 0, 0, fmt.Sprintf("initial layout: %v", tr.err)
	}
	var els []*dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode && !n.IsHTMLElement("html") && !n.IsHTMLElement("body") && !n.IsHTMLElement("head") &&
			!n.IsHTMLElement("style") && !n.IsHTMLElement("title") && !n.IsHTMLElement("script") {
			els = append(els, n)
		}
		return true
	})
	if len(els) == 0 {
		return 0, 0, ""
	}
	// an element animates one property (most of the time), as with CSS
	// animations
	kinds := map[*dom.Node]int{}
	orig := map[*dom.Node]string{} // inline styles before the first change
	var log []string
	for s := 0; s < steps; s++ {
		tr.displayList() // built, as after a painted frame
		var changed []*dom.Node
		for k := 0; k < 1+rng.Intn(3); k++ {
			el := els[rng.Intn(len(els))]
			k, ok := kinds[el]
			if !ok || rng.Intn(8) == 0 {
				k = rng.Intn(11)
				kinds[el] = k
			}
			v := animPaintValue(rng, k)
			if _, ok := orig[el]; !ok {
				orig[el], _ = el.GetAttribute("style")
			}
			el.SetAttribute("style", orig[el]+";"+v)
			changed = append(changed, el)
			log = append(log, fmt.Sprintf("step %d: <%s> style=%q", s, el.LocalName, v))
		}
		g := tr.guess()
		if tr.RestylePaint(changed) {
			if !tr.dlLazy {
				patched++
			} else {
				patchStats[1]++
			}
		} else {
			patchStats[0]++
			if tr = Relayout(tr, doc, r, res, vp); tr == nil {
				return patched, done, "Relayout returned nil"
			}
		}
		if tr.err != nil {
			return patched, done, fmt.Sprintf("step %d: %v", s, tr.err)
		}
		oracle := layoutWith(doc, r, res, vp, nil, g, true)
		d := treeDiff(tr, oracle)
		if d != "" {
			if o2 := layoutWith(doc, r, res, vp, nil, tr.guess(), true); treeDiff(tr, o2) == "" {
				oracle, d = o2, ""
			}
		}
		if d == "" && !bytes.Equal(paintTree(tr, int(vp.W), int(vp.H)), paintTree(oracle, int(vp.W), int(vp.H))) {
			d = "pixels differ"
		}
		if d != "" {
			if len(log) > 12 {
				log = log[len(log)-12:]
			}
			return patched, done, fmt.Sprintf("step %d: %s\n  %s", s, d, fmt.Sprint(log))
		}
		done++
	}
	return patched, done, ""
}

// TestRestylePaintFixedCB: paint-level changes that make (or not) a box
// the containing block of a fixed descendant. Transforms and perspective
// do not apply to non-atomic inlines, nor does layout containment
// (Chromium: the fixed box stays at the viewport's 5,5), filters do; a
// RestylePaint that keeps the tree must agree with a fresh layout
// (FuzzIncremental fixed-in-contain-e, -e2: a transform on an inline
// with contain:layout counted the fixed box's overflow in its parent).
func TestRestylePaintFixedCB(t *testing.T) {
	const page = `<!doctype html><style>
html,body{margin:0}body{font:16px/20px sans-serif}
#c{contain:layout}
.f{position:fixed;left:5px;top:5px;width:15px;height:15px;background:#c60}
</style><div style="margin:20px 0 0 40px"><span id=c>text<span id=f class=f></span></span></div>
<div id=b style="contain:layout;margin:10px 25px;width:120px;height:40px"><div id=g class=f></div></div>`
	cases := []struct {
		id, decl string
		cb       bool // the fixed box (#f in #c, #g in #b) is placed in its parent
	}{
		{"c", "transform:rotate(10deg)", false},
		{"c", "translate:10px 10px", false},
		{"c", "will-change:transform", false},
		{"c", "perspective:100px", false},
		{"c", "filter:blur(1px)", true},
		{"c", "will-change:filter", true},
		{"b", "transform:rotate(10deg)", true},
		{"b", "filter:blur(1px)", true},
	}
	vp := Viewport{W: 300, H: 200, DPR: 1}
	for _, tc := range cases {
		doc := html.ParseString(page, html.ParseOptions{})
		r := style.NewResolver(doc)
		r.SetMedia(css.MediaEnv{Width: vp.W, Height: vp.H, DPR: 1})
		doc.AddObserver(r.NoteMutation)
		res := resource.Null{}
		tr := Layout(doc, r, res, vp)
		cur := tr
		doc.AddObserver(func(rec dom.MutationRecord) { cur.NoteMutation(rec) })
		el := doc.GetElementByID(tc.id)
		el.SetAttribute("style", tc.decl)
		kept := tr.RestylePaint([]*dom.Node{el})
		if !kept {
			if cur = Relayout(tr, doc, r, res, vp); cur == nil {
				t.Fatalf("%s %s: Relayout returned nil", tc.id, tc.decl)
			}
		}
		if d := treeDiff(cur, layoutWith(doc, r, res, vp, nil, nil, true)); d != "" {
			t.Errorf("#%s %s (RestylePaint kept the tree: %v): %s", tc.id, tc.decl, kept, d)
		}
		fid := "f"
		if tc.id == "b" {
			fid = "g"
		}
		bb, ok := cur.BorderBox(doc.GetElementByID(fid))
		if !ok {
			t.Fatalf("#%s %s: no box for #%s", tc.id, tc.decl, fid)
		}
		if inVP := bb.Min.X == 5 && bb.Min.Y == 5; inVP == tc.cb {
			t.Errorf("#%s %s: #%s at %v, containing block in its parent: %v", tc.id, tc.decl, fid, bb.Min, tc.cb)
		}
	}
}
