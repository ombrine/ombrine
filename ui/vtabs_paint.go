package ui

import (
	"image"
	"math"
	"strconv"
	"strings"
	"time"

	"browser/a11y"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
)

// Painting of the vertical tab list (vtabs.go), the top row while it is
// on, and its accessibility nodes.

// paintVTabs repaints the sidebar when it or the chrome changed and
// copies it to the window buffer (render, after the page); it returns the
// window rectangle drawn.
func (b *Browser) paintVTabs() image.Rectangle {
	dev := b.vtabsDev()
	if dev.Empty() {
		b.vt.img = nil
		return image.Rectangle{}
	}
	img := b.vt.img
	fresh := img != nil && img.Rect.Dx() == dev.Dx() && img.Rect.Dy() == dev.Dy() && b.vt.theme == b.chromeTheme()
	if fresh && !b.vt.dirty && !b.dirtyCh {
		return image.Rectangle{}
	}
	if img == nil || img.Rect.Dx() != dev.Dx() || img.Rect.Dy() != dev.Dy() {
		b.vt.img = image.NewRGBA(image.Rect(0, 0, dev.Dx(), dev.Dy()))
	}
	start := time.Now()
	b.paintVTabsImage(b.vt.img)
	b.vt.paintDur = time.Since(start)
	b.vt.dirty, b.vt.theme = false, b.chromeTheme()
	blit(b.buf, b.vt.img, dev.Min.X, dev.Min.Y)
	return dev
}

// blitVTabsRect copies the painted sidebar over window rectangle r (the
// page painters call it so that the page never covers the sidebar).
func (b *Browser) blitVTabsRect(r image.Rectangle) {
	dev := b.vtabsDev()
	img := b.vt.img
	if dev.Empty() {
		return
	}
	if img == nil || b.buf == nil || img.Rect.Dx() != dev.Dx() || img.Rect.Dy() != dev.Dy() || b.vt.theme != b.chromeTheme() {
		b.vt.dirty = true
		return
	}
	r = r.Intersect(dev).Intersect(b.buf.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		so := img.PixOffset(r.Min.X-dev.Min.X, y-dev.Min.Y)
		do := b.buf.PixOffset(r.Min.X, y)
		copy(b.buf.Pix[do:do+4*r.Dx()], img.Pix[so:so+4*r.Dx()])
	}
}

// blitVTabs is blitVTabsRect over the whole content area.
func (b *Browser) blitVTabs() { b.blitVTabsRect(image.Rect(0, b.ch, b.w, b.h)) }

// paintVTabsImage paints the sidebar into img (sidebar px; only the
// rows in view are drawn).
func (b *Browser) paintVTabsImage(img *image.RGBA) {
	p := b.painter(img)
	L := b.vtLayout()
	full := geom.RectXYWH(0, 0, L.w, L.h)
	p.rect(full, colChrome)
	overlay := b.vt.prefs.Collapsed && b.vt.expanded
	p.c.Save()
	p.c.ClipRect(full)
	d := b.vt.drag
	focus := ""
	if !b.addrFocus {
		focus = b.acc.kfocus
	}
	if L.np > 0 && L.visible(geom.RectXYWH(0, L.pinBottom, L.w, 7)) {
		p.rect(L.view(geom.RectXYWH(10, L.pinBottom+3, L.w-20, 1)), colBorder)
	}
	// group decorations: the colour line along each expanded group's tabs
	for k, it := range L.items {
		if it.kind != vtKindGroup || it.g.collapsed || L.icons {
			continue
		}
		end := it.r.Max.Y
		for _, u := range L.items[k+1:] {
			if u.kind != vtKindTab || u.g != it.g {
				break
			}
			end = u.r.Max.Y
		}
		if r := geom.RectXYWH(6, it.r.Max.Y+1, 2.5, end-it.r.Max.Y-2); L.visible(r) {
			p.round(L.view(r), 1.25, groupColor(it.g.color))
		}
	}
	for _, it := range L.items {
		if !L.visible(it.r) {
			continue
		}
		r := L.view(it.r)
		name := ""
		switch it.kind {
		case vtKindGroup:
			b.paintVGroup(p, &L, it, r)
			name = "tabgroup" + strconv.Itoa(it.i)
		case vtKindNew:
			if b.vt.hover == "vnew" {
				p.round(r, 8, colHover)
			}
			cx := r.Min.X + 16
			if L.icons {
				cx = r.Min.X + r.W()/2
			}
			p.plus(cx, r.Min.Y+r.H()/2, 5.5, 1.6, colIcon)
			if !L.icons {
				p.text(i18n.T("vtabs_paint.new_tab", "New tab"), r.Min.X+34, p.baseline(r.Min.Y, r.H()), r.W()-40, colText)
			}
			name = "newtab"
		default:
			if it.i < 0 || it.i >= len(b.tabs) {
				continue
			}
			dragged := d != nil && b.tabs[it.i] == d.t
			if dragged {
				p.c.Save()
				p.c.SetGlobalAlpha(0.35)
			}
			b.paintVTab(p, &L, it, r)
			if dragged {
				p.c.Restore()
			}
			name = "tab" + strconv.Itoa(it.i)
		}
		if focus != "" && focus == name {
			p.strokeRound(r.Inset(1, 1, 1, 1), 8, 2, colFocus)
		}
	}
	if d != nil && !d.detach && d.drop.ok {
		p.round(L.view(d.drop.mark), 1, colFocus)
	}
	if d != nil && !d.detach {
		// the dragged row follows the pointer
		if it, ok := L.tabItem(b.tabIndex(d.t)); ok {
			r := geom.RectXYWH(it.r.Min.X, d.y-d.grabDY, it.r.W(), it.r.H())
			p.round(r.Inset(-1, -1, -1, -1), 9, colGhost)
			p.strokeRound(r.Inset(-0.5, -0.5, -0.5, -0.5), 9, 1, colBorder)
			b.paintVTab(p, &L, it, r)
		}
	}
	// scroll position
	if L.maxScroll > 0 && (b.vt.inside || d != nil) {
		th := math.Max(24, L.h*L.h/L.contentH)
		ty := (L.h - th) * L.scroll / L.maxScroll
		p.round(geom.RectXYWH(L.w-vtHandleW-1, ty+2, 3, th-4), 1.5, colTextDim)
	}
	p.c.Restore()
	// edge: a border, or a shadow while expanded over the page
	if overlay {
		for i, a := range []uint8{48, 32, 20, 11, 5} {
			p.rect(geom.RectXYWH(L.w-1-float64(i), 0, 1, L.h), withAlpha(colShadowBase, a))
		}
	}
	p.rect(geom.RectXYWH(L.w-1, 0, 1, L.h), colBorder)
	if b.vt.hover == "vresize" || b.vt.press.resize {
		p.rect(geom.RectXYWH(L.w-3, 0, 3, L.h), colFocus)
	}
}

// paintVGroup draws a group header: a colour chip with the title (a dot
// for an unnamed group), a chevron and, when collapsed, the tab count.
func (b *Browser) paintVGroup(p *painter, L *vtLayout, it vtItem, r geom.Rect) {
	g := it.g
	col := groupColor(g.color)
	if b.vt.hover == "vgroup"+strconv.Itoa(it.i) {
		p.round(r, 8, colHover)
	}
	if L.icons {
		p.round(geom.RectXYWH(r.Min.X+r.W()/2-12, r.Min.Y+r.H()/2-4, 24, 8), 4, col)
		if g.collapsed {
			p.strokeRound(geom.RectXYWH(r.Min.X+r.W()/2-14, r.Min.Y+r.H()/2-6, 28, 12), 6, 1, col)
		}
		return
	}
	x := r.Min.X + 6
	// chevron: down when expanded, right when collapsed
	cx, cy := x+5, r.Min.Y+r.H()/2
	if g.collapsed {
		p.line(cx-2, cy-4, cx+2, cy, 1.5, colIcon)
		p.line(cx+2, cy, cx-2, cy+4, 1.5, colIcon)
	} else {
		p.line(cx-4, cy-2, cx, cy+2, 1.5, colIcon)
		p.line(cx, cy+2, cx+4, cy-2, 1.5, colIcon)
	}
	x += 16
	count := ""
	if g.collapsed {
		count = strconv.Itoa(len(b.groupTabs(g)))
	}
	maxW := r.Max.X - x - 8
	if count != "" {
		maxW -= p.measure(count) + 10
	}
	if g.title == "" {
		p.round(geom.RectXYWH(x, cy-6, 12, 12), 6, col)
	} else {
		cw := math.Min(p.measure(g.title)+16, math.Max(24, maxW))
		chip := geom.RectXYWH(x, r.Min.Y+4, cw, r.H()-8)
		p.round(chip, 6, col)
		p.text(g.title, chip.Min.X+8, p.baseline(chip.Min.Y, chip.H()), chip.W()-15, groupTextColor(g.color))
	}
	if count != "" {
		p.text(count, r.Max.X-8-p.measure(count), p.baseline(r.Min.Y, r.H()), 0, colTextDim)
	}
}

// paintVTab draws a tab row (icon, title, audio, close) or an icon cell
// (pinned tabs, icons-only mode).
func (b *Browser) paintVTab(p *painter, L *vtLayout, it vtItem, r geom.Rect) {
	t := b.tabs[it.i]
	s := strconv.Itoa(it.i)
	icon := L.iconCell(b, it)
	if it.i == b.active {
		p.round(r, 8, colTabActive)
		if !icon {
			p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 8, 1, colBorder)
		}
	} else if b.vt.hover == "vtab"+s || b.vt.hover == "vclose"+s || b.vt.hover == "vaudio"+s {
		p.round(r, 8, colHover)
	}
	grouped := L.icons && it.g != nil
	if grouped {
		// group membership in the icons-only mode: the rail at the edge
		p.round(geom.RectXYWH(r.Min.X+1, r.Min.Y+6, 3, r.H()-12), 1.5, groupColor(it.g.color))
	}
	if c, ok := b.vtStripeColor(t); ok {
		// the container's stripe, beside the group rail when both show
		x := r.Min.X + 1
		if grouped {
			x += 5
		}
		p.round(geom.RectXYWH(x, r.Min.Y+5, 3, r.H()-10), 1.5, c)
	}
	ix := r.Min.X + 10
	if icon {
		ix = r.Min.X + (r.W()-16)/2
	}
	iy := r.Min.Y + (r.H()-16)/2
	disc := t.x.disc != nil
	b.paintTabIcon(p, t, ix, iy, disc) // tabstrip.go
	b.paintTabCaptureBadge(p, t, ix, iy)
	b.paintAgentTabMark(p, t, r)
	audio := b.tabAudioShown(t)
	if audio {
		ar := vtAudioRect(r, icon)
		if icon {
			bg := gfx.Paint(colChrome)
			if it.i == b.active {
				bg = colTabActive
			}
			p.round(ar.Inset(-1, -1, -1, -1), 7, bg)
		}
		if b.vt.hover == "vaudio"+s {
			p.round(ar.Inset(-2, -2, -2, -2), 6, colHover)
		}
		p.speaker(ar, b.tabMuted(t), icon)
	}
	if icon {
		return
	}
	end := r.Max.X - 8
	showClose := b.vtCloseShown(L, it)
	if showClose {
		end = r.Max.X - 28
	}
	if audio {
		end = r.Max.X - 52
	}
	tc := gfx.Paint(colText)
	if disc {
		tc = colTextDim
	}
	tx := ix + 24
	p.text(clipRunes(tabTitle(t), 200), tx, p.baseline(r.Min.Y, r.H()), end-tx, tc) // a row fits far fewer
	if showClose {
		cr := vtCloseRect(r)
		if b.vt.hover == "vclose"+s {
			p.round(cr.Inset(-2, -2, -2, -2), 8, colHover)
		}
		p.cross(cr.Min.X+8, cr.Min.Y+8, 3.5, 1.4, colTextDim)
	}
}

// vtStripeColor is the colour stripe of t's container (containers.go)
// or in-window private tab indicator.
func (b *Browser) vtStripeColor(t *tab) (gfx.Solid, bool) {
	if t != nil && t.priv {
		return themePrivate.Focus, true
	}
	c, ok := b.tabContainer(t)
	if !ok {
		return gfx.Solid{}, false
	}
	return containerColor(c.Color), true
}

// ---------------------------------------------------------------------------
// The top row while vertical tabs are on: sidebar button, window title,
// tab search.

func (b *Browser) vtToggleRect() geom.Rect { return geom.RectXYWH(8, 4, 30, tabH-8) }

func (b *Browser) vtSearchRect() geom.Rect {
	return geom.RectXYWH(b.uiW()-8-searchW-b.csdControlsW(), 4, searchW, tabH-8)
}

// vtTitleHit names the top row element at pt (chrome px): vtoggle,
// tabsearch, "" for none.
func (b *Browser) vtTitleHit(pt geom.Point) string {
	switch {
	case b.vtToggleRect().Contains(pt):
		return "vtoggle"
	case b.vtSearchRect().Contains(pt):
		return "tabsearch"
	}
	return ""
}

// paintVTitleRow draws the top row (paintTabStrip while vertical tabs
// are on).
func (b *Browser) paintVTitleRow(p *painter) {
	tr := b.vtToggleRect()
	if b.hoverBtn == "vtoggle" {
		p.round(tr, 6, colHover)
	}
	// sidebar glyph: a window with its left column filled when expanded
	g := geom.RectXYWH(tr.Min.X+tr.W()/2-8, tr.Min.Y+tr.H()/2-6.5, 16, 13)
	p.strokeRound(g.Inset(0.75, 0.75, 0.75, 0.75), 2.5, 1.5, colIcon)
	sw := 5.0
	if b.vt.prefs.Collapsed {
		sw = 3
	}
	p.rect(geom.RectXYWH(g.Min.X+1.5, g.Min.Y+1.5, sw, g.H()-3), colIcon)
	sr := b.vtSearchRect()
	if b.hoverBtn == "tabsearch" || b.tx.search != nil {
		p.round(sr, 6, colHover)
	}
	cx, cy := sr.Min.X+sr.W()/2, sr.Min.Y+sr.H()/2
	p.line(cx-4.5, cy-2, cx, cy+2.5, 1.6, colIcon)
	p.line(cx, cy+2.5, cx+4.5, cy-2, 1.6, colIcon)
	title := newTabTitle() // tabstrip.go
	if t := b.cur(); t != nil {
		title = tabTitle(t)
	}
	left, right := tr.Max.X+12, sr.Min.X-12
	if right-left < 40 {
		return
	}
	title = clipRunes(title, 300)
	tw := math.Min(p.measure(title), right-left)
	x := math.Max(left, (b.uiW()-tw)/2)
	if x+tw > right {
		x = right - tw
	}
	p.text(title, x, p.baseline(0, tabH), right-x, colTextDim)
}

// ---------------------------------------------------------------------------
// Accessibility (a11y.go buildChrome): the tab list becomes vertical,
// with the sidebar's geometry and its group headers.

// axVGroup is the first node id of the group headers (at most
// maxAxGroups; tab ids start at tabIDBase).
const (
	axVGroup    a11y.NodeID = 900
	maxAxGroups             = 99
)

// vtA11yFix rewrites the tab list nodes built for the horizontal strip:
// tl is the tab list, rest the tab and close button nodes (and anything
// after them), nt the new tab button. names maps node ids to chrome item
// names (actions).
func (b *Browser) vtA11yFix(tl *a11y.Node, rest []a11y.Node, nt *a11y.Node, names map[a11y.NodeID]string, focusName string, focus *a11y.NodeID) []a11y.Node {
	L := b.vtLayout()
	top := b.vtTop()
	win := func(r geom.Rect) geom.Rect { return b.dev(L.view(r).Translate(0, top)) }
	tl.States = tl.States&^a11y.StateHorizontal | a11y.StateVertical
	tl.Bounds = b.dev(geom.RectXYWH(0, top, L.w, L.h))
	rows := map[string]vtItem{}
	for _, it := range L.items {
		switch it.kind {
		case vtKindTab:
			rows["tab"+strconv.Itoa(it.i)] = it
		case vtKindNew:
			nt.Bounds = win(it.r)
			if !L.visible(it.r) {
				nt.States |= a11y.StateOffscreen
			}
		}
	}
	vis := a11y.StateShowing | a11y.StateOffscreen | a11y.StateInvisible
	out := rest[:0]
	for _, n := range rest {
		name := names[n.ID]
		if strings.HasPrefix(name, "close") {
			// rebuilt below for rows that show their close button
			continue
		}
		if n.Role == a11y.RoleTab && strings.HasPrefix(name, "tab") {
			n.States &^= vis
			n.Children = nil
			it, ok := rows[name]
			switch {
			case !ok:
				n.Bounds = geom.Rect{}
				n.States |= a11y.StateInvisible // in a collapsed group
			default:
				n.Bounds = win(it.r)
				n.States |= a11y.StateShowing
				if !L.visible(it.r) {
					n.States |= a11y.StateOffscreen // scrolled out of the list
				}
				if b.vtCloseShown(&L, it) {
					cid := n.ID + 1
					n.Children = []a11y.NodeID{cid}
					out = append(out, n)
					out = append(out, a11y.Node{ID: cid, Parent: n.ID, Role: a11y.RoleButton, Name: i18n.T("common.close", "Close"), NameFrom: a11y.NameFromAttribute,
						Bounds: win(vtCloseRect(it.r)), States: a11y.StateShowing, Actions: a11y.ActDefault})
					names[cid] = "close" + strconv.Itoa(it.i)
					continue
				}
			}
		}
		out = append(out, n)
	}
	// group headers, before their first tab in the list's children
	var kids []a11y.NodeID
	gi := 0
	for _, id := range tl.Children {
		name := names[id]
		if i, ok := hitIndex(name, "tab"); ok {
			for _, it := range L.items {
				if it.kind != vtKindGroup || it.i != i || gi >= maxAxGroups {
					continue
				}
				gid := axVGroup + a11y.NodeID(gi)
				gi++
				item := "tabgroup" + strconv.Itoa(i)
				n := a11y.Node{ID: gid, Parent: tl.ID, Role: a11y.RoleButton, Name: vtGroupLabel(b, it.g), NameFrom: a11y.NameFromAttribute,
					Description: groupColorLabel(max(0, min(it.g.color, len(groupColors)-1))), Bounds: win(it.r),
					States: a11y.StateShowing | a11y.StateFocusable, Actions: a11y.ActDefault | a11y.ActFocus}
				if it.g.collapsed {
					n.States |= a11y.StateCollapsed
				} else {
					n.States |= a11y.StateExpanded
				}
				if !L.visible(it.r) {
					n.States |= a11y.StateOffscreen
				}
				if focusName == item {
					n.States |= a11y.StateFocused | a11y.StateFocusVisible
					*focus = gid
				}
				names[gid] = item
				kids = append(kids, gid)
				out = append(out, n)
			}
		}
		kids = append(kids, id)
	}
	tl.Children = kids
	return out
}

// vtGroupLabel names a group for menus and assistive technologies.
func vtGroupLabel(b *Browser, g *tabGroup) string {
	if g.title != "" {
		return i18n.T("vtabs_paint.group", "Group {title}", "title", g.title)
	}
	return i18n.T("vtabs_paint.unnamed_group", "Unnamed group, {n, plural, one {# tab} other {# tabs}}", "n", len(b.groupTabs(g)))
}
