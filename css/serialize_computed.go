package css

import "strings"

// serializeComputedShorthand serializes shorthand name from computed
// (resolved) longhand values the way Chromium's getComputedStyle does.
// Unlike specified-value serialization, most shorthands list every
// component. cs, when non-nil, supplies information lost in the strings
// (whether a color is currentcolor). Shorthands without computed-specific
// rules fall back to serializeShorthand.
func serializeComputedShorthand(name string, v map[string]string, cs *ComputedStyle) string {
	d := propByName[name]
	if d == nil {
		return ""
	}
	for _, id := range d.longhands {
		s := v[propTable[id].name]
		if s == "" || isWideKeyword(s) {
			return serializeShorthand(name, v)
		}
	}
	all := func(names ...string) string {
		parts := make([]string, len(names))
		for i, n := range names {
			parts[i] = v[n]
		}
		return strings.Join(parts, " ")
	}
	switch name {
	case "border-top", "border-right", "border-bottom", "border-left",
		"border-block-start", "border-block-end", "border-inline-start", "border-inline-end":
		ln := d.longhands
		return all(propTable[ln[0]].name, propTable[ln[1]].name, propTable[ln[2]].name)
	case "border", "border-block", "border-inline":
		ss := []string{"top", "right", "bottom", "left"}
		if name == "border-block" {
			ss = []string{"block-start", "block-end"}
		} else if name == "border-inline" {
			ss = []string{"inline-start", "inline-end"}
		}
		side := ""
		for i, s := range ss {
			x := all("border-"+s+"-width", "border-"+s+"-style", "border-"+s+"-color")
			if i == 0 {
				side = x
			} else if x != side {
				return ""
			}
		}
		if name == "border" {
			for _, n := range []string{"border-image-source", "border-image-slice", "border-image-width", "border-image-outset", "border-image-repeat"} {
				if v[n] != propByName[n].initial && !isInitialEquivalent(n, v[n]) {
					return ""
				}
			}
		}
		return side
	case "outline":
		return all("outline-color", "outline-style", "outline-width")
	case "column-rule":
		// Chromium omits only the components equal to the initial value
		// as written (medium/currentcolor never match a computed value).
		if v["column-rule-style"] == "none" {
			return all("column-rule-width", "column-rule-color")
		}
		return all("column-rule-width", "column-rule-style", "column-rule-color")
	case "list-style":
		return all("list-style-position", "list-style-image", "list-style-type")
	case "flex-flow":
		return all("flex-direction", "flex-wrap")
	case "-webkit-text-stroke":
		return all("-webkit-text-stroke-width", "-webkit-text-stroke-color")
	case "text-decoration":
		parts := []string{v["text-decoration-line"]}
		if t := v["text-decoration-thickness"]; t != "auto" {
			parts = append(parts, t)
		}
		if s := v["text-decoration-style"]; s != "solid" {
			parts = append(parts, s)
		}
		if c := v["text-decoration-color"]; c != "currentcolor" && (cs == nil || !cs.TextDecorationColor.Current) {
			parts = append(parts, c)
		}
		if len(parts) > 1 && parts[0] == "none" {
			parts = parts[1:]
		}
		return strings.Join(parts, " ")
	case "background":
		return serializeComputedBackground(v)
	case "grid":
		parts := []string{}
		for _, n := range []string{"grid-template-rows", "grid-template-columns", "grid-template-areas",
			"grid-auto-flow", "grid-auto-rows", "grid-auto-columns"} {
			parts = append(parts, v[n])
		}
		return strings.Join(parts, " / ")
	case "transition":
		return serializeComputedLists(v, []string{"transition-property", "transition-duration",
			"transition-timing-function", "transition-delay", "transition-behavior"}, "transition-property", "all")
	case "animation":
		return serializeComputedLists(v, []string{"animation-duration", "animation-timing-function",
			"animation-delay", "animation-iteration-count", "animation-direction", "animation-fill-mode",
			"animation-play-state", "animation-name"}, "animation-name", "none")
	}
	return serializeShorthand(name, v)
}

// serializeComputedLists serializes a coordinated list shorthand
// (transition, animation): components equal to their initial value are
// omitted, except that the duration is kept when a delay follows it;
// keyName is the component printed (as dflt) when nothing else remains;
// its list length is the number of items (other lists repeat).
func serializeComputedLists(v map[string]string, names []string, keyName, dflt string) string {
	lists := make([][]string, len(names))
	n := 0
	for i, name := range names {
		lists[i] = splitTop(v[name])
		if name == keyName {
			n = len(lists[i])
		}
	}
	if n > 1000 {
		return ""
	}
	items := make([]string, 0, n)
	for k := 0; k < n; k++ {
		at := func(i int) string { return lists[i][k%len(lists[i])] }
		val := func(name string) string {
			for i, nm := range names {
				if nm == name {
					return at(i)
				}
			}
			return ""
		}
		var parts []string
		for i, name := range names {
			s := at(i)
			switch name {
			case "transition-duration", "animation-duration":
				delay := "transition-delay"
				if name == "animation-duration" {
					delay = "animation-delay"
				}
				if s == "0s" && val(delay) == "0s" {
					continue
				}
			case "transition-behavior":
				if s == "normal" {
					continue
				}
			case keyName:
				if s == dflt {
					continue
				}
			default:
				if s == propByName[name].initial {
					continue
				}
			}
			parts = append(parts, s)
		}
		if len(parts) == 0 {
			parts = []string{dflt}
		}
		items = append(items, strings.Join(parts, " "))
	}
	return strings.Join(items, ", ")
}

// serializeComputedBackground lists every component of every layer; the
// color goes first in the final layer.
func serializeComputedBackground(v map[string]string) string {
	names := []string{"background-image", "background-repeat", "background-attachment",
		"background-position-x", "background-position-y", "background-size", "background-origin", "background-clip"}
	lists := make([][]string, len(names))
	n := -1
	for i, name := range names {
		lists[i] = splitTop(v[name])
		if n < 0 {
			n = len(lists[i])
		} else if len(lists[i]) != n {
			return ""
		}
	}
	layers := make([]string, n)
	for k := 0; k < n; k++ {
		var b strings.Builder
		if k == n-1 {
			b.WriteString(v["background-color"])
			b.WriteByte(' ')
		}
		b.WriteString(lists[0][k] + " " + lists[1][k] + " " + lists[2][k] + " " + lists[3][k] + " " + lists[4][k] +
			" / " + lists[5][k] + " " + lists[6][k] + " " + lists[7][k])
		layers[k] = b.String()
	}
	return strings.Join(layers, ", ")
}

// ResolvedTransform serializes the transform property as getComputedStyle
// reports it for a box whose transform reference box is w×h CSS px:
// matrix() (or matrix3d() for non-affine transforms) with percentages
// resolved, "none" without a transform.
func (cs *ComputedStyle) ResolvedTransform(w, h float64) string {
	if len(cs.Transform) == 0 {
		return "none"
	}
	return cs.Transform.Matrix4(w, h).cssString()
}
