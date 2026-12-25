package ui

import (
	"image"
	"image/color"
	"math"
	"time"

	"browser/a11y"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Client-side window decorations and window management (Wayland without
// server-side xdg-decoration, such as GNOME/mutter):
//   - minimize, maximize/restore and close buttons at the right end of
//     the tab strip / vertical-tabs title row;
//   - button-1 drag on the empty tab strip / title area sends
//     StartMove(serial), double-click toggles maximize, right-click
//     shows the compositor window menu;
//   - pointer hover within csdResizeEdge logical px of window edges
//     (csdResizeCorner at corners) sets resize cursors, and button-1
//     press sends StartResize(edge, serial), skipped when maximized,
//     fullscreen or along tiled edges;
//   - 1 logical px outer border along untiled edges when windowed.

const (
	csdResizeEdge   = 5.0  // chrome px from each edge
	csdResizeCorner = 12.0 // chrome px along perpendicular axis for corners

	csdBtnW    = 30.0
	csdBtnH    = tabH - 8
	csdBtnY    = 4.0
	csdBtnGap  = 2.0
	csdSepGap  = 10.0 // separator + padding between tab search and window buttons
	csdDragGap = 24.0 // minimum draggable gap kept left of tab search when overflowing

	csdDoubleClickTime = 400 * time.Millisecond
	csdDoubleClickDist = 6.0 // chrome px
)

// csdNow is the clock for double-click detection (tests may override).
var csdNow = time.Now

// Fixed accessibility node IDs for the client-side window control buttons.
const (
	axWinMin   a11y.NodeID = 91
	axWinMax   a11y.NodeID = 92
	axWinClose a11y.NodeID = 93
)

type csdDragState struct {
	on     bool
	x, y   float64 // press position in chrome px
	serial uint32  // button press serial for deferred StartMove
}

type csdState struct {
	wf          platform.WindowFramer
	state       platform.WindowFrameState
	resizeEdge  platform.ResizeEdge
	pointerIn   bool
	buttons     int
	drag        csdDragState
	lastClickAt time.Time
	lastClickX  float64
	lastClickY  float64
	borderDirty bool
}

func (b *Browser) initCSD() {
	if wf, ok := b.win.(platform.WindowFramer); ok {
		b.frame.wf = wf
		b.frame.state = wf.WindowFrameState()
		b.frame.borderDirty = b.frame.state.ClientDecorated
	}
}

// csdOn reports whether client-side window decorations are active.
func (b *Browser) csdOn() bool {
	return b.frame.wf != nil && b.frame.state.ClientDecorated && !b.fullscreen && !b.frame.state.Fullscreen && !b.phoneLayout()
}

// syncWindowFrame refreshes cached frame state from the backend.
func (b *Browser) syncWindowFrame() {
	if b.frame.wf == nil {
		return
	}
	b.handleWindowFrame(b.frame.wf.WindowFrameState())
}

// csdResizeBlocked reports whether an active press, drag, menu or modal
// overlay must take precedence over edge/corner resize handling.
func (b *Browser) csdResizeBlocked() bool {
	asBlocked := b.as != nil && (b.as.resizing || b.as.sel.dragging || (b.as.open && (b.as.picker || b.as.md.menu || b.as.md.dlg != nil)))
	return b.pressBtn != "" || b.tx.press.on || b.vt.press.on || b.vt.press.resize ||
		asBlocked || b.fx.drag.active || b.fx.drag.pending ||
		b.frame.drag.on || b.popupOpen() || b.tabOverlayOpen() || b.ph.sw.open ||
		b.fx.menu != nil || b.fx.edit != nil || b.dl.open || b.dl.save != nil ||
		b.ag.prompt != nil || b.epickLive()
}

// handleWindowFrame applies a WindowFrameEvent from the backend.
func (b *Browser) handleWindowFrame(st platform.WindowFrameState) {
	if st == b.frame.state && st.Fullscreen == b.fullscreen {
		return
	}
	b.frame.state = st
	if st.Fullscreen != b.fullscreen {
		b.applyFullscreen(st.Fullscreen)
	}
	if !b.csdOn() {
		b.frame.drag = csdDragState{}
	}
	b.frame.borderDirty = true
	b.dirtyCh = true
	b.dirtyPg = true
	if !b.csdOn() || st.Maximized || st.Fullscreen || !b.frame.pointerIn || b.frame.buttons != 0 || b.csdResizeBlocked() {
		b.frame.resizeEdge = platform.ResizeEdgeNone
	} else {
		b.frame.resizeEdge = b.csdResizeHit(float64(b.mouseX)/b.scale, float64(b.mouseY)/b.scale)
	}
	b.updateCursor()
}

// csdControlsW is the horizontal space reserved on the right of the tab
// strip / title row for the window control buttons and their separator.
func (b *Browser) csdControlsW() float64 {
	if !b.csdOn() {
		return 0
	}
	return 3*csdBtnW + 2*csdBtnGap + csdSepGap
}

// csdButtonRects returns the minimize, maximize/restore and close button
// rectangles in chrome px (empty when CSD is inactive).
func (b *Browser) csdButtonRects() (minR, maxR, closeR geom.Rect) {
	if !b.csdOn() {
		return geom.Rect{}, geom.Rect{}, geom.Rect{}
	}
	w := b.uiW()
	closeR = geom.RectXYWH(w-8-csdBtnW, csdBtnY, csdBtnW, csdBtnH)
	maxR = geom.RectXYWH(closeR.Min.X-csdBtnGap-csdBtnW, csdBtnY, csdBtnW, csdBtnH)
	minR = geom.RectXYWH(maxR.Min.X-csdBtnGap-csdBtnW, csdBtnY, csdBtnW, csdBtnH)
	return minR, maxR, closeR
}

// csdButtonHit returns "winmin", "winmax", "winclose", or "" for pt
// (chrome px).
func (b *Browser) csdButtonHit(pt geom.Point) string {
	if !b.csdOn() || pt.Y < 0 || pt.Y >= tabH {
		return ""
	}
	minR, maxR, closeR := b.csdButtonRects()
	switch {
	case closeR.Contains(pt):
		return "winclose"
	case maxR.Contains(pt):
		return "winmax"
	case minR.Contains(pt):
		return "winmin"
	}
	return ""
}

// csdResizeHit returns the resize edge or corner under (x, y) in chrome
// px, skipping when CSD is inactive, maximized, fullscreen or along
// tiled edges.
func (b *Browser) csdResizeHit(x, y float64) platform.ResizeEdge {
	if !b.csdOn() {
		return platform.ResizeEdgeNone
	}
	st := b.frame.state
	if st.Maximized || st.Fullscreen {
		return platform.ResizeEdgeNone
	}
	w, h := b.uiW(), b.uiH()
	if w < 2*csdResizeEdge || h < 2*csdResizeEdge {
		return platform.ResizeEdgeNone
	}
	onL := st.Tiled&platform.ResizeEdgeLeft == 0 && x >= 0 && x < csdResizeEdge
	onR := st.Tiled&platform.ResizeEdgeRight == 0 && x >= w-csdResizeEdge && x <= w
	onT := st.Tiled&platform.ResizeEdgeTop == 0 && y >= 0 && y < csdResizeEdge
	onB := st.Tiled&platform.ResizeEdgeBottom == 0 && y >= h-csdResizeEdge && y <= h
	if !onL && !onR && !onT && !onB {
		return platform.ResizeEdgeNone
	}
	var edge platform.ResizeEdge
	if onL {
		edge |= platform.ResizeEdgeLeft
	} else if onR {
		edge |= platform.ResizeEdgeRight
	}
	if onT {
		edge |= platform.ResizeEdgeTop
	} else if onB {
		edge |= platform.ResizeEdgeBottom
	}
	// Expand corner zones along the perpendicular axis when untiled.
	if onL || onR {
		if edge&(platform.ResizeEdgeTop|platform.ResizeEdgeBottom) == 0 && h >= 2*csdResizeCorner {
			if st.Tiled&platform.ResizeEdgeTop == 0 && y >= 0 && y < csdResizeCorner {
				edge |= platform.ResizeEdgeTop
			} else if st.Tiled&platform.ResizeEdgeBottom == 0 && y >= h-csdResizeCorner && y <= h {
				edge |= platform.ResizeEdgeBottom
			}
		}
	}
	if onT || onB {
		if edge&(platform.ResizeEdgeLeft|platform.ResizeEdgeRight) == 0 && w >= 2*csdResizeCorner {
			if st.Tiled&platform.ResizeEdgeLeft == 0 && x >= 0 && x < csdResizeCorner {
				edge |= platform.ResizeEdgeLeft
			} else if st.Tiled&platform.ResizeEdgeRight == 0 && x >= w-csdResizeCorner && x <= w {
				edge |= platform.ResizeEdgeRight
			}
		}
	}
	return edge
}

func resizeEdgeCursor(edge platform.ResizeEdge) platform.Cursor {
	switch edge {
	case platform.ResizeEdgeTop:
		return platform.CursorNResize
	case platform.ResizeEdgeBottom:
		return platform.CursorSResize
	case platform.ResizeEdgeLeft:
		return platform.CursorWResize
	case platform.ResizeEdgeRight:
		return platform.CursorEResize
	case platform.ResizeEdgeTopLeft:
		return platform.CursorNWResize
	case platform.ResizeEdgeTopRight:
		return platform.CursorNEResize
	case platform.ResizeEdgeBottomLeft:
		return platform.CursorSWResize
	case platform.ResizeEdgeBottomRight:
		return platform.CursorSEResize
	default:
		return platform.CursorDefault
	}
}

// csdResizeMouse handles edge/corner hover cursors and button-1 resize
// presses ahead of chrome and page mouse handlers; true if consumed.
func (b *Browser) csdResizeMouse(e platform.MouseEvent) bool {
	b.frame.buttons = e.Buttons
	switch e.Kind {
	case platform.MouseLeave:
		b.frame.pointerIn = false
		b.frame.buttons = 0
		changed := b.frame.resizeEdge != platform.ResizeEdgeNone
		b.frame.resizeEdge = platform.ResizeEdgeNone
		if b.hoverBtn == "winmin" || b.hoverBtn == "winmax" || b.hoverBtn == "winclose" {
			b.hoverBtn = ""
			b.dirtyCh = true
		}
		if changed {
			b.updateCursor()
		}
		return false
	case platform.MouseEnter, platform.MouseMove, platform.MouseDown:
		b.frame.pointerIn = true
	}
	clearResize := func() {
		if b.frame.resizeEdge != platform.ResizeEdgeNone {
			b.frame.resizeEdge = platform.ResizeEdgeNone
			b.updateCursor()
		}
	}
	if !b.csdOn() {
		clearResize()
		return false
	}
	// Never hijack an active drag, press, menu or modal overlay.
	if b.csdResizeBlocked() {
		clearResize()
		return false
	}
	x, y := float64(e.X)/b.scale, float64(e.Y)/b.scale
	edge := b.csdResizeHit(x, y)
	switch e.Kind {
	case platform.MouseMove, platform.MouseEnter:
		if e.Buttons != 0 {
			clearResize()
			return false
		}
		prev := b.frame.resizeEdge
		b.frame.resizeEdge = edge
		if edge != platform.ResizeEdgeNone {
			if b.inPage {
				if t := b.cur(); t != nil {
					t.page.SendInput(platform.MouseEvent{X: e.X - b.pageX(), Y: e.Y - b.ch, Kind: platform.MouseLeave, Mods: e.Mods})
				}
				b.inPage = false
			}
			b.vtLeave()
			if b.hoverBtn != "" {
				b.hoverBtn = ""
				b.dirtyCh = true
			}
			b.updateCursor()
			return true
		}
		if prev != platform.ResizeEdgeNone {
			b.updateCursor()
		}
		return false
	case platform.MouseDown:
		if e.Button == platform.ButtonLeft && edge != platform.ResizeEdgeNone {
			b.frame.lastClickAt = time.Time{}
			b.frame.resizeEdge = edge
			b.updateCursor()
			b.frame.wf.StartResize(edge, e.Serial)
			return true
		}
	}
	return false
}

// csdDragMouse tracks a button-1 press on the empty drag area, deferring
// StartMove until pointer movement reaches dragSlop so quick consecutive
// drags never trigger an accidental double-click maximize.
func (b *Browser) csdDragMouse(e platform.MouseEvent) bool {
	if !b.frame.drag.on {
		return false
	}
	if !b.csdOn() {
		b.frame.drag = csdDragState{}
		return false
	}
	x, y := float64(e.X)/b.scale, float64(e.Y)/b.scale
	switch e.Kind {
	case platform.MouseMove:
		if e.Buttons&platform.ButtonsLeft == 0 {
			b.frame.drag = csdDragState{}
			return false
		}
		if math.Hypot(x-b.frame.drag.x, y-b.frame.drag.y) >= dragSlop {
			ser := b.frame.drag.serial
			b.frame.drag = csdDragState{}
			b.frame.lastClickAt = time.Time{}
			b.frame.wf.StartMove(ser)
		}
		return true
	case platform.MouseUp:
		if e.Button == platform.ButtonLeft {
			px, py := b.frame.drag.x, b.frame.drag.y
			b.frame.drag = csdDragState{}
			if math.Hypot(x-px, y-py) < dragSlop {
				b.frame.lastClickAt = csdNow()
				b.frame.lastClickX, b.frame.lastClickY = px, py
			}
		}
		return true
	case platform.MouseLeave:
		b.frame.drag = csdDragState{}
		return false
	}
	return true
}

// csdDragAreaDown handles presses on the empty drag area of the tab
// strip / title row when CSD is active; true if consumed.
func (b *Browser) csdDragAreaDown(e platform.MouseEvent, x, y float64) bool {
	if !b.csdOn() {
		return false
	}
	switch e.Button {
	case platform.ButtonLeft:
		now := csdNow()
		if !b.frame.lastClickAt.IsZero() &&
			now.Sub(b.frame.lastClickAt) <= csdDoubleClickTime &&
			math.Hypot(x-b.frame.lastClickX, y-b.frame.lastClickY) <= csdDoubleClickDist {
			b.frame.lastClickAt = time.Time{}
			b.frame.drag = csdDragState{}
			b.frame.wf.SetMaximized(!b.frame.state.Maximized)
			return true
		}
		b.frame.lastClickAt = time.Time{}
		b.frame.drag = csdDragState{on: true, x: x, y: y, serial: e.Serial}
		return true
	case platform.ButtonRight:
		b.frame.lastClickAt = time.Time{}
		b.frame.drag = csdDragState{}
		b.frame.wf.ShowWindowMenu(e.X, e.Y, e.Serial)
		return true
	}
	return false
}

// paintCSDControls draws the minimize, maximize/restore and close
// buttons at the right end of the tab strip / title row.
func (b *Browser) paintCSDControls(p *painter) {
	if !b.csdOn() {
		return
	}
	minR, maxR, closeR := b.csdButtonRects()
	sepX := minR.Min.X - csdSepGap/2
	p.rect(geom.RectXYWH(sepX, 8, 1, tabH-16), colBorder)

	// Minimize
	if b.hoverBtn == "winmin" {
		p.round(minR, 6, colHover)
	}
	cx, cy := minR.Min.X+minR.W()/2, minR.Min.Y+minR.H()/2
	p.line(cx-5, cy+1, cx+5, cy+1, 1.5, colIcon)

	// Maximize / Restore
	if b.hoverBtn == "winmax" {
		p.round(maxR, 6, colHover)
	}
	cx, cy = maxR.Min.X+maxR.W()/2, maxR.Min.Y+maxR.H()/2
	if b.frame.state.Maximized {
		p.strokeRound(geom.RectXYWH(cx-4.5, cy-2.5, 7, 7), 1, 1.4, colIcon)
		var back gfx.Path
		back.MoveTo(cx-2, cy-4.5)
		back.LineTo(cx+4.5, cy-4.5)
		back.LineTo(cx+4.5, cy+2)
		p.c.Stroke(&back, gfx.StrokeStyle{Width: 1.4, Cap: gfx.RoundCap, Join: gfx.RoundJoin}, colIcon)
	} else {
		p.strokeRound(geom.RectXYWH(cx-4.5, cy-4.5, 9, 9), 1.2, 1.4, colIcon)
	}

	// Close
	closeIcon := gfx.Paint(colIcon)
	if b.hoverBtn == "winclose" {
		p.round(closeR, 6, colWarn)
		closeIcon = colOnAccent
	}
	cx, cy = closeR.Min.X+closeR.W()/2, closeR.Min.Y+closeR.H()/2
	p.cross(cx, cy, 4.5, 1.5, closeIcon)
}

// paintCSDBorder draws a subtle 1-logical-px border along untiled edges
// of a windowed client-decorated window so overlapping windows separate
// cleanly without server-side frames.
func (b *Browser) paintCSDBorder(dirty image.Rectangle) image.Rectangle {
	if !b.csdOn() || b.buf == nil || b.w <= 2 || b.h <= 2 {
		b.frame.borderDirty = false
		return dirty
	}
	st := b.frame.state
	if st.Maximized || st.Fullscreen {
		b.frame.borderDirty = false
		return dirty
	}
	bw := max(1, int(math.Round(b.scale)))
	c := color.RGBA(colBorder)
	force := b.frame.borderDirty || b.dirtyCh || b.dirtyPg
	b.frame.borderDirty = false
	edges := []struct {
		tiled bool
		r     image.Rectangle
	}{
		{st.Tiled&platform.ResizeEdgeTop != 0, image.Rect(0, 0, b.w, bw)},
		{st.Tiled&platform.ResizeEdgeBottom != 0, image.Rect(0, b.h-bw, b.w, b.h)},
		{st.Tiled&platform.ResizeEdgeLeft != 0, image.Rect(0, 0, bw, b.h)},
		{st.Tiled&platform.ResizeEdgeRight != 0, image.Rect(b.w-bw, 0, b.w, b.h)},
	}
	for _, ed := range edges {
		if ed.tiled {
			continue
		}
		if force || dirty.Overlaps(ed.r) {
			fill(b.buf, ed.r, c)
			dirty = dirty.Union(ed.r)
		}
	}
	return dirty
}

// csdAXNodes adds the minimize, maximize/restore and close buttons to
// the chrome accessibility tree when CSD is active.
func (b *Browser) csdAXNodes(winKids []a11y.NodeID, rest []a11y.Node, names map[a11y.NodeID]string) ([]a11y.NodeID, []a11y.Node) {
	if !b.csdOn() {
		return winKids, rest
	}
	minR, maxR, closeR := b.csdButtonRects()
	maxLabel := i18n.T("csd.maximize", "Maximize")
	if b.frame.state.Maximized {
		maxLabel = i18n.T("csd.restore", "Restore")
	}
	items := []struct {
		id    a11y.NodeID
		item  string
		label string
		r     geom.Rect
	}{
		{axWinMin, "winmin", i18n.T("csd.minimize", "Minimize"), minR},
		{axWinMax, "winmax", maxLabel, maxR},
		{axWinClose, "winclose", i18n.T("common.close", "Close"), closeR},
	}
	for _, it := range items {
		winKids = append(winKids, it.id)
		rest = append(rest, a11y.Node{
			ID:       it.id,
			Parent:   axWindow,
			Role:     a11y.RoleButton,
			Name:     it.label,
			NameFrom: a11y.NameFromAttribute,
			Bounds:   b.dev(it.r),
			States:   a11y.StateShowing,
			Actions:  a11y.ActDefault,
		})
		names[it.id] = it.item
	}
	return winKids, rest
}
