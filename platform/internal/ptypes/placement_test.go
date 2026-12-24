package ptypes

import (
	"image"
	"math"
	"testing"
)

func TestFitRect(t *testing.T) {
	left := Monitor{Bounds: image.Rect(0, 0, 1920, 1080), Work: image.Rect(0, 0, 1920, 1040), Primary: true}
	right := Monitor{Bounds: image.Rect(1920, 0, 1920+2560, 1440), Work: image.Rect(1920, 30, 1920+2560, 1440)}
	two := []Monitor{left, right}
	cases := []struct {
		name string
		r    image.Rectangle
		hint image.Rectangle
		mons []Monitor
		in   Insets
		want image.Rectangle
	}{
		{"inside: unchanged", image.Rect(100, 100, 900, 700), image.Rectangle{}, two, Insets{}, image.Rect(100, 100, 900, 700)},
		{"on the second monitor", image.Rect(2000, 100, 2800, 700), right.Bounds, two, Insets{}, image.Rect(2000, 100, 2800, 700)},
		{"below the panel: moved down", image.Rect(2000, 0, 2800, 600), right.Bounds, two, Insets{}, image.Rect(2000, 30, 2800, 630)},
		{"title bar kept on screen", image.Rect(100, 0, 900, 600), image.Rectangle{}, two, Insets{Top: 30}, image.Rect(100, 30, 900, 630)},
		{"too big: work area", image.Rect(-50, -50, 5000, 5000), image.Rectangle{}, []Monitor{left}, Insets{}, image.Rect(0, 0, 1920, 1040)},
		{"tiny: minimum size", image.Rect(10, 10, 12, 12), image.Rectangle{}, two, Insets{}, image.Rect(10, 10, 10+MinRestoreW, 10+MinRestoreH)},
		{"monitor gone: same offset on the primary", image.Rect(2020, 130, 2820, 730), right.Bounds, []Monitor{left}, Insets{}, image.Rect(100, 130, 900, 730)},
		{"far away, no hint: primary", image.Rect(90000, 90000, 90800, 90600), image.Rectangle{}, two, Insets{}, image.Rect(1120, 440, 1920, 1040)},
		{"no monitors: size bounded only", image.Rect(5, 5, 6, 6), image.Rectangle{}, nil, Insets{}, image.Rect(5, 5, 5+MinRestoreW, 5+MinRestoreH)},
	}
	for _, c := range cases {
		if got := FitRect(c.r, c.hint, c.mons, c.in); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// Hostile input always lands inside a work area.
func TestFitRectHostile(t *testing.T) {
	mons := []Monitor{{Bounds: image.Rect(0, 0, 1280, 800), Work: image.Rect(0, 0, 1280, 770)}, {Bounds: image.Rect(5, 5, 5, 5)}}
	vals := []int{math.MinInt, -1 << 40, -1, 0, 1, 1 << 40, math.MaxInt}
	for _, x := range vals {
		for _, y := range vals {
			for _, w := range vals {
				r := image.Rectangle{Min: image.Pt(x, y), Max: image.Pt(w, y/2)}
				got := FitRect(r, image.Rect(w, w, x, y), mons, Insets{Left: x, Top: y, Right: w, Bottom: -w})
				if !got.In(mons[0].Work) || got.Empty() {
					t.Fatalf("FitRect(%v) = %v", r, got)
				}
			}
		}
	}
}
