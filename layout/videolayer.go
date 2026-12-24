package layout

import (
	"image"
	"math"

	"browser/dom"
	"browser/internal/geom"
)

// VideoLayerCandidate describes one <video> element in the display list
// and whether its CSS/geometry allows presentation on a plain rectangular
// hardware overlay behind the page (Android SurfaceView punch-through).
type VideoLayerCandidate struct {
	Node       *dom.Node
	Dst        image.Rectangle // object-fit destination rect in viewport device px
	Clip       image.Rectangle // intersection of content box, ancestor clips and viewport in device px
	Visible    bool            // !Clip.Empty() && Dst non-empty
	InViewport bool            // moves with viewport (fixed/sticky) rather than scrolling layer 0
	ClipFixed  bool            // an ancestor clip is viewport-dependent
	Eligible   bool            // passes all CSS/geometry eligibility checks
	Reason     string          // non-empty diagnostic reason when !Eligible
}

// VideoLayerCandidates evaluates every <video> item in the tree's display
// list for hardware video layer eligibility at the given viewport transform
// (dpr, scroll offset sx/sy in CSS px, viewport size devW x devH device px).
func (t *Tree) VideoLayerCandidates(dpr, sx, sy float64, devW, devH int) []VideoLayerCandidate {
	if t == nil || devW <= 0 || devH <= 0 || !(dpr > 0) || math.IsNaN(dpr) || math.IsInf(dpr, 0) {
		return nil
	}
	dl := t.displayList()
	if dl == nil || len(dl.items) == 0 {
		return nil
	}
	gen := t.nextGen()
	base := geom.Scale(dpr, dpr).Mul(geom.Translate(-sx, -sy))
	vpRect := geom.Rect{Min: geom.Pt(0, 0), Max: geom.Pt(float64(devW), float64(devH))}
	items := dl.items

	var stack []int
	var out []VideoLayerCandidate
	var outIdx []int // display-list index of each entry in out (for later backdrop-filter check)
	for i := range items {
		it := &items[i]
		switch it.kind {
		case dPush:
			stack = append(stack, i)
			continue
		case dPop:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		case dReplaced:
		default:
			continue
		}
		b := it.box
		if b == nil || b.repl == nil || b.repl.kind != replVideo || b.Node == nil {
			continue
		}
		cand := VideoLayerCandidate{
			Node:       b.Node,
			InViewport: spViewportDependent(it.sp),
			ClipFixed:  clipViewportDependent(it.clip),
		}
		if !visible(b) {
			cand.Reason = "visibility-hidden"
			out = append(out, cand)
			outIdx = append(outIdx, i)
			continue
		}
		vidW, vidH := b.repl.vidW, b.repl.vidH
		if !(vidW > 0 && vidH > 0) {
			cand.Reason = "no-video-size"
			out = append(out, cand)
			outIdx = append(outIdx, i)
			continue
		}
		cs := b.Style
		if cs == nil {
			cand.Reason = "no-style"
			out = append(out, cand)
			outIdx = append(outIdx, i)
			continue
		}
		m := base.Mul(it.sp.worldMatrix(gen))
		if !axisAligned(m) {
			cand.Reason = "transform"
			out = append(out, cand)
			outIdx = append(outIdx, i)
			continue
		}
		g := makeGeom(cs, borderRect(b), b.border, b.padding)
		if !g.rContent.IsZero() {
			cand.Reason = "border-radius"
			out = append(out, cand)
			outIdx = append(outIdx, i)
			continue
		}
		if reason := effectDisqualifies(items, stack); reason != "" {
			cand.Reason = reason
			out = append(out, cand)
			outIdx = append(outIdx, i)
			continue
		}
		contentDev := m.TransformRect(g.content)
		dstDev := m.TransformRect(objectRect(cs, g.content, vidW, vidH))
		if !finiteRect(contentDev) || !finiteRect(dstDev) {
			cand.Reason = "non-finite"
			out = append(out, cand)
			outIdx = append(outIdx, i)
			continue
		}
		clipDev := contentDev.Intersect(vpRect)
		clipReason := ""
		for c, n := it.clip, 0; c != nil; c, n = c.parent, n+1 {
			if n > 256 {
				clipReason = "clip-depth"
				break
			}
			if c.path != nil {
				clipReason = "clip-path"
				break
			}
			if !c.radii.IsZero() {
				clipReason = "rounded-clip"
				break
			}
			mc := base.Mul(c.sp.worldMatrix(gen))
			if !axisAligned(mc) {
				clipReason = "clip-transform"
				break
			}
			r := mc.TransformRect(c.rect)
			if !finiteRect(r) {
				clipReason = "clip-non-finite"
				break
			}
			clipDev = clipDev.Intersect(r)
		}
		if clipReason != "" {
			cand.Reason = clipReason
			out = append(out, cand)
			outIdx = append(outIdx, i)
			continue
		}
		cand.Dst = snapDeviceRect(dstDev)
		cand.Clip = snapDeviceRect(clipDev).Intersect(image.Rect(0, 0, devW, devH))
		cand.Visible = !cand.Clip.Empty() && !cand.Dst.Empty()
		cand.Eligible = true
		out = append(out, cand)
		outIdx = append(outIdx, i)
	}

	// Reject any eligible video covered by a later backdrop-filter item,
	// since software backdrop-filter cannot read pixels from a hardware layer.
	for oi := range out {
		if !out[oi].Eligible || !out[oi].Visible {
			continue
		}
		cClip := out[oi].Clip
		for j := outIdx[oi] + 1; j < len(items); j++ {
			it := &items[j]
			if it.kind != dPush || !itemBackdrop(it) {
				continue
			}
			mb := base.Mul(it.sp.worldMatrix(gen))
			rb := snapDeviceRect(xformRect(mb, it.rect))
			if rb.Overlaps(cClip) {
				out[oi].Eligible = false
				out[oi].Reason = "overlay-backdrop-filter"
				break
			}
		}
	}
	return out
}

func effectDisqualifies(items []ditem, stack []int) string {
	for _, k := range stack {
		e := &items[k]
		if e.opacity < 1 {
			return "opacity"
		}
		if len(e.filters) > 0 {
			return "filter"
		}
		if e.mask {
			return "mask"
		}
		if e.blend != 0 {
			return "mix-blend-mode"
		}
		if itemBackdrop(e) {
			return "backdrop-filter"
		}
	}
	return ""
}

// snapDeviceRect rounds a device-pixel rect to whole pixels consistently
// between hole punching (paintReplaced) and shell SurfaceView positioning.
func snapDeviceRect(r geom.Rect) image.Rectangle {
	if !finiteRect(r) {
		return image.Rectangle{}
	}
	const lim = 1 << 20
	clamp := func(v float64) int {
		if v < -lim {
			return -lim
		}
		if v > lim {
			return lim
		}
		return int(math.Round(v))
	}
	x0, y0 := clamp(r.Min.X), clamp(r.Min.Y)
	x1, y1 := clamp(r.Max.X), clamp(r.Max.Y)
	if x1 <= x0 || y1 <= y0 {
		return image.Rectangle{}
	}
	return image.Rect(x0, y0, x1, y1)
}
