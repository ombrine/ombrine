package engine

import (
	"math"
	"strings"
	"sync"
	"time"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/platform"
	"browser/textgrid"
)

// Text mode (cmd/browser -text / -dump, package tui).
//
// A page created with Config.TextMode lays its documents out with cell
// metrics: its font database must be TextFonts() (every glyph one cell of
// textgrid.CellW x textgrid.CellH px, East Asian wide characters two
// cells), a user style sheet forces one font size and line height, and a
// computed-style override (textStyle) makes every visible border one cell
// thick and shapes form controls for [ ] drawing. Images are not loaded
// unless Config.TextImages is set (their alt text is shown instead).
// Frames are not painted (OnFrame is not used); after each rendering step
// that changed something OnTextFrame is called and the embedder fetches a
// fresh grid with Doc.TextGrid inside Page.Do.

// TextCellHeight is the height of a text-mode cell (CSS px).
const TextCellHeight = textgrid.CellH

const textModeCSS = `*, *::before, *::after, *::marker { font-family: monospace !important; font-size: 16px !important;
	line-height: 16px !important; letter-spacing: 0 !important; word-spacing: 0 !important;
	text-indent: 0 !important; font-variant: normal !important; text-shadow: none !important;
	font-size-adjust: none !important; text-emphasis-style: none !important }
	sup, sub { vertical-align: baseline !important }
	rp { display: none !important }
	rt::before { content: "(" !important } rt::after { content: ")" !important }`

var (
	textFontsOnce sync.Once
	textFontsDB   *text.FontDB
)

// TextFonts returns the cell-metric font database of text-mode pages
// (Config.Fonts with Config.TextMode).
func TextFonts() *text.FontDB {
	textFontsOnce.Do(func() { textFontsDB = text.NewCellFontDB() })
	return textFontsDB
}

// TextCellWidth returns the width of a text-mode cell (CSS px). The
// argument is ignored (kept for older callers).
func TextCellWidth(*text.FontDB) float64 { return textgrid.CellW }

// textModeInit puts a new document of a text-mode page into text mode
// (newDocIn, after the content-blocking setup).
func (ds *docState) textModeInit() {
	if !ds.p.cfg.TextMode || ds.res == nil {
		return
	}
	ds.textMode = true
	if !ds.p.cfg.TextImages {
		ds.noImages = true
	}
	prev := ds.res.Override
	images := !ds.noImages    // fixed for the document (TextSetImages applies to the next one)
	reveal := &textReveal{}   // textgrid_sr.go
	ds.textTall = &textTall{} // textgrid_fixed.go
	ds.res.Override = func(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
		if prev != nil {
			if o := prev(n, cs); o != nil {
				cs = o
			}
		}
		return reveal.style(n, textStyle(n, ds.textViewportStyle(n, cs), images))
	}
	ds.applyUserSheets()
	ds.res.InvalidateStyles()
}

// textFrame tells a text-mode embedder that the page changed
// (renderStep).
func (p *Page) textFrame() {
	if p.cfg.TextMode && p.cfg.OnTextFrame != nil {
		p.cfg.OnTextFrame()
	}
}

// textStyle is the text-mode computed-style override: visible borders
// one cell thick (none on the top and bottom of inline boxes, whose
// border would cover the neighbouring lines), no outlines or shadows,
// form controls one line tall with a cell for each bracket, images sized
// for their alt text when they are not loaded, raised and lowered inline
// boxes back on the baseline.
func textStyle(n *dom.Node, cs *css.ComputedStyle, images bool) *css.ComputedStyle {
	if n == nil || cs == nil || n.Type != dom.ElementNode {
		return cs
	}
	if o := textClipText(cs); o != nil { // textgrid_style.go
		cs = o
	}
	var c *css.ComputedStyle
	mod := func() *css.ComputedStyle {
		if c == nil {
			c = cs.Clone()
		}
		return c
	}
	html := n.Namespace == dom.NamespaceHTML
	ctl := html && (n.LocalName == "input" && n.InputType() != "hidden" || n.LocalName == "select" || n.LocalName == "button")
	box := ctl && (n.InputType() == "checkbox" || n.InputType() == "radio") && n.LocalName == "input"
	cell := func(w float64, st css.BorderStyle, col css.Color, size float64) float64 {
		if !(w > 0) || st == css.BorderStyleNone || st == css.BorderStyleHidden || col.A == 0 {
			return 0
		}
		return size
	}
	top := cell(cs.BorderTopWidth, cs.BorderTopStyle, cs.BorderTopColor, textgrid.CellH)
	right := cell(cs.BorderRightWidth, cs.BorderRightStyle, cs.BorderRightColor, textgrid.CellW)
	bottom := cell(cs.BorderBottomWidth, cs.BorderBottomStyle, cs.BorderBottomColor, textgrid.CellH)
	left := cell(cs.BorderLeftWidth, cs.BorderLeftStyle, cs.BorderLeftColor, textgrid.CellW)
	if cs.Display.IsInlineFlow() {
		top, bottom = 0, 0
		if (cs.PaddingTop.Value != 0 || cs.PaddingBottom.Value != 0) && !ctl {
			// vertical padding of an inline box does not make its line
			// taller: rounded to a cell it would reach into the
			// neighbouring lines (link areas, -dump's [n] markers)
			c := mod()
			c.PaddingTop, c.PaddingBottom = css.Px(0), css.Px(0)
		}
	}
	if html && n.LocalName == "hr" {
		if top+right+bottom+left > 0 {
			top = textgrid.CellH
		}
		right, bottom, left = 0, 0, 0
	}
	if ctl {
		// [ ] in the left and right border cells (textgrid draws them)
		top, bottom, left, right = 0, 0, textgrid.CellW, textgrid.CellW
		if n.LocalName == "button" || n.InputType() == "submit" || n.InputType() == "reset" ||
			n.InputType() == "button" || n.InputType() == "image" || box || n.LocalName == "select" ||
			n.LocalName == "input" {
			c := mod()
			c.BorderLeftStyle, c.BorderRightStyle = css.BorderStyleSolid, css.BorderStyleSolid
			c.BorderTopStyle, c.BorderBottomStyle = css.BorderStyleNone, css.BorderStyleNone
			c.BorderLeftColor, c.BorderRightColor = css.Color{}, css.Color{}
			c.PaddingTop, c.PaddingBottom, c.PaddingLeft, c.PaddingRight = css.Px(0), css.Px(0), css.Px(0), css.Px(0)
			c.MinHeight, c.MaxHeight = css.Px(0), css.LengthNone
			c.BoxSizing = css.BoxSizingContentBox
			if n.LocalName == "input" && !(n.InputType() == "image") {
				c.Height = css.Px(textgrid.CellH)
			} else {
				c.Height = css.LengthAuto
			}
			if box {
				c.Width = css.Px(textgrid.CellW)
				c.MarginTop, c.MarginBottom, c.MarginLeft, c.MarginRight = css.Px(0), css.Px(0), css.Px(0), css.Px(0)
				// no baseline: on the baseline it would make the line taller than a row
				c.VerticalAlign = css.VerticalAlign{Keyword: css.VerticalAlignKeywordTop}
			}
		}
	}
	if !images && !ctl && top+right+bottom+left > 0 && holdsImage(n) && !holdsText(n) {
		// the frame of pictures that are not shown (a column of
		// thumbnails): empty boxes
		top, right, bottom, left = 0, 0, 0, 0
	}
	if top != cs.BorderTopWidth || right != cs.BorderRightWidth || bottom != cs.BorderBottomWidth || left != cs.BorderLeftWidth {
		c := mod()
		c.BorderTopWidth, c.BorderRightWidth, c.BorderBottomWidth, c.BorderLeftWidth = top, right, bottom, left
	}
	if cs.OutlineStyle != css.BorderStyleNone || len(cs.BoxShadow) > 0 {
		c := mod()
		c.OutlineStyle = css.BorderStyleNone
		c.OutlineWidth = 0
		c.BoxShadow = nil
	}
	if cs.VerticalAlign.Keyword != css.VerticalAlignKeywordBaseline && cs.Display.IsInlineLevel() {
		switch cs.VerticalAlign.Keyword {
		case css.VerticalAlignKeywordSub, css.VerticalAlignKeywordSuper:
			mod().VerticalAlign = css.VerticalAlign{}
		}
	}
	if html && cs.Display.IsInlineLevel() && (n.LocalName == "sup" || cs.VerticalAlign.Keyword == css.VerticalAlignKeywordSuper ||
		cs.VerticalAlign.Keyword == css.VerticalAlignKeywordTop || cs.VerticalAlign.Keyword == css.VerticalAlignKeywordTextTop ||
		cs.Position == css.PositionRelative && cs.Top.Unit == css.UnitPx && cs.Top.Value < 0) && textgrid.RaisedCents(n) {
		// raised cents after the whole part ("29<sup>99</sup> €") come
		// back on the line: a cell for the decimal separator, which
		// textgrid writes ("29,99 €")
		mod().MarginLeft = css.Px(textgrid.CellW)
	} else if html && cs.MarginLeft.Value < textgrid.CellW && splitCents(n) {
		// cents in an element after the whole part, raised by flex
		// alignment or a smaller font ("$<span>19</span><span>40</span>"):
		// the same cell for the separator
		mod().MarginLeft = css.Px(textgrid.CellW)
	}
	if cs.VerticalAlign.Keyword == css.VerticalAlignKeywordBaseline && cs.VerticalAlign.Length.Value != 0 && cs.Display.IsInlineLevel() {
		mod().VerticalAlign = css.VerticalAlign{}
	}
	if !images && html && (n.LocalName == "img" || n.LocalName == "input" && n.InputType() == "image") {
		icon := n.LocalName == "img" && cs.Width.Unit == css.UnitPx && cs.Width.Value <= textIconPx &&
			(cs.Height.Unit == css.UnitPx && cs.Height.Value <= textIconPx || cs.Height.Unit == css.UnitAuto)
		c := mod()
		c.Width, c.Height = css.LengthAuto, css.LengthAuto
		c.MinWidth, c.MinHeight = css.Px(0), css.Px(0)
		// the alt text stays inside its container (a product card)
		c.MaxWidth, c.MaxHeight = css.Pct(100), css.LengthNone
		c.AspectRatio = css.AspectRatio{}
		// the frame of a picture that is not shown would box its alt text
		c.BorderTopWidth, c.BorderRightWidth, c.BorderBottomWidth, c.BorderLeftWidth = 0, 0, 0, 0
		c.PaddingTop, c.PaddingRight, c.PaddingBottom, c.PaddingLeft = css.Px(0), css.Px(0), css.Px(0), css.Px(0)
		if icon {
			// a small icon (a tick before a list item): one blank cell
			// rather than its alt text squeezing the text beside it (a
			// link made of icons alone is still labelled by textgrid)
			c.Width, c.Height = css.Px(textgrid.CellW), css.Px(textgrid.CellH)
			c.Visibility = css.VisibilityHidden
		}
	}
	if !images && !ctl && (cs.PaddingTop.Unit == css.UnitPercent && cs.PaddingTop.Value >= 20 ||
		cs.PaddingBottom.Unit == css.UnitPercent && cs.PaddingBottom.Value >= 20) &&
		(cs.Height.Unit == css.UnitAuto || cs.Height.Unit == css.UnitPx && cs.Height.Value == 0) && holdsImage(n) {
		// an aspect-ratio box (padding-top: 100%) holding a picture that
		// is not shown: one row for its alt text, not a screen of blanks
		c := mod()
		c.PaddingTop, c.PaddingBottom = css.Px(0), css.Px(0)
		c.MinHeight = css.Px(textgrid.CellH)
	}
	if !images && !ctl && html && n.LocalName != "img" && n.LocalName != "input" {
		textPictureBox(n, cs, mod) // textgrid_style.go
	}
	if html && n.LocalName == "iframe" {
		// frames are not painted: one row for their link (textgrid)
		c := mod()
		c.Height, c.MinHeight, c.MaxHeight = css.Px(textgrid.CellH), css.Px(0), css.LengthNone
		c.BorderTopWidth, c.BorderRightWidth, c.BorderBottomWidth, c.BorderLeftWidth = 0, 0, 0, 0
		c.PaddingTop, c.PaddingRight, c.PaddingBottom, c.PaddingLeft = css.Px(0), css.Px(0), css.Px(0), css.Px(0)
	}
	if html && (n.LocalName == "img" || n.LocalName == "video" || n.LocalName == "canvas" || n.LocalName == "iframe" ||
		n.LocalName == "object" || n.LocalName == "embed") || n.Namespace == dom.NamespaceSVG && n.LocalName == "svg" {
		// replaced boxes start at the top of the line instead of sitting
		// on the baseline (which would make the line taller than a row)
		if cs.Display.IsInlineLevel() && cs.VerticalAlign.Keyword != css.VerticalAlignKeywordTop {
			mod().VerticalAlign = css.VerticalAlign{Keyword: css.VerticalAlignKeywordTop}
		}
	}
	if n.Namespace == dom.NamespaceSVG && n.LocalName == "svg" && n.Parent != nil && n.Parent.Namespace != dom.NamespaceSVG &&
		!svgHasText(n) { // a chart with labels is drawn (textgrid_style.go)
		// icons: one blank cell (a drawing has no characters; its small
		// shapes would come out as stray bullets)
		c := mod()
		c.Width, c.Height = css.Px(textgrid.CellW), css.Px(textgrid.CellH)
		c.MinWidth, c.MinHeight = css.Px(0), css.Px(0)
		c.Visibility = css.VisibilityHidden
	}
	if cs.Display.IsTable() && cs.BorderCollapse == css.BorderCollapseSeparate && top+right+bottom+left > 0 &&
		cs.BorderSpacing.H <= 4 && cs.BorderSpacing.V <= 4 {
		// a bordered table (<table border>): one grid of lines instead of
		// a box per cell inside the table's box (3 rows per table row)
		mod().BorderCollapse = css.BorderCollapseCollapse
	}
	// effects text cannot show are not computed at all: a filter, a
	// backdrop filter, a mask or a blend mode would make the painter
	// rasterise (blur(10rem) card backgrounds cost seconds each)
	if len(cs.Filter) > 0 || len(cs.BackdropFilter) > 0 || len(cs.MaskImage) > 0 || cs.MixBlendMode != css.BlendModeNormal {
		c := mod()
		c.Filter, c.BackdropFilter, c.MaskImage, c.MixBlendMode = nil, nil, nil, css.BlendModeNormal
	}
	if html && (n.LocalName == "html" || n.LocalName == "body") && n.Parent != nil &&
		(n.LocalName == "html" && n.Parent.Type == dom.DocumentNode || n.Parent.IsHTMLElement("html")) {
		// scroll locks (consent walls, open menus) would cut the
		// document to one screen: the root and body always scroll
		if cs.OverflowX == css.OverflowHidden || cs.OverflowX == css.OverflowClip ||
			cs.OverflowY == css.OverflowHidden || cs.OverflowY == css.OverflowClip || cs.Position == css.PositionFixed {
			c := mod()
			c.OverflowX, c.OverflowY = css.OverflowVisible, css.OverflowVisible
			if c.Position == css.PositionFixed {
				c.Position = css.PositionStatic
			}
		}
	} else if !ctl && !(html && n.LocalName == "textarea") && (cs.OverflowY == css.OverflowAuto || cs.OverflowY == css.OverflowScroll ||
		cs.OverflowX == css.OverflowAuto || cs.OverflowX == css.OverflowScroll) {
		// text has no scroll bars: a scroll box shows all of its
		// content (code blocks), wide content reaching to the right
		// (the interactive grid scrolls sideways)
		c := mod()
		if cs.OverflowY == css.OverflowAuto || cs.OverflowY == css.OverflowScroll {
			c.Height, c.MaxHeight = css.LengthAuto, css.LengthNone
		}
		c.OverflowX, c.OverflowY = css.OverflowVisible, css.OverflowVisible
	}
	// a little padding before the content (a chip, badge or code
	// background: under a cell) would round to a whole blank cell and push
	// the text out of line with its neighbours (about:version values).
	// Next to a border it stays (text off the line); the padding after
	// the content stays in other than plain inline boxes (it may be all
	// that separates siblings).
	if !ctl {
		start, border := &cs.PaddingLeft, left
		if cs.Direction == css.DirectionRtl {
			start, border = &cs.PaddingRight, right
		}
		if c != nil {
			if cs.Direction == css.DirectionRtl {
				start = &c.PaddingRight
			} else {
				start = &c.PaddingLeft
			}
		}
		if start.Unit == css.UnitPx && start.Value > 0 && start.Value < textgrid.CellW && border == 0 {
			if cs.Direction == css.DirectionRtl {
				mod().PaddingRight = css.Px(0)
			} else {
				mod().PaddingLeft = css.Px(0)
			}
		}
		// in a plain inline box (inline code) the little padding after
		// the content goes too: a blank before the next comma or period
		end, border := &cs.PaddingRight, right
		if cs.Direction == css.DirectionRtl {
			end, border = &cs.PaddingLeft, left
		}
		if c != nil {
			if cs.Direction == css.DirectionRtl {
				end = &c.PaddingLeft
			} else {
				end = &c.PaddingRight
			}
		}
		if cs.Display.IsInlineFlow() && end.Unit == css.UnitPx && end.Value > 0 && end.Value < textgrid.CellW && border == 0 {
			if cs.Direction == css.DirectionRtl {
				mod().PaddingLeft = css.Px(0)
			} else {
				mod().PaddingRight = css.Px(0)
			}
		}
	}
	if cs.Position == css.PositionRelative {
		// a nudge of less than a row (a raised price fraction, an icon
		// set on the text) would round to a whole row and overwrite the
		// line above or below; raised inline boxes stay on their line
		inline := cs.Display.IsInlineLevel()
		if t := cs.Top; t.Unit == css.UnitPx && t.Value != 0 && (inline || math.Abs(t.Value) < textgrid.CellH) {
			mod().Top = css.LengthAuto
		}
		if b := cs.Bottom; b.Unit == css.UnitPx && b.Value != 0 && (inline || math.Abs(b.Value) < textgrid.CellH) {
			mod().Bottom = css.LengthAuto
		}
	}
	// lengths in whole cells, so that boxes, borders and lines fall on
	// the grid together
	cur := cs
	if c != nil {
		cur = c
	}
	for _, f := range textLengths {
		if l := f.get(cur); l.Unit == css.UnitPx && l.Value != 0 {
			if v := math.Round(l.Value/f.q) * f.q; v != l.Value && !math.IsNaN(v) {
				f.get(mod()).Value = v
			}
		}
	}
	// any horizontal border spacing keeps a blank column between cells
	if s := cs.BorderSpacing; s.H > 0 || s.V > 0 {
		h, v := math.Max(1, math.Round(s.H/textgrid.CellW))*textgrid.CellW, math.Round(s.V/textgrid.CellH)*textgrid.CellH
		if !(s.H > 0) {
			h = 0
		}
		if h != s.H || v != s.V {
			mod().BorderSpacing = css.Spacing{H: h, V: v}
		}
	}
	if c != nil {
		return c
	}
	return cs
}

// textIconPx is the largest width and height (CSS px) of an image that
// text mode treats as an icon when images are not shown.
const textIconPx = 24

// holdsImage reports whether an <img> is among the first descendants of
// n (an aspect-ratio box around a picture).
func holdsImage(n *dom.Node) bool {
	k, found := 0, false
	n.Descendants(func(c *dom.Node) bool {
		k++
		found = c.IsHTMLElement("img")
		return !found && k < 24
	})
	return found
}

// holdsText reports text among the first descendants of n (or more of
// them than it looks at).
func holdsText(n *dom.Node) bool {
	k, found := 0, false
	n.Descendants(func(c *dom.Node) bool {
		k++
		found = k >= 64 || c.Type == dom.TextNode && strings.TrimSpace(c.Data) != ""
		return !found
	})
	return found
}

// textLengths are the lengths textStyle rounds to whole cells.
var textLengths = []struct {
	get func(*css.ComputedStyle) *css.Length
	q   float64
}{
	{func(c *css.ComputedStyle) *css.Length { return &c.MarginTop }, textgrid.CellH},
	{func(c *css.ComputedStyle) *css.Length { return &c.MarginBottom }, textgrid.CellH},
	{func(c *css.ComputedStyle) *css.Length { return &c.PaddingTop }, textgrid.CellH},
	{func(c *css.ComputedStyle) *css.Length { return &c.PaddingBottom }, textgrid.CellH},
	{func(c *css.ComputedStyle) *css.Length { return &c.Height }, textgrid.CellH},
	{func(c *css.ComputedStyle) *css.Length { return &c.MinHeight }, textgrid.CellH},
	{func(c *css.ComputedStyle) *css.Length { return &c.MaxHeight }, textgrid.CellH},
	{func(c *css.ComputedStyle) *css.Length { return &c.Top }, textgrid.CellH},
	{func(c *css.ComputedStyle) *css.Length { return &c.Bottom }, textgrid.CellH},
	{func(c *css.ComputedStyle) *css.Length { return &c.RowGap }, textgrid.CellH},
	{func(c *css.ComputedStyle) *css.Length { return &c.MarginLeft }, textgrid.CellW},
	{func(c *css.ComputedStyle) *css.Length { return &c.MarginRight }, textgrid.CellW},
	{func(c *css.ComputedStyle) *css.Length { return &c.PaddingLeft }, textgrid.CellW},
	{func(c *css.ComputedStyle) *css.Length { return &c.PaddingRight }, textgrid.CellW},
	{func(c *css.ComputedStyle) *css.Length { return &c.Width }, textgrid.CellW},
	{func(c *css.ComputedStyle) *css.Length { return &c.MinWidth }, textgrid.CellW},
	{func(c *css.ComputedStyle) *css.Length { return &c.MaxWidth }, textgrid.CellW},
	{func(c *css.ComputedStyle) *css.Length { return &c.Left }, textgrid.CellW},
	{func(c *css.ComputedStyle) *css.Length { return &c.Right }, textgrid.CellW},
	{func(c *css.ComputedStyle) *css.Length { return &c.ColumnGap }, textgrid.CellW},
}

// TextGrid renders the document as a character grid (text-mode pages
// only: other pages are not laid out with cell metrics and give an empty
// grid).
func (d *Doc) TextGrid() *textgrid.Grid {
	ds := d.ds
	if ds == nil || ds.doc == nil || ds.res == nil || !ds.textMode {
		return &textgrid.Grid{Focus: -1}
	}
	tree := ds.textTallCheck(ds.layoutTree()) // textgrid_fixed.go
	return textgrid.Render(tree, ds.doc, ds.res, textgrid.Options{Images: !ds.noImages})
}

// textNode returns the document state of n if n is an element of the
// current top-level document.
func (d *Doc) textNode(n *dom.Node) *docState {
	ds := d.ds
	if ds == nil || n == nil || ds.unloaded || n.Type != dom.ElementNode || n.OwnerDocument != ds.doc || !n.IsConnected() {
		return nil
	}
	return ds
}

// TextActivate activates element n as a user click would (focus, user
// activation, click: links navigate, buttons submit, checkboxes toggle).
// It reports whether n was still in the document.
func (d *Doc) TextActivate(n *dom.Node) bool {
	ds := d.textNode(n)
	if ds == nil {
		return false
	}
	if n.IsFocusable() {
		ds.focus(n, true)
	}
	if !ds.current() {
		return true
	}
	ds.notifyActivation()
	ds.click(n, &MouseDetail{Detail: 1})
	ds.p.dirty = true
	return true
}

// TextDownload saves the target of link n, as the GUI's Alt+click or a
// "save link" command does: a user-initiated download that goes through
// the engine's link-download rules (http/https/data/same-origin blob
// only, sandbox allow-downloads, the frame as initiator, referrer policy,
// the multiple-download limiter). It reports whether a download was
// handled (started or refused for a reason logged to the console).
func (d *Doc) TextDownload(n *dom.Node) bool {
	ds := d.textNode(n)
	if ds == nil || !ds.current() {
		return false
	}
	href := linkHref(n)
	if href == "" {
		return false
	}
	ds.notifyActivation()
	return ds.linkDownload(n, href, "", true)
}

// TextFocus focuses element n (nil blurs the focused element).
func (d *Doc) TextFocus(n *dom.Node) {
	if n == nil {
		if ds := d.ds; ds != nil && ds.doc != nil && ds.doc.Focused() != nil {
			ds.focus(nil, false)
		}
		return
	}
	if ds := d.textNode(n); ds != nil && n.IsFocusable() {
		ds.focus(n, true)
	}
}

// isPickerControl reports input types that text mode edits as a value
// string (date/time/color/range) rather than via text-caret editing.
func isPickerControl(n *dom.Node) bool {
	if n == nil || !n.IsHTMLElement("input") {
		return false
	}
	switch n.InputType() {
	case "date", "time", "datetime-local", "month", "week", "color", "range":
		return true
	}
	return false
}

// TextSetValue replaces the value of text field n as the user would
// (input events, change on blur; picker/range/color inputs also fire
// change when the value changes). It reports whether the value was set.
func (d *Doc) TextSetValue(n *dom.Node, v string) bool {
	ds := d.textNode(n)
	if ds == nil {
		return false
	}
	if isTextControl(n) {
		if ds.doc.Focused() != n {
			ds.focus(n, true)
		}
		if !ds.current() || ds.doc.Focused() != n {
			return false
		}
		if len(v) > 1<<20 {
			v = v[:1<<20]
		}
		r := ds.syncEdit(n)
		ds.edit(n, r, v, "insertReplacementText", 0, len(r))
		ds.p.dirty = true
		return true
	}
	if !isPickerControl(n) || n.IsDisabled() || (n.InputType() != "color" && n.InputType() != "range" && n.HasAttribute("readonly")) {
		return false
	}
	if ds.doc.Focused() != n {
		ds.focus(n, true)
	}
	if !ds.current() || ds.doc.Focused() != n {
		return false
	}
	if len(v) > 1<<20 {
		v = v[:1<<20]
	}
	v = strings.Map(func(c rune) rune {
		if c == '\n' || c == '\r' {
			return -1
		}
		return c
	}, v)
	prev := n.Value()
	_ = n.SetValue(v)
	nv := n.Value()
	ds.p.dirty = true
	if nv != prev {
		ie := dom.NewEvent("input", true, false)
		ie.Interface = "Event"
		ie.Composed = true
		ds.dispatch(n, ie)
		if ds.current() {
			ds.dispatch(n, dom.NewEvent("change", true, false))
		}
	}
	return true
}

// TextSubmit presses Enter in text field n as the GUI's key handling
// does: keydown and keypress for Enter on the field (search boxes of
// script-driven sites act on them), then implicit submission unless the
// page cancelled one of them, then keyup.
func (d *Doc) TextSubmit(n *dom.Node) {
	ds := d.textNode(n)
	if ds == nil {
		return
	}
	ds.notifyActivation()
	if ds.doc.Focused() != n && n.IsFocusable() {
		ds.focus(n, true)
	}
	live := func() bool { return ds.current() && n.IsConnected() && n.OwnerDocument == ds.doc }
	k := platform.KeyEvent{Key: "Enter", Code: "Enter", Down: true}
	ok := live() && ds.dispatch(n, keyEvent("keydown", k))
	if ok && live() {
		ok = ds.dispatch(n, keyEvent("keypress", k))
	}
	if ok && live() {
		ds.implicitSubmit(n)
	}
	if live() {
		k.Down = false
		ds.dispatch(n, keyEvent("keyup", k))
	}
	ds.p.dirty = true
}

// TextSelectOption selects option i of select element sel (for a
// multiple select it toggles the option), with input and change events.
func (d *Doc) TextSelectOption(sel *dom.Node, i int) bool {
	ds := d.textNode(sel)
	if ds == nil || !sel.IsHTMLElement("select") || sel.IsDisabled() {
		return false
	}
	opts := sel.Options()
	if i < 0 || i >= len(opts) || opts[i].IsDisabled() {
		return false
	}
	if ds.doc.Focused() != sel {
		ds.focus(sel, true)
	}
	ds.notifyActivation()
	if sel.IsMultipleSelect() {
		opts[i].SetSelected(!opts[i].Selected())
		ds.dispatch(sel, dom.NewEvent("input", true, false))
		ds.dispatch(sel, dom.NewEvent("change", true, false))
	} else {
		ds.setSelectIndex(sel, i)
	}
	ds.p.dirty = true
	return true
}

// TextScrollTo scrolls the viewport to document offset y (CSS px): the
// text-mode embedder scrolls its own copy of the grid and tells the page,
// so that fixed and sticky boxes, scroll events and lazy content follow.
func (d *Doc) TextScrollTo(y float64) {
	if ds := d.ds; ds != nil && !ds.unloaded {
		x := ds.scrollX
		ds.scrollTo(x, y)
	}
}

// TextLoading reports whether the page is still loading (for a progress
// indicator) and how long since the current document started.
func (d *Doc) TextLoading() (loading bool, since time.Duration) {
	ds := d.ds
	if ds == nil {
		return false, 0
	}
	return !ds.loadFired, time.Since(ds.start)
}
