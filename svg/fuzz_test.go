package svg

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/xml"
)

func FuzzPathData(f *testing.F) {
	for _, s := range []string{
		"M10 10 L20 20", "m0 0a1 1 0 00 1 1", "M0,0 C1,1 2,2 3,3 S5 5 6 6 Q1 1 2 2 T 4 4 z",
		"M.5.5.5.5", "M1e1-1e-1h1v1H0V0z", "M0 0 A 0 0 0 1 1 10 10", "M 0 0 L", "Z", "M0 0 z 1",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, d string) {
		fuzzcheck.Run(t, func() {
			pd := parsePathData(d)
			if pd == nil || pd.path == nil {
				t.Fatal("nil path")
			}
			markerVertices(pd.segs)
			if pd.errAt > len(d) {
				t.Fatalf("errAt %d beyond input", pd.errAt)
			}
		}, d)
	})
}

func FuzzTransform(f *testing.F) {
	for _, s := range []string{"translate(1 2) scale(3) rotate(4 5 6) skewX(7) skewY(8) matrix(1 2 3 4 5 6)", "rotate(", ",", "scale(1e400)"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		fuzzcheck.Run(t, func() {
			m, ok := parseTransform(s)
			if ok && !matrixFinite(m) {
				t.Fatalf("non-finite matrix %v", m)
			}
			ParseAspect(s)
			parseViewBox(s)
			parseLengthList(s)
		}, s)
	})
}

// FuzzRenderDocument renders small documents onto a small canvas. Each
// input must finish quickly.
func FuzzRenderDocument(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.svg")
	more, _ := filepath.Glob("../layout/testdata/*.svg")
	files = append(files, more...)
	for _, fn := range files {
		if b, err := os.ReadFile(fn); err == nil && len(b) <= 16<<10 {
			f.Add(b)
		}
	}
	f.Add([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><use href="#a"/><g id="a"><use href="#a"/></g></svg>`))
	f.Add([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><filter id="f"><feGaussianBlur stdDeviation="9"/></filter><text filter="url(#f)" x="1" y="9">a<tspan dy="2">b</tspan></text></svg>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			if len(data) > 16<<10 {
				return
			}
			doc, _ := xml.ParseBytes(data, xml.Options{})
			start := time.Now()
			RenderDocument(doc, 64, 64, nil)
			if d := time.Since(start); d > raceSlowdown*10*time.Second {
				t.Fatalf("render took %v", d)
			}
		}, data)
	})
}

func FuzzTimingAttrs(f *testing.F) {
	for _, s := range []string{
		"1s; a.end+2s; b.begin - 0.5s; click; btn.mouseover+1s; c.repeat(2); indefinite",
		"accessKey(x)+1s", "wallclock(2000-01-01)", "01:02:03.5", "2min", "x\\.y.click", "-", "+.", "a.end+-1s",
		"0;1;0.5", "0 0 1 1; .5 .5 .5 .5", "1e400", ";;;",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		fuzzcheck.Run(t, func() {
			if l, ok := parseTimeList(s); ok {
				if len(l) > maxTimeListEntries {
					t.Fatalf("too many entries: %d", len(l))
				}
				for _, ts := range l {
					if !finite(ts.off) {
						t.Fatalf("non-finite offset in %q", s)
					}
				}
			}
			for _, fn := range []func(string) (float64, bool){parseClock, parseOffset, parseDur, parseRepeatCount, parseRepeatDur} {
				if v, ok := fn(s); ok && math.IsNaN(v) {
					t.Fatalf("NaN from %q", s)
				}
			}
			parseMinMax(s, true)
			parseMinMax(s, false)
			if kt, ok := parseKeyTimes(s); ok {
				for _, v := range kt {
					if v < 0 || v > 1 {
						t.Fatalf("keyTime out of range: %v", v)
					}
				}
			}
			parseKeySplines(s)
			v := parseAval(s, vcGeneric)
			_ = lerp(v, v, 0.5).String()
			p := parsePathValue
			if pv, ok := p(s); ok {
				_ = lerp(pv, pv, 0.3).String()
				newMotionPath(pv)
			}
			transformParams("rotate", s)
		}, s)
	})
}

func FuzzAnimationDoc(f *testing.F) {
	f.Add(`<animate attributeName="x" values="0;10" keyTimes="0;1" dur="1s" begin="0;a.end" id="a"/>`, 1.5)
	f.Add(`<animateMotion path="M0 0 L10 0" keyPoints="0;1" keyTimes="0;1" rotate="auto" dur="1s"/>`, 0.3)
	f.Add(`<animateTransform attributeName="transform" type="rotate" by="90" dur="1s" accumulate="sum" repeatCount="indefinite"/>`, 100.0)
	f.Add(`<set attributeName="fill" to="red" begin="a.repeat(1)" id="a"/>`, 2.0)
	f.Fuzz(func(t *testing.T, anim string, at float64) {
		fuzzcheck.Run(t, func() {
			src := `<svg xmlns="http://www.w3.org/2000/svg" width="20" height="20"><rect id="r" width="10" height="10">` + anim + `</rect></svg>`
			doc, err := xml.ParseString(src, xml.Options{ContentType: "image/svg+xml"})
			if err != nil {
				return
			}
			tl := NewTimeline()
			tl.Update(doc, 0)
			if r := doc.GetElementByID("r"); r != nil {
				tl.Trigger(r, "click", 0.1)
			}
			tl.Update(doc, at)
			tl.Update(doc, at/2)
			_ = RenderDocumentAt(doc, 20, 20, nil, at)
		}, anim, at)
	})
}
