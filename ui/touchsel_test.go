package ui

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/platform"
)

const touchSelPage = `<!doctype html><meta name=viewport content="width=device-width"><title>ready</title>
<body style="margin:0;font:20px/30px sans-serif">
<p id=p style="margin:0">alpha bravo charlie delta</p>
<a id=l href="/x" style="display:block;font-size:30px;line-height:40px;margin-top:20px">a link</a>
<select id=s style="position:absolute;left:0;top:150px;width:200px;height:40px"><option>one</option><option>two</option><option>three</option></select>
<input type=date id=d value="2026-12-24" style="position:absolute;left:0;top:220px;width:200px;height:40px">
<div id=box style="position:absolute;left:300px;top:150px;width:200px;height:200px;overflow:auto"><div style="height:2000px">x</div></div>
<div style="height:3000px"></div>
<script>document.addEventListener("contextmenu",function(){document.title="contextmenu"})</script>`

// pageState evaluates expr on the page and returns its string value.
func pageState(h *uiHarness, expr string) string {
	h.t.Helper()
	h.eval(`document.title="S:"+(` + expr + `)`)
	var ti string
	waitUntil(h.t, "eval "+expr, func() bool { _, ti, _ = h.shown(); return strings.HasPrefix(ti, "S:") })
	h.eval(`document.title="ready"`)
	waitUntil(h.t, "title reset", func() bool { _, t, _ := h.shown(); return t == "ready" })
	return strings.TrimPrefix(ti, "S:")
}

func (h *uiHarness) tapAt(x, y float64, ms int64) {
	h.touch(platform.TouchStart, ms, 0, gp(0, x, y))
	h.touch(platform.TouchEnd, ms+40, 0, gp(0, x, y))
}

// touchShot writes the window image when $UI_SHOT_DIR is set.
func touchShot(h *uiHarness, name string) {
	dir := os.Getenv("UI_SHOT_DIR")
	if dir == "" {
		return
	}
	var img *image.RGBA
	h.call(func() {
		if h.b.buf != nil {
			img = image.NewRGBA(h.b.buf.Rect)
			copy(img.Pix, h.b.buf.Pix)
		}
	})
	if img == nil {
		return
	}
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err == nil {
		_ = png.Encode(f, img)
		f.Close()
	}
}

func TestTouchSelLongPressHandlesToolbar(t *testing.T) {
	h, tw := startTouchUI(t, touchSelPage)
	x, y := h.pagePt(85, 15) // "bravo"
	h.touch(platform.TouchStart, 0, 0, gp(0, x, y))
	waitUntil(t, "haptic", func() bool { return tw.haptics.Load() == 1 })
	h.touch(platform.TouchEnd, 900, 0, gp(0, x, y))
	waitUntil(t, "touch selection", func() bool {
		ok := false
		h.call(func() { ok = h.b.tselShown() && len(h.b.tch.ov.btns) > 0 })
		return ok
	})
	if s := pageState(h, "getSelection()"); s != "bravo" {
		t.Fatalf("selection %q after a long press", s)
	}
	h.call(func() {
		if h.b.fx.menu != nil {
			t.Error("a long press on text opened the context menu")
		}
	})
	touchShot(h, "touchsel-1-word")
	// drag the end handle to "delta"
	var hx, hy float64
	h.call(func() {
		c, _ := h.b.tselHandleCenter(1)
		hx, hy = c.X*h.b.scale, c.Y*h.b.scale
	})
	ex, _ := h.pagePt(250, 15)
	h.touch(platform.TouchStart, 2000, 0, gp(0, hx, hy))
	for i := 1; i <= 8; i++ {
		h.touch(platform.TouchMove, 2000+int64(i*16), -1, gp(0, hx+(ex-hx)*float64(i)/8, hy))
	}
	h.touch(platform.TouchEnd, 2200, 0, gp(0, ex, hy))
	waitUntil(t, "selection extended", func() bool {
		var s string
		h.call(func() { s = h.b.tch.ov.sel.Text })
		return strings.HasPrefix(s, "bravo charlie")
	})
	touchShot(h, "touchsel-2-dragged")
	// Select all from the toolbar
	var bx, by float64
	waitUntil(t, "toolbar", func() bool {
		found := false
		h.call(func() {
			for _, bt := range h.b.tch.ov.btns {
				if bt.id == "selectall" {
					bx, by = (bt.r.Min.X+bt.r.W()/2)*h.b.scale, (bt.r.Min.Y+bt.r.H()/2)*h.b.scale
					found = true
				}
			}
		})
		return found
	})
	h.tapAt(bx, by, 3000)
	waitUntil(t, "select all", func() bool {
		var s string
		h.call(func() { s = h.b.tch.ov.sel.Text })
		return strings.Contains(s, "a link")
	})
	// a tap elsewhere clears it
	tx, ty := h.pagePt(600, 450)
	h.tapAt(tx, ty, 4000)
	waitUntil(t, "selection cleared", func() bool {
		on := true
		h.call(func() { on = h.b.tch.ov.sel.Active })
		return !on
	})
	if s := pageState(h, "getSelection()"); s != "" {
		t.Errorf("selection %q after a tap elsewhere", s)
	}
}

func TestTouchSelLongPressLinkMenuAndHaptic(t *testing.T) {
	h, tw := startTouchUI(t, touchSelPage)
	x, y := h.pagePt(30, 70) // the link
	h.touch(platform.TouchStart, 0, 0, gp(0, x, y))
	waitUntil(t, "context menu", func() bool {
		open := false
		h.call(func() { open = h.b.fx.menu != nil })
		return open
	})
	waitUntil(t, "haptic", func() bool { return tw.haptics.Load() == 1 })
	h.touch(platform.TouchEnd, 900, 0, gp(0, x, y))
	var sel bool
	h.call(func() { sel = h.b.tch.ov.sel.Active })
	if sel {
		t.Error("a long press on a link selected text")
	}
}

func TestTouchSelLongPressBlank(t *testing.T) {
	h, tw := startTouchUI(t, touchSelPage)
	x, y := h.pagePt(600, 450)
	h.touch(platform.TouchStart, 0, 0, gp(0, x, y))
	waitTitleHas(h, "contextmenu")
	h.touch(platform.TouchEnd, 900, 0, gp(0, x, y))
	time.Sleep(200 * time.Millisecond)
	open := true
	h.call(func() { open = h.b.fx.menu != nil || h.b.tch.ov.sel.Active })
	if open || tw.haptics.Load() != 0 {
		t.Errorf("a long press on blank space: menu or selection %v, haptics %d", open, tw.haptics.Load())
	}
}

func TestTouchSheetSelect(t *testing.T) {
	h, _ := startTouchUI(t, touchSelPage)
	x, y := h.pagePt(100, 170)
	h.tapAt(x, y, 0)
	waitUntil(t, "select sheet", func() bool {
		open := false
		h.call(func() {
			open = h.b.tch.ov.sheet != nil && h.b.tch.ov.sheet.sel != nil && len(h.b.tch.ov.sheet.hits) > 0
		})
		return open
	})
	touchShot(h, "touchsheet-1-select")
	var rx, ry float64
	h.call(func() {
		for _, hh := range h.b.tch.ov.sheet.hits {
			if hh.kind == shHitRow && h.b.tch.ov.sheet.sel.Rows[hh.idx].Label == "three" {
				rx, ry = (hh.r.Min.X+hh.r.W()/2)*h.b.scale, (hh.r.Min.Y+hh.r.H()/2)*h.b.scale
			}
		}
	})
	if rx == 0 {
		t.Fatal("no row three")
	}
	h.tapAt(rx, ry, 1000)
	waitUntil(t, "sheet closed", func() bool {
		open := true
		h.call(func() { open = h.b.tch.ov.sheet != nil })
		return !open
	})
	if v := pageState(h, "s.value"); v != "three" {
		t.Errorf("select value %q", v)
	}
}

func TestTouchSheetDate(t *testing.T) {
	h, _ := startTouchUI(t, touchSelPage)
	x, y := h.pagePt(100, 240)
	h.tapAt(x, y, 0)
	waitUntil(t, "date sheet", func() bool {
		open := false
		h.call(func() {
			open = h.b.tch.ov.sheet != nil && h.b.tch.ov.sheet.pick != nil && len(h.b.tch.ov.sheet.hits) > 0
		})
		return open
	})
	touchShot(h, "touchsheet-2-date")
	hitAt := func(kind, idx, dir int) (float64, float64) {
		var px, py float64
		h.call(func() {
			for _, hh := range h.b.tch.ov.sheet.hits {
				if hh.kind == kind && hh.idx == idx && hh.dir == dir {
					px, py = (hh.r.Min.X+hh.r.W()/2)*h.b.scale, (hh.r.Min.Y+hh.r.H()/2)*h.b.scale
				}
			}
		})
		return px, py
	}
	ux, uy := hitAt(shHitSpin, 2, 1) // day up
	h.tapAt(ux, uy, 1000)
	ux, uy = hitAt(shHitSpin, 1, -1) // month down
	h.tapAt(ux, uy, 2000)
	dx, dy := hitAt(shHitDone, 0, 0)
	h.tapAt(dx, dy, 3000)
	waitUntil(t, "sheet closed", func() bool {
		open := true
		h.call(func() { open = h.b.tch.ov.sheet != nil })
		return !open
	})
	if v := pageState(h, "d.value"); v != "2026-11-25" {
		t.Errorf("date value %q", v)
	}
	// Back closes a sheet without an answer
	h.tapAt(x, y, 5000)
	waitUntil(t, "date sheet again", func() bool {
		open := false
		h.call(func() { open = h.b.tch.ov.sheet != nil })
		return open
	})
	h.call(func() { h.b.touchBack() })
	h.call(func() {
		if h.b.tch.ov.sheet != nil {
			t.Error("Back left the sheet open")
		}
	})
}

func TestTouchScrollIndicator(t *testing.T) {
	h, _ := startTouchUI(t, touchSelPage)
	x, y := h.pagePt(600, 450)
	h.touch(platform.TouchStart, 0, 0, gp(0, x, y))
	for i := 1; i <= 10; i++ {
		h.touch(platform.TouchMove, int64(i*16), -1, gp(0, x, y-float64(i*20)))
	}
	h.touch(platform.TouchEnd, 400, 0, gp(0, x, y-200))
	waitUntil(t, "scroll indicator", func() bool {
		a := 0.0
		var r image.Rectangle
		h.call(func() { a = h.b.tindAlpha(); r = h.b.tch.ov.ind.s.Rect })
		return a > 0 && !r.Empty()
	})
	touchShot(h, "touchind-1")
	var v [2]float64
	h.call(func() { v = h.b.tch.ov.ind.s.V })
	if !(v[1] > v[0]) || v[0] <= 0 {
		t.Errorf("page thumb %v after scrolling", v)
	}
	// it fades out
	waitUntil(t, "indicator faded", func() bool {
		a := 1.0
		h.call(func() { a = h.b.tindAlpha() })
		return a == 0
	})
}
