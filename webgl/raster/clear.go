package raster

import (
	"math"
	"sync"

	"browser/webgl/tex"
)

// clearRect returns the cleared rectangle: the framebuffer ∩ scissor.
func clearRect(fb *Framebuffer, st *State) (x0, y0, x1, y1 int, ok bool) {
	w, h := fb.Size()
	r := [4]int32{0, 0, int32(w), int32(h)}
	if st != nil && st.ScissorTest {
		sc := st.Scissor
		clampRect(&r, int64(sc[0]), int64(sc[1]), int64(sc[0])+int64(max(sc[2], 0)), int64(sc[1])+int64(max(sc[3], 0)))
	}
	if r[0] >= r[2] || r[1] >= r[3] {
		return 0, 0, 0, 0, false
	}
	return int(r[0]), int(r[1]), int(r[2]), int(r[3]), true
}

// rows runs fn over row bands of [y0, y1) in parallel for large areas.
func (r *Rasterizer) rows(y0, y1, width int, fn func(ya, yb int)) {
	n := y1 - y0
	nw := 1
	if n*width >= 1<<18 {
		nw = min(r.Workers(), max(1, n/8))
	}
	if nw <= 1 {
		fn(y0, y1)
		return
	}
	var wg sync.WaitGroup
	per := (n + nw - 1) / nw
	for ya := y0; ya < y1; ya += per {
		yb := min(ya+per, y1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn(ya, yb)
		}()
	}
	wg.Wait()
}

// fill writes texel into every pixel of the rectangle of a layer.
func (r *Rasterizer) fill(a Attachment, x0, y0, x1, y1 int, texel []byte) {
	img := a.Img
	bpp := img.Fmt.Bytes
	n := (x1 - x0) * bpp
	r.rows(y0, y1, x1-x0, func(ya, yb int) {
		for y := ya; y < yb; y++ {
			o := img.Offset(x0, y, a.Layer)
			row := img.Data[o : o+n]
			copy(row, texel)
			for k := bpp; k < n; k *= 2 {
				copy(row[k:], row[:k])
			}
		}
	})
}

// each calls fn for every texel of the rectangle (in parallel bands).
func (r *Rasterizer) each(a Attachment, x0, y0, x1, y1 int, fn func(px []byte)) {
	img := a.Img
	bpp := img.Fmt.Bytes
	r.rows(y0, y1, x1-x0, func(ya, yb int) {
		for y := ya; y < yb; y++ {
			o := img.Offset(x0, y, a.Layer)
			for x := x0; x < x1; x++ {
				fn(img.Data[o : o+bpp : o+bpp])
				o += bpp
			}
		}
	})
}

func validAtt(a Attachment) bool {
	return a.Img != nil && a.Layer >= 0 && a.Layer < a.Img.D && a.Img.W > 0 && a.Img.H > 0
}

func (r *Rasterizer) clearColorF(a Attachment, x0, y0, x1, y1 int, v [4]float32, mask [4]bool) {
	f := a.Img.Fmt
	if !f.IsColor() {
		return
	}
	texel := make([]byte, f.Bytes)
	if f.IsInteger() {
		iv := [4]int32{satI(v[0]), satI(v[1]), satI(v[2]), satI(v[3])}
		r.clearColorI(a, x0, y0, x1, y1, iv, mask)
		return
	}
	if mask == [4]bool{true, true, true, true} {
		f.StoreLinear(texel, v)
		r.fill(a, x0, y0, x1, y1, texel)
		return
	}
	if mask == [4]bool{} {
		return
	}
	r.each(a, x0, y0, x1, y1, func(px []byte) {
		d := f.LoadLinear(px)
		nv := v
		for k := 0; k < 4; k++ {
			if !mask[k] {
				nv[k] = d[k]
			}
		}
		f.StoreLinear(px, nv)
	})
}

func satI(f float32) int32 {
	if f != f {
		return 0
	}
	if f >= 2147483647 {
		return 2147483647
	}
	if f <= -2147483648 {
		return -2147483648
	}
	return int32(f)
}

func (r *Rasterizer) clearColorI(a Attachment, x0, y0, x1, y1 int, v [4]int32, mask [4]bool) {
	f := a.Img.Fmt
	if mask == [4]bool{true, true, true, true} {
		texel := make([]byte, f.Bytes)
		f.StoreI(texel, v)
		r.fill(a, x0, y0, x1, y1, texel)
		return
	}
	if mask == [4]bool{} {
		return
	}
	r.each(a, x0, y0, x1, y1, func(px []byte) {
		d := f.LoadI(px)
		nv := v
		for k := 0; k < 4; k++ {
			if !mask[k] {
				nv[k] = d[k]
			}
		}
		f.StoreI(px, nv)
	})
}

func (r *Rasterizer) clearDS(fb *Framebuffer, st *State, doDepth, doStencil bool, depth float32, stencil int32) {
	x0, y0, x1, y1, ok := clearRect(fb, st)
	if !ok {
		return
	}
	depth = clamp01(depth)
	sv := uint8(stencil)
	wm := uint8(0xFF)
	if st != nil {
		wm = uint8(st.StencilFront.WriteMask)
		if !st.DepthMask {
			doDepth = false
		}
	}
	if wm == 0 {
		doStencil = false
	}
	da, sa := fb.Depth, fb.Stencil
	if !validAtt(da) || !da.Img.Fmt.HasDepth() {
		doDepth = false
	}
	if !validAtt(sa) || !sa.Img.Fmt.HasStencil() {
		doStencil = false
	}
	same := doDepth && doStencil && da.Img == sa.Img && da.Layer == sa.Layer
	if doDepth {
		f := da.Img.Fmt
		if !f.HasStencil() || (same && wm == 0xFF) {
			texel := make([]byte, f.Bytes)
			f.StoreDepth(texel, depth)
			if f.HasStencil() {
				f.StoreStencil(texel, sv)
			}
			r.fill(da, x0, y0, x1, y1, texel)
			if same {
				return
			}
		} else {
			r.each(da, x0, y0, x1, y1, func(px []byte) { f.StoreDepth(px, depth) })
		}
	}
	if doStencil {
		f := sa.Img.Fmt
		r.each(sa, x0, y0, x1, y1, func(px []byte) {
			old := f.LoadStencil(px)
			f.StoreStencil(px, old&^wm|sv&wm)
		})
	}
}

// Clear implements glClear: mask is a combination of COLOR_BUFFER_BIT
// (every draw buffer with its colour mask; sRGB targets encode the
// colour), DEPTH_BUFFER_BIT (honours DepthMask) and STENCIL_BUFFER_BIT
// (honours the front stencil write mask); the scissor test applies.
func (r *Rasterizer) Clear(fb *Framebuffer, st *State, mask uint32, color [4]float32, depth float32, stencil int32) {
	if fb == nil {
		return
	}
	if mask&COLOR_BUFFER_BIT != 0 {
		for i := 0; i < MaxDrawBuffers; i++ {
			r.ClearBufferF(fb, st, i, color)
		}
	}
	r.clearDS(fb, st, mask&DEPTH_BUFFER_BIT != 0, mask&STENCIL_BUFFER_BIT != 0, depth, stencil)
}

func (r *Rasterizer) drawBufferAtt(fb *Framebuffer, db int) (Attachment, bool) {
	if fb == nil || db < 0 || db >= MaxDrawBuffers {
		return Attachment{}, false
	}
	a := fb.DrawBuffers[db]
	if a < 0 || a >= MaxDrawBuffers {
		return Attachment{}, false
	}
	att := fb.Color[a]
	return att, validAtt(att)
}

func colorMask(st *State, db int) [4]bool {
	if st == nil {
		return [4]bool{true, true, true, true}
	}
	return st.ColorMask[db]
}

// ClearBufferF implements clearBufferfv(COLOR, drawBuffer) for float and
// normalised attachments (integer attachments get the truncated values).
func (r *Rasterizer) ClearBufferF(fb *Framebuffer, st *State, drawBuffer int, v [4]float32) {
	a, ok := r.drawBufferAtt(fb, drawBuffer)
	if !ok {
		return
	}
	x0, y0, x1, y1, ok := clearRect(fb, st)
	if !ok {
		return
	}
	r.clearColorF(a, x0, y0, x1, y1, v, colorMask(st, drawBuffer))
}

// ClearBufferI implements clearBufferiv(COLOR, drawBuffer).
func (r *Rasterizer) ClearBufferI(fb *Framebuffer, st *State, drawBuffer int, v [4]int32) {
	a, ok := r.drawBufferAtt(fb, drawBuffer)
	if !ok || !a.Img.Fmt.IsColor() {
		return
	}
	x0, y0, x1, y1, ok := clearRect(fb, st)
	if !ok {
		return
	}
	if !a.Img.Fmt.IsInteger() {
		r.clearColorF(a, x0, y0, x1, y1, [4]float32{float32(v[0]), float32(v[1]), float32(v[2]), float32(v[3])}, colorMask(st, drawBuffer))
		return
	}
	r.clearColorI(a, x0, y0, x1, y1, v, colorMask(st, drawBuffer))
}

// ClearBufferUI implements clearBufferuiv(COLOR, drawBuffer).
func (r *Rasterizer) ClearBufferUI(fb *Framebuffer, st *State, drawBuffer int, v [4]uint32) {
	r.ClearBufferI(fb, st, drawBuffer, [4]int32{int32(v[0]), int32(v[1]), int32(v[2]), int32(v[3])})
}

// ClearDepthStencil implements clearBufferfv(DEPTH), clearBufferiv(STENCIL)
// and clearBufferfi(DEPTH_STENCIL), honouring the depth and stencil write
// masks and the scissor.
func (r *Rasterizer) ClearDepthStencil(fb *Framebuffer, st *State, clearDepth, clearStencil bool, depth float32, stencil int32) {
	if fb == nil {
		return
	}
	r.clearDS(fb, st, clearDepth, clearStencil, depth, stencil)
}

// Blit implements blitFramebuffer. readBuffer is the colour attachment
// index of src (glReadBuffer); colour goes to every draw buffer of dst.
// Rectangles are given as GL (x0, y0, x1, y1), mirrored when x1 < x0 or y1
// < y0. Destination pixels whose source pixel centre falls outside the
// source image are left untouched; the scissor test applies, masks do not.
// filter is NEAREST or LINEAR (LINEAR only affects colour). Format
// compatibility is the caller's check (integer formats copy integers;
// sRGB is decoded/encoded).
func (r *Rasterizer) Blit(src *Framebuffer, readBuffer int, dst *Framebuffer, st *State,
	sx0, sy0, sx1, sy1, dx0, dy0, dx1, dy1 int, mask, filter uint32) {
	if src == nil || dst == nil || sx0 == sx1 || sy0 == sy1 || dx0 == dx1 || dy0 == dy1 {
		return
	}
	cx0, cy0, cx1, cy1, ok := clearRect(dst, st)
	if !ok {
		return
	}
	bx0, bx1 := min(dx0, dx1), max(dx0, dx1)
	by0, by1 := min(dy0, dy1), max(dy0, dy1)
	x0, y0 := max(bx0, cx0), max(by0, cy0)
	x1, y1 := min(bx1, cx1), min(by1, cy1)
	if x0 >= x1 || y0 >= y1 {
		return
	}
	scx := (float64(sx1) - float64(sx0)) / (float64(dx1) - float64(dx0))
	scy := (float64(sy1) - float64(sy0)) / (float64(dy1) - float64(dy0))
	mapX := func(x int) float64 { return float64(sx0) + (float64(x)+0.5-float64(dx0))*scx }
	mapY := func(y int) float64 { return float64(sy0) + (float64(y)+0.5-float64(dy0))*scy }
	if mask&COLOR_BUFFER_BIT != 0 && readBuffer >= 0 && readBuffer < MaxDrawBuffers && validAtt(src.Color[readBuffer]) {
		sa := src.Color[readBuffer]
		for db := 0; db < MaxDrawBuffers; db++ {
			da, ok := r.drawBufferAtt(dst, db)
			if !ok {
				continue
			}
			r.blitColor(sa, da, x0, y0, x1, y1, mapX, mapY, filter == LINEAR)
		}
	}
	if mask&DEPTH_BUFFER_BIT != 0 && validAtt(src.Depth) && validAtt(dst.Depth) &&
		src.Depth.Img.Fmt.HasDepth() && dst.Depth.Img.Fmt.HasDepth() {
		r.blitNearest(src.Depth, dst.Depth, x0, y0, x1, y1, mapX, mapY, func(d, s []byte) {
			dst.Depth.Img.Fmt.StoreDepth(d, src.Depth.Img.Fmt.LoadDepth(s))
		})
	}
	if mask&STENCIL_BUFFER_BIT != 0 && validAtt(src.Stencil) && validAtt(dst.Stencil) &&
		src.Stencil.Img.Fmt.HasStencil() && dst.Stencil.Img.Fmt.HasStencil() {
		r.blitNearest(src.Stencil, dst.Stencil, x0, y0, x1, y1, mapX, mapY, func(d, s []byte) {
			dst.Stencil.Img.Fmt.StoreStencil(d, src.Stencil.Img.Fmt.LoadStencil(s))
		})
	}
}

func srcIndex(v float64, n int) (int, bool) {
	if !(v >= 0) || v >= float64(n) {
		return 0, false
	}
	return int(v), true
}

func (r *Rasterizer) blitRows(sa, da Attachment, y0, y1, width int, fn func(ya, yb int)) {
	// Keep overlapping self-blits serial so row reads/writes stay deterministic.
	if sa.Img == da.Img && sa.Layer == da.Layer {
		fn(y0, y1)
		return
	}
	r.rows(y0, y1, width, fn)
}

func (r *Rasterizer) blitNearest(sa, da Attachment, x0, y0, x1, y1 int, mapX, mapY func(int) float64, fn func(d, s []byte)) {
	si, di := sa.Img, da.Img
	if x1 > di.W {
		x1 = di.W
	}
	if y1 > di.H {
		y1 = di.H
	}
	r.blitRows(sa, da, y0, y1, x1-x0, func(ya, yb int) {
		for y := ya; y < yb; y++ {
			sy, ok := srcIndex(mapY(y), si.H)
			if !ok {
				continue
			}
			for x := x0; x < x1; x++ {
				sx, ok := srcIndex(mapX(x), si.W)
				if !ok {
					continue
				}
				so := si.Offset(sx, sy, sa.Layer)
				do := di.Offset(x, y, da.Layer)
				fn(di.Data[do:do+di.Fmt.Bytes], si.Data[so:so+si.Fmt.Bytes])
			}
		}
	})
}

func (r *Rasterizer) blitColor(sa, da Attachment, x0, y0, x1, y1 int, mapX, mapY func(int) float64, linear bool) {
	sf, df := sa.Img.Fmt, da.Img.Fmt
	if !sf.IsColor() || !df.IsColor() {
		return
	}
	if sf.IsInteger() || df.IsInteger() {
		if sf.IsInteger() != df.IsInteger() {
			return
		}
		r.blitNearest(sa, da, x0, y0, x1, y1, mapX, mapY, func(d, s []byte) { df.StoreI(d, sf.LoadI(s)) })
		return
	}
	if !linear {
		if sf == df {
			r.blitNearest(sa, da, x0, y0, x1, y1, mapX, mapY, func(d, s []byte) { copy(d, s) })
		} else {
			r.blitNearest(sa, da, x0, y0, x1, y1, mapX, mapY, func(d, s []byte) { df.StoreLinear(d, sf.LoadLinear(s)) })
		}
		return
	}
	si, di := sa.Img, da.Img
	x1, y1 = min(x1, di.W), min(y1, di.H)
	if sf.Internal == tex.RGBA8 && df.Internal == tex.RGBA8 {
		sbase, dbase := si.Offset(0, 0, sa.Layer), di.Offset(0, 0, da.Layer)
		sstride, dstride := si.W*4, di.W*4
		sdata, ddata := si.Data, di.Data
		r.blitRows(sa, da, y0, y1, x1-x0, func(ya, yb int) {
			for y := ya; y < yb; y++ {
				fy := mapY(y)
				if !(fy >= 0) || fy >= float64(si.H) {
					continue
				}
				v := fy - 0.5
				j0 := int(math.Floor(v))
				b := float32(v - float64(j0))
				ib := 1 - b
				ry0 := sbase + min(max(j0, 0), si.H-1)*sstride
				ry1 := sbase + min(max(j0+1, 0), si.H-1)*sstride
				dy := dbase + y*dstride
				for x := x0; x < x1; x++ {
					fx := mapX(x)
					if !(fx >= 0) || fx >= float64(si.W) {
						continue
					}
					u := fx - 0.5
					i0 := int(math.Floor(u))
					a := float32(u - float64(i0))
					ia := 1 - a
					ix0 := min(max(i0, 0), si.W-1) * 4
					ix1 := min(max(i0+1, 0), si.W-1) * 4
					p00 := sdata[ry0+ix0 : ry0+ix0+4 : ry0+ix0+4]
					p10 := sdata[ry0+ix1 : ry0+ix1+4 : ry0+ix1+4]
					p01 := sdata[ry1+ix0 : ry1+ix0+4 : ry1+ix0+4]
					p11 := sdata[ry1+ix1 : ry1+ix1+4 : ry1+ix1+4]
					dp := ddata[dy+x*4 : dy+x*4+4 : dy+x*4+4]
					for k := 0; k < 4; k++ {
						top := float32(u8f[p00[k]]*ia) + float32(u8f[p10[k]]*a)
						bot := float32(u8f[p01[k]]*ia) + float32(u8f[p11[k]]*a)
						dp[k] = to8(float32(top*ib) + float32(bot*b))
					}
				}
			}
		})
		return
	}
	load := func(x, y int) [4]float32 {
		x = min(max(x, 0), si.W-1)
		y = min(max(y, 0), si.H-1)
		o := si.Offset(x, y, sa.Layer)
		return sf.LoadLinear(si.Data[o : o+sf.Bytes])
	}
	r.blitRows(sa, da, y0, y1, x1-x0, func(ya, yb int) {
		for y := ya; y < yb; y++ {
			fy := mapY(y)
			if !(fy >= 0) || fy >= float64(si.H) {
				continue
			}
			v := fy - 0.5
			j0 := int(math.Floor(v))
			b := float32(v - float64(j0))
			for x := x0; x < x1; x++ {
				fx := mapX(x)
				if !(fx >= 0) || fx >= float64(si.W) {
					continue
				}
				u := fx - 0.5
				i0 := int(math.Floor(u))
				a := float32(u - float64(i0))
				p00, p10, p01, p11 := load(i0, j0), load(i0+1, j0), load(i0, j0+1), load(i0+1, j0+1)
				var c [4]float32
				for k := 0; k < 4; k++ {
					top := float32(p00[k]*(1-a)) + float32(p10[k]*a)
					bot := float32(p01[k]*(1-a)) + float32(p11[k]*a)
					c[k] = float32(top*(1-b)) + float32(bot*b)
				}
				o := di.Offset(x, y, da.Layer)
				df.StoreLinear(di.Data[o:o+df.Bytes], c)
			}
		}
	})
}

var _ = tex.RGBA8
