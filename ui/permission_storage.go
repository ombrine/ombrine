package ui

import (
	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
)

// Storage Access prompt (engine/storageaccess.go): an embedded site asks
// for its unpartitioned cookies (document.requestStorageAccess). The
// camera/microphone bubble (permission.go) shows it with the embedded
// origin on its second line, one text row and two buttons, Block and
// Allow; the engine remembers either answer for 30 days.

// paintStorageAccessRow draws the bubble's row of a Storage Access
// request: a cookie glyph and what allowing means.
func paintStorageAccessRow(p *painter, bb *permBubble, x float64) {
	rr := geom.RectXYWH(bb.rect.Min.X+16, bb.rowsTop(), bb.rect.W()-32, permRowH-4)
	cy := rr.Min.Y + rr.H()/2
	paintCookieGlyph(p, x+8, cy)
	p.text(i18n.T("permission_storage.row", "Use its cookies on this site (e.g. to sign you in)"), x+24, p.baseline(rr.Min.Y, rr.H()), rr.W()-28, colText)
}

// paintCookieGlyph draws a 12px cookie (a disc with three chips).
func paintCookieGlyph(p *painter, cx, cy float64) {
	p.round(geom.RectXYWH(cx-6, cy-6, 12, 12), 6, colIcon)
	for _, d := range [][2]float64{{-2.5, -1.5}, {2, -2.5}, {0.5, 2.5}} {
		p.round(geom.RectXYWH(cx+d[0]-1.1, cy+d[1]-1.1, 2.2, 2.2), 1.1, colPopup)
	}
}

// permOnceLabel is the label of the bubble's allow button.
func permOnceLabel(r engine.PermissionRequest) string {
	if r.StorageAccess || r.ClipboardRead || r.Notifications {
		return i18n.T("common.allow", "Allow")
	}
	return i18n.T("permission_storage.allow_once", "Allow this time")
}
