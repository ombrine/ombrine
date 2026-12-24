package ui

import (
	"browser/internal/geom"

	"browser/internal/i18n"
)

// Clipboard read prompt (engine/clipboard_perm.go): a page asks to read
// the clipboard (navigator.clipboard.readText). The camera/microphone
// bubble (permission.go) shows it with one text row and two buttons,
// Block and Allow; the engine remembers either answer for the origin.

// paintClipboardReadRow draws the bubble's row of a clipboard-read
// request: a clipboard glyph and what allowing means.
func paintClipboardReadRow(p *painter, bb *permBubble, x float64) {
	rr := geom.RectXYWH(bb.rect.Min.X+16, bb.rowsTop(), bb.rect.W()-32, permRowH-4)
	cy := rr.Min.Y + rr.H()/2
	// a clipboard: board with a clip on top
	p.strokeRound(geom.RectXYWH(x+3, cy-6, 10, 13), 1.5, 1.3, colIcon)
	p.round(geom.RectXYWH(x+5.5, cy-8, 5, 3), 1, colIcon)
	p.text(i18n.T("permission_clipboard.read_row", "See text copied to the clipboard"), x+24, p.baseline(rr.Min.Y, rr.H()), rr.W()-28, colText)
}

// paintNotificationsRow draws the bubble's row of a notifications
// request (engine/notifications.go: Notification.requestPermission): a
// bell glyph and what allowing means. Block and Allow are remembered.
func paintNotificationsRow(p *painter, bb *permBubble, x float64) {
	rr := geom.RectXYWH(bb.rect.Min.X+16, bb.rowsTop(), bb.rect.W()-32, permRowH-4)
	cy := rr.Min.Y + rr.H()/2
	// a bell: dome, rim and clapper
	p.round(geom.RectXYWH(x+3.5, cy-6, 9, 10), 4, colIcon)
	p.rect(geom.RectXYWH(x+1.5, cy+3, 13, 1.6), colIcon)
	p.round(geom.RectXYWH(x+6.5, cy+5, 3, 3), 1.5, colIcon)
	p.text(i18n.T("permission_clipboard.notifications_row", "Show notifications"), x+24, p.baseline(rr.Min.Y, rr.H()), rr.W()-28, colText)
}
