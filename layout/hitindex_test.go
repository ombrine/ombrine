package layout

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
	"browser/svg"
)

// hitBoxScan is the reference hit test: every display item, back to
// front, each mapped through its own inverted world matrix (hitBox before
// the index).
func (t *Tree) hitBoxScan(x, y float64) (*Box, geom.Point, *dom.Node) {
	if t == nil || t.displayList() == nil || !finite(x) || !finite(y) {
		return nil, geom.Point{}, nil
	}
	gen := t.queryGen()
	pt := geom.Pt(x, y)
	items := t.dl.items
	for i := len(items) - 1; i >= 0; i-- {
		it := &items[i]
		if !it.hit || it.box == nil {
			continue
		}
		b := it.box
		if it.kind == dText {
			cs := it.fr.style
			if cs == nil || cs.Visibility != css.VisibilityVisible || cs.PointerEvents == css.PointerEventsNone {
				continue
			}
		} else if !hittable(b) {
			continue
		}
		inv, ok := it.sp.worldMatrix(gen).Invert()
		if !ok {
			continue
		}
		lp := inv.Apply(pt)
		if !rectContains(it.rect, lp) {
			continue
		}
		if it.kind == dBox || it.kind == dReplaced {
			radii := borderRadii(b.Style, b.W, b.H)
			if !radii.IsZero() && !inRoundRect(it.rect, radii, lp) {
				continue
			}
		}
		if !t.inClipChainScan(it.clip, pt, gen) {
			continue
		}
		local := geom.Pt(lp.X-b.ax, lp.Y-b.ay)
		if it.kind == dReplaced && b.repl != nil && b.repl.kind == replSVG && SVGHitTest != nil && b.Node != nil {
			g := makeGeom(b.Style, borderRect(b), b.border, b.padding)
			if n := SVGHitTest(b.Node, t.r, g.content, lp); n != nil {
				return b, local, n
			}
		}
		if ib := blockInInlineAt(b, local); ib != nil {
			return ib, geom.Pt(lp.X-ib.ax, lp.Y-ib.ay), nil
		}
		return b, local, nil
	}
	return nil, geom.Point{}, nil
}

func (t *Tree) inClipChainScan(c *clipNode, pt geom.Point, gen int) bool {
	for n := 0; c != nil && n < 1024; c, n = c.parent, n+1 {
		inv, ok := c.sp.worldMatrix(gen).Invert()
		if !ok {
			return false
		}
		lp := inv.Apply(pt)
		if !rectContains(c.rect, lp) {
			return false
		}
		if !c.radii.IsZero() && !inRoundRect(c.rect, c.radii, lp) {
			return false
		}
		if c.path != nil && !c.path.Contains(lp, c.rule) {
			return false
		}
	}
	return true
}

var hitProps = []string{
	"position:relative", "position:absolute", "position:fixed", "position:sticky", "top:7px", "left:-13px",
	"top:40%", "right:3px", "bottom:11px", "width:120px", "width:37%", "height:45px", "height:300px", "width:900px",
	"margin:9px", "margin:-21px", "padding:6px", "border:3px solid red", "border-radius:12px", "border-radius:50%",
	"border-radius:30px 0 8px 40px/10px 20px", "overflow:hidden", "overflow:auto", "overflow:scroll", "overflow:clip",
	"transform:rotate(17deg)", "transform:translate(13.5px,-7.25px)", "transform:scale(1.7,.6)",
	"transform:scale(0)", "transform:skewX(20deg)", "transform:translateX(30px) rotate(-40deg)", "transform:matrix(1,0,0,1,0.5,40)",
	"transform-origin:0 0", "z-index:-1", "z-index:3", "z-index:9", "opacity:.5", "filter:blur(2px)",
	"pointer-events:none", "pointer-events:auto", "pointer-events:none", "visibility:hidden", "visibility:visible",
	"display:inline-block", "display:flex", "display:grid", "display:inline", "float:left", "float:right",
	"clip-path:circle(40%)", "clip-path:inset(5px round 10px)", "clip:rect(0,50px,30px,0)", "contain:paint",
	"cursor:pointer", "line-height:31px", "font-size:23px", "white-space:nowrap", "columns:2", "isolation:isolate",
	"will-change:transform", "background:#abc", "outline:3px solid blue",
}

var hitTags = []string{"div", "div", "div", "span", "a href=#x", "p", "b", "section", "button", "input",
	"img width=40 height=30", "iframe width=90 height=50", "svg width=60 height=40 viewBox='0 0 60 40'",
	"textarea", "label", "table", "td", "ul", "li"}

func randomHitDoc(rng *rand.Rand, n int) string {
	var sb strings.Builder
	sb.WriteString("<!doctype html><style>body{margin:3px;font:15px/18px sans-serif}</style><body>")
	var open []string
	for i := 0; i < n; i++ {
		switch rng.Intn(6) {
		case 0, 1, 2:
			tag := hitTags[rng.Intn(len(hitTags))]
			name := tag
			if k := strings.IndexByte(tag, ' '); k > 0 {
				name = tag[:k]
			}
			fmt.Fprintf(&sb, "<%s id=e%d", tag, i)
			if rng.Intn(4) != 0 {
				sb.WriteString(` style="`)
				for k := rng.Intn(5); k >= 0; k-- {
					sb.WriteString(hitProps[rng.Intn(len(hitProps))] + ";")
				}
				sb.WriteString(`"`)
			}
			sb.WriteString(">")
			if name == "svg" {
				sb.WriteString(`<rect x=5 y=5 width=30 height=20 fill=red /><circle cx=40 cy=20 r=12 pointer-events=stroke stroke=blue stroke-width=4 fill=none /></svg>`)
				continue
			}
			if name == "img" || name == "input" || name == "iframe" {
				continue
			}
			open = append(open, name)
		case 3:
			if len(open) > 0 {
				sb.WriteString("</" + open[len(open)-1] + ">")
				open = open[:len(open)-1]
			}
		default:
			words := []string{"hit ", "test ", "lorem ipsum dolor ", "x", " ", "longwordwithoutanybreaks ", "\n"}
			sb.WriteString(words[rng.Intn(len(words))])
		}
	}
	return sb.String()
}

// hitStats counts what the differential queries hit (coverage of the
// generator).
var hitStats struct{ queries, boxes, svgInner, iframes, transformed, text int }

func compareHits(t *testing.T, tr *Tree, rng *rand.Rand, w, h float64, label string, src string) {
	t.Helper()
	for q := 0; q < 400; q++ {
		x := rng.Float64()*(w+100) - 50
		y := rng.Float64()*(h+100) - 50
		if q%5 == 0 { // integer and half-pixel points hit edges exactly
			x, y = float64(int(x)), float64(int(y))+0.5*float64(q%2)
		}
		b1, l1, n1 := tr.hitBox(x, y)
		b2, l2, n2 := tr.hitBoxScan(x, y)
		hitStats.queries++
		if b1 != nil {
			hitStats.boxes++
			if n1 != nil {
				hitStats.svgInner++
			}
			if b1.repl != nil && b1.repl.kind == replIframe {
				hitStats.iframes++
			}
			if b1.sp != nil && b1.sp.kind == spTransform {
				hitStats.transformed++
			}
			if b1.kind == kindText {
				hitStats.text++
			}
		}
		if b1 != b2 || l1 != l2 || n1 != n2 {
			t.Fatalf("%s: point (%v,%v): index gives %v %v %v, scan %v %v %v\n%s", label, x, y,
				hitBoxName(b1), l1, n1, hitBoxName(b2), l2, n2, src)
		}
		if got, want := tr.HitInfo(x, y), hitInfoRef(tr, x, y); got != want {
			t.Fatalf("%s: point (%v,%v): HitInfo %+v, want %+v", label, x, y, got, want)
		}
	}
}

func hitInfoRef(tr *Tree, x, y float64) HitInfo {
	n, l := tr.HitTest(x, y)
	h := HitInfo{Node: n, Local: l, Cursor: tr.CursorAt(x, y), Link: tr.LinkAt(x, y)}
	h.Frame, h.FX, h.FY, h.FrameOK = tr.FrameAt(x, y)
	return h
}

func hitBoxName(b *Box) string {
	if b == nil {
		return "<nil>"
	}
	if b.Node != nil && b.Node.Type == dom.ElementNode {
		id, _ := b.Node.GetAttribute("id")
		return b.Node.LocalName + "#" + id
	}
	return fmt.Sprintf("box(kind %d)", b.kind)
}

// The hit-test index returns what the linear scan of the display list
// returns, for random documents with transforms, clips, rounded corners,
// pointer-events, visibility, z-order, scroll containers, sticky and fixed
// boxes, inline SVG and iframes, at random scroll offsets, and after
// in-place display list updates.
func TestHitIndexDifferential(t *testing.T) {
	n := 120
	if s := os.Getenv("LAYOUT_HIT_N"); s != "" {
		n, _ = strconv.Atoi(s)
	}
	if testing.Short() {
		n = 30
	}
	seed := int64(5)
	if s := os.Getenv("LAYOUT_HIT_SEED"); s != "" {
		seed, _ = strconv.ParseInt(s, 10, 64)
	}
	oldH := SVGHitTest
	SVGHitTest = svg.HitTest // inline SVG hits its shapes (engine wiring)
	t.Cleanup(func() { SVGHitTest = oldH })
	rng := rand.New(rand.NewSource(seed))
	for i := 0; i < n; i++ {
		src := randomHitDoc(rng, 60+rng.Intn(400))
		doc := html.ParseString(src, html.ParseOptions{})
		r := style.NewResolver(doc)
		doc.AddObserver(r.NoteMutation)
		w, h := float64(200+rng.Intn(900)), float64(150+rng.Intn(700))
		tr := Layout(doc, r, resource.Null{}, Viewport{W: w, H: h, DPR: 1})
		if tr.err != nil {
			t.Fatalf("doc %d: %v", i, tr.err)
		}
		label := fmt.Sprintf("seed %d doc %d", seed, i)
		compareHits(t, tr, rng, w, h, label, src)
		// scroll the viewport and the scroll containers: the index keeps
		// local coordinates, the spatial nodes move
		for k := 0; k < 2; k++ {
			tr.SetScroll(nil, rng.Float64()*400, rng.Float64()*900)
			walkBoxes(tr.Root, func(b *Box) bool {
				if b.Node != nil && b.isScrollContainer() && rng.Intn(2) == 0 {
					tr.SetScroll(b.Node, rng.Float64()*200, rng.Float64()*300)
				}
				return true
			})
			compareHits(t, tr, rng, w+400, h+900, label+" scrolled", src)
		}
		// paint-level restyles (pointer-events, visibility, transforms)
		// update the list in place
		var changed []*dom.Node
		for k := 0; k < 4; k++ {
			el := doc.GetElementByID("e" + strconv.Itoa(rng.Intn(400)))
			if el == nil {
				continue
			}
			v := []string{"pointer-events:none", "visibility:hidden", "transform:translate(3px,9px)", "pointer-events:auto", "transform:rotate(5deg)"}[rng.Intn(5)]
			old, _ := el.GetAttribute("style")
			el.SetAttribute("style", old+";"+v)
			changed = append(changed, el)
		}
		if len(changed) > 0 && tr.RestylePaint(changed) {
			compareHits(t, tr, rng, w+400, h+900, label+" restyled", src)
		}
	}
	t.Logf("%+v", hitStats)
}

// Many items in one group: the bucket index is used (not just the
// small-group scan), including items taller than the bucket span limit.
func TestHitIndexBuckets(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>body{margin:0}.c{width:200px;height:40px;margin:2px;border-radius:9px;display:inline-block}</style>`)
	sb.WriteString(`<div id=tall style="position:absolute;left:0;top:0;width:30px;height:9000px"></div>`)
	for i := 0; i < 2000; i++ {
		fmt.Fprintf(&sb, `<div class=c id=c%d>card %d <a href="#%d">link</a></div>`, i, i, i)
	}
	p := layoutHTML(t, sb.String(), 1000, 700)
	tr := p.tr
	h := tr.hitIndexFor()
	big := false
	for _, g := range h.groups {
		if g.offs != nil {
			big = true
		}
	}
	if !big {
		t.Fatalf("no bucketed group")
	}
	rng := rand.New(rand.NewSource(1))
	compareHits(t, tr, rng, 1000, 25000, "cards", "")
	if n, _ := tr.HitTest(10, 5000); n == nil || n.ID() != "tall" {
		t.Errorf("tall item not hit: %v", n)
	}
}

func BenchmarkHitTestCards(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>body{margin:8px;font:13px sans-serif}.g{display:flex;flex-wrap:wrap;gap:8px}.c{width:220px;border:1px solid #ddd;border-radius:6px;padding:6px}</style><div class=g>`)
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&sb, `<div class=c><div>Item %d</div><div><span>%d,99</span> <a href="#">stars</a></div></div>`, i, i)
	}
	sb.WriteString(`</div>`)
	p := layoutHTML(b, sb.String(), 1280, 800)
	for _, mode := range []string{"index", "scan"} {
		b.Run(mode, func(b *testing.B) {
			for i := range b.N {
				x, y := float64(20+(i*37)%1200), float64(20+(i*53)%9000)
				if mode == "index" {
					p.tr.hitBox(x, y)
				} else {
					p.tr.hitBoxScan(x, y)
				}
			}
		})
	}
}
