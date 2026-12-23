package css

import "strings"

// serializeMask serializes the mask shorthand from its longhands'
// (specified or computed) values, per layer in the canonical order
// <image> <position> [/ <size>] <repeat> <origin> <clip> <composite>
// <mode>, omitting initial values (CSS Masking §7.1, as Chromium does);
// "" when the layer lists differ in length.
func serializeMask(v map[string]string) string {
	names := []string{"mask-image", "mask-position-x", "mask-position-y", "mask-size", "mask-repeat",
		"mask-origin", "mask-clip", "mask-composite", "mask-mode"}
	lists := make([][]string, len(names))
	for i, name := range names {
		lists[i] = splitTop(v[name])
		if len(lists[i]) != len(lists[0]) {
			return ""
		}
	}
	layers := make([]string, len(lists[0]))
	for k := range layers {
		img, px, py, size, rep := lists[0][k], lists[1][k], lists[2][k], lists[3][k], lists[4][k]
		org, clip, comp, mode := lists[5][k], lists[6][k], lists[7][k], lists[8][k]
		var parts []string
		if img != "none" {
			parts = append(parts, img)
		}
		if px != "0%" || py != "0%" || (size != "auto" && size != "auto auto") {
			parts = append(parts, px+" "+py)
			if size != "auto" && size != "auto auto" {
				parts = append(parts, "/ "+size)
			}
		}
		if rep != "repeat" && rep != "repeat repeat" {
			parts = append(parts, rep)
		}
		switch {
		case org == "border-box" && clip == "border-box":
		case org == "border-box" && clip == "no-clip":
			parts = append(parts, clip)
		case org == clip:
			parts = append(parts, org)
		default:
			parts = append(parts, org, clip)
		}
		if comp != "add" {
			parts = append(parts, comp)
		}
		if mode != "match-source" {
			parts = append(parts, mode)
		}
		if len(parts) == 0 {
			parts = []string{"none"}
		}
		layers[k] = strings.Join(parts, " ")
	}
	return strings.Join(layers, ", ")
}
