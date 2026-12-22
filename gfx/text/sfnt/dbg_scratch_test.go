package sfnt

import (
	"fmt"
	"os"
	"testing"

	xsfnt "golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// TestDumpGlyph is a developer tool: it prints one glyph's segments next
// to x/image's (font units, y up) to investigate differential mismatches.
//
//	DBG_FONT=/path/font.ttf DBG_GLYPH=123 go test ./gfx/text/sfnt -run TestDumpGlyph -v
func TestDumpGlyph(t *testing.T) {
	path := os.Getenv("DBG_FONT")
	if path == "" {
		t.Skip("DBG_FONT not set")
	}
	var gid int
	fmt.Sscan(os.Getenv("DBG_GLYPH"), &gid)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	var b Buffer
	ours, err := f.LoadGlyph(&b, GlyphID(gid))
	var xs xsfnt.Segments
	var xerr error
	if xf, e := xsfnt.Parse(data); e == nil {
		var xb xsfnt.Buffer
		xs, xerr = xf.LoadGlyph(&xb, xsfnt.GlyphIndex(gid), fixed.Int26_6(f.UnitsPerEm()), nil)
	} else {
		xerr = e
	}
	t.Logf("ours: %d segments (err %v); x/image: %d (err %v)", len(ours), err, len(xs), xerr)
	for i := range ours {
		line := fmt.Sprintf("%d op%d ours %v", i, ours[i].Op, ours[i].Args[:ours[i].Op.points()])
		if i < len(xs) {
			line += fmt.Sprintf("  x/image op%d", xs[i].Op)
			for k := 0; k < ours[i].Op.points(); k++ {
				line += fmt.Sprintf(" (%d,%d)", xs[i].Args[k].X, -xs[i].Args[k].Y)
			}
		}
		t.Log(line)
	}
}
