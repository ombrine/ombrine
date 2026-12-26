package textgrid_test

import (
	"strings"
	"testing"
)

func TestIconLinkDoesNotOverwriteBoxBorders(t *testing.T) {
	// An icon-only link with a CSS border must keep its left and right │
	// box lines intact when labelEmpty writes its fallback label.
	g := ptRender(t, `<!doctype html><style>
body { margin: 0; }
a { display: inline-block; border: 1px solid #333; width: 48px; height: 16px; }
</style>
<a href="https://example.com/home" aria-label="Home"><svg width="16" height="16"><rect width="16" height="16"/></svg></a>`, 40)
	txt := ptText(g)
	lines := strings.Split(strings.TrimRight(txt, "\n"), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected bordered 3-row box, got:\n%s", txt)
	}
	mid := []rune(lines[1])
	if len(mid) < 3 || mid[0] != '│' || mid[len(mid)-1] != '│' {
		t.Fatalf("icon-only link overwrote its box borders:\n%s", txt)
	}
}
