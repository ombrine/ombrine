package svg

import (
	"fmt"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/gfx"
)

// SVG-2 [High]: <feMerge> in default linearRGB must not allocate a fresh
// full-region RGBA buffer per <feMergeNode> simultaneously.
func TestSec4FeMergeLinearRGBBounded(t *testing.T) {
	var nodes strings.Builder
	for i := 0; i < 60; i++ {
		nodes.WriteString(`<feMergeNode in="SourceGraphic"/>`)
	}
	src := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024">
		<defs><filter id="f" x="0" y="0" width="1024" height="1024" filterUnits="userSpaceOnUse">
			<feMerge>%s</feMerge>
		</filter></defs>
		<rect width="1024" height="1024" fill="red" filter="url(#f)"/>
	</svg>`, nodes.String())

	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_ = render(t, src, 1024, 1024)
	runtime.ReadMemStats(&m2)
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("feMerge (60 nodes, 1024x1024 linearRGB) allocated %d MiB", allocMiB)
	if allocMiB > 48 {
		t.Errorf("feMerge allocated %d MiB (> 48 MiB) by copying SourceGraphic per feMergeNode", allocMiB)
	}
}

// SVG-3 [High]: <textPath> glyph placement must pre-flatten the path once
// rather than calling PointAtLength per glyph.
func TestSec4TextPathLinearFlattening(t *testing.T) {
	var d strings.Builder
	d.WriteString("M 0 0 ")
	for i := 0; i < 40; i++ {
		d.WriteString("C 1e6 1e6 -1e6 1e6 1000 0 ")
	}
	txt := strings.Repeat("a", 2000)
	src := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="200" height="200">
		<defs><path id="p" d="%s"/></defs>
		<text font-size="12"><textPath href="#p">%s</textPath></text>
	</svg>`, d.String(), txt)

	start := time.Now()
	_ = render(t, src, 200, 200)
	elapsed := time.Since(start)
	t.Logf("textPath (40 big curves x 2000 glyphs) took %v", elapsed)
	if elapsed > 500*time.Millisecond {
		t.Errorf("textPath took %v (quadratic per-glyph curve flattening)", elapsed)
	}
}

// SVG-4 [High]: stroke-linejoin="arcs" and <clipPath> must not rasterize a
// full-viewport alpha mask for every join/child uncharged.
func TestSec4StrokeArcsAndClipPathBounded(t *testing.T) {
	// 1. stroke-linejoin="arcs" with 600 curved joins over an 800x800 canvas.
	var d strings.Builder
	d.WriteString("M 10 10 L 790 790 M 10 10 ")
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&d, "q 2 4 4 0 ")
	}
	srcArcs := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="800" height="800">
		<path d="%s" fill="none" stroke="black" stroke-width="6" stroke-linejoin="arcs"/>
	</svg>`, d.String())
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_ = render(t, srcArcs, 800, 800)
	runtime.ReadMemStats(&m2)
	arcsMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("stroke-linejoin=arcs (600 joins, 800x800) allocated %d MiB", arcsMiB)
	if arcsMiB > 64 {
		t.Errorf("stroke-linejoin=arcs allocated %d MiB (> 64 MiB)", arcsMiB)
	}

	// 2. <clipPath> with 400 small rects over an 800x800 canvas.
	var rects strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&rects, `<rect x="%d" y="%d" width="4" height="4"/>`, (i*7)%780, (i*11)%780)
	}
	srcClip := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="800" height="800">
		<defs><clipPath id="c">%s</clipPath></defs>
		<rect width="800" height="800" fill="blue" clip-path="url(#c)"/>
	</svg>`, rects.String())
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_ = render(t, srcClip, 800, 800)
	runtime.ReadMemStats(&m2)
	clipMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("clipPath (400 small rects, 800x800) allocated %d MiB", clipMiB)
	if clipMiB > 64 {
		t.Errorf("clipPath allocated %d MiB (> 64 MiB)", clipMiB)
	}
}

// SVG-5 [Medium]: CSS filter shorthand chains in drawFiltered must be bounded.
func TestSec4CSSFilterChainBounded(t *testing.T) {
	chain := strings.Repeat("blur(1px) ", 300)
	src := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="400" height="400">
		<rect width="400" height="400" fill="green" style="filter: %s"/>
	</svg>`, chain)
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_ = render(t, src, 400, 400)
	runtime.ReadMemStats(&m2)
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("CSS filter chain (300 blur funcs, 400x400) allocated %d MiB", allocMiB)
	if allocMiB > 160 {
		t.Errorf("CSS filter chain allocated %d MiB (> 160 MiB)", allocMiB)
	}
}

// Review finding #2: buildTextPathPts must preserve closed subpaths from
// Path.Flatten so closed <textPath> paths include their closing segment.
func TestSec4TextPathClosedPath(t *testing.T) {
	p := gfx.NewPath()
	p.MoveTo(0, 0)
	p.LineTo(100, 0)
	p.LineTo(100, 100)
	p.LineTo(0, 100)
	p.Close()

	pts, length := buildTextPathPts(p)
	if math.Abs(length-400) > 0.5 {
		t.Errorf("closed 100x100 square textPath length = %v, want 400", length)
	}
	tp := &textPathInfo{path: p, pts: pts, length: length, closed: true}
	pt, ang, ok := tp.pointAtLength(350)
	if !ok {
		t.Fatalf("pointAtLength(350) returned ok=false on closed 400px square")
	}
	if math.Abs(pt.X-0) > 0.5 || math.Abs(pt.Y-50) > 0.5 {
		t.Errorf("pointAtLength(350) = (%v, %v), want (0, 50)", pt.X, pt.Y)
	}
	if math.Abs(ang-(-math.Pi/2)) > 0.05 {
		t.Errorf("pointAtLength(350) angle = %v, want %v", ang, -math.Pi/2)
	}

	// Render a closed <textPath> with text starting on the closing edge (85%).
	src := `<svg xmlns="http://www.w3.org/2000/svg" width="140" height="140">
		<defs><path id="sq" d="M 20 20 L 120 20 L 120 120 L 20 120 Z"/></defs>
		<text font-size="14" fill="black"><textPath href="#sq" startOffset="85%">X</textPath></text>
	</svg>`
	img := render(t, src, 140, 140)
	// Closing edge runs along x=20 from y=120 up to y=20; 85% of 400 is 340 -> y=80.
	nonWhite := 0
	for y := 40; y <= 105; y++ {
		for x := 0; x <= 40; x++ {
			off := img.PixOffset(x, y)
			if img.Pix[off+3] > 0 && (img.Pix[off] < 250 || img.Pix[off+1] < 250 || img.Pix[off+2] < 250) {
				nonWhite++
			}
		}
	}
	if nonWhite == 0 {
		t.Errorf("closed <textPath> with startOffset=85%% rendered no ink on the closing segment")
	}
}

// Review-3 finding #4: textPath pointAtLength must not O(N*M) linearly scan
// zero-length segments or degenerate subpaths.
func TestSec4TextPathZeroLengthSegmentsLinear(t *testing.T) {
	// 1. Direct buildTextPathPts + pointAtLength with 30,000 zero-length segments.
	p := gfx.NewPath()
	p.MoveTo(0, 0)
	for i := 0; i < 30000; i++ {
		p.LineTo(0, 0)
	}
	p.LineTo(100, 0)
	pts, length := buildTextPathPts(p)
	if math.Abs(length-100) > 0.1 {
		t.Fatalf("length = %v, want 100", length)
	}
	if len(pts) > 4 {
		t.Errorf("buildTextPathPts kept %d points for 30,000 zero-length segments (want <= 4)", len(pts))
	}
	tp := &textPathInfo{path: p, pts: pts, length: length}
	start := time.Now()
	for i := 0; i < 15000; i++ {
		pt, ang, ok := tp.pointAtLength(0)
		if !ok || pt.X != 0 || pt.Y != 0 || ang != 0 {
			t.Fatalf("pointAtLength(0) = (%v, %v, %v), want (0,0), 0, true", pt, ang, ok)
		}
	}
	directElapsed := time.Since(start)
	t.Logf("15,000 pointAtLength(0) calls on 30,000 zero-len segs: pts=%d, elapsed=%v", len(pts), directElapsed)
	if directElapsed > 100*time.Millisecond*raceSlowdown {
		t.Errorf("pointAtLength(0) took %v (> %v; O(N*M) scan)", directElapsed, 100*time.Millisecond*raceSlowdown)
	}

	// 2. Degenerate subpaths before a real subpath.
	p2 := gfx.NewPath()
	for i := 0; i < 10000; i++ {
		p2.MoveTo(float64(i), 0)
	}
	p2.MoveTo(10, 20)
	p2.LineTo(110, 20)
	pts2, len2 := buildTextPathPts(p2)
	if len(pts2) != 2 || math.Abs(len2-100) > 0.1 {
		t.Errorf("degenerate subpaths: len(pts)=%d, length=%v, want 2 and 100", len(pts2), len2)
	}

	// 3. Pure zero-length path still returns its fallback point at dist=0.
	p3 := gfx.NewPath()
	p3.MoveTo(5, 7)
	p3.LineTo(5, 7)
	pts3, len3 := buildTextPathPts(p3)
	tp3 := &textPathInfo{path: p3, pts: pts3, length: len3}
	if pt, _, ok := tp3.pointAtLength(0); !ok || pt.X != 5 || pt.Y != 7 {
		t.Errorf("pure zero-length path pointAtLength(0) = (%v, %v), want (5,7), true", pt, ok)
	}

	// 4. End-to-end SVG with 30,000 l 0 0 segments and 15,000 combining marks.
	src := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="200" height="200">
		<defs><path id="p" d="M 0 0 %s L 100 0"/></defs>
		<text font-size="12"><textPath href="#p">%s</textPath></text>
	</svg>`, strings.Repeat("l 0 0 ", 30000), strings.Repeat("\u0301", 15000))
	start = time.Now()
	_ = render(t, src, 200, 200)
	renderElapsed := time.Since(start)
	t.Logf("SVG textPath (30k zero-len segs x 15k marks) rendered in %v", renderElapsed)
	if renderElapsed > 350*time.Millisecond*raceSlowdown {
		t.Errorf("SVG textPath render took %v (> %v)", renderElapsed, 350*time.Millisecond*raceSlowdown)
	}
}
