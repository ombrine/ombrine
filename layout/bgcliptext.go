package layout

import (
	"image"
	"math"

	"browser/css"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

// background-clip: text (CSS Backgrounds 4 §2.1.2): the background is
// painted only where the box's text is: the glyphs of its own text, its
// descendants' text (including ::before/::after content and atomic inline
// descendants) are rendered into a device-space coverage mask, and the
// text-clipped layers are painted through it.

// maxTextClipFrags bounds the text fragments rendered into one mask.
const maxTextClipFrags = 100000

// maxTextClipBoxes bounds the boxes visited to find them.
const maxTextClipBoxes = 200000

// textClipFrag is a text fragment, its origin and its spatial node.
type textClipFrag struct {
	fr     *frag
	ox, oy float64
	sp     *spatial
}

// usesTextClip reports whether painting cs's background needs a text mask.
func usesTextClip(cs *css.ComputedStyle) bool {
	layers := cs.BackgroundLayers()
	if !cs.BackgroundColor.IsTransparent() {
		if n := len(layers); n > 0 {
			if layers[n-1].Clip == css.BoxAreaText {
				return true
			}
		} else if len(cs.BackgroundClip) > 0 && cs.BackgroundClip[0] == css.BoxAreaText {
			return true
		}
	}
	for _, l := range layers {
		if l.Image != nil && l.Clip == css.BoxAreaText {
			return true
		}
	}
	return false
}

// textClipMask renders the coverage of b's text, limited to area (in the
// current canvas space) and the canvas clip, as a device-space mask. It
// returns nil when nothing would be painted through it (no text, nothing
// visible).
func (p *painter) textClipMask(b *Box, area geom.Rect) *image.Alpha {
	if b == nil || area.Empty() {
		return nil
	}
	m := p.c.Transform()
	dev := m.TransformRect(area).Intersect(p.c.ClipBounds())
	if dev.Empty() || !finiteRect(dev) {
		return nil
	}
	rc := image.Rect(int(math.Floor(dev.Min.X)), int(math.Floor(dev.Min.Y)), int(math.Ceil(dev.Max.X)), int(math.Ceil(dev.Max.Y)))
	if rc.Empty() || rc.Dx()*rc.Dy() > maxMaskPixels {
		return nil
	}
	frags := collectTextClipFrags(b)
	if len(frags) == 0 {
		return nil
	}
	img := image.NewRGBA(rc)
	c := gfx.NewCanvas(img)
	black := solid(css.Color{A: 255})
	drawn := false
	for _, f := range frags {
		c.SetTransform(p.world(f.sp))
		origin := geom.Pt(f.ox+f.fr.x, f.oy+f.fr.baseline)
		// skip fragments entirely outside the mask
		r := geom.RectXYWH(f.ox+f.fr.x, f.oy+f.fr.y, f.fr.w, f.fr.h)
		if s := f.fr.font; s != nil {
			r = geom.Rect{Min: geom.Pt(r.Min.X-s.size, r.Min.Y-s.size), Max: geom.Pt(r.Max.X+s.size, r.Max.Y+s.size)}
		}
		if !rectsIntersect(c.Transform().TransformRect(r), dev) {
			continue
		}
		text.DrawText(c, f.fr.glyphs, origin, black)
		// the -webkit-text-stroke area is part of the mask whatever its
		// color (Blink paints the clip with all text colors black)
		cs := f.fr.style
		if cs == nil && f.fr.box != nil {
			cs = f.fr.box.Style
		}
		if cs != nil {
			if sw := cs.WebkitTextStrokeWidth; sw > 0 && !math.IsInf(sw, 0) {
				text.StrokeText(c, f.fr.glyphs, origin, gfx.StrokeStyle{Width: sw, Join: gfx.MiterJoin, MiterLimit: 4}, black)
			}
		}
		drawn = true
	}
	if !drawn {
		return nil
	}
	a := gfx.AlphaOf(img)
	if allZero(a) {
		return nil
	}
	return a
}

// collectTextClipFrags returns the text fragments that background-clip:
// text of b clips to.
func collectTextClipFrags(b *Box) []textClipFrag {
	var out []textClipFrag
	visited := 0
	addLines := func(root *Box, inside *Box) {
		for _, ln := range root.lines {
			for _, fr := range ln.frags {
				if len(out) >= maxTextClipFrags {
					return
				}
				if fr.kind != fragText || len(fr.glyphs) == 0 || fr.symbol != 0 {
					continue
				}
				if fr.style != nil && fr.style.Visibility != css.VisibilityVisible {
					continue
				}
				if inside != nil && !boxWithin(fr.box, inside, root) {
					continue
				}
				ox, oy := fragOrigin(fr, root)
				out = append(out, textClipFrag{fr: fr, ox: ox, oy: oy, sp: root.csp})
			}
		}
	}
	var subtree func(x *Box)
	subtree = func(x *Box) {
		stack := []*Box{x}
		for len(stack) > 0 && visited < maxTextClipBoxes && len(out) < maxTextClipFrags {
			y := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			visited++
			if y.Style != nil && y.Style.Display.Outer == css.DisplayOuterNone {
				continue
			}
			if len(y.lines) > 0 && y.csp != nil {
				addLines(y, nil)
			}
			for i := len(y.Kids) - 1; i >= 0; i-- {
				stack = append(stack, y.Kids[i])
			}
		}
	}
	if b.kind == kindInline {
		// an inline box: its text lives in its IFC root's lines
		root := b.ifcRoot
		if root == nil || root.csp == nil {
			return nil
		}
		addLines(root, b)
		// atomic inline descendants (inline-blocks) have their own lines
		for _, ln := range root.lines {
			for _, fr := range ln.frags {
				if fr.kind == fragAtomic && fr.box != nil && boxWithin(fr.box.Parent, b, root) {
					subtree(fr.box)
				}
			}
		}
		return out
	}
	subtree(b)
	return out
}

// boxWithin reports whether x is anc or one of its descendants, looking no
// further up than stop.
func boxWithin(x, anc, stop *Box) bool {
	for n := 0; x != nil && n < maxBoxDepth+16; x, n = x.Parent, n+1 {
		if x == anc {
			return true
		}
		if x == stop {
			return false
		}
	}
	return false
}
