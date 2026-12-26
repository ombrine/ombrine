package layout

import (
	"image"
	"testing"

	"browser/css"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

func paintMeterColor(t *testing.T, attrs string, dark bool) [3]uint8 {
	t.Helper()
	scheme := "light"
	if dark {
		scheme = "dark"
	}
	src := `<!doctype html><style>html,body{margin:0;color-scheme:` + scheme + `}` +
		`meter{display:block;width:200px;height:40px;margin:0;padding:0;border:0}</style>` +
		`<meter ` + attrs + `></meter>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	r.SetMedia(css.MediaEnv{Width: 200, Height: 40, DPR: 1, PrefersDark: dark})
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 200, H: 40, DPR: 1})
	if tr.err != nil {
		t.Fatalf("layout: %v", tr.err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 200, 40))
	c := gfx.NewCanvas(img)
	tr.Paint(c, geom.RectXYWH(0, 0, 200, 40))
	// Sample inside the filled left portion of the bar (center y=20, x=15).
	o := img.PixOffset(15, 20)
	return [3]uint8{img.Pix[o], img.Pix[o+1], img.Pix[o+2]}
}

func TestMeterRegions(t *testing.T) {
	// Light scheme: optimum > high (e.g. battery level 0..100, low=30, high=70, optimum=80).
	good := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="80" value="85"`, false)
	warn := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="80" value="50"`, false)
	bad := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="80" value="20"`, false)
	if good == warn {
		t.Errorf("light suboptimal meter painted same color as optimum: %v", warn)
	}
	if bad == good || bad == warn {
		t.Errorf("light even-less-good meter did not paint a distinct third color: good=%v warn=%v bad=%v", good, warn, bad)
	}
	// Good is green-dominant, warn is amber/yellow (R>B, G>B), bad is red-dominant.
	if !(good[1] > good[0] && good[1] > good[2]) {
		t.Errorf("expected green optimum, got %v", good)
	}
	if !(warn[0] > 180 && warn[1] > 120 && warn[2] < 100) {
		t.Errorf("expected amber/yellow suboptimal, got %v", warn)
	}
	if !(bad[0] > 170 && bad[1] < 100 && bad[2] < 100) {
		t.Errorf("expected red even-less-good, got %v", bad)
	}

	// Optimum in low region (e.g. error rate: optimum=20, low=30, high=70).
	if c := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="20" value="25"`, false); c != good {
		t.Errorf("opt<low, val<=low: got %v, want good %v", c, good)
	}
	if c := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="20" value="30"`, false); c != good {
		t.Errorf("opt<low, val==low: got %v, want good %v", c, good)
	}
	if c := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="20" value="50"`, false); c != warn {
		t.Errorf("opt<low, low<val<=high: got %v, want warn %v", c, warn)
	}
	if c := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="20" value="80"`, false); c != bad {
		t.Errorf("opt<low, val>high: got %v, want bad %v", c, bad)
	}

	// Optimum in middle region (low <= optimum <= high): never even-less-good.
	if c := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="50" value="50"`, false); c != good {
		t.Errorf("mid opt, in [low,high]: got %v, want good %v", c, good)
	}
	if c := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="50" value="20"`, false); c != warn {
		t.Errorf("mid opt, val<low: got %v, want warn %v", c, warn)
	}
	if c := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="50" value="80"`, false); c != warn {
		t.Errorf("mid opt, val>high: got %v, want warn %v", c, warn)
	}

	// Default attributes (no low/high/optimum): always optimum (matches existing oracle).
	if c := paintMeterColor(t, `value="0.5"`, false); c != good {
		t.Errorf("default meter: got %v, want good %v", c, good)
	}

	// Omitted value defaults to 0 clamped to [min, max]: min=-10, max=10 -> 50% filled.
	if c := paintMeterColor(t, `min="-10" max="10"`, false); c != good {
		t.Errorf("omitted value in [-10,10]: got %v, want good %v", c, good)
	}

	// Dark color scheme: 3 distinct dark-mode region colors.
	dGood := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="80" value="85"`, true)
	dWarn := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="80" value="50"`, true)
	dBad := paintMeterColor(t, `min="0" max="100" low="30" high="70" optimum="80" value="20"`, true)
	if dGood == dWarn || dBad == dGood || dBad == dWarn {
		t.Errorf("dark meter regions not distinct: good=%v warn=%v bad=%v", dGood, dWarn, dBad)
	}
	if dGood == good || dWarn == warn || dBad == bad {
		t.Errorf("dark meter colors should differ from light: light=(%v,%v,%v) dark=(%v,%v,%v)",
			good, warn, bad, dGood, dWarn, dBad)
	}
}
