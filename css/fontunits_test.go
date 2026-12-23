package css

import (
	"math"
	"testing"
)

// ex/ch/cap/ic come from Engine.FontRatios (the primary font's metrics),
// font-size in those units from the parent's font; without a hook (or
// with unusable values) they keep the fixed ratios.
func TestFontRelativeUnitsFromMetrics(t *testing.T) {
	root := E("html", "", E("body", "", E("div", `id=p`, E("span", `id=a`))))
	css := `#p{font:20px Wide} #a{font-size:2ch;width:10ch;height:10ex;min-width:10cap;max-width:10ic;font-family:Narrow}`
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet(css, "http://example.com/", OriginAuthor)})
	eng.FontRatios = func(cs *ComputedStyle) FontRatios {
		if len(cs.FontFamily) > 0 && cs.FontFamily[0] == "Wide" {
			return FontRatios{Ex: 0.6, Ch: 0.9, Cap: 0.8, Ic: 1.1}
		}
		return FontRatios{Ex: 0.4, Ch: 0.3, Cap: math.NaN(), Ic: -1}
	}
	cs := computeChain(eng, root.find("a"))
	if cs.FontSize != 36 { // 2ch of the parent's Wide font at 20px
		t.Errorf("font-size %v, want 36", cs.FontSize)
	}
	check := func(name string, l Length, want float64) {
		t.Helper()
		if l.Unit != UnitPx || math.Abs(l.Value-want) > 1e-9 {
			t.Errorf("%s = %v, want %vpx", name, l, want)
		}
	}
	check("width", cs.Width, 10*36*0.3)
	check("height", cs.Height, 10*36*0.4)
	check("min-width", cs.MinWidth, 10*36*0.7) // NaN: fallback ratio
	check("max-width", cs.MaxWidth, 10*36*1)   // negative: fallback ratio
	if !eng.FontUnitsUsed() {
		t.Error("FontUnitsUsed not set")
	}
	plain := styleOf(t, css, root, "a")
	check("width without metrics", plain.Width, 10*(2*20*0.5)*0.5)
}
