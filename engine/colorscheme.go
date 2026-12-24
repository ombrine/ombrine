package engine

import "browser/css"

// SetPrefersDark sets the user's color-scheme preference that the
// prefers-color-scheme media query reports (the browser's effective
// light/dark theme: the system setting or the user's choice) for the page
// and all its frames, and for documents loaded later. Style sheets are
// re-evaluated live; matchMedia() lists fire their change events at the
// next rendering update. Pages that opt into dark with color-scheme then
// also get dark UA defaults (canvas, form controls, scrollbars, system
// colours). Independent of SetForcedDark, which also reports dark.
// Goroutine-safe.
func (p *Page) SetPrefersDark(dark bool) {
	p.post("rendering", func() {
		if p.prefersDark == dark {
			return
		}
		p.prefersDark = dark
		for _, ds := range p.allDocs() {
			if ds.res == nil || ds.unloaded {
				continue
			}
			ds.res.SetMedia(ds.mediaEnv()) // also drops every cached style
			ds.resGen++                    // relayout and full repaint (drops cached tiles)
		}
		p.invalidate()
	})
}

// prefersDarkScheme is what prefers-color-scheme reports: the user's
// preference, or dark while forced dark mode is on (so pages with their
// own dark theme use it, and are then not remapped, see style/dark.go).
func (p *Page) prefersDarkScheme() bool { return p.prefersDark || p.dark }

// MediaEnv returns the document's media environment (webapi.MediaEnvHost:
// matchMedia sees the same user preferences as style sheets).
func (h *host) MediaEnv() css.MediaEnv {
	h.ds.syncViewportMeta() // viewport.go
	return h.ds.mediaEnv()
}

// PrefersDark reports whether the page's documents match
// (prefers-color-scheme: dark) (page goroutine, inside Do).
func (d *Doc) PrefersDark() bool {
	if d.ds == nil {
		return false
	}
	return d.ds.p.prefersDarkScheme()
}
