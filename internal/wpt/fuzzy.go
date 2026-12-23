//go:build linux

package wpt

import (
	"image"
	"strconv"
	"strings"
)

// Fuzzy is a <meta name=fuzzy> allowance: ranges for the maximum
// per-channel difference and the number of differing pixels. Ref, if set,
// limits it to one reference (absolute URL path).
type Fuzzy struct {
	Ref       string `json:"ref,omitempty"`
	MaxDiff   [2]int `json:"max_diff"`
	TotalPix  [2]int `json:"total_pixels"`
	malformed bool
}

// parseFuzzy parses "[ref:]maxDifference=a-b;totalPixels=c-d" (names
// optional, single numbers allowed), like WPT's manifest.
func parseFuzzy(content, testURL string) (Fuzzy, bool) {
	var f Fuzzy
	value := content
	if i := strings.LastIndexByte(content, ':'); i >= 0 {
		f.Ref = resolveRef(testURL, strings.TrimSpace(content[:i]))
		value = content[i+1:]
	}
	parts := strings.Split(value, ";")
	if len(parts) != 2 {
		return f, false
	}
	named := map[string][2]int{}
	var pos [][2]int
	for _, p := range parts {
		name := ""
		if k, v, ok := strings.Cut(p, "="); ok {
			name, p = strings.TrimSpace(k), v
			if name != "maxDifference" && name != "totalPixels" {
				return f, false
			}
		}
		lo, hi, ok := strings.Cut(p, "-")
		if !ok {
			hi = lo
		}
		a, err1 := strconv.Atoi(strings.TrimSpace(lo))
		b, err2 := strconv.Atoi(strings.TrimSpace(hi))
		if err1 != nil || err2 != nil {
			return f, false
		}
		if name == "" {
			pos = append(pos, [2]int{a, b})
		} else {
			named[name] = [2]int{a, b}
		}
	}
	next := func(name string) ([2]int, bool) {
		if v, ok := named[name]; ok {
			return v, true
		}
		if len(pos) == 0 {
			return [2]int{}, false
		}
		v := pos[0]
		pos = pos[1:]
		return v, true
	}
	var ok1, ok2 bool
	f.MaxDiff, ok1 = next("maxDifference")
	f.TotalPix, ok2 = next("totalPixels")
	return f, ok1 && ok2
}

// fuzzyFor picks the allowance for a reference: a ref-keyed one first,
// then an unkeyed one.
func fuzzyFor(fs []Fuzzy, ref string) (Fuzzy, bool) {
	for _, f := range fs {
		if f.Ref != "" && f.Ref == ref {
			return f, true
		}
	}
	for _, f := range fs {
		if f.Ref == "" {
			return f, true
		}
	}
	return Fuzzy{}, false
}

// imageDiff returns the maximum per-channel difference (RGB) and the
// number of differing pixels. Images of different sizes compare the
// overlapping area and count the rest as maximally different.
func imageDiff(a, b *image.RGBA) (maxDiff, count int) {
	ab, bb := a.Bounds(), b.Bounds()
	w, h := min(ab.Dx(), bb.Dx()), min(ab.Dy(), bb.Dy())
	for y := 0; y < h; y++ {
		ra := a.Pix[(y)*a.Stride:]
		rb := b.Pix[(y)*b.Stride:]
		for x := 0; x < w; x++ {
			i := x * 4
			d := 0
			for c := 0; c < 3; c++ {
				v := int(ra[i+c]) - int(rb[i+c])
				if v < 0 {
					v = -v
				}
				d = max(d, v)
			}
			if d > 0 {
				count++
				maxDiff = max(maxDiff, d)
			}
		}
	}
	if extra := ab.Dx()*ab.Dy() + bb.Dx()*bb.Dy() - 2*w*h; extra > 0 {
		count += extra
		maxDiff = 255
	}
	return
}

// fuzzyEqual applies wptrunner's check_pass rule.
func fuzzyEqual(maxDiff, count int, f Fuzzy, has bool) bool {
	if !has || (f.MaxDiff == [2]int{} && f.TotalPix == [2]int{}) {
		return maxDiff == 0 && count == 0
	}
	return (count == 0 && f.TotalPix[0] == 0) || (maxDiff == 0 && f.MaxDiff[0] == 0) ||
		(f.MaxDiff[0] <= maxDiff && maxDiff <= f.MaxDiff[1] && f.TotalPix[0] <= count && count <= f.TotalPix[1])
}
