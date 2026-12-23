package gfx

import (
	"image"
	"math"

	"browser/internal/geom"
)

// FillRule selects how winding numbers map to inside/outside.
type FillRule int

const (
	NonZero FillRule = iota
	EvenOdd
)

// rasterizer converts device-space line segments into anti-aliased coverage
// using exact signed-area accumulation (the technique used by font-rs /
// stb_truetype / FreeType's "gray" rasterizer): each edge deposits, per
// pixel cell, the signed area it sweeps; a running prefix sum along a row
// yields the exact (winding-weighted) coverage of every pixel. The rule is
// applied to the accumulated value (|w| clamped for nonzero, folded for
// even-odd).
//
// Work is limited to the clip box: edges are clipped vertically, edges left
// of the box are projected onto its left side (preserving winding) and edges
// right of the box onto its right side. Rows are processed in bands so
// memory stays proportional to band area.
type rasterizer struct {
	box   image.Rectangle // device region rendered
	lines []rline
	acc   []float32
	cov   []uint8
	minX  []int32
	maxX  []int32
	// scratch for sortByBand
	counts []int
	sorted []rline
	active []int // scratch for render
	// stop, if set, counts units of work (edge rows, pixels) and reports
	// whether rendering must be abandoned (Canvas.SetInterrupt).
	stop func(units int) bool
}

type rline struct {
	x0, y0, x1, y1 float64 // relative to box.Min; y0 < y1 after normalization
	dir            float32
}

func (r *rasterizer) reset(box image.Rectangle) {
	r.box = box
	r.lines = r.lines[:0]
}

// maxCoord bounds device coordinates to keep float math well-behaved.
const maxCoord = 1 << 24

func clampCoord(v float64) float64 {
	if v > maxCoord {
		return maxCoord
	}
	if v < -maxCoord {
		return -maxCoord
	}
	return v
}

// addLine adds a device-space edge.
func (r *rasterizer) addLine(a, b geom.Point) {
	if !finitePt(a) || !finitePt(b) {
		return
	}
	x0, y0 := clampCoord(a.X)-float64(r.box.Min.X), clampCoord(a.Y)-float64(r.box.Min.Y)
	x1, y1 := clampCoord(b.X)-float64(r.box.Min.X), clampCoord(b.Y)-float64(r.box.Min.Y)
	if y0 == y1 {
		return
	}
	dir := float32(1)
	if y0 > y1 {
		x0, y0, x1, y1 = x1, y1, x0, y0
		dir = -1
	}
	h := float64(r.box.Dy())
	w := float64(r.box.Dx())
	if y1 <= 0 || y0 >= h {
		return
	}
	// vertical clip
	if y0 < 0 {
		x0 += (x1 - x0) * (0 - y0) / (y1 - y0)
		y0 = 0
	}
	if y1 > h {
		x1 = x0 + (x1-x0)*(h-y0)/(y1-y0)
		y1 = h
	}
	if y0 >= y1 {
		return
	}
	// horizontal: split at x=0 and x=w, projecting outside parts.
	r.addClippedX(x0, y0, x1, y1, dir, w)
}

func (r *rasterizer) addClippedX(x0, y0, x1, y1 float64, dir float32, w float64) {
	// Collect split points in y at x=0 and x=w crossings.
	type pt struct{ x, y float64 }
	pts := [4]pt{{x0, y0}}
	n := 1
	if x0 != x1 {
		var ts [2]float64
		nt := 0
		for _, xc := range [2]float64{0, w} {
			if (x0 < xc && x1 > xc) || (x0 > xc && x1 < xc) {
				ts[nt] = (xc - x0) / (x1 - x0)
				nt++
			}
		}
		if nt == 2 && ts[0] > ts[1] {
			ts[0], ts[1] = ts[1], ts[0]
		}
		for k := 0; k < nt; k++ {
			t := ts[k]
			pts[n] = pt{x0 + (x1-x0)*t, y0 + (y1-y0)*t}
			n++
		}
	}
	pts[n] = pt{x1, y1}
	n++
	for k := 0; k+1 < n; k++ {
		a, b := pts[k], pts[k+1]
		if b.y <= a.y {
			continue
		}
		mx := (a.x + b.x) / 2
		ax, bx := a.x, b.x
		if mx <= 0 {
			ax, bx = 0, 0
		} else if mx >= w {
			ax, bx = w, w
		} else {
			ax = math.Max(0, math.Min(w, ax))
			bx = math.Max(0, math.Min(w, bx))
		}
		r.lines = append(r.lines, rline{ax, a.y, bx, b.y, dir})
	}
}

// spanFunc receives the coverage of one row: pixels [x, x+len(cov)) of
// device row y. cov is only valid during the call.
type spanFunc func(y, x int, cov []uint8)

// render rasterizes the accumulated lines with rule, calling fn for each row
// segment that may have nonzero coverage.
func (r *rasterizer) render(rule FillRule, fn spanFunc) {
	if len(r.lines) == 0 || r.box.Empty() {
		return
	}
	W := r.box.Dx()
	H := r.box.Dy()
	stride := W + 2
	bandH := 65536 / stride
	if bandH < 4 {
		bandH = 4
	}
	if bandH > H {
		bandH = H
	}
	if bandH > 256 {
		bandH = 256
	}
	r.sortByBand(bandH, H)
	// the accumulator comes from the pool for the call (a rasterizer
	// lives as long as its canvas, often a single band or layer)
	r.acc = accPool.Get(stride * bandH)
	defer func() {
		accPool.Put(r.acc)
		r.acc = nil
	}()
	if cap(r.cov) < W {
		r.cov = make([]uint8, W)
	}
	r.cov = r.cov[:W]
	if cap(r.minX) < bandH {
		r.minX = make([]int32, bandH)
		r.maxX = make([]int32, bandH)
	}
	r.minX, r.maxX = r.minX[:bandH], r.maxX[:bandH]
	for i := range r.minX {
		r.minX[i] = math.MaxInt32
		r.maxX[i] = -1
	}
	active := r.active[:0]
	defer func() { r.active = active[:0] }()
	next := 0
	for by := 0; by < H; by += bandH {
		bh := bandH
		if by+bh > H {
			bh = H - by
		}
		top, bot := float64(by), float64(by+bh)
		// drop finished, add new
		k := 0
		for _, li := range active {
			if r.lines[li].y1 > top {
				active[k] = li
				k++
			}
		}
		active = active[:k]
		for next < len(r.lines) && r.lines[next].y0 < bot {
			if r.lines[next].y1 > top {
				active = append(active, next)
			}
			next++
		}
		if len(active) == 0 {
			if next >= len(r.lines) {
				break
			}
			continue
		}
		for _, li := range active {
			l := &r.lines[li]
			x0, y0, x1, y1 := l.x0, l.y0, l.x1, l.y1
			if r.stop != nil && r.stop(int(math.Min(y1, bot)-math.Max(y0, top))+2) {
				return
			}
			if y0 < top {
				x0 += (x1 - x0) * (top - y0) / (y1 - y0)
				y0 = top
			}
			if y1 > bot {
				x1 = x0 + (x1-x0)*(bot-y0)/(y1-y0)
				y1 = bot
			}
			if y1 <= y0 {
				continue
			}
			r.accumulate(x0, y0-top, x1, y1-top, l.dir, W, stride)
		}
		for row := 0; row < bh; row++ {
			mn, mx := int(r.minX[row]), int(r.maxX[row])
			if mx < 0 {
				continue
			}
			if r.stop != nil && r.stop(mx-mn+1) {
				return
			}
			acc := r.acc[row*stride : row*stride+stride]
			if mx > W+1 {
				mx = W + 1
			}
			var s float32
			end := mx
			if end > W-1 {
				end = W - 1
			}
			cov := r.cov
			y := r.box.Min.Y + by + row
			ps := -1 // start of the pending nonzero span
			for x := mn; x <= end; {
				s += acc[x]
				v := s
				if v < 0 {
					v = -v
				}
				if rule == EvenOdd {
					if v > 1 {
						v -= 2 * float32(int(v*0.5))
						if v > 1 {
							v = 2 - v
						}
					}
				} else if v > 1 {
					v = 1
				}
				c := uint8(v*255 + 0.5)
				// cells with no deposit keep the same coverage
				j := x + 1
				for j <= end && acc[j] == 0 {
					j++
				}
				if c == 0 {
					if ps >= 0 {
						fn(y, r.box.Min.X+ps, cov[ps:x])
						ps = -1
					}
				} else {
					if ps < 0 {
						ps = x
					}
					run := cov[x:j]
					for k := range run {
						run[k] = c
					}
				}
				x = j
			}
			if ps >= 0 {
				fn(y, r.box.Min.X+ps, cov[ps:end+1])
			}
			clear(acc[mn : mx+1])
			r.minX[row] = math.MaxInt32
			r.maxX[row] = -1
		}
	}
}

// sortByBand orders lines by the band containing their top (counting
// sort, O(n)); within a band order is irrelevant.
func (r *rasterizer) sortByBand(bandH, H int) {
	nb := (H + bandH - 1) / bandH
	if nb <= 1 {
		return
	}
	if cap(r.counts) < nb+1 {
		r.counts = make([]int, nb+1)
	}
	counts := r.counts[:nb+1]
	clear(counts)
	band := func(l *rline) int {
		b := int(l.y0) / bandH
		if b >= nb {
			b = nb - 1
		}
		if b < 0 {
			b = 0
		}
		return b
	}
	for i := range r.lines {
		counts[band(&r.lines[i])+1]++
	}
	for i := 1; i <= nb; i++ {
		counts[i] += counts[i-1]
	}
	if cap(r.sorted) < len(r.lines) {
		r.sorted = make([]rline, len(r.lines))
	}
	out := r.sorted[:len(r.lines)]
	for i := range r.lines {
		b := band(&r.lines[i])
		out[counts[b]] = r.lines[i]
		counts[b]++
	}
	r.lines, r.sorted = out, r.lines
}

// accumulate deposits the signed area of one edge (band-relative coords,
// 0 <= x <= W) into r.acc.
func (r *rasterizer) accumulate(x0, y0, x1, y1 float64, dir float32, W, stride int) {
	dxdy := (x1 - x0) / (y1 - y0)
	x := x0
	yStart := int(y0)
	yEnd := int(math.Ceil(y1))
	fw := float64(W)
	for y := yStart; y < yEnd; y++ {
		rowTop := math.Max(float64(y), y0)
		rowBot := math.Min(float64(y+1), y1)
		dy := rowBot - rowTop
		if dy <= 0 {
			continue
		}
		xnext := x + dxdy*dy
		if y == yEnd-1 {
			xnext = x1
		}
		xnext = math.Max(0, math.Min(fw, xnext))
		d := float32(dy) * dir
		xa, xb := x, xnext
		if xa > xb {
			xa, xb = xb, xa
		}
		acc := r.acc[y*stride : y*stride+stride]
		x0f := math.Floor(xa)
		x0i := int(x0f)
		x1c := math.Ceil(xb)
		x1i := int(x1c)
		if x1i <= x0i+1 {
			xmf := float32(0.5*(x+xnext) - x0f)
			acc[x0i] += d - d*xmf
			acc[x0i+1] += d * xmf
			x1i = x0i + 1
		} else {
			s := float32(1 / (xb - xa))
			fx0 := float32(xa - x0f)
			a0 := 0.5 * s * (1 - fx0) * (1 - fx0)
			fx1 := float32(xb - x1c + 1)
			am := 0.5 * s * fx1 * fx1
			acc[x0i] += d * a0
			if x1i == x0i+2 {
				acc[x0i+1] += d * (1 - a0 - am)
			} else {
				a1 := s * (1.5 - fx0)
				acc[x0i+1] += d * (a1 - a0)
				ds := d * s
				for xi := x0i + 2; xi < x1i-1; xi++ {
					acc[xi] += ds
				}
				a2 := a1 + float32(x1i-x0i-3)*s
				acc[x1i-1] += d * (1 - a2 - am)
			}
			acc[x1i] += d * am
		}
		if int32(x0i) < r.minX[y] {
			r.minX[y] = int32(x0i)
		}
		if int32(x1i) > r.maxX[y] {
			r.maxX[y] = int32(x1i)
		}
		x = xnext
	}
}

// rasterizePath flattens p under m and renders its coverage within box.
func (r *rasterizer) rasterizePath(p *Path, m geom.Matrix, rule FillRule, box image.Rectangle, fn spanFunc) {
	r.reset(box)
	if box.Empty() || p.Empty() {
		return
	}
	cull := geom.Rect{Min: geom.Point{X: float64(box.Min.X), Y: float64(box.Min.Y)}, Max: geom.Point{X: float64(box.Max.X), Y: float64(box.Max.Y)}}
	if r.stop == nil {
		flattenFill(p, m, DefaultTolerance, cull, r.addLine)
	} else {
		n, halted := 0, false
		flattenFill(p, m, DefaultTolerance, cull, func(a, b geom.Point) {
			if halted {
				return
			}
			if n++; n&4095 == 0 && r.stop(4096*4) {
				halted = true
				return
			}
			r.addLine(a, b)
		})
		if halted {
			return
		}
	}
	r.render(rule, fn)
}

// pathDeviceBounds returns the integer device bounds of p under m (based on
// control points, so conservative), or ok=false if empty/invalid.
func pathDeviceBounds(p *Path, m geom.Matrix) (image.Rectangle, bool) {
	if p.Empty() {
		return image.Rectangle{}, false
	}
	b := m.TransformRect(p.ControlBounds())
	if m.IsIdentity() {
		b = p.ControlBounds()
	} else {
		// transform all points for a tighter box
		minX, minY := math.Inf(1), math.Inf(1)
		maxX, maxY := math.Inf(-1), math.Inf(-1)
		for _, q := range p.pts {
			t := m.Apply(q)
			minX = math.Min(minX, t.X)
			minY = math.Min(minY, t.Y)
			maxX = math.Max(maxX, t.X)
			maxY = math.Max(maxY, t.Y)
		}
		b = geom.Rect{Min: geom.Point{X: minX, Y: minY}, Max: geom.Point{X: maxX, Y: maxY}}
	}
	if !finitePt(b.Min) || !finitePt(b.Max) {
		// Non-finite transforms: fall back to "everything" and let clipping cull.
		if math.IsNaN(b.Min.X) || math.IsNaN(b.Min.Y) || math.IsNaN(b.Max.X) || math.IsNaN(b.Max.Y) {
			return image.Rectangle{}, false
		}
	}
	x0 := int(math.Floor(clampCoord(b.Min.X)))
	y0 := int(math.Floor(clampCoord(b.Min.Y)))
	x1 := int(math.Ceil(clampCoord(b.Max.X))) + 1
	y1 := int(math.Ceil(clampCoord(b.Max.Y))) + 1
	return image.Rect(x0, y0, x1, y1), true
}

// RasterizeMask renders p (transformed by m) with rule into an alpha mask
// covering bounds. Useful for custom effects (box shadows, SVG masks).
func RasterizeMask(p *Path, m geom.Matrix, rule FillRule, bounds image.Rectangle) *image.Alpha {
	mask := image.NewAlpha(bounds)
	pb, ok := pathDeviceBounds(p, m)
	if !ok {
		return mask
	}
	box := pb.Intersect(bounds)
	r := rasPool.Get().(*rasterizer)
	defer rasPool.Put(r)
	r.stop = nil
	r.rasterizePath(p, m, rule, box, func(y, x int, cov []uint8) {
		off := mask.PixOffset(x, y)
		copy(mask.Pix[off:off+len(cov)], cov)
	})
	return mask
}
