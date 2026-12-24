package engine

import "browser/textgrid"

// Text mode hooks for the interactive text browser (package tui): grids
// wider than the viewport (horizontal scrolling), inline image pixels,
// and turning image loading on or off without a new page.

// TextGridWith renders the document as a character grid like TextGrid,
// with the embedder's options (Wide, ImagePixels, ImageCellW/H, Cache).
// Images follows the page (TextImages / TextSetImages): the layout
// depends on it.
func (d *Doc) TextGridWith(o textgrid.Options) *textgrid.Grid {
	ds := d.ds
	if ds == nil || ds.doc == nil || ds.res == nil || !ds.textMode {
		return &textgrid.Grid{Focus: -1}
	}
	o.Images = !ds.noImages
	tree := ds.textTallCheck(ds.layoutTree()) // textgrid_fixed.go
	return textgrid.Render(tree, ds.doc, ds.res, o)
}

// TextSetImages turns image loading of a text-mode page on or off for the
// documents it loads from now on (the current one keeps its mode: reload
// it to apply). It runs on the page's loop (inside Page.Do).
func (d *Doc) TextSetImages(on bool) {
	if ds := d.ds; ds != nil && ds.p != nil && ds.p.cfg.TextMode {
		ds.p.cfg.TextImages = on
	}
}
