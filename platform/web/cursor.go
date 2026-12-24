package web

import "browser/platform/internal/ptypes"

// cssCursor is the CSS cursor keyword for c: every Cursor is named after
// its keyword, so the page shows the browser's own cursor for it.
func cssCursor(c ptypes.Cursor) string {
	if c < 0 || int(c) >= ptypes.NumCursors {
		return "default"
	}
	return c.String()
}
