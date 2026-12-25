package engine

import "browser/css"

// MediaPrefs are the user's accessibility preferences that pages see
// through media queries (Media Queries 5): prefers-reduced-motion,
// prefers-reduced-transparency, prefers-contrast and forced-colors. With
// ForcedColors the forced colors mode of CSS Color Adjust 1 is also
// applied (style.Resolver.ForcedColors) with Palette.
type MediaPrefs struct {
	ReducedMotion       bool
	ReducedTransparency bool
	ForcedColors        bool
	Contrast            string // "", "more", "less", "custom"
	// Palette is the forced colors palette (nil: the default high-contrast
	// palette, see style.DefaultForcedPalette).
	Palette *css.ForcedPalette
}

func (m MediaPrefs) equal(o MediaPrefs) bool {
	if m.ReducedMotion != o.ReducedMotion || m.ReducedTransparency != o.ReducedTransparency ||
		m.ForcedColors != o.ForcedColors || m.Contrast != o.Contrast {
		return false
	}
	if (m.Palette == nil) != (o.Palette == nil) {
		return false
	}
	return m.Palette == nil || *m.Palette == *o.Palette
}

func (m MediaPrefs) apply(env *css.MediaEnv) {
	env.PrefersReducedMotion = m.ReducedMotion
	env.PrefersReducedTransparency = m.ReducedTransparency
	env.ForcedColors = m.ForcedColors
	switch m.Contrast {
	case "more", "less", "custom":
		env.PrefersContrast = m.Contrast
	default:
		env.PrefersContrast = ""
	}
	if m.ForcedColors && env.PrefersContrast == "" {
		// Media Queries 5: forced colors with no explicit preference
		// match (prefers-contrast: custom)
		env.PrefersContrast = "custom"
	}
}

// SetMediaPrefs changes the accessibility media preferences of the page,
// its frames and documents loaded later: media queries are re-evaluated
// (matchMedia listeners fire) and forced colors mode is applied or
// removed. Goroutine-safe.
func (p *Page) SetMediaPrefs(m MediaPrefs) {
	p.comp.setReducedMotion(m.ReducedMotion) // (compositor smooth scrolling)
	p.post("rendering", func() {
		if p.mediaPrefs.equal(m) {
			return
		}
		prevReduced := p.mediaPrefs.ReducedMotion
		p.mediaPrefs = m
		for _, ds := range p.allDocs() {
			if ds.res == nil || ds.unloaded {
				continue
			}
			if m.ReducedMotion && !prevReduced {
				ds.finishAllSmoothScrolls()
			}
			ds.applyForcedColors()
			ds.res.SetMedia(ds.mediaEnv()) // also drops every cached style
			ds.resGen++                    // relayout and full repaint
		}
		p.invalidate()
	})
}

// MediaPrefs returns the page's media preferences (loop goroutine only;
// for tests use Page.Do).
func (d *Doc) MediaPrefs() MediaPrefs {
	if d.ds == nil {
		return MediaPrefs{}
	}
	return d.ds.p.mediaPrefs
}

// applyForcedColors configures the resolver's forced colors mode from
// the page preferences.
func (ds *docState) applyForcedColors() {
	if ds.res == nil {
		return
	}
	m := ds.p.mediaPrefs
	ds.res.ForcedColors = m.ForcedColors
	ds.res.ForcedPalette = m.Palette
}
