package engine

import (
	"fmt"
	"image"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/platform"
	"browser/profile"
)

// diffRectInRef is a simple pixel-by-pixel reference for diffRectIn.
func diffRectInRef(prev, f *image.RGBA, r image.Rectangle) image.Rectangle {
	r = r.Intersect(f.Rect)
	if r.Empty() {
		return image.Rectangle{}
	}
	minX, minY, maxX, maxY := r.Max.X, r.Max.Y, r.Min.X, r.Min.Y
	found := false
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			fo := f.PixOffset(x, y)
			po := prev.PixOffset(x, y)
			if f.Pix[fo] != prev.Pix[po] || f.Pix[fo+1] != prev.Pix[po+1] ||
				f.Pix[fo+2] != prev.Pix[po+2] || f.Pix[fo+3] != prev.Pix[po+3] {
				found = true
				minX = min(minX, x)
				minY = min(minY, y)
				maxX = max(maxX, x+1)
				maxY = max(maxY, y+1)
			}
		}
	}
	if !found {
		return image.Rectangle{}
	}
	return image.Rect(minX, minY, maxX, maxY)
}

func TestDiffRectInMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	sizes := [][2]int{{1, 1}, {7, 5}, {16, 16}, {63, 40}, {128, 96}, {257, 130}}
	for _, sz := range sizes {
		w, h := sz[0], sz[1]
		prev := image.NewRGBA(image.Rect(0, 0, w, h))
		cur := image.NewRGBA(image.Rect(0, 0, w, h))
		for i := range prev.Pix {
			prev.Pix[i] = 0xff
			cur.Pix[i] = 0xff
		}
		// Identical images
		if got := diffRectIn(prev, cur, prev.Rect); !got.Empty() {
			t.Fatalf("%dx%d identical: got %v, want empty", w, h, got)
		}
		// Centered white-margin diffs (like about:settings), single-pixel diffs,
		// edge diffs, and random sub-rectangles.
		for trial := 0; trial < 30; trial++ {
			copy(cur.Pix, prev.Pix)
			switch trial % 5 {
			case 0:
				// single pixel (including each channel byte 0..3)
				x, y, ch := rng.Intn(w), rng.Intn(h), rng.Intn(4)
				cur.Pix[cur.PixOffset(x, y)+ch] ^= 0x55
			case 1:
				// centered column with white margins left & right
				lx := w / 5
				rx := w - w/5
				if rx <= lx {
					lx, rx = 0, w
				}
				ty := rng.Intn(h)
				by := ty + 1 + rng.Intn(h-ty)
				for y := ty; y < by; y++ {
					for x := lx; x < rx; x++ {
						cur.Pix[cur.PixOffset(x, y)+rng.Intn(4)] ^= 1
					}
				}
			case 2:
				// sparse random pixels
				n := 1 + rng.Intn(8)
				for k := 0; k < n; k++ {
					x, y := rng.Intn(w), rng.Intn(h)
					cur.Pix[cur.PixOffset(x, y)+rng.Intn(4)] ^= 0xff
				}
			case 3:
				// full frame change
				for i := range cur.Pix {
					cur.Pix[i] ^= 0x11
				}
			case 4:
				// corners only
				cur.Pix[cur.PixOffset(0, 0)+2] ^= 1
				cur.Pix[cur.PixOffset(w-1, h-1)+3] ^= 1
			}
			// Test both full rect and a random clipped subrect
			rects := []image.Rectangle{prev.Rect}
			x0, y0 := rng.Intn(w), rng.Intn(h)
			x1, y1 := x0+rng.Intn(w-x0+1), y0+rng.Intn(h-y0+1)
			rects = append(rects, image.Rect(x0, y0, x1, y1))
			for _, sub := range rects {
				got := diffRectIn(prev, cur, sub)
				want := diffRectInRef(prev, cur, sub)
				if got != want {
					t.Fatalf("%dx%d trial %d sub %v: got %v, want %v", w, h, trial, sub, got, want)
				}
			}
		}
	}
}

// TestSettingsStickySidebarCompositorScroll checks that about:settings'
// sticky sidebar (.side { position: sticky; top: 0 }) does not force
// compositor wheel declines at the top of the page (y=0..80), and that
// compositor-composed frames across the unstuck-to-stuck transition are
// pixel-identical to layout's direct rendering.
func TestSettingsStickySidebarCompositorScroll(t *testing.T) {
	prof := profile.OpenInMemory()
	fl := &frameLog{keep: true}
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) {
		c.Width, c.Height, c.DPR = 1280, 800, 1
		c.NoSmoothScroll = true
		c.OnFrame = fl.onFrame
	})
	tp.load("about:settings")
	waitCommit(t, tp)

	// At scrollY=0, the commit should model the sticky sidebar across the
	// entire scrollable range (lo == 0, hi == maxY > 1000).
	var lo, hi, maxY float64
	tp.do(func(d *Doc) {
		cp := &d.ds.p.comp
		cp.mu.Lock()
		if cp.c != nil {
			lo, hi, maxY = cp.c.lo, cp.c.hi, cp.c.maxY
		}
		cp.mu.Unlock()
	})
	if lo != 0 || hi < maxY-1 || !(maxY > 1000) {
		t.Fatalf("at y=0: commit range [%.0f, %.0f] of maxY=%.0f, want full [0, %.0f]", lo, hi, maxY, maxY)
	}

	// Scroll from y=0 across the sticky transition (0 -> 20 -> 30 -> 50 -> 60 -> 80 -> 100 -> 300)
	// via wheel events and verify zero "sticky range" declines and pixel equality
	// against direct rendering (Snapshot).
	for _, dy := range []float64{20, 10, 20, 10, 20, 20, 200} {
		tp.SendInput(platform.WheelEvent{X: 640, Y: 400, DY: dy, DeltaMode: platform.DeltaPixel})
		tp.idle()
		var sy float64
		tp.do(func(d *Doc) { _, sy = d.Scroll() })
		snap, err := tp.Snapshot(false)
		if err != nil {
			t.Fatal(err)
		}
		var presented *image.RGBA
		tp.ReadFrame(func(img *image.RGBA, _ image.Rectangle) {
			if img != nil {
				presented = image.NewRGBA(img.Rect)
				copy(presented.Pix, img.Pix)
			}
		})
		if presented == nil {
			t.Fatalf("y=%.0f: no presented frame", sy)
		}
		if n, at := countDiff(presented, snap, 1); n > 0 {
			t.Errorf("y=%.0f: presented frame differs from Snapshot in %d pixels (first at %v: %v vs %v)",
				sy, n, at, presented.RGBAAt(at.X, at.Y), snap.RGBAAt(at.X, at.Y))
		}
	}

	var st ScrollStats
	tp.do(func(d *Doc) { st = d.ScrollStats() })
	if st.Declined["sticky range"] != 0 {
		t.Errorf("got %d sticky range declines, want 0 (%s)", st.Declined["sticky range"], st)
	}
	if st.CompositorScrolls < 7 {
		t.Errorf("got %d compositor scrolls, want >= 7 (%s)", st.CompositorScrolls, st)
	}
}

// TestSettingsScrollPhoneVisualParity verifies that scrolling about:settings
// at a phone viewport (412x915 CSS px at DPR 2.6, MobileViewport) produces
// presented frames visually identical to direct Snapshot rendering.
func TestSettingsScrollPhoneVisualParity(t *testing.T) {
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) {
		c.Width = int(math.Round(412 * 2.6))
		c.Height = int(math.Round(915 * 2.6))
		c.DPR = 2.6
		c.MobileViewport = true
		c.MaxTouchPoints = 5
		c.NoSmoothScroll = true
	})
	tp.load("about:settings")
	waitCommit(t, tp)
	for _, dy := range []float64{650, 1300, 2600} {
		tp.TouchScroll(500, 1200, 0, dy)
		tp.idle()
		var sy float64
		tp.do(func(d *Doc) { _, sy = d.Scroll() })
		snap, err := tp.Snapshot(false)
		if err != nil {
			t.Fatal(err)
		}
		var presented *image.RGBA
		tp.ReadFrame(func(img *image.RGBA, _ image.Rectangle) {
			if img != nil {
				presented = image.NewRGBA(img.Rect)
				copy(presented.Pix, img.Pix)
			}
		})
		if presented == nil {
			t.Fatalf("y=%.1f: no presented frame", sy)
		}
		// Compare rows 1..H-1 (same top-edge band vs direct AA note as desktop).
		diff := 0
		var firstPt image.Point
		for y := 1; y < snap.Rect.Dy(); y++ {
			for x := 0; x < snap.Rect.Dx(); x++ {
				a, b := presented.RGBAAt(x, y), snap.RGBAAt(x, y)
				if absInt(int(a.R)-int(b.R)) > 1 || absInt(int(a.G)-int(b.G)) > 1 || absInt(int(a.B)-int(b.B)) > 1 {
					if diff == 0 {
						firstPt = image.Pt(x, y)
					}
					diff++
				}
			}
		}
		if diff > 0 {
			t.Errorf("phone y=%.1f: presented differs from Snapshot in %d pixels (first at %v: %v vs %v)",
				sy, diff, firstPt, presented.RGBAAt(firstPt.X, firstPt.Y), snap.RGBAAt(firstPt.X, firstPt.Y))
		}
	}
}

// TestCompositorScrollKeepsSwapFastPath verifies that during paced
// compositor scrolling (where the loop runs renderStep between scroll
// steps), the loop does not clear compShown and break the compositor's
// zero-copy swap fast path on desktop or phone viewports.
func TestCompositorScrollKeepsSwapFastPath(t *testing.T) {
	for _, tc := range []struct {
		name   string
		w, h   int
		dpr    float64
		mobile bool
		touch  bool
	}{
		{"desktop", 1280, 800, 1.0, false, false},
		{"phone", 1071, 2379, 2.6, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prof := profile.OpenInMemory()
			tp := newTestPage(t, false, withProfile(prof), func(c *Config) {
				c.Width, c.Height, c.DPR = tc.w, tc.h, tc.dpr
				c.MobileViewport = tc.mobile
				if tc.mobile {
					c.MaxTouchPoints = 5
				}
				c.NoSmoothScroll = true
			})
			tp.load("about:settings")
			waitCommit(t, tp)
			// Prepaint a few bands ahead so compositor frames are complete.
			waitBands(t, tp, 0, min(tc.h+4*tileBandDev, 6000))

			var swaps0, frames0 int
			tp.do(func(d *Doc) {
				cp := &d.ds.p.comp
				cp.mu.Lock()
				swaps0, frames0 = cp.stats.swaps, cp.stats.frames
				cp.mu.Unlock()
			})

			for i := 0; i < 12; i++ {
				if tc.touch {
					tp.TouchScroll(tc.w/2, tc.h/2, 0, 130)
				} else {
					tp.SendInput(platform.WheelEvent{X: tc.w / 2, Y: tc.h / 2, DY: 100, DeltaMode: platform.DeltaPixel})
				}
				// Let the compositor present and the loop catch up (sync + renderStep)
				// on every single step: before the fix, every loop renderStep cleared
				// compShown, reducing swaps to ~0.
				tp.idle()
			}

			var swaps, compFrames int
			tp.do(func(d *Doc) {
				cp := &d.ds.p.comp
				cp.mu.Lock()
				swaps = cp.stats.swaps - swaps0
				compFrames = cp.stats.frames - frames0
				cp.mu.Unlock()
			})
			if compFrames < 8 {
				t.Fatalf("too few compositor frames: %d", compFrames)
			}
			// After the first compositor frame establishes compShown, subsequent
			// paced frames should swap instead of re-diffing the full framebuffer.
			if swaps < compFrames/2 {
				t.Errorf("%s: compositor swaps=%d out of %d frames (want >= %d): loop renderStep cleared compShown",
					tc.name, swaps, compFrames, compFrames/2)
			}
		})
	}
}

func makeComparableDocHTML() string {
	var b strings.Builder
	b.WriteString(`<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><style>
body{font-family:sans-serif;margin:0;background:#fff;color:#222}
header{padding:16px 24px;border-bottom:1px solid #ddd;background:#fafafa}
header h1{font-size:20px;margin:0}
main{max-width:780px;margin:0 auto;padding:8px 24px 48px}
section.card{border:1px solid #ddd;border-radius:8px;padding:6px 18px 14px;margin:10px 0;background:#fff}
h2{font-size:15px;color:#555;margin:22px 0 6px;font-weight:normal}
h3{font-size:16px;margin:10px 0 8px}
.opt{padding:8px 0;border-top:1px solid #f0f0f0}
.opt:first-of-type{border-top:0}
.desc{color:#5f6368;font-size:13px}
</style></head><body><header><h1>Documentation</h1></header><main>`)
	for g := 0; g < 11; g++ {
		fmt.Fprintf(&b, `<h2>Section Group %d</h2>`, g+1)
		for s := 0; s < 3; s++ {
			fmt.Fprintf(&b, `<section class="card"><h3>Topic %d.%d</h3>`, g+1, s+1)
			for r := 0; r < 4; r++ {
				fmt.Fprintf(&b, `<div class="opt"><div>Option label %d.%d.%d</div><div class="desc">A descriptive paragraph explaining this documentation item and how it behaves across different configurations and platforms.</div></div>`, g+1, s+1, r+1)
			}
			b.WriteString(`</section>`)
		}
	}
	b.WriteString(`</main></body></html>`)
	return b.String()
}

type frameStats struct {
	durations []time.Duration
}

func (fs *frameStats) summary() string {
	if len(fs.durations) == 0 {
		return "n=0"
	}
	v := slices.Clone(fs.durations)
	slices.Sort(v)
	p := func(q float64) float64 {
		idx := min(len(v)-1, int(q*float64(len(v))))
		return float64(v[idx]) / float64(time.Millisecond)
	}
	var sum time.Duration
	for _, d := range v {
		sum += d
	}
	avg := float64(sum) / float64(len(v)) / float64(time.Millisecond)
	return fmt.Sprintf("n=%d avg=%.2fms p50=%.2fms p95=%.2fms max=%.2fms",
		len(v), avg, p(0.50), p(0.95), p(1.0))
}

func TestSettingsScrollProfile(t *testing.T) {
	profDir := os.Getenv("SETTINGS_SCROLL_PROF")
	if profDir == "" {
		t.Skip("set SETTINGS_SCROLL_PROF=<dir> to run settings scroll profiling")
	}
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		t.Fatal(err)
	}

	docSrv := newServer(t, map[string]string{"/doc": makeComparableDocHTML()})

	type scenario struct {
		name     string
		url      string
		cssW     int
		cssH     int
		dpr      float64
		mobile   bool
		useTouch bool
		hover    bool
		smooth   bool
		cold     bool
		stepDY   float64
	}
	scenarios := []scenario{
		{name: "settings-desktop-cold", url: "about:settings", cssW: 1280, cssH: 800, dpr: 1.0, cold: true, stepDY: 120},
		{name: "doc-desktop-cold", url: docSrv.URL + "/doc", cssW: 1280, cssH: 800, dpr: 1.0, cold: true, stepDY: 120},
		{name: "settings-desktop-hover", url: "about:settings", cssW: 1280, cssH: 800, dpr: 1.0, hover: true, stepDY: 120},
		{name: "doc-desktop-hover", url: docSrv.URL + "/doc", cssW: 1280, cssH: 800, dpr: 1.0, hover: true, stepDY: 120},
		{name: "settings-desktop-smooth", url: "about:settings", cssW: 1280, cssH: 800, dpr: 1.0, smooth: true, stepDY: 48},
		{name: "doc-desktop-smooth", url: docSrv.URL + "/doc", cssW: 1280, cssH: 800, dpr: 1.0, smooth: true, stepDY: 48},
		{name: "settings-phone-cold", url: "about:settings", cssW: 412, cssH: 915, dpr: 2.6, mobile: true, cold: true, stepDY: 120},
		{name: "doc-phone-cold", url: docSrv.URL + "/doc", cssW: 412, cssH: 915, dpr: 2.6, mobile: true, cold: true, stepDY: 120},
		{name: "settings-phone-fling", url: "about:settings", cssW: 412, cssH: 915, dpr: 2.6, mobile: true, useTouch: true, stepDY: 260},
		{name: "doc-phone-fling", url: docSrv.URL + "/doc", cssW: 412, cssH: 915, dpr: 2.6, mobile: true, useTouch: true, stepDY: 260},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			prof := profile.OpenInMemory()
			ps := prof.Prefs()
			for _, host := range []string{"example.com", "news.example.org", "docs.example.net"} {
				ps.SetSite("https://"+host, profile.SiteSettings{JavaScript: profile.ToggleAllow})
			}

			var frameMu sync.Mutex
			frameCount := 0
			var frameTimes []time.Time
			devW := int(math.Round(float64(sc.cssW) * sc.dpr))
			devH := int(math.Round(float64(sc.cssH) * sc.dpr))
			tp := newTestPage(t, false, withProfile(prof), func(c *Config) {
				c.Width = devW
				c.Height = devH
				c.DPR = sc.dpr
				c.MobileViewport = sc.mobile
				if sc.mobile {
					c.MaxTouchPoints = 5
				}
				c.NoSmoothScroll = !sc.smooth
				c.OnFrame = func(img *image.RGBA, dirty image.Rectangle) {
					frameMu.Lock()
					frameCount++
					frameTimes = append(frameTimes, time.Now())
					frameMu.Unlock()
				}
			})
			tp.load(sc.url)

			var docW, docH float64
			var domCount, volCount int
			tp.do(func(d *Doc) {
				tree := d.ds.layoutTree()
				docW, docH = tree.DocumentSize()
				volCount = len(tree.VolatileItems())
				d.Document().Walk(func(n *dom.Node) bool {
					if n.Type == dom.ElementNode {
						domCount++
					}
					return true
				})
			})

			pf, err := os.Create(filepath.Join(profDir, sc.name+".cpu.pb.gz"))
			if err != nil {
				t.Fatal(err)
			}
			if err := pprof.StartCPUProfile(pf); err != nil {
				pf.Close()
				t.Fatal(err)
			}

			probeX := devW / 2
			probeY := devH / 2
			var renderFS, totalFS frameStats
			var layouts0, layouts1 int

			if sc.cold {
				tp.do(func(d *Doc) {
					d.ds.p.tiles.reset()
					d.ds.p.comp.invalidate()
					d.ds.scrollTo(0, 0)
					layouts0 = d.ds.layouts
				})
				maxY := max(0, docH-float64(sc.cssH))
				steps := min(100, int(maxY/sc.stepDY)+2)
				for i := 0; i < steps; i++ {
					t0 := time.Now()
					var rd time.Duration
					tp.do(func(d *Doc) {
						d.ds.scrollBy(nil, 0, sc.stepDY)
						rs0 := time.Now()
						d.ds.p.renderStep()
						rd = time.Since(rs0)
					})
					renderFS.durations = append(renderFS.durations, rd)
					totalFS.durations = append(totalFS.durations, time.Since(t0))
				}
			} else if sc.hover {
				tp.do(func(d *Doc) {
					d.ds.p.tiles.reset()
					d.ds.p.comp.invalidate()
					d.ds.scrollTo(0, 0)
					d.ds.p.renderStep()
					layouts0 = d.ds.layouts
				})
				for i := 0; i < 60; i++ {
					t0 := time.Now()
					var rd time.Duration
					mx := devW/3 + (i*37)%(devW/2)
					my := 100 + (i*53)%(devH-200)
					tp.do(func(d *Doc) {
						d.ds.handleMouse(platform.MouseEvent{X: mx, Y: my, Kind: platform.MouseMove})
						d.ds.handleWheel(platform.WheelEvent{X: mx, Y: my, DY: sc.stepDY, DeltaMode: platform.DeltaPixel})
						rs0 := time.Now()
						d.ds.p.renderStep()
						rd = time.Since(rs0)
					})
					renderFS.durations = append(renderFS.durations, rd)
					totalFS.durations = append(totalFS.durations, time.Since(t0))
				}
			} else if sc.smooth {
				tp.do(func(d *Doc) {
					d.ds.scrollTo(0, 0)
					d.ds.p.renderStep()
					layouts0 = d.ds.layouts
				})
				frameMu.Lock()
				frameTimes = frameTimes[:0]
				frameMu.Unlock()
				for i := 0; i < 40; i++ {
					tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: sc.stepDY, DeltaMode: platform.DeltaPixel})
					time.Sleep(40 * time.Millisecond)
				}
				tp.idle()
			} else if sc.useTouch {
				tp.do(func(d *Doc) {
					d.ds.p.tiles.reset()
					d.ds.p.comp.invalidate()
					d.ds.scrollTo(0, 0)
					d.ds.p.renderStep()
					layouts0 = d.ds.layouts
				})
				tp.idle()
				frameMu.Lock()
				frameTimes = frameTimes[:0]
				frameMu.Unlock()
				for i := 0; i < 50; i++ {
					tp.TouchScroll(probeX, probeY, 0, sc.stepDY)
					time.Sleep(16 * time.Millisecond)
				}
				tp.idle()
			}

			pprof.StopCPUProfile()
			pf.Close()

			var st ScrollStats
			var endY float64
			var swaps int
			var bandsPainted, bandsReused int
			tp.do(func(d *Doc) {
				layouts1 = d.ds.layouts
				_, endY = d.Scroll()
				st = d.ScrollStats()
				d.ds.p.comp.mu.Lock()
				swaps = d.ds.p.comp.stats.swaps
				d.ds.p.comp.mu.Unlock()
				bandsPainted = d.ds.p.tiles.stats.bandsPainted
				bandsReused = d.ds.p.tiles.stats.bandsReused
			})

			var gapFS frameStats
			frameMu.Lock()
			for i := 1; i < len(frameTimes); i++ {
				gapFS.durations = append(gapFS.durations, frameTimes[i].Sub(frameTimes[i-1]))
			}
			nFrames := len(frameTimes)
			frameMu.Unlock()

			t.Logf("%s: doc=%.0fx%.0f els=%d vol=%d layouts=%d->%d endY=%.0f frames=%d swaps=%d bands(paint=%d reuse=%d)",
				sc.name, docW, docH, domCount, volCount, layouts0, layouts1, endY, nFrames, swaps, bandsPainted, bandsReused)
			if len(renderFS.durations) > 0 {
				t.Logf("  renderStep: %s | total: %s", renderFS.summary(), totalFS.summary())
			}
			if len(gapFS.durations) > 0 {
				t.Logf("  frameGap:   %s", gapFS.summary())
			}
			t.Logf("  stats: %s", st)
		})
	}
}

func BenchmarkDiffRectInMargins(b *testing.B) {
	// Phone framebuffer with white left/right margins (about:settings at DPR 2.6).
	const w, h = 1071, 2379
	prev := image.NewRGBA(image.Rect(0, 0, w, h))
	cur := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range prev.Pix {
		prev.Pix[i] = 0xff
		cur.Pix[i] = 0xff
	}
	for y := 40; y < h-40; y++ {
		for x := 32; x < w-32; x++ {
			cur.Pix[cur.PixOffset(x, y)] = 0xee
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = diffRectIn(prev, cur, prev.Rect)
	}
}
