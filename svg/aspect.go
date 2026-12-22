package svg

import (
	"strings"

	"browser/internal/geom"
)

// Alignment values of preserveAspectRatio.
const (
	alignNone = iota
	alignXMinYMin
	alignXMidYMin
	alignXMaxYMin
	alignXMinYMid
	alignXMidYMid
	alignXMaxYMid
	alignXMinYMax
	alignXMidYMax
	alignXMaxYMax
)

var alignNames = map[string]int{
	"none": alignNone, "xMinYMin": alignXMinYMin, "xMidYMin": alignXMidYMin, "xMaxYMin": alignXMaxYMin,
	"xMinYMid": alignXMinYMid, "xMidYMid": alignXMidYMid, "xMaxYMid": alignXMaxYMid,
	"xMinYMax": alignXMinYMax, "xMidYMax": alignXMidYMax, "xMaxYMax": alignXMaxYMax,
}

// Aspect is a parsed preserveAspectRatio value.
type Aspect struct {
	Align int  // alignNone .. alignXMaxYMax
	Slice bool // meetOrSlice == slice
}

var defaultAspect = Aspect{Align: alignXMidYMid}

// ParseAspect parses preserveAspectRatio ("[defer] <align> [meet|slice]").
// Invalid values yield the default xMidYMid meet.
func ParseAspect(s string) Aspect {
	f := strings.Fields(s)
	if len(f) > 0 && f[0] == "defer" {
		f = f[1:]
	}
	if len(f) == 0 || len(f) > 2 {
		return defaultAspect
	}
	al, ok := alignNames[f[0]]
	if !ok {
		return defaultAspect
	}
	a := Aspect{Align: al}
	if len(f) == 2 {
		switch f[1] {
		case "meet":
		case "slice":
			a.Slice = true
		default:
			return defaultAspect
		}
	}
	return a
}

// viewBox states.
const (
	vbNone     = iota // absent or invalid: ignored
	vbValid           // usable
	vbDisabled        // zero width or height: disables rendering
)

// parseViewBox parses "min-x min-y width height".
func parseViewBox(s string) (geom.Rect, int) {
	l, ok := parseNumberList(s)
	if !ok || len(l) != 4 {
		return geom.Rect{}, vbNone
	}
	if l[2] < 0 || l[3] < 0 {
		return geom.Rect{}, vbNone
	}
	if l[2] == 0 || l[3] == 0 {
		return geom.Rect{}, vbDisabled
	}
	r := geom.RectXYWH(l[0], l[1], l[2], l[3])
	if !(r.W() > 0 && r.H() > 0) {
		// a width far below the precision of x ("1e8 0 1e-9 1") rounds to
		// an empty rect: treat it like a zero width (lab fuzz finding)
		return geom.Rect{}, vbDisabled
	}
	return r, vbValid
}

// ViewBoxTransform computes the matrix mapping viewBox vb into the viewport
// vp per preserveAspectRatio a (SVG 2 §8.2 "equivalent transform").
func ViewBoxTransform(vb geom.Rect, a Aspect, vp geom.Rect) geom.Matrix {
	if vb.W() <= 0 || vb.H() <= 0 {
		return geom.Identity
	}
	sx := vp.W() / vb.W()
	sy := vp.H() / vb.H()
	if a.Align != alignNone {
		s := sx
		if a.Slice {
			if sy > s {
				s = sy
			}
		} else if sy < s {
			s = sy
		}
		sx, sy = s, s
	}
	tx := vp.Min.X - vb.Min.X*sx
	ty := vp.Min.Y - vb.Min.Y*sy
	if a.Align != alignNone {
		ex := vp.W() - vb.W()*sx // extra space
		ey := vp.H() - vb.H()*sy
		switch a.Align {
		case alignXMidYMin, alignXMidYMid, alignXMidYMax:
			tx += ex / 2
		case alignXMaxYMin, alignXMaxYMid, alignXMaxYMax:
			tx += ex
		}
		switch a.Align {
		case alignXMinYMid, alignXMidYMid, alignXMaxYMid:
			ty += ey / 2
		case alignXMinYMax, alignXMidYMax, alignXMaxYMax:
			ty += ey
		}
	}
	return geom.Matrix{A: sx, D: sy, E: tx, F: ty}
}

// fitRect places a w×h box inside vp per preserveAspectRatio and returns
// the destination rectangle (used for <image>).
func fitRect(w, h float64, a Aspect, vp geom.Rect) geom.Rect {
	m := ViewBoxTransform(geom.RectXYWH(0, 0, w, h), a, vp)
	return m.TransformRect(geom.RectXYWH(0, 0, w, h))
}
