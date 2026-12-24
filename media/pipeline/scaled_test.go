package pipeline

import (
	"image"
	"testing"
	"time"

	"browser/media/codec/video"
	"browser/media/internal/fakemedia"
)

// ramp is a w x h frame with a horizontal luma ramp.
func ramp(w, h int) *video.Frame {
	f := grey(w, h, 0)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			f.Y[y*f.YStride+x] = byte(16 + x*219/max(1, w-1))
		}
	}
	return f
}

// CurrentFrameScaled converts straight to the painted size, caches per
// frame and size, follows the paused/newest-frame rules of CurrentFrame,
// returns the display-size frame when asked for that size, converts
// enlargements up to maxScaleUpArea at the painted size and leaves larger
// ones to the painter.
func TestLiveCurrentFrameScaled(t *testing.T) {
	clock := time.Unix(100, 0)
	l := NewLive(LiveConfig{Now: func() time.Time { return clock }})
	defer l.Close()
	if l.CurrentFrameScaled(64, 36) != nil || l.HasCurrentFrame() {
		t.Fatal("frame before any push")
	}
	l.SetPlaying(true)
	src := ramp(1920, 1080)
	l.PushVideo(src, clock)
	if !l.HasCurrentFrame() {
		t.Fatal("HasCurrentFrame false after a push")
	}
	img := l.CurrentFrameScaled(640, 360)
	if img == nil || img.Rect != image.Rect(0, 0, 640, 360) {
		t.Fatalf("scaled frame %v", img)
	}
	// close to converting at full size and box-filtering down
	full := image.NewRGBA(image.Rect(0, 0, 640, 360))
	video.ToRGBAScaled(full, full.Rect, src)
	for i := range img.Pix {
		if d := int(img.Pix[i]) - int(full.Pix[i]); d < -3 || d > 3 {
			t.Fatalf("pixel byte %d: %d, direct scaling %d", i, img.Pix[i], full.Pix[i])
		}
	}
	if again := l.CurrentFrameScaled(640, 360); again != img {
		t.Fatal("same frame and size converted again")
	}
	if fr := l.CurrentFrameScaled(1920, 1080); fr == nil || fr.Rect.Dx() != 1920 {
		t.Fatal("display size: want the full-size frame")
	}
	if fr := l.CurrentFrameScaled(2560, 1440); fr == nil || fr.Rect != image.Rect(0, 0, 2560, 1440) {
		t.Fatalf("enlarging up to 4K: want the painted size, got %v", fr)
	}
	if fr := l.CurrentFrameScaled(4000, 3000); fr == nil || fr.Rect.Dx() != 1920 {
		t.Fatal("enlarging past 4K: want the full-size frame")
	}
	// paused: the shown frame stays
	l.SetPlaying(false)
	l.PushVideo(grey(1920, 1080, 235), clock)
	if s := l.CurrentFrameScaled(640, 360); s.Pix[0] > 100 {
		t.Fatal("paused frame changed")
	}
	l.SetPlaying(true)
	if s := l.CurrentFrameScaled(640, 360); s.Pix[0] < 200 {
		t.Fatal("newest frame not shown after resume")
	}
	l.ResetVideo()
	if l.CurrentFrameScaled(640, 360) != nil || l.HasCurrentFrame() {
		t.Fatal("frame after ResetVideo")
	}
}

// reduce halves only 8-bit 4:2:0 frames, only while they stay at least
// twice the target, and reuses its scratch frames.
func TestReducer(t *testing.T) {
	var r reducer
	f := ramp(1921, 1081)
	g := r.reduce(f, 640, 360)
	if g.Width != 960 || g.Height != 540 {
		t.Fatalf("reduced to %dx%d", g.Width, g.Height)
	}
	if g2 := r.reduce(f, 200, 100); g2.Width != 240 || g2.Height != 135 {
		t.Fatalf("reduced to %dx%d", g2.Width, g2.Height)
	}
	if g3 := r.reduce(f, 1000, 600); g3 != f {
		t.Fatal("frame less than twice the target was reduced")
	}
	hi := &video.Frame{Width: 64, Height: 64, BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1}
	if r.reduce(hi, 8, 8) != hi {
		t.Fatal("10-bit frame was reduced")
	}
	if r.reduce(f, 0, 0) != f {
		t.Fatal("empty target")
	}
}

// BenchmarkLiveScaled1080pTo360p is the per-frame cost of a 1080p
// camera frame painted at 640x360: the scaled conversion (reduce +
// ToRGBAScaled) against converting at full size (what painting did
// before; the painter then also scaled the RGBA down).
func BenchmarkLiveScaled1080pTo360p(b *testing.B) {
	src := ramp(1920, 1080)
	b.Run("scaled", func(b *testing.B) {
		l := NewLive(LiveConfig{})
		defer l.Close()
		l.SetPlaying(true)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			l.PushVideo(src, time.Time{})
			l.CurrentFrameScaled(640, 360)
		}
	})
	b.Run("full", func(b *testing.B) {
		l := NewLive(LiveConfig{})
		defer l.Close()
		l.SetPlaying(true)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			l.PushVideo(src, time.Time{})
			l.CurrentFrame()
		}
	})
}

// The player converts the shown frame on demand: at the painted size
// (CurrentFrameScaled) or full size (CurrentFrame), each once per frame.
func TestPlayerCurrentFrameScaled(t *testing.T) {
	p, clk := newTestPlayer(t)
	spec := fakemedia.Spec{Video: true, W: 64, H: 32, FPS: 10, Duration: 2 * time.Second}
	p.OpenProgressive(NewCompleteSource(fakemedia.File(spec)), "video/x-fake")
	waitState(t, p, "enough data", func(s State) bool { return s.Ready == HaveEnoughData })
	if !p.HasCurrentFrame() {
		t.Fatal("no current frame")
	}
	s1 := p.CurrentFrameScaled(16, 8)
	if s1 == nil || s1.Rect != image.Rect(0, 0, 16, 8) {
		t.Fatalf("scaled frame %v", s1)
	}
	if p.CurrentFrameScaled(16, 8) != s1 {
		t.Fatal("same frame and size converted again")
	}
	f := p.CurrentFrame()
	if f == nil || f.Img == nil || f.Img.Rect.Dx() != 64 {
		t.Fatalf("full frame %+v", f)
	}
	if p.CurrentFrame().Img != f.Img {
		t.Fatal("full frame converted again")
	}
	if img := p.CurrentFrameScaled(64, 32); img != f.Img {
		t.Fatal("display size: want CurrentFrame's image")
	}
	gen := p.Update().FrameGen
	p.Play()
	clk.Add(300 * time.Millisecond)
	waitState(t, p, "next frame", func(s State) bool { return s.FrameGen != gen })
	if s2 := p.CurrentFrameScaled(16, 8); s2 == nil || s2 == s1 {
		t.Fatal("new frame not converted")
	}
}
