package pdfrender

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestCorpusOracle compares the renders of TestCorpusRender
// (PDFRENDER_OUT) with reference renders of the same pages at the same
// resolution made by another renderer (PDFRENDER_REF, same file names;
// dev only: e.g. pdftoppm -r 100 on a lab host). It reports the share of
// pixels that differ clearly after a 2x2 box filter (anti-aliasing and
// font hinting differences mostly vanish) and fails above
// PDFRENDER_MAXDIFF percent (default: report only).
func TestCorpusOracle(t *testing.T) {
	out, ref := os.Getenv("PDFRENDER_OUT"), os.Getenv("PDFRENDER_REF")
	if out == "" || ref == "" {
		t.Skip("PDFRENDER_OUT/PDFRENDER_REF not set")
	}
	maxDiff := -1.0
	if v := os.Getenv("PDFRENDER_MAXDIFF"); v != "" {
		fmt.Sscan(v, &maxDiff)
	}
	files, _ := filepath.Glob(filepath.Join(out, "*.png"))
	type res struct {
		name string
		diff float64
		note string
	}
	var rs []res
	for _, f := range files {
		name := filepath.Base(f)
		a, err := readPNG(f)
		if err != nil {
			continue
		}
		b, err := readPNG(filepath.Join(ref, name))
		if err != nil {
			rs = append(rs, res{name, -1, "no reference"})
			continue
		}
		d, note := imageDiff(a, b)
		rs = append(rs, res{name, d, note})
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].diff > rs[j].diff })
	var sum float64
	n, over1, over5 := 0, 0, 0
	for _, r := range rs {
		if r.diff < 0 {
			continue
		}
		sum += r.diff
		n++
		if r.diff > 1 {
			over1++
		}
		if r.diff > 5 {
			over5++
		}
	}
	if n > 0 {
		t.Logf("%d pages compared: mean %.2f%% differing pixels, %d over 1%%, %d over 5%%", n, sum/float64(n), over1, over5)
	}
	for i, r := range rs {
		if i >= 40 || r.diff < 0.5 {
			break
		}
		t.Logf("%6.2f%% %s %s", r.diff, r.name, r.note)
		if maxDiff >= 0 && r.diff > maxDiff {
			t.Errorf("%s differs by %.2f%%", r.name, r.diff)
		}
	}
}

func readPNG(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return png.Decode(f)
}

// imageDiff returns the percentage of 2x2 blocks whose mean colour
// differs by more than 48 in some channel.
func imageDiff(a, b image.Image) (float64, string) {
	ab, bb := a.Bounds(), b.Bounds()
	note := ""
	if ab.Dx() != bb.Dx() || ab.Dy() != bb.Dy() {
		note = fmt.Sprintf("size %dx%d vs %dx%d", ab.Dx(), ab.Dy(), bb.Dx(), bb.Dy())
		if abs(ab.Dx()-bb.Dx()) > 3 || abs(ab.Dy()-bb.Dy()) > 3 {
			return 100, note
		}
	}
	w, h := min(ab.Dx(), bb.Dx())/2, min(ab.Dy(), bb.Dy())/2
	if w == 0 || h == 0 {
		return 0, note
	}
	mean := func(img image.Image, o image.Point, x, y int) (r, g, b int) {
		for dy := 0; dy < 2; dy++ {
			for dx := 0; dx < 2; dx++ {
				cr, cg, cb, ca := img.At(o.X+2*x+dx, o.Y+2*y+dy).RGBA()
				// composite on white
				cr += 0xffff - ca
				cg += 0xffff - ca
				cb += 0xffff - ca
				r += int(cr >> 8)
				g += int(cg >> 8)
				b += int(cb >> 8)
			}
		}
		return r / 4, g / 4, b / 4
	}
	bad := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r1, g1, b1 := mean(a, ab.Min, x, y)
			r2, g2, b2 := mean(b, bb.Min, x, y)
			if abs(r1-r2) > 48 || abs(g1-g2) > 48 || abs(b1-b2) > 48 {
				bad++
			}
		}
	}
	return 100 * float64(bad) / float64(w*h), strings.TrimSpace(note)
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
