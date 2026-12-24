package layout

import (
	"bytes"
	"strings"
	"testing"

	"browser/gfx/text"
	"browser/resource"
)

// Fragments share the glyphs of their inline items (sliceGlyphs): these
// tests check that they do where they may (left-to-right text without
// tab stops or justification), that their glyphs are rebased all the
// same, and that glyphs a fragment shares are never written again (an
// earlier tree's fragments stay as they were when the text is broken
// into lines again).

// shareFrags returns the text fragments of the tree with their IFC roots.
func shareFrags(tr *Tree) (frs []*frag, roots []*Box) {
	walkBoxes(tr.Root, func(b *Box) bool {
		for _, ln := range b.lines {
			for _, fr := range ln.frags {
				if fr.kind == fragText && fr.gen == "" {
					frs = append(frs, fr)
					roots = append(roots, b)
				}
			}
		}
		return true
	})
	return frs, roots
}

// sharesItem reports whether fr's glyphs are part of the glyphs of an
// item of root's inline formatting context.
func sharesItem(fr *frag, root *Box) bool {
	if len(fr.glyphs) == 0 || root.ifc == nil {
		return false
	}
	for _, list := range [][]inlineItem{root.ifc.items, root.ifc.base} {
		for i := range list {
			g := list[i].glyphs
			for j := range g {
				if &g[j] == &fr.glyphs[0] {
					return true
				}
			}
		}
	}
	return false
}

func rebased(g text.Glyphs) bool {
	x := 0.0
	for i := range g {
		if g[i].X != x {
			return false
		}
		x += g[i].Advance
	}
	return true
}

const glyphSharePage = `<!doctype html><style>body{margin:0;font:16px/20px sans-serif} p{margin:0 0 8px}
#fl::first-line{font-size:24px} #j{text-align:justify} #pre{white-space:pre;tab-size:4} #w{overflow-wrap:anywhere}</style>
<div id="box" style="width:260px">
<p id="a">The quick brown fox jumps over the lazy dog and <b>keeps running</b> through <i>several lines of text</i> that wrap around.</p>
<p id="fl">A first line styled larger, followed by more words that fill a second and a third line of this paragraph.</p>
<p id="j">Justified text has spaces that grow on every line but the last one of the paragraph, which stays as it is.</p>
<p id="r" dir="rtl">שלום עולם זהו טקסט מימין לשמאל שנשבר לכמה שורות בתוך התיבה הצרה הזאת</p>
<p id="pre">a	tab	stops	here</p>
<p id="w">Supercalifragilisticexpialidocious pneumonoultramicroscopicsilicovolcanoconiosis</p>
</div>`

func TestFragmentsShareItemGlyphs(t *testing.T) {
	doc, r := incrDoc(glyphSharePage)
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	frs, roots := shareFrags(tr)
	if len(frs) < 40 {
		t.Fatalf("%d text fragments", len(frs))
	}
	shared, glyphs := map[string]int{}, 0
	for i, fr := range frs {
		if !rebased(fr.glyphs) {
			t.Errorf("fragment %d of #%s: glyphs not rebased to x=0", i, roots[i].Node.ID())
		}
		if cap(fr.glyphs) != len(fr.glyphs) {
			t.Errorf("fragment %d of #%s: glyphs have spare capacity (an append would write the item's glyphs)", i, roots[i].Node.ID())
		}
		id := roots[i].Node.ID()
		sh := sharesItem(fr, roots[i])
		if sh {
			shared[id]++
			glyphs += len(fr.glyphs)
		}
		switch id {
		case "a", "w":
			if !sh && len(fr.glyphs) > 0 {
				t.Errorf("#%s: fragment %d has its own copy of the glyphs", id, i)
			}
		case "r":
			if sh && fr.level%2 == 1 {
				t.Errorf("#r: a right-to-left fragment shares the (logical order) glyphs of its item")
			}
		case "pre":
			if sh {
				t.Errorf("#pre: a fragment with tab stops shares the glyphs of its item")
			}
		}
	}
	t.Logf("%d text fragments; sharing their item's glyphs: %v (%d glyphs)", len(frs), shared, glyphs)
	if shared["a"] < 10 || glyphs < 100 {
		t.Errorf("shared fragments: %v (%d glyphs)", shared, glyphs)
	}
	// justification changes advances, on copies: the items keep theirs
	j := tr.boxOf[doc.GetElementByID("j")]
	if len(j.lines) < 3 {
		t.Fatalf("#j has %d lines", len(j.lines))
	}
	for li, ln := range j.lines {
		for _, fr := range ln.frags {
			if fr.kind != fragText || len(fr.glyphs) == 0 {
				continue
			}
			if sh := sharesItem(fr, j); sh != (li == len(j.lines)-1) {
				t.Errorf("#j line %d: shares the item's glyphs: %v", li, sh)
			}
		}
	}
	for i := range j.ifc.items {
		it := &j.ifc.items[i]
		if it.kind != itText || len(it.glyphs) == 0 {
			continue
		}
		w := 0.0
		for _, g := range it.glyphs {
			w += g.Advance
		}
		if cw := it.cum[len(it.cum)-1]; w != cw {
			t.Errorf("#j item %d: advances sum to %v, cum says %v (justification wrote the item's glyphs)", i, w, cw)
		}
	}
}

func cloneGlyphs(frs []*frag) []text.Glyphs {
	out := make([]text.Glyphs, len(frs))
	for i, fr := range frs {
		out[i] = append(text.Glyphs(nil), fr.glyphs...)
	}
	return out
}

func TestSharedGlyphsNotRewritten(t *testing.T) {
	doc, r := incrDoc(glyphSharePage)
	vp := Viewport{W: 800, H: 600, DPR: 1}
	tr := Layout(doc, r, resource.Null{}, vp)
	box := doc.GetElementByID("box")
	// widths that break the lines elsewhere: #w breaks inside its
	// words (overflow-wrap: anywhere), so the parts of its item start
	// at other glyphs from one width to the next, in the same (carried)
	// inline formatting context
	wroot := tr.boxOf[doc.GetElementByID("w")]
	wifc := wroot.ifc
	copies := 0
	for step, style := range []string{"width:180px", "width:90px", "width:23px", "width:400px;text-align:justify", "width:171px", "width:260px;letter-spacing:1px", "width:260px", "width:55px"} {
		old, _ := shareFrags(tr)
		want := cloneGlyphs(old)
		var wg *text.Glyph
		if b := tr.boxOf[doc.GetElementByID("w")]; b != nil && b.ifc == wifc && wifc != nil && len(wifc.items) > 0 && len(wifc.items[0].glyphs) > 0 {
			wg = &wifc.items[0].glyphs[0]
		}
		box.SetAttribute("style", style)
		if step%2 == 1 {
			// a text change in one paragraph: the others are carried
			doc.GetElementByID("a").AppendChild(doc.CreateTextNode(" and more"))
		}
		tr = Relayout(tr, doc, r, resource.Null{}, vp)
		for i, fr := range old {
			if !glyphsSame(fr.glyphs, want[i]) {
				t.Fatalf("step %d (%s): the glyphs of fragment %d of the previous tree changed", step, style, i)
			}
		}
		if b := tr.boxOf[doc.GetElementByID("w")]; wg != nil && b != nil && b.ifc == wifc && &wifc.items[0].glyphs[0] != wg {
			copies++ // the carried context copied its glyphs before rebasing them
		}
		oracle := layoutWith(doc, r, resource.Null{}, vp, nil, nil, true)
		if d := treeDiff(tr, oracle); d != "" {
			t.Fatalf("step %d (%s): %s", step, style, d)
		}
		if !bytes.Equal(paintTree(tr, 800, 600), paintTree(oracle, 800, 600)) {
			t.Fatalf("step %d (%s): pixels differ", step, style)
		}
		frs, _ := shareFrags(tr)
		for i, fr := range frs {
			if !rebased(fr.glyphs) {
				t.Fatalf("step %d (%s): fragment %d not rebased", step, style, i)
			}
		}
	}
	if copies == 0 {
		t.Error("#w was never broken into other parts in a carried inline formatting context: the test checks nothing")
	}
}

// TestGlyphShareLayoutTwice: the same inline formatting context broken
// into lines several times in one layout (a flex item is measured, then
// laid out; ::first-line runs the lines again) ends with fragments whose
// glyphs are those of a single run.
func TestGlyphShareLayoutTwice(t *testing.T) {
	src := `<!doctype html><style>body{margin:0;font:16px/20px sans-serif} .f{display:flex;width:300px} .f>div{flex:1}
p::first-line{letter-spacing:3px}</style>
<div class="f"><div>` + strings.Repeat("measured then laid out ", 6) + `</div><div><p>` + strings.Repeat("first line and the rest ", 6) + `</p></div></div>`
	doc, r := incrDoc(src)
	vp := Viewport{W: 800, H: 600, DPR: 1}
	tr := Layout(doc, r, resource.Null{}, vp)
	frs, _ := shareFrags(tr)
	if len(frs) < 20 {
		t.Fatalf("%d text fragments", len(frs))
	}
	for i, fr := range frs {
		if !rebased(fr.glyphs) {
			t.Errorf("fragment %d not rebased", i)
		}
	}
	oracle := layoutWith(doc, r, resource.Null{}, vp, nil, nil, true)
	if d := treeDiff(tr, oracle); d != "" {
		t.Fatal(d)
	}
}

// TestInlineItemsExact: the items of an inline formatting context are
// kept in an array of their number (collectInline gathers them in a
// buffer of the layout pass), each context has its own, and the buffer
// leaves nothing of one context in another.
func TestInlineItemsExact(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>body{font:14px sans-serif;width:300px}</style>`)
	for i := 0; i < 40; i++ {
		sb.WriteString(`<p>`)
		for j := 0; j <= i%7; j++ {
			sb.WriteString(`word <b>bold <i>both</i></b> <span>שלום</span> `)
		}
		sb.WriteString(`</p>`)
	}
	// more items than the buffer holds, then small ones again
	sb.WriteString(`<p id="big">` + strings.Repeat(`<i>x</i> `, 2*maxItemBuf) + `</p><p>after <b>the</b> big one</p><p>and another</p>`)
	doc, r := incrDoc(sb.String())
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	seen := map[*inlineItem]*Box{}
	n := 0
	walkBoxes(tr.Root, func(b *Box) bool {
		d := b.ifc
		if d == nil || len(d.items) == 0 {
			return true
		}
		n++
		if c, l := cap(d.items), len(d.items); c-l > l/8 {
			t.Errorf("an inline formatting context keeps %d items in an array of %d", l, c)
		}
		if o := seen[&d.items[0]]; o != nil {
			t.Errorf("two inline formatting contexts share an array of items")
		}
		seen[&d.items[0]] = b
		for i := range d.items {
			it := &d.items[i]
			in := false
			for p := it.box; p != nil; p = p.Parent {
				if p == b {
					in = true
					break
				}
			}
			if !in {
				t.Fatalf("item %d of an inline formatting context is of a box outside it", i)
			}
		}
		return true
	})
	if n < 43 {
		t.Fatalf("%d inline formatting contexts", n)
	}
	if big := tr.boxOf[doc.GetElementByID("big")]; big.ifc == nil || len(big.ifc.items) < 2*maxItemBuf {
		t.Errorf("#big: items missing")
	}
}
