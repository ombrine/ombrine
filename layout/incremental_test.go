package layout

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"image"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gomono"
)

// Differential tests of incremental layout: random DOM and style mutations
// are applied to documents, and after every step the tree produced by
// Relayout (reusing the previous tree) must be identical to a layout from
// scratch: same boxes, geometry, line boxes, fragments, glyphs, display
// list and pixels. The oracle starts from the same scrollbar guess as
// Relayout (the previous layout's scrollbars) and reuses nothing.

// treeDiff returns a description of the first difference between the
// incremental tree a and the oracle tree b ("" when identical).
func treeDiff(a, b *Tree) string {
	if (a == nil) != (b == nil) {
		return "nil tree"
	}
	if a == nil {
		return ""
	}
	if a.docW != b.docW || a.docH != b.docH {
		return fmt.Sprintf("document size %vx%v, want %vx%v", a.docW, a.docH, b.docW, b.docH)
	}
	if a.vsb != b.vsb {
		return fmt.Sprintf("viewport scrollbar %v, want %v", a.vsb, b.vsb)
	}
	ga, gb := map[*dom.Node]uint8{}, map[*dom.Node]uint8{}
	for n, v := range a.gutters {
		if v != 0 {
			ga[n] = v
		}
	}
	for n, v := range b.gutters {
		if v != 0 {
			gb[n] = v
		}
	}
	if !reflect.DeepEqual(ga, gb) {
		return fmt.Sprintf("gutters %v, want %v", ga, gb)
	}
	if d := treeLinks(a.Root); d != "" {
		return d
	}
	m := map[*Box]*Box{}
	if d := boxDiff(b.r, a.Root, b.Root, m, "root", 0); d != "" {
		return d
	}
	if d := fragDiff(b.r, a.Root, m); d != "" {
		return d
	}
	return dlDiff(a, b, m)
}

// styleDiffStr names the differing style fields (debugging output).
func styleDiffStr(a, b *css.ComputedStyle) string {
	if a == nil || b == nil {
		return "nil style"
	}
	var out []string
	for _, pair := range [][2]reflect.Value{{reflect.ValueOf(a.InheritedStyle), reflect.ValueOf(b.InheritedStyle)}, {reflect.ValueOf(a.ResetStyle), reflect.ValueOf(b.ResetStyle)}} {
		for i := 0; i < pair[0].NumField(); i++ {
			if !pair[0].Type().Field(i).IsExported() {
				continue
			}
			if !reflect.DeepEqual(pair[0].Field(i).Interface(), pair[1].Field(i).Interface()) {
				out = append(out, pair[0].Type().Field(i).Name)
			}
		}
	}
	if len(out) == 0 {
		return "other fields"
	}
	return strings.Join(out, ",")
}

// glyphsSame compares shaped glyphs; faces compare by family and style:
// the font database can answer a fallback lookup with another file of
// the same family later on (it loads fonts lazily), so a reused
// fragment may hold an equivalent face (same glyphs and advances, which
// are compared).
func glyphsSame(a, b []text.Glyph) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if !faceSame(x.Face, y.Face) {
			return false
		}
		x.Face, y.Face = nil, nil
		if x != y {
			return false
		}
	}
	return true
}

func faceSame(a, b text.Face) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || reflect.TypeOf(a) != reflect.TypeOf(b) {
		return false
	}
	return a.Family() == b.Family() && a.Weight() == b.Weight() && a.Style() == b.Style() && a.Stretch() == b.Stretch()
}

// styleSame compares computed values: every field but the cache
// bookkeeping (css.SameStyle) or, failing that and only for a style
// layout derived (derived: not the resolver's own style of the box's
// node, see resolverStyle), the computed values alone: inherited and reset properties, and inheritsReset (through
// css.DiffStyles), without the custom property set and the invalidation
// dependencies. The resolver changes both in place in a style it keeps
// (css.ComputedStyle.KeepDeps merges the dependencies of an equal
// recomputation, RebaseCustom gives it the parent's new custom
// properties in an inherited-only restyle, which the style change log
// does not record), so a style layout derived from it earlier (table
// wrapper and grid boxes, anonymous boxes) and carried keeps the older
// ones. Layout and painting read neither: values using var() are
// substituted in the computed values compared here
// (FuzzIncremental hash-b-custom-property-reinherit: `.inh{--w:inherit}`
// added to a table whose parent has no --w; 87701b7413458891: --w2 set
// on an ancestor of an anonymous block).
//
// A box whose fresh style is the resolver's own must carry the same
// style (both trees share the resolver): one differing only in Custom is
// a stale carried pointer.
func styleSame(a, b *css.ComputedStyle, derived bool) bool {
	if css.SameStyle(a, b) {
		return true
	}
	if !derived || a == nil || b == nil {
		return false
	}
	if !reflect.DeepEqual(a.InheritedStyle, b.InheritedStyle) || !reflect.DeepEqual(a.ResetStyle, b.ResetStyle) {
		return false
	}
	x := *b
	x.Custom = a.Custom
	return css.DiffStyles(a, &x) == 0
}

// resolverStyle reports whether cs is the style the resolver gives box
// b's node (or pseudo-element), not one layout derived from it
// (anonymous boxes, table wrapper and grid boxes, propagated or
// logicalized copies).
func resolverStyle(r *style.Resolver, b *Box, cs *css.ComputedStyle) bool {
	if r == nil || b == nil || b.Node == nil || b.anon || cs == nil {
		return false
	}
	if b.pseudo != css.PseudoNone {
		return b.Node.Type == dom.ElementNode && r.PseudoStyle(b.Node, b.pseudo) == cs
	}
	return r.Style(b.Node) == cs
}

func boxName(b *Box) string {
	if b == nil {
		return "<nil>"
	}
	s := fmt.Sprintf("kind%d", b.kind)
	if b.anon {
		s += " anon"
	}
	if b.pseudo != css.PseudoNone {
		s += fmt.Sprintf(" pseudo%d", b.pseudo)
	}
	if b.Node != nil {
		if b.Node.Type == dom.ElementNode {
			s += " <" + b.Node.LocalName
			if id := b.Node.ID(); id != "" {
				s += " #" + id
			}
			s += ">"
		} else {
			s += fmt.Sprintf(" %q", truncate(b.Node.Data, 20))
		}
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func boxDiff(r *style.Resolver, a, b *Box, m map[*Box]*Box, path string, depth int) string {
	if (a == nil) != (b == nil) {
		return fmt.Sprintf("%s: box %s, want %s", path, boxName(a), boxName(b))
	}
	if a == nil {
		return ""
	}
	m[a] = b
	path += " > " + boxName(a)
	if depth > 40 {
		path = "..." + path[len(path)-200:]
	}
	type cmp struct {
		name string
		x, y any
	}
	cs := []cmp{
		{"node", a.Node, b.Node}, {"kind", a.kind, b.kind}, {"pseudo", a.pseudo, b.pseudo}, {"anon", a.anon, b.anon},
		{"inline", a.inline, b.inline}, {"float", a.float, b.float}, {"abspos", a.abspos, b.abspos},
		{"text", a.text, b.text}, {"domOff", a.domOff(), b.domOff()}, {"symbol", a.symbol, b.symbol},
		{"X", a.X, b.X}, {"Y", a.Y, b.Y}, {"W", a.W, b.W}, {"H", a.H, b.H},
		{"margin", a.margin, b.margin}, {"border", a.border, b.border}, {"padding", a.padding, b.padding},
		{"hasBase", a.hasBase, b.hasBase}, {"sbW", a.sbW(), b.sbW()}, {"sbH", a.sbH(), b.sbH()},
		{"scrollW", a.scrollW(), b.scrollW()}, {"scrollH", a.scrollH(), b.scrollH()}, {"ovfl", a.ovfl, b.ovfl},
		{"rel", pt(a.rel()), pt(b.rel())}, {"ax", a.ax, b.ax}, {"ay", a.ay, b.ay},
		{"sc", a.sc, b.sc}, {"vert", a.vert, b.vert}, {"mc", a.mc() != nil, b.mc() != nil},
		{"lines", len(a.lines), len(b.lines)}, {"kids", len(a.Kids), len(b.Kids)}, {"marker", a.marker() != nil, b.marker() != nil},
		{"gridCols", gridCols(a), gridCols(b)}, {"gridRows", gridRows(a), gridRows(b)}, {"colSpan", a.colSpan, b.colSpan},
	}
	if a.hasBase {
		cs = append(cs, cmp{"baseline", a.baseline, b.baseline})
	}
	if a.abspos {
		cs = append(cs, cmp{"static", pt(a.static()), pt(b.static())})
	}
	if a.repl != nil && b.repl != nil {
		cs = append(cs, cmp{"repl", [4]float64{a.repl.natW, a.repl.natH, a.repl.ratio, 0}, [4]float64{b.repl.natW, b.repl.natH, b.repl.ratio, 0}},
			cmp{"label", a.repl.label, b.repl.label})
	}
	for _, c := range cs {
		if !reflect.DeepEqual(c.x, c.y) {
			return fmt.Sprintf("%s: %s = %v, want %v", path, c.name, c.x, c.y)
		}
	}
	if !styleSame(a.Style, b.Style, !resolverStyle(r, b, b.Style)) {
		return fmt.Sprintf("%s: style differs", path)
	}
	for i, ln := range a.lines {
		o := b.lines[i]
		if ln.x != o.x || ln.y != o.y || ln.w != o.w || ln.h != o.h || ln.baseline != o.baseline || ln.width != o.width ||
			ln.hasContent != o.hasContent || ln.ellX1 != o.ellX1 || len(ln.frags) != len(o.frags) {
			return fmt.Sprintf("%s: line %d = %+v, want %+v", path, i, *ln, *o)
		}
	}
	for i := range a.Kids {
		if d := boxDiff(r, a.Kids[i], b.Kids[i], m, path, depth+1); d != "" {
			return d
		}
	}
	return boxDiff(r, a.marker(), b.marker(), m, path+" (marker)", depth+1)
}

// treeLinks checks the box tree's structure: every box once, Parent
// consistent with its position.
func treeLinks(root *Box) string {
	if root == nil {
		return ""
	}
	seen := map[*Box]bool{}
	var walk func(b *Box, path string) string
	walk = func(b *Box, path string) string {
		if seen[b] {
			return path + ": box appears twice"
		}
		seen[b] = true
		kids := b.Kids
		if b.marker() != nil {
			kids = append(kids[:len(kids):len(kids)], b.marker())
		}
		for _, k := range kids {
			p := path + " > " + boxName(k)
			if k.Parent != b {
				return fmt.Sprintf("%s: Parent is %s", p, boxName(k.Parent))
			}
			if d := walk(k, p); d != "" {
				return d
			}
		}
		return ""
	}
	return walk(root, "root")
}

// fragDiff compares the fragments of every line (after boxDiff mapped the
// boxes).
func fragDiff(r *style.Resolver, root *Box, m map[*Box]*Box) string {
	var out string
	walkBoxes(root, func(a *Box) bool {
		if out != "" {
			return false
		}
		b := m[a]
		for i, ln := range a.lines {
			for j, fa := range ln.frags {
				fb := b.lines[i].frags[j]
				where := fmt.Sprintf("%s line %d frag %d", boxName(a), i, j)
				if (fa.box == nil) != (fb.box == nil) || fa.box != nil && m[fa.box] != fb.box {
					out = fmt.Sprintf("%s: box %s, want %s", where, boxName(fa.box), boxName(fb.box))
					return false
				}
				if fa.kind != fb.kind || fa.x != fb.x || fa.y != fb.y || fa.w != fb.w || fa.h != fb.h || fa.baseline != fb.baseline ||
					fa.startEdge != fb.startEdge || fa.endEdge != fb.endEdge || fa.level != fb.level || fa.gen != fb.gen ||
					fa.symbol != fb.symbol || fa.start != fb.start || fa.end != fb.end || fa.item != fb.item || fa.cbase != fb.cbase {
					out = fmt.Sprintf("%s: %+v, want %+v", where, *fa, *fb)
					return false
				}
				if !glyphsSame(fa.glyphs, fb.glyphs) {
					out = fmt.Sprintf("%s (y=%v, box %s): glyphs differ: %d glyphs, want %d", where, a.Y, boxName(fa.box), len(fa.glyphs), len(fb.glyphs))
					for k := 0; k < len(fa.glyphs) && k < len(fb.glyphs); k++ {
						if !reflect.DeepEqual(fa.glyphs[k], fb.glyphs[k]) {
							out += fmt.Sprintf("; first at %d: %+v, want %+v", k, fa.glyphs[k], fb.glyphs[k])
							if fx, fy := fa.glyphs[k].Face, fb.glyphs[k].Face; fx != nil && fy != nil {
								out += fmt.Sprintf(" (faces %s %d %v %d, want %s %d %v %d)", fx.Family(), fx.Weight(), fx.Style(), fx.Stretch(), fy.Family(), fy.Weight(), fy.Style(), fy.Stretch())
							}
							break
						}
					}
					return false
				}
				if (fa.font == nil) != (fb.font == nil) || fa.font != nil && (!sameFace(fa.font.face, fb.font.face) || fa.font.size != fb.font.size || fa.font.ascent != fb.font.ascent) {
					out = where + ": font differs"
					return false
				}
				if !styleSame(fa.style, fb.style, !resolverStyle(r, fb.box, fb.style)) {
					out = where + ": style differs: " + styleDiffStr(fa.style, fb.style)
					return false
				}
				if len(fa.decos) != len(fb.decos) {
					out = where + ": decorations differ"
					return false
				}
				for k := range fa.decos {
					da, db := fa.decos[k], fb.decos[k]
					da.font, db.font = nil, nil
					if da != db {
						out = fmt.Sprintf("%s: decoration %+v, want %+v", where, da, db)
						return false
					}
				}
			}
		}
		return true
	})
	return out
}

func dlDiff(a, b *Tree, m map[*Box]*Box) string {
	if (a.displayList() == nil) != (b.displayList() == nil) {
		return "display list missing"
	}
	if a.dl == nil {
		return ""
	}
	ia, ib := a.dl.items, b.dl.items
	if len(ia) != len(ib) {
		return fmt.Sprintf("display list has %d items, want %d", len(ia), len(ib))
	}
	for i := range ia {
		x, y := &ia[i], &ib[i]
		if x.kind != y.kind || x.rect != y.rect || x.ox != y.ox || x.oy != y.oy || x.hit != y.hit || x.opacity != y.opacity ||
			(x.box == nil) != (y.box == nil) || x.box != nil && m[x.box] != y.box {
			return fmt.Sprintf("display item %d: kind %d %v box %s, want kind %d %v box %s", i, x.kind, x.rect, boxName(x.box), y.kind, y.rect, boxName(y.box))
		}
		// effect values and ink margins (memoized in the items: patched
		// in place by RestylePaint) and world matrices
		if x.blend != y.blend || x.mask != y.mask || !reflect.DeepEqual(x.filters, y.filters) || inkMargin(x) != inkMargin(y) {
			return fmt.Sprintf("display item %d (box %s): effects or ink differ: blend %v mask %v filters %v ink %v, want %v %v %v %v",
				i, boxName(x.box), x.blend, x.mask, x.filters, inkMargin(x), y.blend, y.mask, y.filters, inkMargin(y))
		}
		if mx, my := x.sp.worldMatrix(a.nextGen()), y.sp.worldMatrix(b.nextGen()); mx != my {
			return fmt.Sprintf("display item %d (box %s): world matrix %v, want %v", i, boxName(x.box), mx, my)
		}
	}
	return ""
}

func paintTree(t *Tree, w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	c := gfx.NewCanvas(img)
	t.Paint(c, geom.RectXYWH(0, 0, float64(w), float64(h)))
	return img.Pix
}

// ---------------------------------------------------------------------------
// mutations

var incrProps = append([]string{
	"color:red", "color:blue", "background:yellow", "outline:3px solid red", "opacity:.3", "transform:translate(5px,3px)",
	"width:37px", "width:120px", "height:22px", "height:auto", "margin-left:13px", "padding:7px", "font-size:21px",
	"display:none", "display:block", "display:inline-block", "position:relative;top:3px", "position:absolute;top:0;left:9px",
	"float:right;width:40px", "line-height:30px", "border:2px solid", "min-height:50px", "max-width:60%", "text-decoration:underline",
	"overflow:auto;height:40px", "overflow:hidden;width:80px", "contain:layout", "contain:strict;width:50px;height:50px",
	"flex:1 1 50px", "flex-direction:column", "order:2", "align-self:center", "grid-column:1/3", "white-space:nowrap",
	"letter-spacing:2px", "text-indent:10px", "vertical-align:middle", "visibility:hidden", "z-index:3",
}, randProps...)

// incrPaintProps are paint-level declarations (css.StylePaint).
var incrPaintProps = []string{
	"color:red", "color:#0a0", "background-color:yellow", "background:linear-gradient(red,blue)", "outline:2px solid blue",
	"opacity:.5", "opacity:1", "transform:translate(3px,4px)", "transform:rotate(10deg)", "visibility:hidden", "visibility:visible",
	"box-shadow:0 0 4px black", "filter:blur(1px)", "border-color:green", "text-shadow:1px 1px red", "cursor:pointer",
	"mix-blend-mode:multiply", "isolation:isolate",
}

// paintStep appends paint-level declarations to the inline style of a
// few elements and returns them.
func (m *mutator) paintStep(rng *rand.Rand) ([]*dom.Node, string) {
	els, _ := m.nodes()
	if len(els) == 0 {
		return nil, "no paint step"
	}
	var out []*dom.Node
	var desc []string
	for i := 0; i < 1+rng.Intn(2); i++ {
		el := els[rng.Intn(len(els))]
		old, _ := el.GetAttribute("style")
		v := incrPaintProps[rng.Intn(len(incrPaintProps))]
		el.SetAttribute("style", old+";"+v)
		out = append(out, el)
		desc = append(desc, fmt.Sprintf("<%s> += %q", el.LocalName, v))
	}
	return out, "paint: " + strings.Join(desc, ", ")
}

var incrTags = []string{"div", "span", "p", "b", "li", "img", "br", "a", "em", "section", "button", "input", "table", "td", "ul"}

var incrWords = []string{"hello", "world", "a much longer piece of text that wraps around", "x", "", " ", "שלום", "日本語", "\n", "averyveryverylongwordwithoutanybreaks"}

type mutator struct {
	rng     *rand.Rand
	doc     *dom.Document
	classes []string
}

func newMutator(rng *rand.Rand, doc *dom.Document) *mutator {
	m := &mutator{rng: rng, doc: doc}
	seen := map[string]bool{}
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode {
			for _, c := range n.ClassList() {
				if !seen[c] {
					seen[c] = true
					m.classes = append(m.classes, c)
				}
			}
		}
		return true
	})
	sort.Strings(m.classes)
	m.classes = append(m.classes, "x", "zz-new")
	return m
}

// nodes returns the body's descendants (elements and text).
func (m *mutator) nodes() (els, texts []*dom.Node) {
	body := m.doc.Body()
	if body == nil {
		body = m.doc.DocumentElement()
	}
	if body == nil {
		return nil, nil
	}
	body.Walk(func(n *dom.Node) bool {
		switch n.Type {
		case dom.ElementNode:
			if n.IsHTMLElement("script") || n.IsHTMLElement("style") {
				return false
			}
			els = append(els, n)
		case dom.TextNode:
			texts = append(texts, n)
		}
		return true
	})
	return els, texts
}

func (m *mutator) newElement() *dom.Node {
	tag := incrTags[m.rng.Intn(len(incrTags))]
	e := m.doc.CreateElement(tag)
	if m.rng.Intn(2) == 0 {
		e.SetAttribute("style", m.props(1+m.rng.Intn(3)))
	}
	if m.rng.Intn(3) == 0 && len(m.classes) > 0 {
		e.SetAttribute("class", m.classes[m.rng.Intn(len(m.classes))])
	}
	if tag == "img" {
		e.SetAttribute("width", strconv.Itoa(5+m.rng.Intn(60)))
		e.SetAttribute("height", strconv.Itoa(5+m.rng.Intn(40)))
		e.SetAttribute("alt", "alt text")
	}
	if tag != "img" && tag != "br" && tag != "input" {
		_ = e.AppendChild(m.doc.CreateTextNode(incrWords[m.rng.Intn(len(incrWords))]))
	}
	return e
}

func (m *mutator) props(n int) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteString(incrProps[m.rng.Intn(len(incrProps))])
		sb.WriteByte(';')
	}
	return sb.String()
}

// mutate applies one random mutation and returns its description.
func (m *mutator) mutate() string {
	els, texts := m.nodes()
	if len(els) == 0 {
		body := m.doc.Body()
		if body == nil {
			return "none"
		}
		_ = body.AppendChild(m.newElement())
		return "append to empty body"
	}
	el := els[m.rng.Intn(len(els))]
	name := el.LocalName
	switch k := m.rng.Intn(20); {
	case k < 5:
		v := m.props(1 + m.rng.Intn(3))
		el.SetAttribute("style", v)
		return fmt.Sprintf("<%s>.style = %q", name, v)
	case k < 6:
		el.RemoveAttribute("style")
		return fmt.Sprintf("<%s> remove style", name)
	case k < 9:
		c := m.classes[m.rng.Intn(len(m.classes))]
		el.SetAttribute("class", c)
		return fmt.Sprintf("<%s>.class = %q", name, c)
	case k < 11:
		n := m.newElement()
		ref := els[m.rng.Intn(len(els))]
		if m.rng.Intn(2) == 0 {
			_ = ref.AppendChild(n)
		} else if ref.Parent != nil {
			_ = ref.Parent.InsertBefore(n, ref)
		}
		return fmt.Sprintf("insert <%s> near <%s>", n.LocalName, ref.LocalName)
	case k < 13:
		if el.Parent != nil {
			_ = el.Parent.RemoveChild(el)
		}
		return fmt.Sprintf("remove <%s>", name)
	case k < 14:
		to := els[m.rng.Intn(len(els))]
		if to != el && !isAncestorNode(el, to) && el.Parent != nil {
			_ = el.Parent.RemoveChild(el)
			_ = to.AppendChild(el)
			return fmt.Sprintf("move <%s> into <%s>", name, to.LocalName)
		}
		return "noop move"
	case k < 17:
		if len(texts) > 0 {
			tn := texts[m.rng.Intn(len(texts))]
			w := incrWords[m.rng.Intn(len(incrWords))]
			if m.rng.Intn(2) == 0 {
				tn.SetData(tn.Data + " " + w)
			} else {
				tn.SetData(w)
			}
			return fmt.Sprintf("text = %q", truncate(tn.Data, 30))
		}
		_ = el.AppendChild(m.doc.CreateTextNode("new text"))
		return "append text"
	case k < 18:
		attrs := [][2]string{{"width", "33"}, {"height", "17"}, {"colspan", "2"}, {"lang", "ar"}, {"lang", "ja"}, {"hidden", ""},
			{"dir", "rtl"}, {"open", ""}, {"size", "5"}, {"title", "t"}, {"data-x", "1"}, {"start", "4"}, {"value", "v"}}
		a := attrs[m.rng.Intn(len(attrs))]
		if el.HasAttribute(a[0]) && m.rng.Intn(2) == 0 {
			el.RemoveAttribute(a[0])
			return fmt.Sprintf("<%s> remove %s", name, a[0])
		}
		el.SetAttribute(a[0], a[1])
		return fmt.Sprintf("<%s>.%s = %q", name, a[0], a[1])
	default:
		// several small changes at once
		for i := 0; i < 3; i++ {
			e := els[m.rng.Intn(len(els))]
			e.SetAttribute("style", m.props(1))
		}
		return "3 style writes"
	}
}

func isAncestorNode(a, n *dom.Node) bool {
	for p := n; p != nil; p = p.Parent {
		if p == a {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// harness

type incrStats struct {
	steps, carried, unstable, restyled, reused int
}

// runIncremental applies steps random mutations to the document src and
// checks Relayout against the oracle after each. It returns the first
// failure ("" if none).
func runIncremental(src string, seed int64, steps int, vp Viewport, paint bool, st *incrStats) string {
	rng := rand.New(rand.NewSource(seed))
	// paint-only steps draw from their own source: with
	// LAYOUT_INCR_NOPAINT set, the other steps are those of runs made
	// before they existed (lab replays)
	prng := rand.New(rand.NewSource(seed ^ 0x5eed))
	crng := rand.New(rand.NewSource(seed ^ 0xc7e1))
	noPaint := os.Getenv("LAYOUT_INCR_NOPAINT") != ""
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	r.SetMedia(css.MediaEnv{Width: vp.W, Height: vp.H, DPR: 1})
	doc.AddObserver(r.NoteMutation)
	res := resource.Null{}
	tr := Layout(doc, r, res, vp)
	if tr.err != nil {
		return fmt.Sprintf("initial layout: %v", tr.err)
	}
	// inter-pass reuse of a single Layout against a fresh layout
	if d := treeDiff(tr, layoutWith(doc, r, res, vp, nil, nil, true)); d != "" {
		return "initial layout: " + d
	}
	var cur *Tree = tr
	// trG is the scrollbar guess tr was laid out from (the layout of a
	// document may depend on it: the oracle starts from the same one)
	var trG *layoutGuess
	doc.AddObserver(func(rec dom.MutationRecord) { cur.NoteMutation(rec) })
	m := newMutator(rng, doc)
	var log []string
	for s := 0; s < steps; s++ {
		if !noPaint && prng.Intn(4) == 0 {
			// paint-only change: updated in place when possible
			// (RestylePaint, the engine's hover path)
			els, desc := m.paintStep(prng)
			log = append(log, fmt.Sprintf("step %d: %s", s, desc))
			if len(els) > 0 && tr.RestylePaint(els) {
				oracle := layoutWith(doc, r, res, vp, nil, trG, true)
				d := treeDiff(tr, oracle)
				if d != "" {
					// classic scrollbars make layout depend on the guess
					// it starts from, and a document can have two stable
					// layouts (with a viewport scrollbar the content is
					// taller and needs it, without it fits). Kept in place,
					// tr is also what a Relayout of tr (its own guess)
					// would give: either one is a from-scratch layout
					if o2 := layoutWith(doc, r, res, vp, nil, tr.guess(), true); treeDiff(tr, o2) == "" {
						oracle, d = o2, ""
					}
				}
				if d != "" && treeDiff(layoutWith(doc, r, res, vp, nil, trG, true), oracle) != "" {
					if st != nil {
						st.unstable++
					}
					return "" // no stable layout (see below)
				}
				if d == "" && paint && !bytes.Equal(paintTree(tr, int(vp.W), int(vp.H)), paintTree(oracle, int(vp.W), int(vp.H))) {
					d = "pixels differ"
				}
				if d != "" {
					if len(log) > 12 {
						log = log[len(log)-12:]
					}
					return fmt.Sprintf("step %d (RestylePaint): %s\nmutations:\n  %s", s, d, strings.Join(log, "\n  "))
				}
				if st != nil {
					st.steps++
					st.restyled++
				}
				continue
			}
		} else {
			n := 1 + rng.Intn(3)
			for i := 0; i < n; i++ {
				log = append(log, fmt.Sprintf("step %d: %s", s, m.mutate()))
			}
			// form control state (not a DOM mutation), from its own source
			if crng.Intn(3) == 0 {
				if d := controlStep(crng, m); d != "" {
					log = append(log, fmt.Sprintf("step %d: %s", s, d))
				}
			}
		}
		g := tr.guess()
		if incrTrace != nil {
			incrTrace(s, doc, tr, nil, nil)
		}
		ntr := Relayout(tr, doc, r, res, vp)
		if ntr == nil {
			return "Relayout returned nil"
		}
		if ntr.err != nil {
			return fmt.Sprintf("step %d: %v", s, ntr.err)
		}
		oracle := layoutWith(doc, r, res, vp, nil, g, true)
		if incrTrace != nil {
			incrTrace(s, doc, tr, ntr, oracle)
		}
		d := treeDiff(ntr, oracle)
		if d != "" && treeDiff(layoutWith(doc, r, res, vp, nil, g, true), oracle) != "" {
			// the document has no stable layout (container queries
			// whose sizes do not converge within maxContainerPasses:
			// each layout starts from the resolver's container sizes
			// left by the previous one), so there is nothing to compare
			if st != nil {
				st.unstable++
			}
			return ""
		}
		if d == "" && paint {
			if !bytes.Equal(paintTree(ntr, int(vp.W), int(vp.H)), paintTree(oracle, int(vp.W), int(vp.H))) {
				d = "pixels differ"
			}
		}
		if d != "" {
			if len(log) > 12 {
				log = log[len(log)-12:]
			}
			return fmt.Sprintf("step %d: %s\nmutations:\n  %s", s, d, strings.Join(log, "\n  "))
		}
		if st != nil {
			st.steps++
			st.carried += ntr.carried
			st.reused += ntr.reused
		}
		tr = ntr
		cur = ntr
		trG = g
	}
	return ""
}

// controlStep changes the state of a random form control (value,
// checkedness, selectedness: no mutation record) and returns its
// description ("" when there is none).
func controlStep(rng *rand.Rand, m *mutator) string {
	els, _ := m.nodes()
	var ctls []*dom.Node
	for _, e := range els {
		if e.IsHTMLElement("input") || e.IsHTMLElement("textarea") || e.IsHTMLElement("select") {
			ctls = append(ctls, e)
		}
	}
	if len(ctls) == 0 {
		return ""
	}
	c := ctls[rng.Intn(len(ctls))]
	switch {
	case c.IsHTMLElement("select"):
		opts := c.Options()
		if len(opts) == 0 {
			return ""
		}
		i := rng.Intn(len(opts))
		c.SetSelectedIndex(i)
		return fmt.Sprintf("<select>.selectedIndex = %d", i)
	case rng.Intn(3) == 0:
		c.SetChecked(!c.Checked())
		return "<input>.checked toggled"
	default:
		v := incrWords[rng.Intn(len(incrWords))]
		_ = c.SetValue(v)
		return fmt.Sprintf("<%s>.value = %q", c.LocalName, v)
	}
}

// controlsPage: product cards with form controls (an add-to-basket
// submit input, a quantity select, a text field) in a wrapping flex grid.
func controlsPage(n int) string {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>
body{font:13px sans-serif;margin:8px}
.grid{display:flex;flex-wrap:wrap;gap:8px}
.card{width:180px;border:1px solid #ddd;padding:6px}
.btn{position:relative;display:inline-block;background:#fd0;border-radius:8px}
.btn input{position:absolute;inset:0;opacity:.01}
input[type=text]{width:120px}
</style><form><div class="grid">`)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, `<div class="card"><div class="t">Item %d</div><span class="btn"><input type="submit" value="Add %d"><span>Add to basket</span></span>`, i, i)
		switch i % 4 {
		case 0:
			sb.WriteString(`<select><option>1</option><option>2</option><option>a longer quantity</option></select>`)
		case 1:
			sb.WriteString(`<input type="text" placeholder="note"><label><input type="checkbox"> gift</label>`)
		case 2:
			sb.WriteString(`<textarea rows="2" placeholder="review"></textarea>`)
		default:
			sb.WriteString(`<input type="radio" name="r"><input type="range"><input type="color">`)
		}
		sb.WriteString(`</div>`)
	}
	sb.WriteString(`</div></form>`)
	return sb.String()
}

// collapsePage: border-collapse tables (with differing cell, row, column
// and table borders, spans and a nested table) between paragraphs.
func collapsePage(n int) string {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>
body{font:13px sans-serif;margin:8px}
table{border-collapse:collapse;border:3px solid #333;margin:6px 0}
td,th{border:1px solid #999;padding:2px 4px}
tr.hot td{border-bottom:4px double red}
col.w{border-left:5px solid blue}
td.thick{border:6px groove green}
table.sep{border-collapse:separate;border-spacing:2px}
</style>`)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, `<p>Paragraph %d before the table.</p><table><colgroup><col><col class="w"><col></colgroup><thead><tr><th>A</th><th>B</th><th>C</th></tr></thead><tbody>`, i)
		for r := 0; r < 4; r++ {
			cls := ""
			if r == 1 {
				cls = ` class="hot"`
			}
			fmt.Fprintf(&sb, `<tr%s><td>r%dc0</td><td class="%s">r%d c1 text</td><td>`, cls, r, map[bool]string{true: "thick"}[r == 2], r)
			if r == 3 && i%2 == 0 {
				sb.WriteString(`<table class="sep"><tr><td>in</td><td>ner</td></tr></table>`)
			} else {
				fmt.Fprintf(&sb, `%d`, r*i)
			}
			sb.WriteString(`</td></tr>`)
		}
		sb.WriteString(`<tr><td colspan="2">span</td><td rowspan="1">end</td></tr></tbody></table>`)
	}
	return sb.String()
}

// A border-collapse table in which nothing changed is reused as a whole
// (its cells take their borders from their neighbours: never one by one).
func TestCollapseTableReuse(t *testing.T) {
	doc, r := incrDoc(collapsePage(4))
	vp := Viewport{W: 800, H: 600, DPR: 1}
	tr := Layout(doc, r, resource.Null{}, vp)
	var tables, ps []*dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if n.IsHTMLElement("table") && n.Parent != nil && n.Parent.IsHTMLElement("body") {
			tables = append(tables, n)
		}
		if n.IsHTMLElement("p") {
			ps = append(ps, n)
		}
		return true
	})
	check := func(what string) {
		t.Helper()
		oracle := layoutWith(doc, r, resource.Null{}, vp, nil, nil, true)
		if d := treeDiff(tr, oracle); d != "" {
			t.Fatalf("%s: %s", what, d)
		}
		if !bytes.Equal(paintTree(tr, 800, 600), paintTree(oracle, 800, 600)) {
			t.Fatalf("%s: pixels differ", what)
		}
	}
	before := tr.boxOf[tables[2]]
	ps[0].FirstChild.SetData("Changed paragraph text that is a good deal longer and wraps onto another line at this width, or two.")
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	if tr.boxOf[tables[2]] != before {
		t.Fatalf("unchanged collapse table not reused")
	}
	check("outside")
	// a change inside a table: its cells' borders are resolved again
	var cell *dom.Node
	tables[1].Walk(func(n *dom.Node) bool {
		if cell == nil && n.IsHTMLElement("td") {
			cell = n
		}
		return true
	})
	cell.SetAttribute("style", "border:7px solid orange")
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	check("cell border")
	cell.SetAttribute("style", "")
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	check("cell border removed")
	tables[3].SetAttribute("style", "width:500px")
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	check("table width")
	doc.Body().SetAttribute("style", "margin:20px")
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	check("body margin")
}

// incrTrace observes runIncremental (debugging): before each Relayout
// (ntr == nil) and after it.
var incrTrace func(step int, doc *dom.Document, prev, ntr, oracle *Tree)

// incrPages returns the documents of the differential tests.
func incrPages(t testing.TB) map[string]string {
	pages := map[string]string{"cards": cardsPage(40), "controls": controlsPage(24), "collapse": collapsePage(6)}
	files, _ := filepath.Glob("testdata/*.html")
	more, _ := filepath.Glob("../testdata/oracle/*/*.html")
	files = append(files, more...)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil || len(b) > 200_000 {
			continue
		}
		pages[f] = string(b)
	}
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 20; i++ {
		pages[fmt.Sprintf("random%d", i)] = randomDoc(rng)
	}
	return pages
}

func pt(x, y float64) [2]float64 { return [2]float64{x, y} }

func gridCols(b *Box) []float64 {
	if b.grid() == nil {
		return nil
	}
	return b.grid().cols
}

func gridRows(b *Box) []float64 {
	if b.grid() == nil {
		return nil
	}
	return b.grid().rows
}

func TestIncrementalDifferential(t *testing.T) {
	steps := 8
	stride := 1
	if testing.Short() {
		steps, stride = 4, 4
	}
	if s := os.Getenv("LAYOUT_INCR_STEPS"); s != "" {
		steps, _ = strconv.Atoi(s)
	}
	base, _ := strconv.ParseInt(os.Getenv("LAYOUT_INCR_SEED"), 10, 64)
	pages := incrPages(t)
	names := make([]string, 0, len(pages))
	for n := range pages {
		names = append(names, n)
	}
	sort.Strings(names)
	var st incrStats
	fails := 0
	only := os.Getenv("LAYOUT_INCR_PAGE")
	for i, name := range names {
		if i%stride != 0 && only == "" || only != "" && !strings.Contains(name, only) {
			continue
		}
		vp := Viewport{W: 400, H: 300, DPR: 1}
		if d := runIncremental(pages[name], base+int64(i)+1, steps, vp, i%3 == 0, &st); d != "" {
			t.Errorf("%s: %s", name, d)
			if fails++; fails > 10 {
				t.Fatal("too many failures")
			}
		}
	}
	t.Logf("%d pages, %d steps, %d subtrees carried (%d not rebuilt), %d paint-only updates in place, %d runs without a stable layout", len(names), st.steps, st.carried, st.reused, st.restyled, st.unstable)
}

// incrPageRing orders page names by a hash of the name, for
// incrPageByKey.
func incrPageRing(pages map[string]string) (keys []uint32, names []string) {
	names = make([]string, 0, len(pages))
	for n := range pages {
		names = append(names, n)
	}
	key := func(n string) uint32 { h := fnv.New32a(); h.Write([]byte(n)); return h.Sum32() }
	sort.Slice(names, func(i, j int) bool {
		ki, kj := key(names[i]), key(names[j])
		return ki < kj || ki == kj && names[i] < names[j]
	})
	keys = make([]uint32, len(names))
	for i, n := range names {
		keys[i] = key(n)
	}
	return keys, names
}

// incrPageByKey picks the first page whose name hash is at or after
// page<<16 (wrapping around). Adding or removing test pages only moves
// the inputs that pointed at the neighbouring hash range, so stored fuzz
// inputs keep naming the same document (a plain index into the sorted
// names shifted with every new oracle page).
func incrPageByKey(keys []uint32, names []string, page uint16) string {
	k := uint32(page) << 16
	i := sort.Search(len(keys), func(i int) bool { return keys[i] >= k })
	if i == len(keys) {
		i = 0
	}
	return names[i]
}

// FuzzIncremental: the seed picks a mutation sequence and the viewport
// width; page picks the document by name hash (incrPageByKey).
func FuzzIncremental(f *testing.F) {
	pages := incrPages(f)
	keys, names := incrPageRing(pages)
	for i := 0; i < 8; i++ {
		f.Add(uint64(i), uint16(i*8209))
	}
	f.Fuzz(func(t *testing.T, seed uint64, page uint16) {
		name := incrPageByKey(keys, names, page)
		w := float64(200 + seed%700)
		if d := runIncremental(pages[name], int64(seed), 6, Viewport{W: w, H: 300, DPR: 1}, seed%5 == 0, nil); d != "" {
			t.Fatalf("%s (w=%v): %s", name, w, d)
		}
	})
}

// Subtrees holding form controls are reused by the builder, and a
// control whose value or selected option changed (no mutation record) is
// built again.
func TestControlSubtreeReuse(t *testing.T) {
	doc, r := incrDoc(controlsPage(24))
	vp := Viewport{W: 1000, H: 600, DPR: 1}
	tr := Layout(doc, r, resource.Null{}, vp)
	var text, sel *dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if text == nil && n.IsHTMLElement("input") && n.InputType() == "text" {
			text = n
		}
		if sel == nil && n.IsHTMLElement("select") {
			sel = n
		}
		return true
	})
	// an unrelated change: the cards are reused
	card := text.Parent
	before := tr.boxOf[card]
	doc.Body().AppendChild(doc.CreateTextNode("tail"))
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	if tr.reused == 0 || tr.boxOf[card] != before {
		t.Fatalf("card with controls not reused (%d subtrees reused)", tr.reused)
	}
	check := func(what string) {
		t.Helper()
		oracle := layoutWith(doc, r, resource.Null{}, vp, nil, nil, true)
		if d := treeDiff(tr, oracle); d != "" {
			t.Fatalf("%s: %s", what, d)
		}
		if !bytes.Equal(paintTree(tr, 1000, 600), paintTree(oracle, 1000, 600)) {
			t.Fatalf("%s: pixels differ", what)
		}
	}
	check("append")
	_ = text.SetValue("typed text")
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	if b := tr.boxOf[text]; b == nil || b.repl == nil || b.repl.label != "typed text" {
		t.Fatalf("text input label not updated")
	}
	check("value")
	sel.SetSelectedIndex(2)
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	if b := tr.boxOf[sel]; b == nil || b.repl == nil || b.repl.label != "a longer quantity" {
		t.Fatalf("select label not updated")
	}
	check("select")
}

// List items whose marker does not depend on their ordinal are reused
// (their list-item increments replayed); numbered ones are rebuilt, and
// both match a fresh layout when items before them come and go.
func TestListItemReuse(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>body{font:14px sans-serif}.n{list-style:none}.s{list-style-type:"> "}</style>`)
	for _, cls := range []string{"", "n", "s"} {
		sb.WriteString(`<ul class="` + cls + `">`)
		for i := 0; i < 12; i++ {
			fmt.Fprintf(&sb, `<li id="%s%d">item %d<ol><li>sub a<li>sub b</ol></li>`, cls+"x", i, i)
		}
		sb.WriteString(`</ul>`)
	}
	sb.WriteString(`<ol id="num">`)
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&sb, `<li id="o%d">numbered %d</li>`, i, i)
	}
	sb.WriteString(`</ol>`)
	doc, r := incrDoc(sb.String())
	vp := Viewport{W: 800, H: 600, DPR: 1}
	tr := Layout(doc, r, resource.Null{}, vp)
	check := func(what string) {
		t.Helper()
		oracle := layoutWith(doc, r, resource.Null{}, vp, nil, nil, true)
		if d := treeDiff(tr, oracle); d != "" {
			t.Fatalf("%s: %s", what, d)
		}
		if !bytes.Equal(paintTree(tr, 800, 600), paintTree(oracle, 800, 600)) {
			t.Fatalf("%s: pixels differ", what)
		}
	}
	for _, id := range []string{"x5", "nx5", "sx5"} {
		li := doc.GetElementByID(id)
		before := tr.boxOf[li]
		li.Parent.FirstChild.AppendChild(doc.CreateTextNode(" changed"))
		tr = Relayout(tr, doc, r, resource.Null{}, vp)
		if b := tr.boxOf[li]; b != before || b.prebuilt != prebuildSeq.Load() {
			t.Errorf("%s: unchanged list item not reused by the builder", id)
		}
		check("change in " + id)
	}
	// an item removed before numbered ones: they are numbered again
	o := doc.GetElementByID("o2")
	o.Parent.RemoveChild(o)
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	check("numbered")
	// and one removed before bullets: the nested numbered lists stay
	x := doc.GetElementByID("x1")
	x.Parent.RemoveChild(x)
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	check("bullets")
}

// TestFontArrivalReuse: after NoteFontsChanged, a relayout reuses the
// boxes using other font families and lays out those using the changed
// one, as a fresh layout would; a font change not noted lays out afresh.
func TestFontArrivalReuse(t *testing.T) {
	src := `<!doctype html><style>body{font:16px sans-serif;width:500px}.w{font-family:"Web Face",sans-serif}
.m{font-family:Mono2,sans-serif}.f{display:flex}.f>div{flex:none}</style>
<p id=plain>plain text that wraps over a few lines of the paragraph at this width, plain text</p>
<p id=web class=w>web font text that wraps over a few lines of the paragraph at this width</p>
<p id=mixed>sans <span id=sp class=w>web span inside</span> and sans again, sans again</p>
<div class=f id=flex><div id=fa>flex item</div><div id=fb class=w>web flex item</div></div>
<ul><li id=li class=w>web list item</li><li id=li2>plain item</li></ul>
<p id=other class=m>other family text</p>`
	doc, r := incrDoc(src)
	db := resource.Null{}.Fonts().NewDocumentDB()
	res := resource.Null{DB: db}
	vp := Viewport{W: 800, H: 600, DPR: 1}
	tr := Layout(doc, r, res, vp)
	check := func(what string) {
		t.Helper()
		oracle := layoutWith(doc, r, res, vp, nil, nil, true)
		if d := treeDiff(tr, oracle); d != "" {
			t.Fatalf("%s: %s", what, d)
		}
		if !bytes.Equal(paintTree(tr, 800, 600), paintTree(oracle, 800, 600)) {
			t.Fatalf("%s: pixels differ", what)
		}
	}
	box := func(id string) *Box { return tr.boxOf[doc.GetElementByID(id)] }
	plain, other, fa, li2 := box("plain"), box("other"), box("fa"), box("li2")
	spW := spanWidth(tr, doc.GetElementByID("sp"))

	if _, err := db.AddWebFont("web face", gobold.TTF, text.WebFontDescriptor{}); err != nil {
		t.Fatal(err)
	}
	tr.NoteFontsChanged([]string{`"Web  Face"`}, db.Generation())
	tr = Relayout(tr, doc, r, res, vp)
	for id, b := range map[string]*Box{"plain": plain, "other": other, "fa": fa, "li2": li2} {
		if box(id) != b {
			t.Errorf("font arrival: box of #%s not reused", id)
		}
	}
	if w := spanWidth(tr, doc.GetElementByID("sp")); w == spW {
		t.Errorf("font arrival: web span width %v unchanged", w)
	}
	check("font arrival")

	// a change not noted: from scratch (and still right)
	plain = box("plain")
	if _, err := db.AddWebFont("Mono2", gomono.TTF, text.WebFontDescriptor{}); err != nil {
		t.Fatal(err)
	}
	tr = Relayout(tr, doc, r, res, vp)
	if box("plain") == plain {
		t.Errorf("font change not noted: boxes reused")
	}
	check("font change not noted")

	// the body text's family: laid out from scratch (most boxes change)
	doc2, r2 := incrDoc(`<!doctype html><style>body{font:16px Body2,sans-serif}</style><p id=a>one</p><p id=b>two <b>three</b></p>`)
	tr2 := Layout(doc2, r2, res, vp)
	pa := tr2.boxOf[doc2.GetElementByID("a")]
	if _, err := db.AddWebFont("Body2", gobold.TTF, text.WebFontDescriptor{}); err != nil {
		t.Fatal(err)
	}
	tr2.NoteFontsChanged([]string{"Body2"}, db.Generation())
	tr2 = Relayout(tr2, doc2, r2, res, vp)
	if tr2.boxOf[doc2.GetElementByID("a")] == pa {
		t.Errorf("body font change: boxes reused")
	}
	if d := treeDiff(tr2, layoutWith(doc2, r2, res, vp, nil, nil, true)); d != "" {
		t.Errorf("body font change: %s", d)
	}
}

// sameFace reports whether a and b are the same face, or matches of the
// same faces (a box carried across a web font change, which matched its
// family again, keeps the match of the previous font generation).
func sameFace(a, b text.Face) bool {
	if a == b {
		return true
	}
	ma, ok1 := a.(*text.MatchedFace)
	mb, ok2 := b.(*text.MatchedFace)
	if !ok1 || !ok2 || ma.ID() != mb.ID() || len(ma.Faces()) != len(mb.Faces()) {
		return false
	}
	for i, f := range ma.Faces() {
		if f.ID() != mb.Faces()[i].ID() {
			return false
		}
	}
	return true
}

// spanWidth returns the summed width of the fragments of inline element n.
func spanWidth(tr *Tree, n *dom.Node) float64 {
	w := 0.0
	for _, r := range tr.ClientRects(n) {
		w += r.W()
	}
	return w
}

// TestClearLayoutAnchorState: a box that is no longer laid out (its
// parent became a table column) loses the anchor placement of its last
// layout. Its position-visibility verdict hid it from the display list
// although a fresh layout, which never places it, paints it
// (FuzzIncremental hash-d-anchor-fallback-scroll-flip).
func TestClearLayoutAnchorState(t *testing.T) {
	doc, r := incrDoc(`<!doctype html><style>
#sc{position:relative;width:240px;height:140px;overflow:auto}
#a{anchor-name:--a;width:60px;height:30px;visibility:hidden}
#tip{position:absolute;position-anchor:--a;left:anchor(left);top:anchor(bottom);width:60px;height:50px;background:#c00}
</style><body><div id=sc><div id=a></div><div id=tip></div></div></body>`)
	vp := Viewport{W: 400, H: 300, DPR: 1}
	res := resource.Null{}
	tr := Layout(doc, r, res, vp)
	cur := tr
	doc.AddObserver(func(rec dom.MutationRecord) { cur.NoteMutation(rec) })
	tip := doc.GetElementByID("tip")
	if b := tr.boxOf[tip]; b == nil || b.anc() == nil || !b.anc().hidden {
		t.Fatalf("#tip not hidden by position-visibility (anchor invisible)")
	}
	doc.Body().SetAttribute("style", "display:table-column")
	if cur = Relayout(tr, doc, r, res, vp); cur == nil {
		t.Fatal("Relayout returned nil")
	}
	if d := treeDiff(cur, layoutWith(doc, r, res, vp, nil, nil, true)); d != "" {
		t.Fatal(d)
	}
}

// TestCarriedDerivedStyles: styles layout derives from the resolver's
// (table wrapper and grid boxes, anonymous boxes) and carries over keep
// the custom properties and invalidation dependencies they were derived
// with, which the resolver changes in place in the styles it keeps
// (css KeepDeps, RebaseCustom); every computed value still equals a
// fresh layout's. Cases: a class that only adds a dependency to a table
// (`--w:inherit` under a parent without --w; FuzzIncremental
// hash-b-custom-property-reinherit), and a custom property set on an
// ancestor of an anonymous block (hash-b2). styleSame still tells real
// computed-value changes apart.
func TestCarriedDerivedStyles(t *testing.T) {
	cases := []struct{ src, id, class, probe string }{
		{`<div id=o><table id=t><tr><td>cell</td></tr></table><p>after</p></div>`, "t", "inh", "t"},
		{`<div id=a><b id=ib style="display:block">text<p>p</p></b></div>`, "a", "own", "ib"},
	}
	for _, tc := range cases {
		doc, r := incrDoc(`<!doctype html><style>.inh{--w:inherit}.inh>b{display:block;padding-top:var(--w,0px)}` +
			`.own{--w2:calc(var(--w,1px) * 2)}</style>` + tc.src + `<div id=x>x</div>`)
		vp := Viewport{W: 400, H: 300, DPR: 1}
		res := resource.Null{}
		tr := Layout(doc, r, res, vp)
		cur := tr
		doc.AddObserver(func(rec dom.MutationRecord) { cur.NoteMutation(rec) })
		doc.GetElementByID(tc.id).SetAttribute("class", tc.class)
		doc.GetElementByID("x").SetAttribute("style", "display:flex;position:sticky")
		if cur = Relayout(tr, doc, r, res, vp); cur == nil {
			t.Fatal("Relayout returned nil")
		}
		fresh := layoutWith(doc, r, res, vp, nil, nil, true)
		if d := treeDiff(cur, fresh); d != "" {
			t.Fatalf("#%s.%s: %s", tc.id, tc.class, d)
		}
		n := doc.GetElementByID(tc.probe)
		a, b := cur.boxOf[n], fresh.boxOf[n]
		if a == nil || b == nil || len(a.Kids) == 0 || len(b.Kids) == 0 {
			t.Fatalf("#%s: no box", tc.probe)
		}
		c := *b.Kids[0].Style
		c.Color = css.Color{R: 1, A: 255}
		if styleSame(a.Kids[0].Style, &c, true) {
			t.Fatalf("#%s: styleSame ignores a computed color change", tc.probe)
		}
	}
}

// TestAnchoredStyleCurrent: AnchoredStyle (getComputedStyle of an
// anchor-positioned box) takes the placement from layout and the rest
// from the resolver's current style: custom properties an ancestor
// change rebases in place (no new style, no relayout of the box) and
// paint-level changes (RestylePaint swaps the box's style) are seen.
func TestAnchoredStyleCurrent(t *testing.T) {
	doc, r := incrDoc(`<!doctype html><style>body{margin:0}#a{anchor-name:--a;height:30px}
#tip{position:absolute;position-anchor:--a;top:anchor(bottom);color:rgb(1,2,3)}</style>
<div id=p style="--x:1"><div id=a></div><div id=tip></div></div>`)
	vp := Viewport{W: 400, H: 300, DPR: 1}
	res := resource.Null{}
	tr := Layout(doc, r, res, vp)
	cur := tr
	doc.AddObserver(func(rec dom.MutationRecord) { cur.NoteMutation(rec) })
	tip, p := doc.GetElementByID("tip"), doc.GetElementByID("p")
	check := func(what, x string, color css.Color) {
		t.Helper()
		cs := cur.AnchoredStyle(tip, css.PseudoNone)
		if cs == nil {
			t.Fatalf("%s: no anchored style", what)
		}
		if cs.Top.Unit != css.UnitPx || cs.Top.Value != 30 {
			t.Errorf("%s: top %+v, want 30px", what, cs.Top)
		}
		if v, _ := cs.Custom.Get("--x"); strings.TrimSpace(css.SerializeValue(v)) != x {
			t.Errorf("%s: --x %q, want %q", what, css.SerializeValue(v), x)
		}
		if c := cs.Color; c.R != color.R || c.G != color.G || c.B != color.B {
			t.Errorf("%s: color %v, want %v", what, c, color)
		}
	}
	check("initial", "1", css.Color{R: 1, G: 2, B: 3, A: 255})
	// a custom-property-only change of p: paint-level for p (the
	// engine's RestylePaint path), its descendants rebased in place
	p.SetAttribute("style", "--x:2")
	if !cur.RestylePaint([]*dom.Node{p}) {
		if cur = Relayout(cur, doc, r, res, vp); cur == nil {
			t.Fatal("Relayout returned nil")
		}
	}
	check("--x changed", "2", css.Color{R: 1, G: 2, B: 3, A: 255})
	tip.SetAttribute("style", "color:rgb(4,5,6)")
	if !cur.RestylePaint([]*dom.Node{tip}) {
		if cur = Relayout(cur, doc, r, res, vp); cur == nil {
			t.Fatal("Relayout returned nil")
		}
	}
	check("color changed", "2", css.Color{R: 4, G: 5, B: 6, A: 255})
}
