package engine

import (
	"fmt"
	"image"
	"image/color"
	"strings"
	"testing"
	"time"

	"browser/platform"
)

// vpPage has a fixed consent dialog in an iframe, a fixed header and an
// offscreen CSS animation: the shape of the news pages that repainted
// their fixed frame on every animation frame.
func vpPage() string {
	return `<!DOCTYPE html><style>
body{margin:0;font:15px sans-serif}
#hdr{position:fixed;top:0;left:0;right:0;height:40px;background:rgba(20,40,80,.9);color:#fff;z-index:5}
#cmp{position:fixed;left:40px;right:40px;bottom:20px;height:160px;border:0;box-shadow:0 4px 18px rgba(0,0,0,.5);border-radius:8px;z-index:6}
@keyframes spin{to{transform:rotate(360deg)}}
@keyframes pulse{to{background:rgb(200,0,0);transform:translateX(30px)}}
#sp{width:40px;height:40px;margin:20px;border:4px solid #888;border-top-color:#06c;border-radius:50%;animation:spin 1s linear infinite}
</style><div id=hdr>header <span id=hs>text</span></div>
<iframe id=cmp srcdoc="<body style='margin:0;background:#fff;font:14px sans-serif'><div style='margin:12px;padding:10px;border-radius:6px;box-shadow:0 2px 6px rgba(0,0,0,.4)'><h3 id=t>Consent</h3><p>We use cookies. <input type=checkbox id=cb></p><div id=sc style='height:24px;width:200px;overflow:hidden'><div style='height:20px;background:#c00'></div><div style='height:20px;background:#0a0'></div></div></div></body>"></iframe>` +
		tileFiller(30, "") + `<div id=sp></div>` + tileFiller(2, "")
}

// vpStep runs a rendering step as the event loop would (without marking
// the page dirty) and compares the frame with a direct paint.
func vpStep(t *testing.T, d *Doc, what string) {
	t.Helper()
	p := d.ds.p
	p.renderStep()
	ds := p.cur
	tree := ds.layoutTree()
	ref := image.NewRGBA(p.frame.Rect)
	ds.paintInto(ref, tree, ds.scrollX, ds.scrollY, true)
	if n, at := pixelDiff(p.frame, ref); n > 0 {
		t.Errorf("%s: %d pixels differ, first at %v: got %v want %v", what, n, at, p.frame.RGBAAt(at.X, at.Y), ref.RGBAAt(at.X, at.Y))
	}
}

func TestStationaryTiledFrames(t *testing.T) {
	s := newServer(t, map[string]string{"/v": vpPage()})
	for _, dpr := range []float64{1, 2} {
		t.Run(fmt.Sprint(dpr), func(t *testing.T) {
			tp := newTestPage(t, false, func(c *Config) { c.DPR = dpr })
			tp.load(s.URL + "/v")
			var st0, st tileStats
			tp.do(func(d *Doc) {
				tileStep(t, d, "first", true)
				st0 = d.ds.p.tiles.stats
			})
			// the offscreen animation keeps rendering: nothing to repaint
			for i := 0; i < 6 && !t.Failed(); i++ {
				time.Sleep(20 * time.Millisecond)
				tp.do(func(d *Doc) { vpStep(t, d, fmt.Sprintf("anim frame %d", i)) })
			}
			tp.do(func(d *Doc) { st = d.ds.p.tiles.stats })
			if st.vpSkipped-st0.vpSkipped < 4 {
				t.Errorf("stationary frames skipped %d times, want >= 4 (stats %+v)", st.vpSkipped-st0.vpSkipped, st)
			}
			// changes in the frame document, the fixed header and the
			// scrolling content are recomposited in place
			steps := []struct {
				what string
				f    func(d *Doc)
			}{
				{"frame text", func(d *Doc) {
					for _, c := range d.ds.frames {
						if e := c.doc.GetElementByID("t"); e != nil {
							e.AppendChild(c.doc.CreateTextNode(" more"))
						}
					}
				}},
				{"header text", func(d *Doc) {
					d.Document().GetElementByID("hs").AppendChild(d.Document().CreateTextNode(" changed"))
				}},
				{"header style", func(d *Doc) {
					d.Document().GetElementByID("hdr").SetAttribute("style", "background:#a30;height:60px")
				}},
				{"content", func(d *Doc) {
					d.Document().GetElementByID("p1").SetAttribute("style", "color:#c00;background:#ffc")
				}},
				{"frame moves", func(d *Doc) {
					d.Document().GetElementByID("cmp").SetAttribute("style", "bottom:120px")
				}},
				{"frame checkbox", func(d *Doc) {
					for _, c := range d.ds.frames {
						c.doc.GetElementByID("cb").SetChecked(true)
					}
				}},
				{"frame element scroll", func(d *Doc) {
					for _, c := range d.ds.frames {
						c.setElementScroll(c.doc.GetElementByID("sc"), 0, 16)
					}
				}},
				{"frame style", func(d *Doc) {
					for _, c := range d.ds.frames {
						c.doc.Body().SetAttribute("style", "margin:0;background:#eef")
					}
				}},
				{"nothing", func(d *Doc) {}},
				// an animation of a fixed box: patched in place
				// (RestylePaint), in the viewport layer
				{"fixed animation", func(d *Doc) {
					d.Document().GetElementByID("hs").SetAttribute("style", "display:inline-block;animation:pulse .3s linear infinite")
				}},
				{"fixed animation 1", func(d *Doc) { time.Sleep(40 * time.Millisecond) }},
				{"fixed animation 2", func(d *Doc) { time.Sleep(40 * time.Millisecond) }},
				{"fixed animation 3", func(d *Doc) { time.Sleep(40 * time.Millisecond) }},
			}
			for _, s := range steps {
				st0 = st
				tp.do(func(d *Doc) {
					s.f(d)
					vpStep(t, d, s.what)
					st = d.ds.p.tiles.stats
				})
				if st.frames == st0.frames {
					t.Errorf("%s: frame not tiled", s.what)
				}
				// (at DPR 2 the test viewport is 400x300 CSS px: the dialog
				// is most of it)
				if dpr == 1 && strings.HasPrefix(s.what, "frame text") && st.vpRegions == st0.vpRegions {
					t.Errorf("%s: not recomposited in part (stats %+v)", s.what, st)
				}
			}
			t.Logf("stats %+v", st)
		})
	}
}

// An offscreen animation on a page the compositor scrolls keeps the
// compositor's viewport layer capture (no repaint of the fixed content
// per frame); a change of the fixed content is captured again, and a
// compositor frame still equals the loop's frame.
func TestStationaryFramesKeepCompositorCapture(t *testing.T) {
	fl := &frameLog{keep: true}
	anim := `<style>@keyframes spin{to{transform:rotate(360deg)}}#sp{width:30px;height:30px;background:#06c;animation:spin 1s linear infinite}</style>`
	// (clipped: a rotating box at the end of the document would change
	// its scrollable height)
	tp := newCompPage(t, stripesPage(anim, `<div style="height:60px;overflow:hidden;padding:10px"><div id=sp></div></div>`), fl)
	waitBands(t, tp, 0, 1100)
	capture := func() *image.RGBA {
		var vl *image.RGBA
		tp.do(func(d *Doc) {
			vc := &d.ds.p.vlLast
			if vl = vc.vl; vl == nil && len(vc.vls) > 0 {
				vl = vc.vls[0].img // (layers in paint order: the box at the end of the document is swept under the badge)
			}
		})
		return vl
	}
	frames := func() (n int) {
		tp.do(func(d *Doc) { n = d.ds.p.tiles.stats.frames })
		return n
	}
	vl0, f0 := capture(), frames()
	if vl0 == nil {
		t.Fatal("no viewport layer capture")
	}
	time.Sleep(200 * time.Millisecond)
	if f := frames(); f-f0 < 3 {
		t.Fatalf("the animation rendered %d frames", f-f0)
	}
	if capture() != vl0 {
		t.Error("an offscreen animation captured the viewport layer again")
	}
	tp.do(func(d *Doc) {
		d.Document().GetElementByID("hdr").SetAttribute("style", "position:fixed;top:0;left:0;width:200px;height:30px;background:rgb(0,160,0)")
	})
	tp.waitFor0("new capture", func() bool { return capture() != vl0 })
	busy(t, tp, busyPeriod)
	t0 := time.Now()
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 250})
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 250})
	f, ok := fl.waitProbe(t, t0, stripeColor(5), busyFrameLimit())
	if !ok {
		t.Fatalf("no compositor frame (stats %+v)", compStatsOf(tp))
	}
	if got := f.img.RGBAAt(20, 10); got != (color.RGBA{0, 160, 0, 255}) {
		t.Errorf("compositor frame shows the header as %v, want the new green", got)
	}
	tp.idle()
	tp.do(func(d *Doc) { d.Document().GetElementByID("sp").SetAttribute("style", "animation:none") })
	tp.idle()
	img, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	// (the spinner is offscreen at this offset: the frames agree)
	if n, at := countDiff(f.img, img, 1); n > 0 {
		t.Errorf("compositor frame differs from the loop's frame in %d pixels (first at %v: %v vs %v)", n, at, f.img.RGBAAt(at.X, at.Y), img.RGBAAt(at.X, at.Y))
	}
}

// clusterRects keeps every rectangle once, merges nearby ones and keeps
// far-apart ones separate.
func TestClusterRects(t *testing.T) {
	r := image.Rect
	cases := []struct {
		in   []image.Rectangle
		want int
	}{
		{nil, 0},
		{[]image.Rectangle{r(0, 0, 10, 10)}, 1},
		// a ticker at the bottom, a spinner at the top
		{[]image.Rectangle{r(0, 600, 1280, 700), r(600, 20, 640, 60)}, 2},
		// small rectangles together
		{[]image.Rectangle{r(0, 0, 10, 10), r(40, 40, 50, 50), r(80, 0, 90, 10)}, 1},
		// neighbours together, one far away
		{[]image.Rectangle{r(0, 0, 300, 100), r(0, 100, 300, 200), r(900, 900, 1200, 1000)}, 2},
	}
	for i, c := range cases {
		got := clusterRects(c.in)
		if len(got) != c.want {
			t.Errorf("case %d: %d clusters, want %d: %v", i, len(got), c.want, got)
		}
		n := 0
		for _, cl := range got {
			n += len(cl)
		}
		if n != len(c.in) {
			t.Errorf("case %d: %d rectangles out, %d in", i, n, len(c.in))
		}
	}
	// far apart: at most 3 paints
	var far []image.Rectangle
	for i := 0; i < 6; i++ {
		far = append(far, r(i*400, i*400, i*400+20, i*400+20))
	}
	if got := clusterRects(far); len(got) != 3 {
		t.Errorf("%d clusters for 6 far-apart rectangles, want 3", len(got))
	}
	// many rectangles: one paint
	var many []image.Rectangle
	for i := 0; i < 200; i++ {
		many = append(many, r(i*50, (i%7)*300, i*50+20, (i%7)*300+20))
	}
	if got := clusterRects(many); len(got) != 1 || len(got[0]) != len(many) {
		t.Errorf("%d clusters for %d rectangles", len(got), len(many))
	}
}
