package engine

import (
	"encoding/binary"
	"image"
	"math"

	"browser/gfx"
	"browser/internal/geom"
	"browser/layout"
)

// Layers in paint order (layout.Tree.PaintLayers).
//
// When fixed content is overlapped by scrolling content painted after it,
// the display list is cut into layers in paint order: the first scrolling
// layer (the usual bands, opaque), then viewport and scrolling layers
// alternating. Upper scrolling layers are cached in bands of their own
// (tileCache keys carry the layer: bandKey), painted on transparent
// pixels; a frame copies the first layer's bands, then paints each
// viewport layer and composites each upper scrolling layer's bands
// source-over, in order (composeLayers). The compositor gets the bands of
// every scrolling layer and a capture of every viewport layer in its
// commit (compCommit.layers) and composites them the same way at any
// offset (compose), so such pages scroll on the compositor too.

// compLayer is a layer above the first scrolling layer in a commit.
type compLayer struct {
	scroll bool // a scrolling layer (bands); else a viewport layer capture
	sl     int  // the scrolling layer's position among the scrolling layers
	// scrolling layer: bands (current) and stale bands, as compCommit's
	bands, stale map[int]*image.RGBA
	// blend: a blend layer's blend mode (layout PaintLayer.Blend), else
	// source-over
	blend gfx.CompositeOp
	// viewport layer: its pixels (premultiplied, nil if empty) and their
	// device position
	img *image.RGBA
	at  image.Point
	// bds: the backdrops applied before the layer is composited (for a
	// scrolling layer, at the commit's offset: moved with the scroll)
	bds []*layout.Backdrop
}

// composeLayers paints the layers above the first scrolling layer of the
// tile cache's plan, then the viewport scrollbars, into p.frame (the
// first layer's bands already copied there), inside the device
// rectangles devs (nil: the whole frame).
func (p *Page) composeLayers(ds *docState, tree *layout.Tree, devs []image.Rectangle) {
	tc := &p.tiles
	frame := p.frame
	dpr := p.dpr
	syDev := int(ds.scrollY * dpr)
	clipped := devs != nil
	if !clipped {
		devs = []image.Rectangle{frame.Rect}
	}
	var u image.Rectangle
	var clip gfx.Path
	for _, d := range devs {
		u = u.Union(d)
		clip.Rect(float64(d.Min.X), float64(d.Min.Y), float64(d.Dx()), float64(d.Dy()))
	}
	sx, sy := ds.scrollX, ds.scrollY
	m := float64(layout.BandMargin)
	docU := geom.Rect{Min: geom.Pt(float64(u.Min.X)/dpr+sx-m, float64(u.Min.Y)/dpr+sy-m), Max: geom.Pt(float64(u.Max.X)/dpr+sx+m, float64(u.Max.Y)/dpr+sy+m)}
	docU = docU.Intersect(p.vpView(ds))
	c := gfx.NewCanvas(frame)
	c.SetMipCache(ds.mipCache())
	if clipped {
		c.ClipPath(&clip, gfx.NonZero)
	}
	c.SetTransform(geom.Scale(dpr, dpr).Mul(geom.Translate(-sx, -sy)))
	for _, l := range tc.plan {
		if l.Index == 0 {
			continue
		}
		if l.Viewport {
			c.Save()
			tree.PaintLayerTo(c, docU, l, true)
			c.Restore()
			continue
		}
		if l.HasBackdrop() {
			// backdrop-filter groups of scrolling content: their backdrops
			// over what is composited so far, then their layer
			for _, bd := range tree.LayerBackdrops(l, geom.Scale(dpr, dpr).Mul(geom.Translate(-sx, -sy))) {
				layout.ApplyBackdrop(c, bd)
			}
		}
		for _, d := range devs {
			d = d.Intersect(frame.Rect)
			if l.Blend != gfx.SourceOver {
				// (a blend layer: by band)
				for y := d.Min.Y; y < d.Max.Y; {
					i := (syDev + y) / tileBandDev
					n := min((i+1)*tileBandDev-(syDev+y), d.Max.Y-y)
					if b := tc.bands[bandKey(l.Scroll, i)]; b != nil && !b.img.Rect.Empty() {
						blendRows(frame, b.img, d.Min.X, d.Max.X, y, syDev+y-i*tileBandDev, n, l.Blend)
					}
					y += n
				}
				continue
			}
			for y := d.Min.Y; y < d.Max.Y; y++ {
				i := (syDev + y) / tileBandDev
				b := tc.bands[bandKey(l.Scroll, i)]
				if b == nil || b.img.Rect.Empty() {
					continue
				}
				fo := frame.PixOffset(d.Min.X, y)
				bo := b.img.PixOffset(d.Min.X, syDev+y-i*tileBandDev)
				overRow(frame.Pix[fo:fo+4*d.Dx()], b.img.Pix[bo:bo+4*d.Dx()])
			}
		}
	}
	c.Save()
	tree.PaintViewportLayerBar(c, docU, true)
	c.Restore()
}

// overRow composites the premultiplied pixels s over d (source-over, the
// arithmetic of gfx's compositing: round(x·a/255)).
func overRow(d, s []uint8) {
	n := min(len(d), len(s)) &^ 3
	for i := 0; i < n; {
		if i+16 <= n && binary.LittleEndian.Uint64(s[i:])|binary.LittleEndian.Uint64(s[i+8:]) == 0 {
			i += 16 // (upper layers are mostly transparent)
			continue
		}
		a := uint32(s[i+3])
		switch a {
		case 0:
		case 255:
			d[i], d[i+1], d[i+2], d[i+3] = s[i], s[i+1], s[i+2], 255
		default:
			ia := 255 - a
			d[i] = s[i] + uint8((uint32(d[i])*ia+127)/255)
			d[i+1] = s[i+1] + uint8((uint32(d[i+1])*ia+127)/255)
			d[i+2] = s[i+2] + uint8((uint32(d[i+2])*ia+127)/255)
			d[i+3] = uint8(a + (uint32(d[i+3])*ia+127)/255)
		}
		i += 4
	}
}

// blendRows composites columns [x0, x1) of n rows of src, from row sy0,
// over dst from row dy0, with blend mode op: gfx's arithmetic for a
// group composited with its blend mode (a blend layer, layout
// PaintLayer.Blend).
func blendRows(dst, src *image.RGBA, x0, x1, dy0, sy0, n int, op gfx.CompositeOp) {
	r := image.Rect(x0, sy0, x1, sy0+n).Intersect(src.Rect)
	if r.Empty() {
		return
	}
	sub := src.SubImage(r).(*image.RGBA)
	moved := &image.RGBA{Pix: sub.Pix, Stride: sub.Stride, Rect: r.Add(image.Pt(0, dy0-sy0))}
	mr := geom.Rect{Min: geom.Pt(float64(moved.Rect.Min.X), float64(moved.Rect.Min.Y)), Max: geom.Pt(float64(moved.Rect.Max.X), float64(moved.Rect.Max.Y))}
	c := gfx.NewCanvas(dst)
	c.SetCompositeOp(op)
	c.DrawImage(moved, mr, mr, false)
}

// composeBands composites the bands of an upper scrolling layer over dst
// for the frame at device row sy (compose), except where the bands
// listed in skip were shown from low bands. It reports whether bands
// were missing or stale.
func composeBands(dst *image.RGBA, l *compLayer, sy int, skip map[int]bool) (missing, stale bool) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	for row := 0; row < h; {
		docRow := sy + row
		i := docRow / tileBandDev
		n := min((i+1)*tileBandDev-docRow, h-row)
		if skip[i] {
			row += n
			continue
		}
		b := l.bands[i]
		if b == nil {
			if b = l.stale[i]; b != nil {
				stale = true
			} else {
				missing = true
			}
		}
		if b != nil && l.blend != gfx.SourceOver {
			blendRows(dst, b, 0, min(w, b.Rect.Dx()), row, docRow-i*tileBandDev, n, l.blend)
		} else if b != nil {
			bw := min(w, b.Rect.Dx())
			for k := 0; k < n; k++ {
				do := (row + k) * dst.Stride
				bo := (docRow + k - i*tileBandDev) * b.Stride
				overRow(dst.Pix[do:do+4*bw], b.Pix[bo:bo+4*bw])
			}
		}
		row += n
	}
	return missing, stale
}

// snapFractional enables snapping fractional root scroll offsets for
// painting (a variable for tests).
var snapFractional = true

// snapScroll returns the root scroll offset ds is painted at when its
// offset is not a whole number of device pixels: the nearest one within
// the scroll range (ok false: the offset is whole already).
func (p *Page) snapScroll(ds *docState, tree *layout.Tree) (sx, sy float64, ok bool) {
	dpr := p.dpr
	if !(dpr > 0) || !snapFractional {
		return 0, 0, false
	}
	sw, sh, cw, ch := tree.ScrollInfo(nil)
	snap := func(v, maxV float64) float64 {
		d := math.Round(v * dpr)
		if d/dpr > maxV {
			d = math.Floor(maxV * dpr)
		}
		return math.Max(0, d/dpr)
	}
	sx, sy = snap(ds.scrollX, math.Max(0, sw-cw)), snap(ds.scrollY, math.Max(0, sh-ch))
	whole := func(v float64) bool { d := v * dpr; return math.Abs(d-math.Round(d)) < 1e-6 }
	if whole(ds.scrollX) && whole(ds.scrollY) {
		return 0, 0, false
	}
	return sx, sy, true
}

// wholeDev returns v (device px) rounded when it is within rounding error
// of a whole number.
func wholeDev(v float64) float64 {
	if r := math.Round(v); math.Abs(v-r) < 1e-6 {
		return r
	}
	return v
}
