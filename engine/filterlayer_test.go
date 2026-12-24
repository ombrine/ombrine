package engine

import (
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	"browser/platform"
)

// Isolated filter groups (layout/isolate.go): blurred and drop-shadowed
// content is painted over its whole extent, so the tile cache and the
// compositor keep working on pages that have it.

// filterPage has blur and drop-shadow groups across band boundaries
// (256 device px), clipped by an overflow:hidden hero, nested in opacity
// and transforms, holding a canvas, plus a fixed blurred header painted
// below positioned scrolling content (hoisted) and a fixed drop-shadowed
// badge.
func filterPage() string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
body{margin:0;font:15px sans-serif}
.hero{position:relative;height:300px;overflow:hidden;background:#246}
.hero .bg{position:absolute;inset:-40px;background:linear-gradient(45deg,#f80,#08f);filter:blur(30px)}
.card{display:inline-block;width:230px;height:150px;margin:8px;border-radius:8px;background:linear-gradient(#fff,#eef);
  vertical-align:top;padding:8px;box-sizing:border-box}
.sh{filter:drop-shadow(3px 5px 6px rgba(0,0,0,.6))}
.bl{filter:blur(4px)}
.op{opacity:.8;transform:rotate(-3deg)}
#hdr{position:fixed;top:0;left:0;right:0;height:44px;background:rgba(255,255,255,.7);filter:blur(1px);z-index:1}
#badge{position:fixed;right:20px;bottom:20px;width:60px;height:30px;background:#c33;filter:drop-shadow(0 0 8px #000);z-index:3}
.pos{position:relative;z-index:2}
</style>
<div id=hdr>header</div><div id=badge></div>
<div class=hero><div class=bg id=bg></div><h1 style="position:relative;color:#fff;margin:0;padding:40px">Hero</h1></div>`)
	for i := 0; i < 40; i++ {
		cls := "card"
		switch i % 5 {
		case 1:
			cls += " sh"
		case 2:
			cls += " bl"
		case 3:
			cls += " op sh"
		}
		fmt.Fprintf(&b, `<div class="%s" id=c%d><b>Item %d</b><p>Lorem ipsum dolor sit amet.</p></div>`, cls, i, i)
		if i == 12 {
			b.WriteString(`<div class=bl style="margin:10px;width:300px"><canvas id=cv width=120 height=60 style="background:#ff0"></canvas> canvas</div>`)
		}
	}
	b.WriteString(`<div class=pos style="height:30px;background:#9c9">positioned</div>`)
	b.WriteString(tileFiller(10, ""))
	return b.String()
}

func TestFilteredLayersTiled(t *testing.T) {
	s := newServer(t, map[string]string{"/f": filterPage()})
	for _, dpr := range []float64{1, 2} {
		t.Run(fmt.Sprint(dpr), func(t *testing.T) {
			tp := newTestPage(t, false, func(c *Config) { c.DPR = dpr })
			tp.load(s.URL + "/f")
			tp.do(func(d *Doc) {
				ds := d.ds
				doc := d.Document()
				for i, y := range []float64{0, 128, 250, 700, 701, 1300, 64, 2000, 900} {
					switch i {
					case 3:
						doc.GetElementByID("c2").SetAttribute("style", "background:#c00")
					case 4:
						doc.GetElementByID("bg").SetAttribute("style", "background:linear-gradient(45deg,#0f8,#80f)")
					case 6:
						evalIn(d, `var c=document.getElementById("cv").getContext("2d");c.fillStyle="#00f";c.fillRect(10,10,50,30)`)
					case 7:
						r := doc.CreateRange()
						r.SelectNodeContents(doc.GetElementByID("c7"))
						doc.Selection().AddRange(r)
					}
					ds.scrollTo(0, y)
					tileStep(t, d, fmt.Sprintf("step %d scroll %v", i, y), true)
				}
			})
		})
	}
}

// evalIn runs script src in d's document (loop goroutine).
func evalIn(d *Doc, src string) {
	d.ds.runScript(nil, src, "test", false)
}

// The compositor scrolls pages with blurred and shadowed content, and its
// frames equal the loop's.
func TestFilteredLayersCompositor(t *testing.T) {
	fl := &frameLog{keep: true}
	tp := newCompPage(t, filterPage(), fl)
	waitBands(t, tp, 0, 1400)
	busy(t, tp, busyPeriod)
	t0 := time.Now()
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY + 100, DY: 300})
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY + 100, DY: 200})
	var f loggedFrame
	deadline := time.Now().Add(busyFrameLimit())
	for time.Now().Before(deadline) {
		fl.mu.Lock()
		if n := len(fl.frames); n > 0 && fl.frames[n-1].at.After(t0) {
			f = fl.frames[n-1]
		}
		fl.mu.Unlock()
		if st := compStatsOf(tp); f.img != nil && st.frames > 0 && st.fast == 2 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	st := compStatsOf(tp)
	if st.fast != 2 || f.img == nil {
		t.Fatalf("not scrolled by the compositor: stats %+v", st)
	}
	time.Sleep(20 * time.Millisecond)
	fl.mu.Lock()
	f = fl.frames[len(fl.frames)-1]
	fl.mu.Unlock()
	tp.idle()
	img, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	if got := evalJS(tp, `scrollY`); got != "500" {
		t.Fatalf("scrollY %s, want 500", got)
	}
	if n, at := countDiff(f.img, img, 1); n > 0 {
		t.Errorf("compositor frame differs from the loop's frame in %d pixels (first at %v: %v vs %v)", n, at, f.img.RGBAAt(at.X, at.Y), img.RGBAAt(at.X, at.Y))
	}
}

// hoistPage has fixed content painted below later positioned scrolling
// content that comes within a few pixels of it horizontally (columns)
// without overlapping (what kept tumblr off the tile cache): a fixed
// scrolling nav whose scrollbar strip is 3 px left of positioned text,
// a fixed sidebar box 2 px left of a positioned column.
func hoistPage() string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
body{margin:0;font:14px/17px sans-serif}
#nav{position:fixed;left:20px;top:100px;width:200px;height:300px;overflow:auto;background:#fff;border:1px solid #888}
#side{position:fixed;left:20px;top:420px;width:202px;height:100px;background:#c9c}
.it{position:relative;margin-left:224px;width:300px;height:30px}
.it span{position:relative;background:#ddd;padding-left:6px}
</style><div id=nav>` + strings.Repeat("<p>nav entry</p>", 40) + `</div><div id=side></div>`)
	for i := 0; i < 120; i++ {
		fmt.Fprintf(&b, `<div class=it><span>row %d</span></div>`, i)
	}
	return b.String()
}

func TestHoistNearMisses(t *testing.T) {
	s := newServer(t, map[string]string{"/h": hoistPage()})
	tp := newTestPage(t, false, func(c *Config) {})
	tp.load(s.URL + "/h")
	tp.do(func(d *Doc) {
		for i, y := range []float64{0, 3, 100, 800, 1300, 40} {
			d.ds.scrollTo(0, y)
			tileStep(t, d, fmt.Sprintf("step %d scroll %v", i, y), true)
		}
		if fb := d.ds.p.tiles.stats.fallback; len(fb) > 0 {
			t.Logf("fallbacks %v", fb)
		}
	})
}

// backdropPage has fixed backdrop-filter elements (a translucent
// blurred header, a rounded half-opaque badge) over scrolling content.
func backdropPage(extra string) string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
body{margin:0;font:15px sans-serif}
#hdr{position:fixed;top:0;left:0;right:0;height:56px;background:rgba(255,255,255,.5);backdrop-filter:blur(6px) saturate(1.5);z-index:5}
#badge{position:fixed;right:30px;bottom:30px;width:120px;height:50px;border-radius:14px;backdrop-filter:grayscale(1) blur(2px);opacity:.8;background:rgba(0,0,80,.2);z-index:6}
.s{height:90px;border-bottom:3px solid #333}
` + extra + `</style><div id=hdr>header text</div><div id=badge>badge</div>`)
	for i := 0; i < 70; i++ {
		fmt.Fprintf(&b, `<div class=s style="background:hsl(%d,70%%,60%%)">row %d <b>bold</b></div>`, i*23%360, i)
	}
	return b.String()
}

func TestBackdropTiled(t *testing.T) {
	s := newServer(t, map[string]string{"/b": backdropPage("")})
	for _, dpr := range []float64{1, 2} {
		t.Run(fmt.Sprint(dpr), func(t *testing.T) {
			tp := newTestPage(t, false, func(c *Config) { c.DPR = dpr })
			tp.load(s.URL + "/b")
			tp.do(func(d *Doc) {
				for i, y := range []float64{0, 45, 300, 1000, 1001, 120} {
					if i == 3 {
						d.Document().GetElementByID("hdr").AppendChild(d.Document().CreateTextNode(" changed"))
					}
					d.ds.scrollTo(0, y)
					tileStep(t, d, fmt.Sprintf("step %d scroll %v", i, y), true)
				}
			})
		})
	}
}

func TestBackdropCompositor(t *testing.T) {
	fl := &frameLog{keep: true}
	tp := newCompPage(t, backdropPage(""), fl)
	waitBands(t, tp, 0, 1400)
	busy(t, tp, busyPeriod)
	t0 := time.Now()
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY + 100, DY: 300})
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY + 100, DY: 150})
	deadline := time.Now().Add(busyFrameLimit())
	for (compStatsOf(tp).frames == 0 || compStatsOf(tp).fast < 2) && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if st := compStatsOf(tp); st.fast != 2 || st.frames == 0 {
		t.Fatalf("not scrolled by the compositor: %+v", st)
	}
	time.Sleep(20 * time.Millisecond)
	fl.mu.Lock()
	f := fl.frames[len(fl.frames)-1]
	fl.mu.Unlock()
	if !f.at.After(t0) {
		t.Fatal("no frame after the wheel")
	}
	tp.idle()
	if got := evalJS(tp, `scrollY`); got != "450" {
		t.Fatalf("scrollY %s, want 450", got)
	}
	img, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	if n, at := countDiff(f.img, img, 1); n > 0 {
		t.Errorf("compositor frame differs from the loop's frame in %d pixels (first at %v: %v vs %v)", n, at, f.img.RGBAAt(at.X, at.Y), img.RGBAAt(at.X, at.Y))
	}
}

// commitBands reports whether the compositor's commit has current
// (stale false) or any bands for device rows [y0, y1).
func commitBands(tp *testPage, y0, y1 int, stale bool) bool {
	cp := &tp.Page.comp
	cp.mu.Lock()
	defer cp.mu.Unlock()
	c := cp.c
	if c == nil || c.noFast != "" {
		return false
	}
	for i := y0 / tileBandDev; i <= (y1-1)/tileBandDev; i++ {
		if c.bands[i] == nil && (!stale || c.stale[i] == nil) {
			return false
		}
	}
	return true
}

// An idle page prepaints far ahead of the viewport, and the compositor
// shows bands of an earlier layout rather than white: a long script
// right after a change, then a long wheel scroll, shows no white.
func TestCompositorBusyNoWhite(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>body{margin:0;font:15px sans-serif}.r{height:80px;border-bottom:2px solid #444}</style>`)
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, `<div class=r style="background:hsl(%d,60%%,70%%)">row %d</div>`, i*37%360, i)
	}
	fl := &frameLog{keep: true}
	tp := newCompPage(t, b.String(), fl)
	// idle prepaint, without input or rendering requests
	tp.waitFor0("idle prepaint", func() bool { return commitBands(tp, 0, 600+10*tileBandDev, false) })
	// a change, then a long script right after the frame painting it:
	// the bands out of view keep the old tree
	tp.Eval(fmt.Sprintf(`document.body.style.fontSize='16px';requestAnimationFrame(function(){setTimeout(function(){console.log('nw-busy');var t=Date.now();while(Date.now()-t<%d){}},0)})`,
		busyPeriod.Milliseconds()))
	tp.waitFor0("busy loop", func() bool { return tp.logs.has("log nw-busy") })
	before := compStatsOf(tp)
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 2000})
	deadline := time.Now().Add(busyFrameLimit())
	for compStatsOf(tp).frames == before.frames && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	st := compStatsOf(tp)
	if st.frames == before.frames || st.fast != before.fast+1 {
		t.Fatalf("not scrolled by the compositor: %+v", st)
	}
	if st.checker != before.checker {
		t.Errorf("white bands shown after the wheel: %+v (stale frames %d)", st, st.stale-before.stale)
	}
	// (whether bands were still stale by then depends on the steps the
	// loop ran before the script: TestComposeStale covers them)
	t.Logf("stale frames %d", st.stale-before.stale)
}

// TestComposeStale: compose shows a stale band where the commit has no
// current one, and white only where it has neither.
func TestComposeStale(t *testing.T) {
	band := func(v uint8) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 8, tileBandDev))
		for i := range img.Pix {
			img.Pix[i] = v
		}
		return img
	}
	c := &compCommit{w: 8, h: 2 * tileBandDev, dpr: 1,
		bands: map[int]*image.RGBA{0: band(10)}, stale: map[int]*image.RGBA{0: band(20), 1: band(30)}}
	dst := image.NewRGBA(image.Rect(0, 0, 8, 2*tileBandDev))
	missing, stale := c.compose(dst, 0)
	if missing || !stale || dst.Pix[0] != 10 || dst.Pix[dst.PixOffset(0, tileBandDev)] != 30 {
		t.Errorf("missing %v stale %v pixels %d %d, want false true 10 30", missing, stale, dst.Pix[0], dst.Pix[dst.PixOffset(0, tileBandDev)])
	}
	missing, stale = c.compose(dst, tileBandDev)
	if !missing || !stale || dst.Pix[0] != 30 || dst.Pix[dst.PixOffset(0, tileBandDev)] != 255 {
		t.Errorf("at band 1: missing %v stale %v pixels %d %d, want true true 30 255", missing, stale, dst.Pix[0], dst.Pix[dst.PixOffset(0, tileBandDev)])
	}
}

// A fixed box overlapped by later-painted scrolling content further down
// (and one overlapped at the top): the display list is cut into layers in
// paint order, the compositor scrolls across the overlap and its frames
// equal the loop's.
func TestCompositorHoistRange(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>body{margin:0;font:15px sans-serif}.r{height:60px;border-bottom:1px solid #999}</style>
<div style="position:fixed;top:100px;left:0;width:200px;height:50px;background:rgba(200,0,0,.8)"></div>
<div style="position:fixed;top:0;left:300px;width:200px;height:40px;background:rgb(0,150,0)"></div>
<div style="position:relative;z-index:1;margin-left:350px;width:100px;height:20px;background:rgba(0,0,0,.5)">over</div>
<div style="height:500px"></div>
<div style="position:relative;z-index:1;width:300px;height:100px;background:rgb(0,0,200)">over <i>the</i> box</div>`)
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&b, `<div class=r style="position:relative">row %d <b>bold</b></div>`, i)
	}
	fl := &frameLog{keep: true}
	tp := newCompPage(t, b.String(), fl)
	waitBands(t, tp, 0, 1400)
	tp.do(func(d *Doc) {
		if n := d.ds.p.tiles.nScroll; n < 2 {
			t.Fatalf("%d scrolling layers, want 2 or more", n)
		}
	})
	busy(t, tp, busyPeriod)
	before := compStatsOf(tp)
	t0 := time.Now()
	tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 420})
	deadline := time.Now().Add(busyFrameLimit())
	for compStatsOf(tp).frames == before.frames && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	st := compStatsOf(tp)
	if st.fast != before.fast+1 || st.frames == before.frames {
		t.Fatalf("not scrolled by the compositor: %+v", st)
	}
	time.Sleep(20 * time.Millisecond)
	fl.mu.Lock()
	f := fl.frames[len(fl.frames)-1]
	fl.mu.Unlock()
	if !f.at.After(t0) {
		t.Fatal("no frame after the wheel")
	}
	tp.idle()
	if got := evalJS(tp, `scrollY`); got != "420" {
		t.Fatalf("scrollY %s, want 420", got)
	}
	img, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	if n, at := countDiff(f.img, img, 1); n > 0 {
		t.Errorf("compositor frame differs from the loop's frame in %d pixels (first at %v: %v vs %v)", n, at, f.img.RGBAAt(at.X, at.Y), img.RGBAAt(at.X, at.Y))
	}
	tp.do(func(d *Doc) {
		for _, y := range []float64{420, 0, 33, 700} {
			d.ds.scrollTo(0, y)
			tileStep(t, d, fmt.Sprintf("scroll %v", y), true)
		}
	})
}
