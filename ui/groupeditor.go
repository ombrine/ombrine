package ui

import (
	"math"
	"strings"
	"time"

	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// The tab group editor bubble (right click on a group chip, or after
// "Add tab to new group"): name field, colour swatches and group actions.

type groupEditor struct {
	g     *tabGroup
	x     float64
	text  []rune
	hover int // action row under the pointer (-1: none)
}

const (
	editorW     = 280.0
	editorRowH  = 30.0
	editorField = 34.0
	swatchD     = 20.0
)

type editorAction struct {
	label string
	run   func(b *Browser, g *tabGroup)
}

func (b *Browser) editorActions() []editorAction {
	acts := []editorAction{
		{i18n.T("groupeditor.new_tab", "New tab in group"), func(b *Browser, g *tabGroup) { b.newTabInGroup(g) }},
		{i18n.T("groupeditor.ungroup", "Ungroup"), func(b *Browser, g *tabGroup) { b.ungroup(g) }},
		{i18n.T("groupeditor.close_group", "Close group"), func(b *Browser, g *tabGroup) { b.closeGroup(g) }},
	}
	if b.canOpenWindows() {
		acts = append(acts, editorAction{i18n.T("groupeditor.move_to_window", "Move group to new window"), func(b *Browser, g *tabGroup) { b.moveGroupToNewWindow(g) }})
	}
	return acts
}

// openGroupEditor opens the editor of g below its chip (x < 0: find the
// chip).
func (b *Browser) openGroupEditor(g *tabGroup, x float64) {
	b.closeTabOverlays()
	if x < 0 && b.vtabsOn() {
		x = b.vtEditorX() // vtabs.go
	}
	if x < 0 {
		L := b.layoutStrip()
		x = stripX0
		for _, c := range L.chips {
			if c.g == g {
				x = c.r.Min.X
			}
		}
	}
	b.tx.editor = &groupEditor{g: g, x: x, text: []rune(g.title), hover: -1}
	b.tx.cardTab, b.tx.hoverTab = nil, nil
	b.overlayChanged()
}

func (b *Browser) editorRect() geom.Rect {
	ed := b.tx.editor
	if ed == nil {
		return geom.Rect{}
	}
	h := 12 + editorField + 12 + swatchD + 12 + 1 + float64(len(b.editorActions()))*editorRowH + 8
	x := math.Max(4, math.Min(ed.x, b.uiW()-editorW-4))
	y := tabH + 2
	if b.vtabsOn() {
		y = math.Max(4, math.Min(b.vtEditorY(ed.g), b.uiH()-h-4)) // vtabs.go: next to the group header
	}
	return geom.RectXYWH(x, y, editorW, h)
}

func (b *Browser) editorLayout() (field geom.Rect, swatches []geom.Rect, rows []geom.Rect) {
	r := b.editorRect()
	field = geom.RectXYWH(r.Min.X+12, r.Min.Y+12, r.W()-24, editorField)
	y := field.Max.Y + 12
	gap := (r.W() - 24 - float64(len(groupColors))*swatchD) / float64(len(groupColors)-1)
	for i := range groupColors {
		swatches = append(swatches, geom.RectXYWH(r.Min.X+12+float64(i)*(swatchD+gap), y, swatchD, swatchD))
	}
	y += swatchD + 12 + 1
	for range b.editorActions() {
		rows = append(rows, geom.RectXYWH(r.Min.X, y, r.W(), editorRowH))
		y += editorRowH
	}
	return
}

func (b *Browser) paintGroupEditor(p *painter) {
	ed := b.tx.editor
	r := b.editorRect()
	p.panel(r, 8)
	field, sw, rows := b.editorLayout()
	p.round(field, 6, colField)
	p.strokeRound(field.Inset(1, 1, 1, 1), 5, 2, colFocus)
	base := p.baseline(field.Min.Y, field.H())
	s := string(ed.text)
	if s == "" {
		p.text(i18n.T("groupeditor.name_placeholder", "Name this group"), field.Min.X+10, base, field.W()-20, colTextDim)
	} else {
		p.text(s, field.Min.X+10, base, field.W()-20, colText)
	}
	if (time.Since(b.blinkStart)/(530*time.Millisecond))%2 == 0 {
		cx := field.Min.X + 10 + math.Min(p.measure(s), field.W()-20)
		p.rect(geom.RectXYWH(cx, field.Min.Y+8, 1.2, field.H()-16), colText)
	}
	for i, c := range sw {
		p.round(c, swatchD/2, groupColor(i))
		if i == ed.g.color {
			p.strokeRound(c.Inset(-3, -3, -3, -3), swatchD/2+3, 2, groupColor(i))
		}
	}
	p.rect(geom.RectXYWH(r.Min.X+1, sw[0].Max.Y+12, r.W()-2, 1), colBorder)
	for i, a := range b.editorActions() {
		if i == ed.hover {
			p.rect(rows[i], colHover)
		}
		p.text(a.label, rows[i].Min.X+16, p.baseline(rows[i].Min.Y, rows[i].H()), rows[i].W()-32, colText)
	}
}

func (b *Browser) editorMouse(e platform.MouseEvent, pt geom.Point) {
	ed := b.tx.editor
	_, sw, rows := b.editorLayout()
	hover := -1
	for i, r := range rows {
		if r.Contains(pt) {
			hover = i
		}
	}
	if hover != ed.hover {
		ed.hover = hover
		b.overlayChanged()
	}
	if e.Kind != platform.MouseDown {
		return
	}
	if !b.editorRect().Contains(pt) {
		b.closeTabOverlays()
		return
	}
	if e.Button != platform.ButtonLeft {
		return
	}
	for i, r := range sw {
		if r.Inset(-3, -3, -3, -3).Contains(pt) {
			ed.g.color = i
			b.overlayChanged()
			return
		}
	}
	if hover >= 0 {
		g := ed.g
		b.closeTabOverlays()
		b.editorActions()[hover].run(b, g)
		b.dirtyCh = true
	}
}

func (b *Browser) editorKey(e platform.KeyEvent) {
	ed := b.tx.editor
	b.blinkStart = time.Now()
	switch {
	case e.Key == "Escape", e.Key == "Enter":
		b.closeTabOverlays()
		return
	case e.Key == "Backspace":
		if len(ed.text) > 0 {
			ed.text = ed.text[:len(ed.text)-1]
		}
	case accelMods(e.Mods) && strings.EqualFold(e.Key, "v") && b.clip != nil:
		if s, err := b.clip.ReadClipboard(); err == nil {
			ed.text = appendTitleRunes(ed.text, s)
		}
	case e.Text != "" && !accelMods(e.Mods) && !e.Mods.Alt():
		ed.text = appendTitleRunes(ed.text, e.Text)
	default:
		return
	}
	ed.g.title = string(ed.text)
	b.overlayChanged()
}

// appendTitleRunes appends the printable runes of s to r, up to
// maxGroupTitle runes.
func appendTitleRunes(r []rune, s string) []rune {
	for _, c := range s {
		if len(r) >= maxGroupTitle {
			break
		}
		if c < 0x20 || c == 0x7f || (c >= 0x80 && c < 0xa0) || c == '\u2028' || c == '\u2029' {
			continue
		}
		r = append(r, c)
	}
	return r
}
