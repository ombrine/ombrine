package xcursor

// cssNames maps CSS cursor keywords to the file names cursor themes use
// for them, most specific first: the CSS name (freedesktop cursor spec
// and current themes), then the legacy X core-font names and common
// aliases (as Chromium and GTK try them).
var cssNames = map[string][]string{
	"default":       {"default", "left_ptr", "top_left_arrow", "left_arrow", "arrow"},
	"pointer":       {"pointer", "hand2", "pointing_hand", "hand", "hand1"},
	"text":          {"text", "xterm", "ibeam"},
	"vertical-text": {"vertical-text", "text", "xterm"},
	"wait":          {"wait", "watch"},
	"progress":      {"progress", "left_ptr_watch", "half-busy", "wait", "watch"},
	"crosshair":     {"crosshair", "cross", "tcross"},
	"cell":          {"cell", "plus", "crosshair"},
	"move":          {"move", "fleur", "size_all"},
	"all-scroll":    {"all-scroll", "fleur", "move"},
	"not-allowed":   {"not-allowed", "crossed_circle", "forbidden", "circle"},
	"no-drop":       {"no-drop", "dnd-no-drop", "not-allowed", "crossed_circle"},
	"grab":          {"grab", "openhand", "hand1"},
	"grabbing":      {"grabbing", "closedhand", "dnd-none", "grab", "openhand"},
	"help":          {"help", "question_arrow", "whats_this", "left_ptr_help"},
	"context-menu":  {"context-menu", "default", "left_ptr"},
	"copy":          {"copy", "dnd-copy"},
	"alias":         {"alias", "link", "dnd-link"},
	"zoom-in":       {"zoom-in"},
	"zoom-out":      {"zoom-out"},
	"col-resize":    {"col-resize", "split_h", "sb_h_double_arrow", "ew-resize"},
	"row-resize":    {"row-resize", "split_v", "sb_v_double_arrow", "ns-resize"},
	"ew-resize":     {"ew-resize", "sb_h_double_arrow", "h_double_arrow", "size_hor"},
	"ns-resize":     {"ns-resize", "sb_v_double_arrow", "v_double_arrow", "size_ver"},
	"nesw-resize":   {"nesw-resize", "fd_double_arrow", "size_bdiag"},
	"nwse-resize":   {"nwse-resize", "bd_double_arrow", "size_fdiag"},
	"n-resize":      {"n-resize", "top_side", "ns-resize", "sb_v_double_arrow"},
	"s-resize":      {"s-resize", "bottom_side", "ns-resize", "sb_v_double_arrow"},
	"e-resize":      {"e-resize", "right_side", "ew-resize", "sb_h_double_arrow"},
	"w-resize":      {"w-resize", "left_side", "ew-resize", "sb_h_double_arrow"},
	"ne-resize":     {"ne-resize", "top_right_corner", "nesw-resize", "fd_double_arrow"},
	"sw-resize":     {"sw-resize", "bottom_left_corner", "nesw-resize", "fd_double_arrow"},
	"nw-resize":     {"nw-resize", "top_left_corner", "nwse-resize", "bd_double_arrow"},
	"se-resize":     {"se-resize", "bottom_right_corner", "nwse-resize", "bd_double_arrow"},
}

// Names returns the theme file names to try for a CSS cursor keyword
// ("auto" and unknown keywords: the default arrow; "none": nil). The
// slice must not be modified.
func Names(css string) []string {
	if css == "none" {
		return nil
	}
	if n, ok := cssNames[css]; ok {
		return n
	}
	return cssNames["default"]
}

// Keywords returns the CSS cursor keywords Names knows.
func Keywords() []string {
	out := make([]string, 0, len(cssNames))
	for k := range cssNames {
		out = append(out, k)
	}
	return out
}
