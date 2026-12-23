package gfx

import (
	"image"
	"testing"

	"browser/internal/geom"
)

type recSink struct {
	ops    []string
	clips  []int
	layers int
}

func (r *recSink) Fill(p *Path, rule FillRule, paint Paint, st *VectorState) {
	r.ops = append(r.ops, "fill")
	r.clips = append(r.clips, st.Clip.Depth())
}
func (r *recSink) Stroke(p *Path, s StrokeStyle, paint Paint, st *VectorState) {
	r.ops = append(r.ops, "stroke")
	r.clips = append(r.clips, st.Clip.Depth())
}
func (r *recSink) Image(src image.Image, sr, dr geom.Rect, f Filter, st *VectorState) {
	r.ops = append(r.ops, "image")
	r.clips = append(r.clips, st.Clip.Depth())
}
func (r *recSink) Mask(m *image.Alpha, dx, dy int, paint Paint, st *VectorState) {
	r.ops = append(r.ops, "mask")
	r.clips = append(r.clips, st.Clip.Depth())
}
func (r *recSink) PushLayer(o LayerOptions, st *VectorState) { r.ops = append(r.ops, "push"); r.layers++ }
func (r *recSink) PopLayer()                                 { r.ops = append(r.ops, "pop"); r.layers-- }

func TestVectorSinkForwarding(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 50, 50))
	c := NewCanvas(img)
	s := &recSink{}
	c.SetVectorSink(s)
	c.BeginParallel(4) // ignored in vector mode
	c.FillRect(geom.RectXYWH(0, 0, 10, 10), Solid{A: 255})
	c.Save()
	c.ClipRect(geom.RectXYWH(0, 0, 20, 20))
	p := &Path{}
	p.Circle(10, 10, 5)
	c.ClipPath(p, NonZero)
	c.Stroke(p, StrokeStyle{Width: 2}, Solid{A: 255})
	c.PushLayer(0.5)
	c.DrawImage(image.NewRGBA(image.Rect(0, 0, 4, 4)), geom.RectXYWH(0, 0, 4, 4), geom.RectXYWH(0, 0, 8, 8), true)
	c.FillMask(image.NewAlpha(image.Rect(0, 0, 3, 3)), 1, 1, Solid{A: 255})
	c.PopLayer()
	c.Restore()
	c.FillRing(geom.RectXYWH(0, 0, 20, 20), CornerRadii{}, geom.RectXYWH(2, 2, 16, 16), CornerRadii{}, Solid{A: 255})
	c.ClearRect(geom.RectXYWH(0, 0, 5, 5))
	c.Flush()
	want := []string{"fill", "stroke", "push", "image", "mask", "pop", "fill", "fill"}
	if len(s.ops) != len(want) {
		t.Fatalf("ops %v, want %v", s.ops, want)
	}
	for i := range want {
		if s.ops[i] != want[i] {
			t.Fatalf("ops %v, want %v", s.ops, want)
		}
	}
	wantClips := []int{0, 2, 2, 2, 0, 0}
	for i, d := range wantClips {
		if s.clips[i] != d {
			t.Errorf("op %d clip depth %d, want %d", i, s.clips[i], d)
		}
	}
	if s.layers != 0 {
		t.Errorf("unbalanced layers %d", s.layers)
	}
	for _, px := range img.Pix {
		if px != 0 {
			t.Fatal("vector mode rasterized pixels")
		}
	}
}
