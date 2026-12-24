package ui

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/gfx"
	"browser/internal/geom"
	"browser/profile"
)

// saveCrop writes the chrome-px rectangle r of the window image as
// name.png, and a 4x enlargement as name-x4.png (BROWSERGO_AGENT_SHOTS).
func saveCrop(t *testing.T, h *tabsHarness, name string, x0, y0, x1, y1 float64) {
	dir := os.Getenv("BROWSERGO_AGENT_SHOTS")
	if dir == "" {
		return
	}
	h.on(func() { h.b.dirtyCh = true })
	time.Sleep(250 * time.Millisecond)
	src := h.win.Image()
	var sc float64
	h.on(func() { sc = h.b.scale })
	r := image.Rect(int(x0*sc), int(y0*sc), int(x1*sc), int(y1*sc)).Intersect(src.Bounds())
	crop := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(crop, crop.Bounds(), src, r.Min, draw.Src)
	big := image.NewRGBA(image.Rect(0, 0, 4*r.Dx(), 4*r.Dy()))
	for y := 0; y < big.Bounds().Dy(); y++ {
		for x := 0; x < big.Bounds().Dx(); x++ {
			big.Set(x, y, crop.At(x/4, y/4))
		}
	}
	for n, img := range map[string]image.Image{name: crop, name + "-x4": big} {
		f, err := os.Create(filepath.Join(dir, n+".png"))
		if err != nil {
			t.Log(err)
			return
		}
		_ = png.Encode(f, img)
		f.Close()
	}
}

// TestAssistantIconShots captures the toolbar button (idle and active)
// and the panel header in the light, dark and private themes.
func TestAssistantIconShots(t *testing.T) {
	if os.Getenv("BROWSERGO_AGENT_SHOTS") == "" {
		t.Skip("screenshots only (BROWSERGO_AGENT_SHOTS)")
	}
	for _, theme := range []string{"light", "dark", "private"} {
		t.Run(theme, func(t *testing.T) {
			h := startTabs(t, Config{Private: theme == "private"}, false)
			if theme == "dark" {
				h.on(func() { h.b.setThemePref(profile.ThemeDark) })
			} else if theme == "light" {
				h.on(func() { h.b.setThemePref(profile.ThemeLight) })
			}
			crop := func(name string) {
				var x0, y0, x1, y1 float64
				h.on(func() {
					r := h.b.assistButtonRect()
					x0, y0, x1, y1 = r.Min.X-70, r.Min.Y-4, r.Max.X+40, r.Max.Y+4
				})
				saveCrop(t, h, "assistant-icon-"+theme+"-"+name, x0, y0, x1, y1)
			}
			crop("toolbar")
			assistSetup(t, h, "http://127.0.0.1:9")
			crop("toolbar-active")
			var x0, y0 float64
			h.on(func() {
				pr := h.b.assistRect()
				x0, y0 = pr.Min.X, pr.Min.Y
			})
			saveCrop(t, h, "assistant-icon-"+theme+"-header", x0, y0, x0+260, y0+assistHeadH)
		})
	}
}

// renderAssistGlyph draws the glyph at size (chrome px) and scale on a
// toolbar background; the glyph's centre is at (box/2, box/2) chrome px.
func renderAssistGlyph(size, scale float64, th *Theme, active bool) (*image.RGBA, float64) {
	box := size + 12
	n := int(box * scale)
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	p := &painter{c: gfx.NewCanvas(img), size: 13, scale: scale}
	p.c.SetTransform(geom.Scale(scale, scale))
	p.rect(geom.RectXYWH(0, 0, box, box), th.Toolbar)
	col := th.Icon
	if active {
		p.round(geom.RectXYWH(1, 1, box-2, box-2), 14, th.Hover)
		col = th.Focus
	}
	paintAssistGlyph(p, box/2, box/2, size, col)
	return img, box
}

func near(c, want color.Color) int {
	r, g, b, _ := c.RGBA()
	wr, wg, wb, _ := want.RGBA()
	d := func(a, b uint32) int {
		x := int(a>>8) - int(b>>8)
		if x < 0 {
			return -x
		}
		return x
	}
	return d(r, wr) + d(g, wg) + d(b, wb)
}

// TestAssistantGlyph: the glyph's outline edges fall on whole pixels at
// 16 and 20 px, 1x and 2x (crisp: full colour on one side, background on
// the other), the bubble is hollow and the fin is drawn, in every theme.
func TestAssistantGlyph(t *testing.T) {
	var sheet []*image.RGBA
	for _, th := range []*Theme{&themeLight, &themeDark, &themePrivate} {
		for _, active := range []bool{false, true} {
			for _, size := range []float64{16, 20} {
				for _, scale := range []float64{1, 2} {
					img, box := renderAssistGlyph(size, scale, th, active)
					sheet = append(sheet, img)
					u := size / 16
					c := box / 2
					at := func(x, y float64) color.Color { // chrome px
						return img.At(int(x*scale), int(y*scale))
					}
					var fg, bg color.Color = th.Icon, at(4, c) // the toolbar, or the hover fill
					if active {
						fg = th.Focus
					}
					what := fmt.Sprintf("%s active=%v %vpx %vx", th.Name, active, size, scale)
					left := c - float64(int(8*u+0.5))
					// the left edge: the first pixel inside is solid, the one outside is background
					if d := near(at(left+0.25, c-2), fg); d > 6 {
						t.Errorf("%s: left edge not crisp inside (off by %d)", what, d)
					}
					if d := near(at(left-0.25, c-2), bg); d > 6 {
						t.Errorf("%s: left edge not crisp outside (off by %d)", what, d)
					}
					top := c - float64(int(7*u+0.5))
					if d := near(at(c, top+0.25), fg); d > 6 {
						t.Errorf("%s: top edge not crisp (off by %d)", what, d)
					}
					// hollow: background inside the bubble, left of the fin
					if d := near(at(c-5*u, c-4*u), bg); d > 6 {
						t.Errorf("%s: bubble not hollow (off by %d)", what, d)
					}
					// the fin: its middle is the icon colour
					if d := near(at(c+0.4*u, c-1.2*u), fg); d > 60 {
						t.Errorf("%s: no fin (off by %d)", what, d)
					}
				}
			}
		}
	}
	dir := os.Getenv("BROWSERGO_AGENT_SHOTS")
	if dir == "" {
		return
	}
	// a contact sheet, each image 4x (nearest), rows of 8
	cell := 0
	for _, im := range sheet {
		cell = max(cell, 4*im.Bounds().Dx())
	}
	cols := 8
	rows := (len(sheet) + cols - 1) / cols
	out := image.NewRGBA(image.Rect(0, 0, cols*(cell+8), rows*(cell+8)))
	draw.Draw(out, out.Bounds(), image.NewUniform(color.Gray{128}), image.Point{}, draw.Src)
	for i, im := range sheet {
		ox, oy := (i%cols)*(cell+8)+4, (i/cols)*(cell+8)+4
		for y := 0; y < 4*im.Bounds().Dy(); y++ {
			for x := 0; x < 4*im.Bounds().Dx(); x++ {
				out.Set(ox+x, oy+y, im.At(x/4, y/4))
			}
		}
	}
	f, err := os.Create(filepath.Join(dir, "assistant-glyph-sheet.png"))
	if err == nil {
		_ = png.Encode(f, out)
		f.Close()
	}
}
