package gfx

import (
	"image"
	"math"
	"sync"

	"browser/internal/geom"
)

// Lazy path clips.
//
// A large ClipPath (rounded overflow clips, the "outside the border box"
// clips of box shadows, SVG clip paths) used to rasterize a dense mask
// over its whole bounds although later drawing often touches a small part
// of it. A lazyMask keeps the path's device edges and rasterizes chunks
// of lazyRows rows on first use (each chunk once, safe for concurrent use
// by the stripes of a parallel Flush). The coverage of a row depends only
// on the edges crossing it, so chunks are the rows a whole-box rasterization
// produces.

const (
	lazyRows = 16
	// lazyMinArea: see var below
	// lazyMaxLines bounds the edges a lazy clip keeps (bigger paths are
	// rasterized at once, with the interrupt polling of the eager path)
	lazyMaxLines = 1 << 18
	// lazyIndexSlack is the edge and bucket memory a lazy clip may keep
	// beyond the size of the eager (box-sized) mask; past it the clip is
	// rasterized at once (see newLazyMask)
	lazyIndexSlack = 16 << 10
)

type lazyMask struct {
	box    image.Rectangle
	rule   FillRule
	old    *clipRegion // previous clip when masked
	lines  []geom.Point
	bucket [][]int32 // per chunk: indices of the lines crossing its rows
	chunks []lazyChunk
	nidx   int // bucket entries (sum of len(bucket[i]))
}

type lazyChunk struct {
	once sync.Once
	pix  []uint8
}

var rasPool = sync.Pool{New: func() any { return new(rasterizer) }}

// newLazyMask flattens p under m for box. It returns nil when the path has
// no edges in box, and eager when the caller should rasterize the clip at
// once instead: a lazy mask keeps its edges plus, per chunk of rows, the
// indices of the edges crossing it, which for a path of many tall edges
// (a 20000-point zigzag polygon over a narrow box: megabytes) is far more
// than the box-sized mask the eager path keeps. Recording and the clip
// cache charge what a lazy mask holds (bytes), but a page can repeat such
// clips, so the index may not exceed the eager mask by more than
// lazyIndexSlack.
func newLazyMask(p *Path, m geom.Matrix, rule FillRule, box image.Rectangle, old *clipRegion) (lm *lazyMask, eager bool) {
	if 32*len(p.pts) > box.Dx()*box.Dy()+lazyIndexSlack {
		// about an edge per point (fewer when culled or horizontal,
		// more for curves): most likely too many edges for the box
		// (decided before flattening, which eager does again)
		return nil, true
	}
	cull := geom.Rect{Min: geom.Point{X: float64(box.Min.X), Y: float64(box.Min.Y)}, Max: geom.Point{X: float64(box.Max.X), Y: float64(box.Max.Y)}}
	var lines []geom.Point
	tooMany := false
	flattenFill(p, m, DefaultTolerance, cull, func(a, b geom.Point) {
		if tooMany || a.Y == b.Y {
			return
		}
		if len(lines) >= 2*lazyMaxLines {
			tooMany = true
			return
		}
		lines = append(lines, a, b)
	})
	if tooMany {
		return nil, true
	}
	if len(lines) == 0 {
		return nil, false
	}
	// The eager path shrinks a clip to the bounds of its nonzero coverage,
	// and painters size layers and effect regions from ClipBounds; the
	// bounds of the edges are those bounds but for pixels covered less
	// than 1/510 and for coverage cancelled by the previous clip.
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, q := range lines {
		minX, minY = math.Min(minX, q.X), math.Min(minY, q.Y)
		maxX, maxY = math.Max(maxX, q.X), math.Max(maxY, q.Y)
	}
	eb := image.Rect(int(math.Floor(clampCoord(minX))), int(math.Floor(clampCoord(minY))),
		int(math.Ceil(clampCoord(maxX))), int(math.Ceil(clampCoord(maxY))))
	box = box.Intersect(eb)
	if box.Empty() {
		return nil, false
	}
	nc := (box.Dy() + lazyRows - 1) / lazyRows
	// chunk range [c0, c1) of the edge at lines[k] (empty outside box)
	span := func(k int) (int, int) {
		a, b := lines[k], lines[k+1]
		y0, y1 := math.Min(a.Y, b.Y), math.Max(a.Y, b.Y)
		if !(y1 > float64(box.Min.Y)) || !(y0 < float64(box.Max.Y)) {
			return 0, 0
		}
		r0 := int(math.Floor(math.Max(y0, float64(box.Min.Y)))) - box.Min.Y
		r1 := int(math.Ceil(math.Min(y1, float64(box.Max.Y)))) - box.Min.Y
		return r0 / lazyRows, min((r1-1)/lazyRows+1, nc)
	}
	// size the index before building it
	nidx := 0
	counts := make([]int32, nc)
	for k := 0; k < len(lines); k += 2 {
		c0, c1 := span(k)
		for c := c0; c < c1; c++ {
			counts[c]++
		}
		nidx += max(c1-c0, 0)
	}
	if lazyIndexBytes(len(lines), nidx, nc) > box.Dx()*box.Dy()+lazyIndexSlack {
		return nil, true
	}
	lm = &lazyMask{box: box, rule: rule, lines: lines, bucket: make([][]int32, nc), chunks: make([]lazyChunk, nc), nidx: nidx}
	if old.masked() {
		lm.old = old
	}
	// one backing array for all buckets, each sized exactly
	idx := make([]int32, 0, nidx)
	for c, n := range counts {
		lm.bucket[c] = idx[len(idx) : len(idx) : len(idx)+int(n)]
		idx = idx[:len(idx)+int(n)]
	}
	for k := 0; k < len(lines); k += 2 {
		c0, c1 := span(k)
		for c := c0; c < c1; c++ {
			lm.bucket[c] = append(lm.bucket[c], int32(k))
		}
	}
	return lm, false
}

// lazyIndexBytes is the memory of the edges (npts points) and the chunk
// index (nidx entries over nc chunks) of a lazy mask.
func lazyIndexBytes(npts, nidx, nc int) int {
	return 16*npts + 4*nidx + (24+32)*nc
}

// row returns the coverage of pixels [x0, x0+n) of row y (inside box).
func (lm *lazyMask) row(y, x0, n int) []uint8 {
	i := (y - lm.box.Min.Y) / lazyRows
	ch := &lm.chunks[i]
	ch.once.Do(func() { ch.pix = lm.render(i) })
	w := lm.box.Dx()
	off := (y-lm.box.Min.Y-i*lazyRows)*w + x0 - lm.box.Min.X
	return ch.pix[off : off+n]
}

// render rasterizes chunk i.
func (lm *lazyMask) render(i int) []uint8 {
	y0 := lm.box.Min.Y + i*lazyRows
	y1 := min(y0+lazyRows, lm.box.Max.Y)
	w := lm.box.Dx()
	pix := make([]uint8, w*(y1-y0))
	r := rasPool.Get().(*rasterizer)
	defer rasPool.Put(r)
	r.stop = nil
	r.reset(image.Rect(lm.box.Min.X, y0, lm.box.Max.X, y1))
	for _, k := range lm.bucket[i] {
		r.addLine(lm.lines[k], lm.lines[k+1])
	}
	old := lm.old
	r.render(lm.rule, func(y, x int, cov []uint8) {
		row := pix[(y-y0)*w+(x-lm.box.Min.X):]
		copy(row, cov)
		if old != nil {
			om := old.row(y, x, len(cov))
			for j := range cov {
				row[j] = mul255(uint32(row[j]), uint32(om[j]))
			}
		}
	})
	r.lines = r.lines[:0]
	return pix
}

// bytes estimates the memory a lazy mask holds or may hold: its edges and
// chunk index plus a quarter of its area (callers rarely touch all of it;
// fullBytes counts all of it).
func (lm *lazyMask) bytes() int {
	return lm.box.Dx()*lm.box.Dy()/4 + lazyIndexBytes(len(lm.lines), lm.nidx, len(lm.chunks))
}

// fullBytes is bytes with every chunk rasterized.
func (lm *lazyMask) fullBytes() int {
	return lm.box.Dx()*lm.box.Dy() + lazyIndexBytes(len(lm.lines), lm.nidx, len(lm.chunks))
}

// lazyMinArea is the clip box area from which path clips are lazy
// (smaller clips are rasterized at once; a variable for tests).
var lazyMinArea = 4 << 10
