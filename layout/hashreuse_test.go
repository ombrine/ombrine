package layout

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/resource"
	"browser/style"
)

// Regression tests for reuse decisions that used to rest on weak hashes:
// the builder's subtree reuse and the carry-over compared 32-bit unseeded
// FNV signatures of attributes (collisions are found in about a second),
// and band hashes were unkeyed and skipped values nested deeper than 12
// reflection levels.

// oldAttrSig is the former 32-bit FNV attribute signature (attrSigs), kept
// here to brute-force colliding attribute values.
func oldAttrSig(n *dom.Node) uint32 {
	h := uint32(2166136261)
	f := func(h uint32, s string) uint32 {
		for i := 0; i < len(s); i++ {
			h ^= uint32(s[i])
			h *= 16777619
		}
		h ^= 0xff
		h *= 16777619
		return h
	}
	for i := range n.Attrs {
		a := &n.Attrs[i]
		if a.Namespace == "" {
			switch a.Name {
			case "class", "style", "id", "lang":
				continue
			}
		}
		h = f(f(f(h, a.Namespace), a.Name), a.Value)
	}
	return h
}

// oldSigPair finds two values v1 != v2 for which an element with
// attributes set by set(v) has the same former signature.
func oldSigPair(n *dom.Node, set func(v string), pfx1, pfx2 string) (string, string) {
	seen := map[uint32]string{}
	for i := 0; i < 1<<18; i++ {
		v := fmt.Sprintf("%s%06x", pfx1, i)
		set(v)
		seen[oldAttrSig(n)] = v
	}
	for i := 0; i < 1<<26; i++ {
		v := fmt.Sprintf("%s%07x", pfx2, i)
		set(v)
		if w, ok := seen[oldAttrSig(n)]; ok && w != v {
			return w, v
		}
	}
	panic("no collision")
}

// relayoutMatches applies mut and checks that Relayout gives the boxes and
// pixels of a fresh layout.
func relayoutMatches(t *testing.T, name, src string, mut func(doc *dom.Document)) {
	t.Helper()
	vp := Viewport{W: 400, H: 300, DPR: 1}
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	r.SetMedia(css.MediaEnv{Width: vp.W, Height: vp.H, DPR: 1})
	doc.AddObserver(r.NoteMutation)
	res := resource.Null{}
	tr := Layout(doc, r, res, vp)
	cur := tr
	doc.AddObserver(func(rec dom.MutationRecord) { cur.NoteMutation(rec) })
	tr = Relayout(tr, doc, r, res, vp) // settle
	cur = tr
	mut(doc)
	g := tr.guess()
	ntr := Relayout(tr, doc, r, res, vp)
	oracle := layoutWith(doc, r, res, vp, nil, g, true)
	d := treeDiff(ntr, oracle)
	if d == "" && !bytes.Equal(paintTree(ntr, int(vp.W), int(vp.H)), paintTree(oracle, int(vp.W), int(vp.H))) {
		d = "pixels differ"
	}
	if d != "" {
		t.Errorf("%s: stale relayout: %s", name, d)
	}
}

func TestRelayoutAttrSigCollision(t *testing.T) {
	src := `<!DOCTYPE html><body><div id=o><div><img id=im alt="%s"></div>` +
		`<table><tr><td id=td colspan="%s">a</td><td>b</td></tr><tr><td>c</td><td>d</td></tr></table></div>`
	probe := html.ParseString(fmt.Sprintf(src, "x", "1"), html.ParseOptions{})
	im, td := probe.GetElementByID("im"), probe.GetElementByID("td")
	a1, a2 := oldSigPair(im, func(v string) { im.SetAttribute("alt", v) }, "SAFE-", "EVIL-")
	c1, c2 := oldSigPair(td, func(v string) { td.SetAttribute("colspan", v) }, "1 ", "2 ")
	page := fmt.Sprintf(src, a1, c1)
	relayoutMatches(t, "alt", page, func(doc *dom.Document) { doc.GetElementByID("im").SetAttribute("alt", a2) })
	relayoutMatches(t, "colspan", page, func(doc *dom.Document) { doc.GetElementByID("td").SetAttribute("colspan", c2) })
}

// The former band hasher's word step (xor, multiply by an odd constant,
// xorshift) maps a bit-63 difference to bits 63 and 34 whatever the
// state: two words chosen that way collide for every seed and prefix.
func TestBandHasherNoStructuralCollision(t *testing.T) {
	for _, pre := range []uint64{0, 1, 0x123456789abcdef} {
		var a, b hasher
		a.reset()
		b.reset()
		a.wu(pre)
		b.wu(pre)
		a.wu(5)
		a.wu(7)
		b.wu(5 ^ 1<<63)
		b.wu(7 ^ (1<<63 | 1<<34))
		if a.Sum64() == b.Sum64() {
			t.Errorf("prefix %#x: crafted words collide", pre)
		}
	}
	// long inputs (several blocks) and their prefixes differ
	var a, b hasher
	a.reset()
	b.reset()
	for i := 0; i < 100; i++ {
		a.wu(uint64(i))
		b.wu(uint64(i))
	}
	if a.Sum64() != b.Sum64() {
		t.Error("equal inputs hash differently")
	}
	b.wu(0)
	if a.Sum64() == b.Sum64() {
		t.Error("a trailing zero word is not hashed")
	}
}

// bandsTrackPixels lays out src, applies mut, and reports an error when
// the painted scrolling layer changed but neither the band hashes nor the
// volatile items did (the embedder would keep stale cached bands).
func bandsTrackPixels(t *testing.T, name, src string, mut func(doc *dom.Document)) {
	t.Helper()
	vp := Viewport{W: 400, H: 300, DPR: 1}
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	r.SetMedia(css.MediaEnv{Width: vp.W, Height: vp.H, DPR: 1})
	doc.AddObserver(r.NoteMutation)
	res := resource.Null{}
	tr := Layout(doc, r, res, vp)
	cur := tr
	doc.AddObserver(func(rec dom.MutationRecord) { cur.NoteMutation(rec) })
	h0, v0 := tr.BandHashes(256), tr.VolatileItems()
	p0 := paintTree(tr, 400, 300)
	mut(doc)
	ntr := Relayout(tr, doc, r, res, vp)
	h1, v1 := ntr.BandHashes(256), ntr.VolatileItems()
	p1 := paintTree(ntr, 400, 300)
	if h0 != nil && reflect.DeepEqual(h0, h1) && reflect.DeepEqual(v0, v1) && !bytes.Equal(p0, p1) {
		t.Errorf("%s: pixels changed but band hashes and volatile items did not", name)
	}
}

func nestCalc(x string, n int) string {
	for i := 0; i < n; i++ {
		if i%2 == 0 {
			x = "max(0%, " + x + ")"
		} else {
			x = "min(100%, " + x + ")"
		}
	}
	return x
}

func TestBandHashDeepValues(t *testing.T) {
	setStyle := func(v string) func(doc *dom.Document) {
		return func(doc *dom.Document) { doc.GetElementByID("p").SetAttribute("style", v) }
	}
	page := func(st string) string {
		return `<!DOCTYPE html><body><div id=p style="` + st + `">text</div>`
	}
	base := "width:200px;height:100px;"
	for _, prop := range []string{
		"background:radial-gradient(circle at max(10%, %Vpx) 50%, red, blue)",
		"background:linear-gradient(90deg, red max(10%, %Vpx), blue)",
		"background:linear-gradient(red,blue) no-repeat;background-size:max(1%, %Vpx) 20px",
		"background:red;border-radius:max(1%, %Vpx)",
	} {
		a := base + strings.Replace(prop, "%V", "20", 1)
		b := base + strings.Replace(prop, "%V", "80", 1)
		bandsTrackPixels(t, prop, page(a), setStyle(b))
	}
	base += "background:linear-gradient(red,blue) no-repeat;background-size:20px 20px;"
	for _, n := range []int{1, 3, 8, 20} {
		for _, prop := range []string{"background-position:%s 0", "border-radius:%s", "background-size:%s 20px"} {
			a := base + strings.Replace(prop, "%s", nestCalc("calc(10px + 1%)", n), 1)
			b := base + strings.Replace(prop, "%s", nestCalc("calc(60px + 1%)", n), 1)
			bandsTrackPixels(t, fmt.Sprintf("%s depth %d", prop, n), page(a), setStyle(b))
		}
	}
}

// Media controls are painted from the controls attribute (paintReplaced)
// and media boxes are not volatile: the band hash must see the attribute.
func TestBandHashMediaControls(t *testing.T) {
	bandsTrackPixels(t, "video controls", `<!DOCTYPE html><body><video id=v width=200 height=100 style="background:#eee"></video>`,
		func(doc *dom.Document) { doc.GetElementByID("v").SetAttribute("controls", "") })
	bandsTrackPixels(t, "audio controls", `<!DOCTYPE html><body><audio id=v controls></audio>`,
		func(doc *dom.Document) { doc.GetElementByID("v").RemoveAttribute("controls") })
}
