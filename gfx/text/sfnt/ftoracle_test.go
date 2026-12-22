package sfnt

import (
	"bufio"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestFontToolsOracle compares outlines with dumps made by fontTools (an
// exact, float-based implementation) when SFNT_FTDUMP names an index file
// of "dumpfile fontfile index" lines. glyf dumps hold the flattened points
// (getCoordinates), CFF dumps the decomposed pen segments.
func TestFontToolsOracle(t *testing.T) {
	idxFile := os.Getenv("SFNT_FTDUMP")
	if idxFile == "" {
		t.Skip("SFNT_FTDUMP not set")
	}
	lines, err := os.ReadFile(idxFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, ln := range strings.Split(strings.TrimSpace(string(lines)), "\n") {
		fs := strings.Fields(ln)
		if len(fs) != 3 {
			continue
		}
		idx, _ := strconv.Atoi(fs[2])
		data, err := os.ReadFile(fs[1])
		if err != nil {
			t.Fatal(err)
		}
		f, err := ParseIndex(data, idx)
		if err != nil {
			t.Fatal(err)
		}
		checked, bad := compareDump(t, f, fs[0], fs[1])
		t.Logf("%s#%d: %d glyphs compared, %d differ", fs[1], idx, checked, bad)
	}
}

func compareDump(t *testing.T, f *Font, dump, name string) (checked, bad int) {
	fh, err := os.Open(dump)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	kind := ""
	var coords []float64
	var b Buffer
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1e-6 }
	for sc.Scan() {
		hdr := strings.Fields(sc.Text())
		if len(hdr) > 0 && (hdr[0] == "glyf" || hdr[0] == "cff") {
			// section header: outline kind and optional normalized coords
			kind, coords = hdr[0], nil
			for _, c := range hdr[1:] {
				v, _ := strconv.ParseFloat(c, 64)
				coords = append(coords, v)
			}
			continue
		}
		if len(hdr) < 2 || hdr[0] != "g" {
			continue
		}
		gid, _ := strconv.Atoi(hdr[1])
		if len(hdr) == 3 && hdr[2] == "err" {
			continue
		}
		checked++
		ok := true
		if kind == "glyf" {
			sc.Scan()
			nums := strings.Fields(sc.Text())
			sc.Scan()
			ends := strings.Fields(sc.Text())
			b.pts, b.ends, b.comps = b.pts[:0], b.ends[:0], 0
			if err := f.glyfPoints(&b, GlyphID(gid), 0); err != nil {
				ok = false
			} else if len(b.pts)*3 != len(nums) || len(ends) != len(b.ends) {
				ok = false
			} else {
				for i, p := range b.pts {
					x, _ := strconv.ParseFloat(nums[3*i], 64)
					y, _ := strconv.ParseFloat(nums[3*i+1], 64)
					on := nums[3*i+2] == "1"
					if !near(x, p.x) || !near(y, p.y) || on != p.on {
						ok = false
						if bad < 5 {
							t.Logf("%s g%d pt%d: ours (%v,%v,%v) fontTools (%v,%v,%v)", name, gid, i, p.x, p.y, p.on, x, y, on)
						}
						break
					}
				}
				for i, e := range ends {
					if v, _ := strconv.Atoi(e); v != b.ends[i] {
						ok = false
					}
				}
			}
		} else {
			sc.Scan()
			want := []string{}
			if s := sc.Text(); s != "" {
				want = strings.Split(s, ";")
			}
			segs, err := f.LoadGlyphVar(&b, GlyphID(gid), coords)
			if err != nil || len(segs) != len(want) {
				ok = false
				if bad < 5 {
					t.Logf("%s g%d: err %v, %d segs vs fontTools %d", name, gid, err, len(segs), len(want))
				}
			} else {
				for i, s := range segs {
					w := strings.Fields(want[i])
					op := map[SegmentOp]string{SegMoveTo: "M", SegLineTo: "L", SegCubeTo: "C"}[s.Op]
					if w[0] != op || len(w) != 1+2*s.Op.points() {
						ok = false
						break
					}
					for k := 0; k < s.Op.points(); k++ {
						x, _ := strconv.ParseFloat(w[1+2*k], 64)
						y, _ := strconv.ParseFloat(w[2+2*k], 64)
						if !near(x, s.Args[k].X) || !near(y, s.Args[k].Y) {
							ok = false
						}
					}
					if !ok {
						if bad < 5 {
							t.Logf("%s g%d seg %d: ours %v fontTools %v", name, gid, i, s, want[i])
						}
						break
					}
				}
			}
		}
		if !ok {
			bad++
		}
	}
	if bad > 0 {
		t.Errorf("%s: %d/%d glyphs differ from fontTools", name, bad, checked)
	}
	return checked, bad
}

// TestTestdataOracle compares the generated test fonts (testdata/
// gen_fonts.py) with their fontTools reference outlines.
func TestTestdataOracle(t *testing.T) {
	for _, name := range []string{"ttfeatures.ttf", "seac.otf", "cff2var.otf", "cidcff.otf", "dejavusub.ttf"} {
		data, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := Parse(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		dump := "testdata/" + strings.TrimSuffix(strings.TrimSuffix(name, ".ttf"), ".otf") + ".ftdump"
		n, _ := compareDump(t, f, dump, name)
		if n < 3 {
			t.Errorf("%s: only %d glyphs compared", name, n)
		}
	}
}
