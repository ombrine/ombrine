package layout

import (
	"fmt"
	"image"
	"image/color"
	"testing"

	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// videoRes serves an opaque test pattern as every <video>'s frame.
type videoRes struct {
	resource.Null
	w, h   int
	opaque bool // MediaFrameOpaque
	scaled bool // frames at the painted size (MediaFrameScaler)
}

func pattern(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(x * 7), uint8(y * 5), uint8(x ^ y), 255})
		}
	}
	return img
}

func (r *videoRes) MediaFrame(*dom.Node) image.Image                         { return pattern(r.w, r.h) }
func (r *videoRes) MediaSize(*dom.Node) (int, int)                           { return r.w, r.h }
func (r *videoRes) MediaState(*dom.Node) uint64                              { return 7 }
func (r *videoRes) MediaFrameOpaque(*dom.Node) bool                          { return r.opaque }
func (r *videoRes) PaintMediaOverlay(*gfx.Canvas, *dom.Node, geom.Rect) bool { return false }

type scaledVideoRes struct{ *videoRes }

func (r scaledVideoRes) MediaFrameScaled(_ *dom.Node, w, h int) image.Image { return pattern(w, h) }

// TestVideoOcclusionPixels: painting with what lies under an opaque
// playing video skipped (occlude.go) gives the same pixels as painting
// everything, for the whole page and for regions around the player (the
// damage of a new frame, bands crossing it).
func TestVideoOcclusionPixels(t *testing.T) {
	const page = `<body style="margin:0;background:#fff">
<div style="height:21.5px">masthead</div>
<div style="position:relative;margin:7px 16px;width:%[1]vpx;height:%[2]vpx">
 <div style="position:absolute;inset:0;border-radius:8px;overflow:hidden">
  <div style="position:absolute;inset:0;filter:blur(6px);background:linear-gradient(90deg,#c33,#36c)"></div>
 </div>
 <div style="position:absolute;inset:0;border-radius:12px;overflow:hidden;background:#000">
  <div style="position:absolute;inset:10px;background:#0f0"></div>
  <video id=v style="position:absolute;left:0;top:0;width:100%%;height:100%%;%[3]s"></video>
  <div style="position:absolute;left:12px;right:12px;bottom:0;height:24px;opacity:.5;background:#00f"></div>
 </div>
</div><p>text below</p>`
	for _, tc := range []struct {
		name   string
		w, h   float64
		extra  string
		scaled bool
		occl   bool // expect occlusion to be used for the region of the video
	}{
		{"exact", 160, 90, "", true, true},
		{"fractional", 160.5, 90.25, "", true, true},
		{"unscaled", 160, 90, "", false, true},
		{"contain", 160, 120, "object-fit:contain", true, true}, // letterbox: the frame covers a band
		{"opacity", 160, 90, "opacity:.9", true, false},
		{"hidden", 160, 90, "visibility:hidden", true, false},
		{"rounded", 160, 90, "border-radius:6px", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := fmt.Sprintf(page, tc.w, tc.h, tc.extra)
			vr := &videoRes{w: 64, h: 36, opaque: true}
			var res resource.Provider = vr
			if tc.scaled {
				res = scaledVideoRes{vr}
			}
			doc := html.ParseString(src, html.ParseOptions{})
			tr := Layout(doc, style.NewResolver(doc), res, Viewport{W: 240, H: 200, DPR: 1})
			regions := []geom.Rect{
				geom.RectXYWH(0, 0, 240, 200),
				geom.RectXYWH(15, 27.5, tc.w+2, tc.h+2), // the frame's damage
				geom.RectXYWH(0, 40, 240, 32),           // a band through the player
				geom.RectXYWH(0, 20, 240, 64),           // one across its top corners
				geom.RectXYWH(40, 50, 30, 30),           // inside the frame
			}
			used := 0
			for _, r := range regions {
				paint := func(opaque bool) *image.RGBA {
					vr.opaque = opaque
					img := image.NewRGBA(image.Rect(0, 0, 240, 200))
					for i := range img.Pix {
						img.Pix[i] = 0x55 // what an occluded paint must not leave
					}
					c := gfx.NewCanvas(img)
					c.ClipRect(r)
					n := occludedPaints.Load()
					tr.Paint(c, r)
					if occludedPaints.Load() != n {
						used++
					}
					return img
				}
				want, got := paint(false), paint(true)
				if md, n := maxDiff(got, want, 0); n != 0 {
					t.Errorf("region %v: occluded paint differs: max %d, %d pixels", r, md, n)
				}
			}
			if tc.occl && used == 0 {
				t.Errorf("occlusion never used")
			}
			if !tc.occl && used != 0 {
				t.Errorf("occlusion used %d times", used)
			}
		})
	}
}

// TestRoundedClipAsRect: a rounded overflow clip applied as a rectangle
// where the canvas clip is away from its corners gives the same pixels
// as the rounded path, at fractional positions and device scales.
func TestRoundedClipAsRect(t *testing.T) {
	const page = `<body style="margin:0;background:#fff">
<div style="height:13.3px"></div>
<div style="margin-left:9.6px;width:180.4px;height:150.7px;border-radius:14px 6px 20px 3px;overflow:hidden;background:#123">
 <div style="height:400px;background:linear-gradient(#f00,#0f0 50%,#00f)"></div>
</div>
<div style="margin:5px;width:100px;height:80px;border-radius:50%;overflow:hidden"><div style="height:80px;background:#f80"></div></div>`
	defer func() { roundedClipRects = true }()
	for _, dpr := range []float64{1, 1.5, 2} {
		doc := html.ParseString(page, html.ParseOptions{})
		tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 240, H: 300, DPR: dpr})
		W, H := int(240*dpr), int(300*dpr)
		for _, band := range []int{17, 32, 64, 300} {
			for y := 0; y < H; y += band {
				r := image.Rect(0, y, W, min(y+band, H))
				paint := func(on bool) *image.RGBA {
					roundedClipRects = on
					img := image.NewRGBA(image.Rect(0, 0, W, H))
					c := gfx.NewCanvas(img)
					c.ClipRect(geom.Rect{Min: geom.Pt(float64(r.Min.X), float64(r.Min.Y)), Max: geom.Pt(float64(r.Max.X), float64(r.Max.Y))})
					c.Scale(dpr, dpr)
					tr.Paint(c, geom.Rect{Min: geom.Pt(0, float64(r.Min.Y)/dpr), Max: geom.Pt(240, float64(r.Max.Y)/dpr)})
					return img
				}
				want, got := paint(false), paint(true)
				if md, n := maxDiff(got, want, 0); n != 0 {
					t.Errorf("dpr %v band %v: differs: max %d, %d pixels", dpr, r, md, n)
				}
			}
		}
	}
}

// stillMips is a MipCache that accepts every source (an embedder whose
// images are all still) without storing anything.
type stillMips struct{ ok bool }

func (m stillMips) LoadMip(gfx.MipKey) (*gfx.Mip, bool) { return nil, m.ok }
func (m stillMips) StoreMip(gfx.MipKey, *gfx.Mip)       {}

// TestIsoCacheStillImage: a blurred group holding a still <img> (the
// thumbnail behind YouTube's player) is cached like one without images
// when the embedder vouches for the bitmap, keyed by it: the same pixels
// as painting it again, and a new bitmap is a new entry.
func TestIsoCacheStillImage(t *testing.T) {
	defer func() { useFilterCache = true }()
	const src = `<body style="margin:0"><div style="position:relative;width:400px;height:250px;border-radius:8px;overflow:hidden">
<img src=t.png style="position:absolute;inset:0;width:100%;height:100%;filter:blur(10px)"></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	thumb := pattern(48, 27)
	tr := Layout(doc, style.NewResolver(doc), imgProvider{img: thumb}, Viewport{W: 420, H: 270, DPR: 1})
	p := &page{t: t, doc: doc, tr: tr}
	paint := func(ok bool) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 420, 270))
		c := gfx.NewCanvas(img)
		c.SetMipCache(stillMips{ok})
		r := geom.RectXYWH(0, 0, 420, 270)
		c.ClipRect(r)
		tr.Paint(c, r)
		return img
	}
	n0 := filterEntries(p)
	useFilterCache = false
	ref := paint(true)
	useFilterCache = true
	paint(false)
	if n := filterEntries(p); n != n0 {
		t.Fatalf("an image the embedder does not vouch for was cached (%d entries)", n-n0)
	}
	for i := 0; i < 2; i++ {
		if md, n := maxDiff(paint(true), ref, 0); n != 0 {
			t.Errorf("paint %d: cached blur differs: max %d, %d pixels", i, md, n)
		}
	}
	if n := filterEntries(p); n != n0+1 {
		t.Fatalf("%d entries cached for the still image, want 1", n-n0)
	}
	tr = Layout(doc, style.NewResolver(doc), imgProvider{img: pattern(48, 27)}, Viewport{W: 420, H: 270, DPR: 1})
	paint(true)
	if n := filterEntries(p); n != n0+2 {
		t.Errorf("a new bitmap reused the entry (%d entries)", n-n0)
	}
}
