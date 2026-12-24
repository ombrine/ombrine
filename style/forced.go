package style

import (
	"browser/css"
	"browser/dom"
)

// Forced colors mode (CSS Color Adjust 1, §3): the user's high-contrast
// palette replaces author colors.
//
// When Resolver.ForcedColors is set, every computed style of an element
// whose forced-color-adjust is auto passes through forceColors after the
// cascade and the Override hook (animations), like the forced dark pass
// (which it replaces). The effect is that of reverting the author origin
// for the forced properties, with the UA sheet's system colors taken from
// the palette (Resolver.ForcedPalette, default css.DefaultForcedPalette):
//
//   - color: LinkText / VisitedText for links, ButtonText for buttons,
//     FieldText for text fields and selects, MarkText for <mark>, GrayText
//     for disabled controls, CanvasText for the root; any other element
//     inherits its parent's (already forced) color. -webkit-text-fill/
//     stroke, text-decoration, outline, column-rule, SVG fill/stroke (when
//     a color), stop/flood/lighting colors follow it; borders too, except
//     ButtonBorder for buttons and fields. caret-color and accent-color
//     become auto.
//   - background-color: transparent stays transparent; any other color
//     becomes ButtonFace / Field / Mark / Canvas with the author's alpha
//     kept (the spec's alpha preservation, as Chromium does).
//   - background-image: gradients are dropped, url() images kept.
//   - box-shadow and text-shadow: none.
//   - the canvas: when neither the root nor the body paints a background,
//     the root gets Canvas so the page background follows the palette.
//
// forced-color-adjust: none and preserve-parent-color opt an element out
// (it still inherits forced values from its parent). System color
// keywords in author styles are resolved by the css engine with its
// light/dark tables, not the palette (a gap for opted-out content).
//
// ::selection gets Highlight / HighlightText.

// forceKind is the UA semantics of an element for forced colors.
type forceKind uint8

const (
	forcePlain forceKind = iota
	forceLink
	forceVisited
	forceButton
	forceField
	forceMark
	forceDisabled
)

func forceKindOf(e *dom.Node) forceKind {
	if e == nil || e.Type != dom.ElementNode {
		return forcePlain
	}
	if e.IsHTML() {
		switch e.LocalName {
		case "a", "area":
			if e.HasAttribute("href") {
				if e.HasState(dom.StateVisited) {
					return forceVisited
				}
				return forceLink
			}
		case "button":
			if e.IsDisabled() {
				return forceDisabled
			}
			return forceButton
		case "select", "textarea":
			if e.IsDisabled() {
				return forceDisabled
			}
			return forceField
		case "input":
			if e.IsDisabled() {
				return forceDisabled
			}
			switch e.InputType() {
			case "button", "submit", "reset", "image", "file", "color":
				return forceButton
			case "checkbox", "radio", "range", "hidden":
				return forcePlain
			}
			return forceField
		case "mark":
			return forceMark
		}
		return forcePlain
	}
	if e.IsSVG() && e.LocalName == "a" {
		return forceLink
	}
	return forcePlain
}

// forcedPalette returns the palette in effect.
func (r *Resolver) forcedPalette() *css.ForcedPalette {
	if r.ForcedPalette != nil {
		return r.ForcedPalette
	}
	return &css.DefaultForcedPalette
}

func forcedOpaque(c css.Color) css.Color {
	c.A = 255
	c.Current = false
	return c
}

func withAlpha(c css.Color, a uint8) css.Color {
	c = forcedOpaque(c)
	c.A = a
	return c
}

// forcedImages drops the gradients of a background-image list (url() and
// image-set() layers stay); bg itself is never modified.
func forcedImages(bg []css.Image) []css.Image {
	var out []css.Image
	for i, im := range bg {
		switch im.(type) {
		case *css.LinearGradient, *css.RadialGradient, *css.ConicGradient:
			if out == nil {
				out = append([]css.Image(nil), bg...)
			}
			out[i] = nil
		}
	}
	if out == nil {
		return bg
	}
	return out
}

// forceColors returns a forced copy of cs (cs itself is never modified).
// parent is the element's parent style (nil at the root); pseudo is the
// pseudo-element (PseudoNone for elements).
func forceColors(cs, parent *css.ComputedStyle, kind forceKind, root bool, pal *css.ForcedPalette, pseudo css.PseudoElement) *css.ComputedStyle {
	d := cs.Clone()
	var fg css.Color
	switch {
	case pseudo == css.PseudoSelection:
		fg = pal.HighlightText
	case kind == forceLink:
		fg = pal.LinkText
	case kind == forceVisited:
		fg = pal.VisitedText
	case kind == forceButton:
		fg = pal.ButtonText
	case kind == forceField:
		fg = pal.FieldText
	case kind == forceMark:
		fg = pal.MarkText
	case kind == forceDisabled:
		fg = pal.GrayText
	case root || parent == nil:
		fg = pal.CanvasText
	default:
		fg = forcedOpaque(parent.Color)
		if parent.Color.A == 0 {
			fg = pal.CanvasText
		}
	}
	fg = forcedOpaque(fg)
	d.Color = fg
	d.WebkitTextFillColor = fg
	d.WebkitTextStrokeColor = fg
	d.TextDecorationColor = fg
	d.TextEmphasisColor = fg
	d.OutlineColor = fg
	d.ColumnRuleColor = fg
	d.CaretColor = css.AutoColor{Auto: true}
	d.AccentColor = css.AutoColor{Auto: true}
	border := fg
	if kind == forceButton || kind == forceField {
		border = forcedOpaque(pal.ButtonBorder)
	}
	d.BorderTopColor, d.BorderRightColor, d.BorderBottomColor, d.BorderLeftColor = border, border, border, border
	if cs.Fill.Kind == css.PaintColor || cs.Fill.HasFallback {
		d.Fill.Color = withAlpha(fg, cs.Fill.Color.A)
	}
	if cs.Stroke.Kind == css.PaintColor || cs.Stroke.HasFallback {
		d.Stroke.Color = withAlpha(fg, cs.Stroke.Color.A)
	}
	d.StopColor = withAlpha(fg, cs.StopColor.A)
	d.FloodColor = withAlpha(fg, cs.FloodColor.A)
	d.LightingColor = withAlpha(fg, cs.LightingColor.A)

	if a := cs.BackgroundColor.A; a != 0 {
		var bg css.Color
		switch {
		case pseudo == css.PseudoSelection:
			bg = pal.Highlight
		case kind == forceButton:
			bg = pal.ButtonFace
		case kind == forceField:
			bg = pal.Field
		case kind == forceMark:
			bg = pal.Mark
		default:
			bg = pal.Canvas
		}
		d.BackgroundColor = withAlpha(bg, a)
	} else if pseudo == css.PseudoSelection {
		d.BackgroundColor = forcedOpaque(pal.Highlight)
	}
	d.BackgroundImage = forcedImages(cs.BackgroundImage)
	d.BoxShadow = nil
	d.TextShadow = nil
	return d
}

// applyForced is the forced colors post-pass for element e.
func (r *Resolver) applyForced(e *dom.Node, cs, parent *css.ComputedStyle) *css.ComputedStyle {
	if cs == nil || cs.ForcedColorAdjust != css.ForcedColorAdjustAuto {
		return cs
	}
	pal := r.forcedPalette()
	isRoot := r.Doc != nil && e == r.Doc.DocumentElement()
	d := forceColors(cs, parent, forceKindOf(e), isRoot, pal, css.PseudoNone)
	if isRoot {
		r.forcedRoot = nil
		if d.BackgroundColor.A == 0 && !hasBgImage(d) {
			// the canvas would keep the UA white: paint it with Canvas
			// unless the body has a background of its own
			d.BackgroundColor = forcedOpaque(pal.Canvas)
			r.forcedRoot = d
		}
		return d
	}
	if root := r.forcedRoot; root != nil && e.IsHTMLElement("body") && e.Parent == r.Doc.DocumentElement() {
		if d.BackgroundColor.A != 0 || hasBgImage(d) {
			root.BackgroundColor = css.Color{}
		}
		r.forcedRoot = nil
	}
	return d
}

// postPass reports whether a post-cascade color pass (forced dark or
// forced colors) is on: styles then depend on more than the cascade, and
// incremental shortcuts that reuse inherited values are off.
func (r *Resolver) postPass() bool { return r.ForcedDark || r.ForcedColors }

// ForcedColorsPass applies the forced colors pass to a style computed
// outside the resolver (the SVG renderer's own cascade); cs is returned
// unchanged when forced colors mode is off.
func (r *Resolver) ForcedColorsPass(n *dom.Node, cs, parent *css.ComputedStyle) *css.ComputedStyle {
	if r == nil || !r.ForcedColors || cs == nil || cs.ForcedColorAdjust != css.ForcedColorAdjustAuto {
		return cs
	}
	return forceColors(cs, parent, forceKindOf(n), false, r.forcedPalette(), css.PseudoNone)
}
