package layout

import "browser/css"

// Light and dark native appearance (CSS Color Adjustment: an element whose
// used color-scheme is dark gets dark form controls, scrollbars and, at
// the root, a dark canvas). The colours are Chromium's (sampled from
// Chromium 150 on Linux, light and dark).

// usedDark reports whether style cs's used color-scheme is dark: its
// color-scheme property against the user's prefers-color-scheme.
func (t *Tree) usedDark(cs *css.ComputedStyle) bool {
	if cs == nil || len(cs.ColorScheme.Schemes) == 0 {
		return false // normal: light
	}
	prefersDark := false
	if t.r != nil && t.r.Engine != nil {
		prefersDark = t.r.Engine.Media().PrefersDark
	}
	return cs.ColorScheme.UsedDark(prefersDark)
}

// ctlColors are the native form control colours of one scheme.
type ctlColors struct {
	border      css.Color // checkbox/radio/field border
	accent      css.Color // checked fill, range/progress value (accent-color: auto)
	fill        css.Color // unchecked checkbox/radio background
	mark        css.Color // check mark / radio gap on the accent
	face        css.Color // button face (file input button)
	track       css.Color // range/progress/meter track
	trackBorder css.Color // range and progress track border
	meterBorder css.Color
	meterGood   css.Color // meter optimum value
	meterWarn   css.Color // meter suboptimal value
	meterBad    css.Color // meter even-less-good value
}

var (
	ctlLight = ctlColors{
		border:      css.Color{R: 0x76, G: 0x76, B: 0x76, A: 255},
		accent:      css.Color{R: 0x00, G: 0x75, B: 0xff, A: 255},
		fill:        css.Color{R: 0xff, G: 0xff, B: 0xff, A: 255},
		mark:        css.Color{R: 0xff, G: 0xff, B: 0xff, A: 255},
		face:        css.Color{R: 0xef, G: 0xef, B: 0xef, A: 255},
		track:       css.Color{R: 0xef, G: 0xef, B: 0xef, A: 255},
		trackBorder: css.Color{R: 0xb2, G: 0xb2, B: 0xb2, A: 255},
		meterBorder: css.Color{R: 0xcb, G: 0xcb, B: 0xcb, A: 255},
		meterGood:   css.Color{R: 0x10, G: 0x7c, B: 0x10, A: 255},
		meterWarn:   css.Color{R: 0xf7, G: 0xa0, B: 0x00, A: 255},
		meterBad:    css.Color{R: 0xd1, G: 0x34, B: 0x38, A: 255},
	}
	ctlDark = ctlColors{
		border:      css.Color{R: 0x85, G: 0x85, B: 0x85, A: 255},
		accent:      css.Color{R: 0x99, G: 0xc8, B: 0xff, A: 255},
		fill:        css.Color{R: 0x3b, G: 0x3b, B: 0x3b, A: 255},
		mark:        css.Color{R: 0x3b, G: 0x3b, B: 0x3b, A: 255},
		face:        css.Color{R: 0x6b, G: 0x6b, B: 0x6b, A: 255},
		track:       css.Color{R: 0x3b, G: 0x3b, B: 0x3b, A: 255},
		trackBorder: css.Color{R: 0x85, G: 0x85, B: 0x85, A: 255},
		meterBorder: css.Color{R: 0x85, G: 0x85, B: 0x85, A: 255},
		meterGood:   css.Color{R: 0x74, G: 0xb3, B: 0x74, A: 255},
		meterWarn:   css.Color{R: 0xe6, G: 0xc2, B: 0x5c, A: 255},
		meterBad:    css.Color{R: 0xe5, G: 0x73, B: 0x73, A: 255},
	}
)

// ctl returns the control colours for an element with style cs.
func (t *Tree) ctl(cs *css.ComputedStyle) *ctlColors {
	if t.usedDark(cs) {
		return &ctlDark
	}
	return &ctlLight
}

// accent returns the accent colour of cs (accent-color, or the scheme's
// default).
func (c *ctlColors) accentOf(cs *css.ComputedStyle) css.Color {
	if !cs.AccentColor.Auto {
		return cs.AccentColor.Color
	}
	return c.accent
}

// sbColors are the scrollbar colours of one scheme (Chromium's Fluent
// scrollbars: a rounded thumb inset in the track, triangle arrows).
type sbColors struct {
	track, thumb, arrow, corner css.Color
	// overlay scrollbars (no space reserved)
	overlayThumb, overlayTrack css.Color
}

var (
	sbLight = sbColors{
		track:        css.Color{R: 0xfc, G: 0xfc, B: 0xfc, A: 255},
		thumb:        css.Color{R: 0x8b, G: 0x8b, B: 0x8b, A: 255},
		arrow:        css.Color{R: 0x8b, G: 0x8b, B: 0x8b, A: 255},
		corner:       css.Color{R: 0xfc, G: 0xfc, B: 0xfc, A: 255},
		overlayThumb: css.Color{A: 110},
		overlayTrack: css.Color{A: 18},
	}
	sbDark = sbColors{
		track:        css.Color{R: 0x2c, G: 0x2c, B: 0x2c, A: 255},
		thumb:        css.Color{R: 0x9f, G: 0x9f, B: 0x9f, A: 255},
		arrow:        css.Color{R: 0x9f, G: 0x9f, B: 0x9f, A: 255},
		corner:       css.Color{R: 0x2c, G: 0x2c, B: 0x2c, A: 255},
		overlayThumb: css.Color{R: 255, G: 255, B: 255, A: 120},
		overlayTrack: css.Color{R: 255, G: 255, B: 255, A: 22},
	}
)

func (t *Tree) sb(cs *css.ComputedStyle) *sbColors {
	if t.usedDark(cs) {
		return &sbDark
	}
	return &sbLight
}

// darkCanvas is the canvas colour under a root whose used color-scheme
// is dark (Canvas in dark mode).
var darkCanvas = css.Color{R: 0x12, G: 0x12, B: 0x12, A: 255}
