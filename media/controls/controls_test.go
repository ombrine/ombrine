package controls

import (
	"image"
	"image/png"
	"os"
	"math"
	"testing"

	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

func TestFormatTime(t *testing.T) {
	for in, want := range map[float64]string{0: "0:00", 5.9: "0:05", 65: "1:05", 3600 + 62: "1:01:02", math.NaN(): "0:00", -3: "0:00"} {
		if got := FormatTime(in); got != want {
			t.Errorf("FormatTime(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestHitTestAndPaint(t *testing.T) {
	r := geom.RectXYWH(10, 20, 640, 360)
	s := &State{Controls: true, Paused: true, Duration: 100, Current: 25, Volume: 1, Rate: 1,
		Buffered: [][2]float64{{0, 50}}, Captions: []string{"English"}, CaptionShowing: -1}
	g := layoutFor(r, s)
	if p, _ := HitTest(r, s, center(g.play).X, center(g.play).Y); p != Play {
		t.Errorf("play button: %v", p)
	}
	if p, v := HitTest(r, s, g.track.Min.X+g.track.W()/4, center(g.track).Y); p != Timeline || math.Abs(v-0.25) > 1e-9 {
		t.Errorf("timeline: %v %v", p, v)
	}
	if p, _ := HitTest(r, s, center(g.full).X, center(g.full).Y); p != Fullscreen {
		t.Errorf("fullscreen: %v", p)
	}
	if p, _ := HitTest(r, s, center(g.overlay).X, center(g.overlay).Y); p != OverlayPlay {
		t.Errorf("overlay: %v", p)
	}
	s.Menu = MenuSpeed
	g = layoutFor(r, s)
	if p, v := HitTest(r, s, center(g.items[3]).X, center(g.items[3]).Y); p != MenuItem || v != 3 {
		t.Errorf("menu item: %v %v", p, v)
	}
	c := gfx.NewCanvas(image.NewRGBA(image.Rect(0, 0, 700, 400)))
	db := text.NewFontDB()
	s.CueLines = []string{"Hello", "world"}
	Paint(c, db, r, s)
	sig := Sig(s)
	s.Current = 26
	if Sig(s) == sig {
		t.Error("signature ignores the position")
	}
	// audio panel and hostile sizes
	a := &State{Audio: true, Controls: true, Paused: true, Duration: math.Inf(1)}
	Paint(c, db, geom.RectXYWH(0, 0, 300, 54), a)
	Paint(c, db, geom.RectXYWH(0, 0, 1e9, 1e9), a)
	Paint(c, db, geom.RectXYWH(0, 0, 3, 3), s)
	if p, _ := HitTest(geom.RectXYWH(0, 0, 300, 54), a, 24, 27); p != Play {
		t.Errorf("audio play: %v", p)
	}
}

// TestDumpPNG writes a rendering of the controls to $CONTROLS_PNG (visual
// check during development).
func TestDumpPNG(t *testing.T) {
	out := os.Getenv("CONTROLS_PNG")
	if out == "" {
		t.Skip("CONTROLS_PNG not set")
	}
	img := image.NewRGBA(image.Rect(0, 0, 680, 520))
	for i := range img.Pix {
		img.Pix[i] = 90
	}
	c := gfx.NewCanvas(img)
	db := text.NewFontDB()
	Paint(c, db, geom.RectXYWH(20, 20, 640, 360), &State{Controls: true, Visible: true, Started: true, Duration: 754, Current: 123,
		Volume: 0.7, Rate: 1, Buffered: [][2]float64{{0, 300}}, Captions: []string{"English", "French"}, CaptionShowing: 0,
		CueLines: []string{"This is a caption line", "and a second one"}, Menu: MenuSpeed})
	Paint(c, db, geom.RectXYWH(20, 400, 300, 54), &State{Audio: true, Controls: true, Paused: true, Duration: 61, Current: 5, Volume: 1, Rate: 1})
	Paint(c, db, geom.RectXYWH(340, 400, 320, 100), &State{Controls: true, Paused: true, Duration: 10, Volume: 1, Rate: 1})
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}
