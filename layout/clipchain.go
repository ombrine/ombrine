package layout

import (
	"browser/css"
	"browser/dom"
	"browser/internal/geom"
)

// ClipAncestor is a box that clips the overflow of a node's containing
// block chain (ClipChain).
type ClipAncestor struct {
	Node *dom.Node
	// Rect is the clip rect in document coordinates: the padding box
	// without scrollbars (the scrollport of a scroll container).
	Rect geom.Rect
	// ClipX and ClipY report which axes are clipped (overflow-x/-y other
	// than visible).
	ClipX, ClipY bool
	// Scroll reports a scroll container (IntersectionObserver
	// scrollMargin applies to its scrollport).
	Scroll bool
}

// maxClipChain bounds the boxes ClipChain walks.
const maxClipChain = maxBoxDepth + 64

// ClipChain returns the boxes that clip n's overflow, innermost first, on
// n's containing block chain up to stop (exclusive; nil: up to the
// viewport, which is not listed). Absolutely positioned boxes skip the
// clippers between them and their containing block; fixed ones are only
// clipped by a containing block other than the viewport. ok is false when
// n has no box.
func (t *Tree) ClipChain(n, stop *dom.Node) (clips []ClipAncestor, ok bool) {
	if t == nil || n == nil {
		return nil, false
	}
	b := t.boxOf[n]
	if b == nil {
		return nil, false
	}
	gen := -1
	for i := 0; i < maxClipChain; i++ {
		var p *Box
		if b.abspos {
			p = absCB(b)
		} else {
			p = b.Parent
		}
		if p == nil || p.Parent == nil {
			// the root box: its overflow is the viewport's
			break
		}
		if stop != nil && p.Node == stop {
			break
		}
		if p.clipsOverflow() {
			if gen < 0 {
				gen = t.queryGen()
			}
			clips = append(clips, t.clipOf(p, gen))
		}
		b = p
	}
	return clips, true
}

// OwnClip returns the clip n's box applies to its content, if it clips
// its overflow (the root element's is the viewport's: none).
func (t *Tree) OwnClip(n *dom.Node) (ClipAncestor, bool) {
	if t == nil || n == nil {
		return ClipAncestor{}, false
	}
	b := t.boxOf[n]
	if b == nil || b.Parent == nil || !b.clipsOverflow() {
		return ClipAncestor{}, false
	}
	return t.clipOf(b, t.queryGen()), true
}

func (t *Tree) clipOf(p *Box, gen int) ClipAncestor {
	cw, ch := p.clientSize()
	br := borderRect(p)
	r := geom.RectXYWH(br.Min.X+p.border.Left, br.Min.Y+p.border.Top, cw, ch)
	return ClipAncestor{
		Node:   p.Node,
		Rect:   t.docRectOf(p, r, gen),
		ClipX:  p.Style.OverflowX != css.OverflowVisible,
		ClipY:  p.Style.OverflowY != css.OverflowVisible,
		Scroll: p.isScrollContainer(),
	}
}
