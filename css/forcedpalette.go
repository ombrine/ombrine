package css

// ForcedPalette is the system color palette of forced colors mode (CSS
// Color Adjust 1): the colors of a high-contrast theme that replace
// author colors (style.Resolver.ForcedColors).
type ForcedPalette struct {
	Canvas, CanvasText                   Color
	LinkText, VisitedText, ActiveText    Color
	ButtonFace, ButtonText, ButtonBorder Color
	Field, FieldText                     Color
	Highlight, HighlightText             Color
	SelectedItem, SelectedItemText       Color
	Mark, MarkText                       Color
	GrayText                             Color
	AccentColor, AccentColorText         Color
}

// DefaultForcedPalette is used when the platform gives no palette: a
// dark high-contrast theme (Windows 11 "Night sky").
var DefaultForcedPalette = ForcedPalette{
	Canvas:           RGB(0, 0, 0),
	CanvasText:       RGB(255, 255, 255),
	LinkText:         RGB(0x80, 0x80, 0xff),
	VisitedText:      RGB(0xd0, 0xad, 0xf0),
	ActiveText:       RGB(0x80, 0x80, 0xff),
	ButtonFace:       RGB(0, 0, 0),
	ButtonText:       RGB(0xff, 0xee, 0x32),
	ButtonBorder:     RGB(0xff, 0xee, 0x32),
	Field:            RGB(0, 0, 0),
	FieldText:        RGB(255, 255, 255),
	Highlight:        RGB(0xd6, 0xb4, 0xfd),
	HighlightText:    RGB(0x2b, 0x2b, 0x2b),
	SelectedItem:     RGB(0xd6, 0xb4, 0xfd),
	SelectedItemText: RGB(0x2b, 0x2b, 0x2b),
	Mark:             RGB(0xff, 0xee, 0x32),
	MarkText:         RGB(0, 0, 0),
	GrayText:         RGB(0xa6, 0xa6, 0xa6),
	AccentColor:      RGB(0xd6, 0xb4, 0xfd),
	AccentColorText:  RGB(0x2b, 0x2b, 0x2b),
}

// SystemColor returns the palette's value of a system color keyword
// (lowercase, including the deprecated aliases of CSS Color 4), ok false
// if name is not a system color.
func (p *ForcedPalette) SystemColor(name string) (Color, bool) {
	switch name {
	case "canvas", "window", "background", "appworkspace", "infobackground", "menu", "scrollbar",
		"activecaption", "inactivecaption":
		return p.Canvas, true
	case "canvastext", "windowtext", "captiontext", "infotext", "menutext":
		return p.CanvasText, true
	case "linktext":
		return p.LinkText, true
	case "visitedtext":
		return p.VisitedText, true
	case "activetext":
		return p.ActiveText, true
	case "buttonface", "buttonhighlight", "buttonshadow", "threedface":
		return p.ButtonFace, true
	case "buttontext":
		return p.ButtonText, true
	case "buttonborder", "activeborder", "inactiveborder", "threeddarkshadow", "threedhighlight",
		"threedlightshadow", "threedshadow", "windowframe":
		return p.ButtonBorder, true
	case "field":
		return p.Field, true
	case "fieldtext":
		return p.FieldText, true
	case "highlight":
		return p.Highlight, true
	case "highlighttext":
		return p.HighlightText, true
	case "selecteditem":
		return p.SelectedItem, true
	case "selecteditemtext":
		return p.SelectedItemText, true
	case "mark":
		return p.Mark, true
	case "marktext":
		return p.MarkText, true
	case "graytext", "inactivecaptiontext":
		return p.GrayText, true
	case "accentcolor":
		return p.AccentColor, true
	case "accentcolortext":
		return p.AccentColorText, true
	}
	return Color{}, false
}
