package raster

import (
	"bytes"
	"math"
	"testing"

	"browser/webgl/tex"
)

func TestBlitParallelAndSelfOverlap(t *testing.T) {
	const W, H = 512, 512
	src := newFB(t, W, H, tex.RGBA8, tex.DEPTH24_STENCIL8)
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			o := src.Color[0].Img.Offset(x, y, 0)
			src.Color[0].Img.Data[o] = byte(x)
			src.Color[0].Img.Data[o+1] = byte(y)
			src.Color[0].Img.Data[o+2] = byte(x ^ y)
			src.Color[0].Img.Data[o+3] = 255
			do := src.Depth.Img.Offset(x, y, 0)
			src.Depth.Img.Fmt.StoreDepth(src.Depth.Img.Data[do:do+4], float32(x+y)/float32(W+H))
			src.Depth.Img.Fmt.StoreStencil(src.Depth.Img.Data[do:do+4], byte((x+y)&0xFF))
		}
	}
	for _, filter := range []uint32{NEAREST, LINEAR} {
		dst1 := newFB(t, W, H, tex.RGBA8, tex.DEPTH24_STENCIL8)
		dst4 := newFB(t, W, H, tex.RGBA8, tex.DEPTH24_STENCIL8)
		st := DefaultState(W, H)
		r1 := NewWithWorkers(1)
		r4 := NewWithWorkers(4)
		mask := uint32(COLOR_BUFFER_BIT)
		if filter == NEAREST {
			mask |= DEPTH_BUFFER_BIT | STENCIL_BUFFER_BIT
		}
		r1.Blit(src, 0, dst1, &st, 0, 0, W, H, 0, 0, W, H, mask, filter)
		r4.Blit(src, 0, dst4, &st, 0, 0, W, H, 0, 0, W, H, mask, filter)
		if !bytes.Equal(dst1.Color[0].Img.Data, dst4.Color[0].Img.Data) {
			t.Fatalf("filter %#x: parallel blit color mismatch", filter)
		}
		if filter == NEAREST && !bytes.Equal(dst1.Depth.Img.Data, dst4.Depth.Img.Data) {
			t.Fatalf("filter %#x: parallel blit depth/stencil mismatch", filter)
		}
	}

	// Self-blit with overlapping rectangles must stay deterministic (no data race).
	self1 := newFB(t, 256, 256, tex.RGBA8, 0)
	self4 := newFB(t, 256, 256, tex.RGBA8, 0)
	for i := range self1.Color[0].Img.Data {
		self1.Color[0].Img.Data[i] = byte(i * 13)
		self4.Color[0].Img.Data[i] = byte(i * 13)
	}
	st := DefaultState(256, 256)
	NewWithWorkers(1).Blit(self1, 0, self1, &st, 0, 0, 200, 200, 32, 32, 232, 232, COLOR_BUFFER_BIT, NEAREST)
	NewWithWorkers(4).Blit(self4, 0, self4, &st, 0, 0, 200, 200, 32, 32, 232, 232, COLOR_BUFFER_BIT, NEAREST)
	if !bytes.Equal(self1.Color[0].Img.Data, self4.Color[0].Img.Data) {
		t.Fatal("overlapping self-blit differed between 1 and 4 workers")
	}
}

func TestDepth32FDirect(t *testing.T) {
	for _, dfmt := range []uint32{tex.DEPTH_COMPONENT32F, tex.DEPTH32F_STENCIL8} {
		fb := newFB(t, 16, 16, tex.RGBA8, dfmt)
		r := NewWithWorkers(2)
		st := DefaultState(16, 16)
		r.Clear(fb, &st, COLOR_BUFFER_BIT|DEPTH_BUFFER_BIT|STENCIL_BUFFER_BIT, [4]float32{0, 0, 0, 1}, 0.5, 0)

		st.DepthTest = true
		st.DepthFunc = LESS
		quad := func(z float32) *Vertices {
			return &Vertices{Pos: []float32{-1, -1, z, 1, 3, -1, z, 1, -1, 3, z, 1}}
		}
		// z_ndc = 0.5 -> z_win = 0.75 > 0.5: fails LESS.
		if err := r.Draw(&Draw{Mode: TRIANGLES, Verts: quad(0.5), State: &st, FB: fb, NewShader: solid([4]float32{1, 0, 0, 1})}); err != nil {
			t.Fatal(err)
		}
		if got := px(fb, 4, 4); got[0] != 0 || got[1] != 0 || got[2] != 0 {
			t.Fatalf("%#x: failed LESS wrote %v", dfmt, got)
		}
		// z_ndc = -0.5 -> z_win = 0.25 < 0.5: passes LESS and updates depth to 0.25.
		if err := r.Draw(&Draw{Mode: TRIANGLES, Verts: quad(-0.5), State: &st, FB: fb, NewShader: solid([4]float32{0, 1, 0, 1})}); err != nil {
			t.Fatal(err)
		}
		if got := px(fb, 4, 4); got[1] != 255 {
			t.Fatalf("%#x: passed LESS got %v", dfmt, got)
		}
		// z_ndc = -0.2 -> z_win = 0.4 > 0.25: fails LESS against updated depth.
		if err := r.Draw(&Draw{Mode: TRIANGLES, Verts: quad(-0.2), State: &st, FB: fb, NewShader: solid([4]float32{0, 0, 1, 1})}); err != nil {
			t.Fatal(err)
		}
		if got := px(fb, 4, 4); got[1] != 255 || got[2] != 0 {
			t.Fatalf("%#x: second LESS got %v", dfmt, got)
		}
		// Verify stored depth value is 0.25.
		o := fb.Depth.Img.Offset(4, 4, 0)
		d := fb.Depth.Img.Fmt.LoadDepth(fb.Depth.Img.Data[o : o+fb.Depth.Img.Fmt.Bytes])
		if math.Abs(float64(d-0.25)) > 1e-6 {
			t.Fatalf("%#x: stored depth = %v want 0.25", dfmt, d)
		}
	}
}

func BenchmarkBlitRGBA8(b *testing.B) {
	const W, H = 512, 512
	src := newFB(b, W, H, tex.RGBA8, 0)
	dst := newFB(b, W, H, tex.RGBA8, 0)
	st := DefaultState(W, H)
	r := NewWithWorkers(4)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.Blit(src, 0, dst, &st, 0, 0, W, H, 0, 0, W, H, COLOR_BUFFER_BIT, LINEAR)
	}
}
