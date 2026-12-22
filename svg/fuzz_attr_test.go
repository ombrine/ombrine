package svg

import (
	"math"
	"strings"
	"testing"

	"browser/internal/fuzzcheck"
	"browser/internal/geom"
	"browser/xml"
)

var attrSeeds = []string{
	"0 0 10 10", "0,0,10,10", "-5 -5 1e3 1e3", "0 0 0 10", "1 2 3", "xMidYMid slice", "defer xMinYMax meet", "none",
	"10 20, 30 40 50,60", "1e400 1", "5px", "5%", "1.5em", "3ex", "2mm", "1in", "-.5e-3pt", "4pc", "1cm",
	"5 3 2", "5,3,2,1", "none", "red", "#0f08", "rgba(0,0,255,.5)", "url(#g) blue", "currentColor", "inherit",
	"translate(1 2) scale(3) rotate(45 5 5) skewX(7) matrix(1 0 0 1 2 3)", "1 0 0 0 0  0 1 0 0 0  0 0 1 0 0  0 0 0 1 0",
	"0 1 0 1 -4 1 0 1 0", "3", "3 3", "0.05 0.2", "auto", "auto-start-reverse", "45deg", "1.5rad", "100grad", "0.25turn",
	"stroke markers fill", "normal", "path(\"M0 0 L10 10\")", "#a", "M0 0 L10 10 Z", "arithmetic", "multiply",
	"table", "discrete", "gamma", "0 .5 1", "fill:red;stroke:blue;stroke-width:3", "objectBoundingBox", "userSpaceOnUse",
	"a\\.b", "\u00a0 1", "\x00", strings.Repeat("1 ", 64),
}

// FuzzAttrMicroParsers runs every standalone attribute micro-parser on the
// same string (numbers, number lists, lengths, angles, viewBox,
// preserveAspectRatio, paint-order, path()/CSS helpers, animation value
// templates) and checks that numbers come out finite and clamped.
func FuzzAttrMicroParsers(f *testing.F) {
	for _, s := range attrSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 64<<10 {
			return
		}
		fuzzcheck.Run(t, func() { fuzzAttrMicroParsers(t, s) }, s)
	})
}

func checkNum(t *testing.T, what, s string, v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1e9 {
		t.Fatalf("%s(%q) = %v: not finite or not clamped", what, s, v)
	}
}

func fuzzAttrMicroParsers(t *testing.T, s string) {
	if v, ok := parseNumber(s); ok {
		checkNum(t, "parseNumber", s, v)
	}
	l, ok := parseNumberList(s)
	if len(l) > maxListLen+1 {
		t.Fatalf("parseNumberList: %d entries", len(l))
	}
	for _, v := range l {
		checkNum(t, "parseNumberList", s, v)
	}
	if a, b, ok2 := parseNumberOptionalNumber(s); ok2 {
		checkNum(t, "parseNumberOptionalNumber", s, a)
		checkNum(t, "parseNumberOptionalNumber", s, b)
		if !ok || len(l) == 0 || len(l) > 2 {
			t.Fatalf("parseNumberOptionalNumber accepted %q but the list is %v (%v)", s, l, ok)
		}
	}
	_ = splitList(s)
	if ln, ok := parseLength(s); ok {
		checkNum(t, "parseLength", s, ln.V)
	}
	ll, _ := parseLengthList(s)
	for _, ln := range ll {
		checkNum(t, "parseLengthList", s, ln.V)
	}
	if a, ok := parseAngle(s); ok && (math.IsNaN(a) || math.IsInf(a, 0)) {
		t.Fatalf("parseAngle(%q) = %v", s, a)
	}
	a := ParseAspect(s)
	vb, st := parseViewBox(s)
	if st == vbValid {
		if !(vb.W() > 0 && vb.H() > 0) {
			t.Fatalf("parseViewBox(%q) valid with empty rect %v", s, vb)
		}
		m := ViewBoxTransform(vb, a, geom.RectXYWH(0, 0, 64, 48))
		if !matrixFinite(m) {
			t.Fatalf("ViewBoxTransform(%v, %v) = %v", vb, a, m)
		}
	}
	po := paintOrder(s)
	seen := [3]bool{}
	for _, k := range po {
		if k < 0 || k > 2 || seen[k] {
			t.Fatalf("paintOrder(%q) = %v is not a permutation", s, po)
		}
		seen[k] = true
	}
	_ = addPxUnits(s)
	_ = cssPathString(s)
	_ = affectedAttrs(s)
	_ = unescapeID(s)
	_ = supportedExtension(s)
	_, _ = motionPoint(s)
	if v, ok := parseNumTemplate(s); ok {
		_ = lerp(v, v, 0.25).String()
	}
	_ = normSep(s)
	_ = splitValues(s)
	_, _ = parseSemicolonNumbers(s, 2)
	if m, ok := parseTransform(s); ok && !matrixFinite(m) {
		t.Fatalf("parseTransform(%q) = %v", s, m)
	}
	pd := parsePathData(cssPathString(s))
	if pd == nil || pd.path == nil {
		t.Fatal("nil path")
	}
}

// attrTemplates place the fuzzed value into one attribute of one element
// (id="t") of a small document that makes the attribute matter for
// rendering: shapes, viewports, gradients, markers, patterns, text and
// every filter primitive.
var attrTemplates = []struct{ body, attr string }{
	{`<polygon id="t" fill="red" stroke="blue" points="1 1 20 5 10 30"/>`, "points"},
	{`<polyline id="t" fill="none" stroke="blue" marker-mid="url(#m)" points="1 1 20 5"/>`, "points"},
	{`<rect width="10" height="10"/>`, "viewBox"},
	{`<rect width="10" height="10"/>`, "preserveAspectRatio"},
	{`<rect width="10" height="10"/>`, "width"},
	{`<rect id="t" x="1" y="1" width="20" height="20" fill="green"/>`, "width"},
	{`<rect id="t" x="1" y="1" width="20" height="20" fill="green"/>`, "x"},
	{`<rect id="t" x="1" y="1" width="20" height="20" rx="2" fill="green"/>`, "rx"},
	{`<circle id="t" cx="20" cy="20" r="5" fill="green"/>`, "r"},
	{`<ellipse id="t" cx="20" cy="20" rx="5" ry="9" fill="green"/>`, "ry"},
	{`<line id="t" x1="0" y1="0" x2="40" y2="40" stroke="black" marker-end="url(#m)"/>`, "x2"},
	{`<path id="t" d="M0 0 L10 10" stroke="black" fill="red" marker-start="url(#m)" marker-mid="url(#m)"/>`, "d"},
	{`<rect id="t" width="40" height="40" fill="none" stroke="black" stroke-width="3"/>`, "stroke-dasharray"},
	{`<rect id="t" width="40" height="40" fill="none" stroke="black" stroke-dasharray="3 2"/>`, "stroke-dashoffset"},
	{`<rect id="t" width="40" height="40" fill="none" stroke="black"/>`, "stroke-width"},
	{`<rect id="t" width="40" height="40" fill="none" stroke="black"/>`, "stroke-miterlimit"},
	{`<rect id="t" width="40" height="40"/>`, "fill"},
	{`<rect id="t" width="40" height="40"/>`, "stroke"},
	{`<rect id="t" width="40" height="40" fill="url(#lg)"/>`, "transform"},
	{`<rect id="t" width="40" height="40"/>`, "style"},
	{`<rect id="t" width="40" height="40" fill="red"/>`, "clip-path"},
	{`<rect id="t" width="40" height="40" fill="red"/>`, "mask"},
	{`<rect id="t" width="40" height="40" fill="red"/>`, "filter"},
	{`<rect id="t" width="40" height="40" fill="red" stroke="blue" stroke-width="4"/>`, "paint-order"},
	{`<rect id="t" width="40" height="40" fill="red"/>`, "opacity"},
	{`<rect id="t" width="40" height="40" fill="red"/>`, "fill-opacity"},
	{`<rect id="t" width="40" height="40" fill="red"/>`, "visibility"},
	{`<rect width="40" height="40" fill="url(#lg)"/>`, "@lg:gradientTransform"},
	{`<rect width="40" height="40" fill="url(#lg)"/>`, "@lg:x2"},
	{`<rect width="40" height="40" fill="url(#lg)"/>`, "@lg:spreadMethod"},
	{`<rect width="40" height="40" fill="url(#rg)"/>`, "@rg:fr"},
	{`<rect width="40" height="40" fill="url(#rg)"/>`, "@rg:r"},
	{`<rect width="40" height="40" fill="url(#lg)"/>`, "@s1:offset"},
	{`<rect width="40" height="40" fill="url(#lg)"/>`, "@s1:stop-color"},
	{`<rect width="40" height="40" fill="url(#pt)"/>`, "@pt:viewBox"},
	{`<rect width="40" height="40" fill="url(#pt)"/>`, "@pt:patternTransform"},
	{`<rect width="40" height="40" fill="url(#pt)"/>`, "@pt:width"},
	{`<rect width="40" height="40" fill="url(#pt)"/>`, "@pt:patternUnits"},
	{`<path d="M5 5 L20 20 L35 5" stroke="black" marker-mid="url(#m)"/>`, "@m:orient"},
	{`<path d="M5 5 L20 20 L35 5" stroke="black" marker-mid="url(#m)"/>`, "@m:viewBox"},
	{`<path d="M5 5 L20 20 L35 5" stroke="black" marker-mid="url(#m)"/>`, "@m:markerWidth"},
	{`<path d="M5 5 L20 20 L35 5" stroke="black" marker-mid="url(#m)"/>`, "@m:refX"},
	{`<text id="t" x="2" y="20">Hello <tspan dy="3">w</tspan></text>`, "x"},
	{`<text id="t" x="2" y="20">Hello <tspan dy="3">w</tspan></text>`, "dx"},
	{`<text id="t" x="2" y="20">Hello <tspan dy="3">w</tspan></text>`, "rotate"},
	{`<text id="t" x="2" y="20">Hello <tspan dy="3">w</tspan></text>`, "textLength"},
	{`<text id="t" x="2" y="20">Hello <tspan dy="3">w</tspan></text>`, "font"},
	{`<text id="t" x="2" y="20">Hello <tspan dy="3">w</tspan></text>`, "font-size"},
	{`<text><textPath id="t" href="#tp">along the path</textPath></text>`, "startOffset"},
	{`<use id="t" href="#u" x="3"/>`, "href"},
	{`<use id="t" href="#u" x="3"/>`, "x"},
	{`<rect width="40" height="40" fill="red" clip-path="url(#cp)"/>`, "@cpr:transform"},
	{`<rect width="40" height="40" fill="red" clip-path="url(#cp)"/>`, "@cp:clipPathUnits"},
	{`<rect width="40" height="40" fill="red" mask="url(#mk)"/>`, "@mk:x"},
	{`<rect width="40" height="40" fill="red" mask="url(#mk)"/>`, "@mk:maskUnits"},
	{`<foreignObject id="t" width="10" height="10"/>`, "width"},
	{`<image id="t" width="10" height="10" href="data:,x"/>`, "preserveAspectRatio"},
	{`<svg id="t" x="5" y="5" width="20" height="20" viewBox="0 0 5 5"><rect width="5" height="5"/></svg>`, "viewBox"},
	{`<svg id="t" x="5" y="5" width="20" height="20" viewBox="0 0 5 5"><rect width="5" height="5"/></svg>`, "width"},
}

// filterTemplates hold a filter primitive with id="t"; the filter is applied
// to a shape. The value replaces attribute attr of the primitive.
var filterTemplates = []struct{ prims, attr string }{
	{`<feGaussianBlur id="t" stdDeviation="2"/>`, "stdDeviation"},
	{`<feGaussianBlur id="t" stdDeviation="2"/>`, "edgeMode"},
	{`<feColorMatrix id="t" type="matrix" values="1 0 0 0 0 0 1 0 0 0 0 0 1 0 0 0 0 0 1 0"/>`, "values"},
	{`<feColorMatrix id="t" type="saturate" values="0.5"/>`, "type"},
	{`<feConvolveMatrix id="t" order="3" kernelMatrix="0 1 0 1 -4 1 0 1 0"/>`, "kernelMatrix"},
	{`<feConvolveMatrix id="t" order="3" kernelMatrix="0 1 0 1 -4 1 0 1 0"/>`, "order"},
	{`<feConvolveMatrix id="t" order="3" kernelMatrix="0 1 0 1 -4 1 0 1 0"/>`, "targetX"},
	{`<feConvolveMatrix id="t" order="3" kernelMatrix="0 1 0 1 -4 1 0 1 0"/>`, "divisor"},
	{`<feConvolveMatrix id="t" order="3" kernelMatrix="0 1 0 1 -4 1 0 1 0"/>`, "kernelUnitLength"},
	{`<feComponentTransfer><feFuncR id="t" type="table" tableValues="0 1"/><feFuncA type="gamma" amplitude="2" exponent="3"/></feComponentTransfer>`, "tableValues"},
	{`<feComponentTransfer><feFuncR id="t" type="table" tableValues="0 1"/></feComponentTransfer>`, "type"},
	{`<feComponentTransfer><feFuncG id="t" type="gamma" amplitude="1" exponent="2" offset="0"/></feComponentTransfer>`, "exponent"},
	{`<feTurbulence id="t" baseFrequency="0.05" numOctaves="2"/>`, "baseFrequency"},
	{`<feTurbulence id="t" baseFrequency="0.05" numOctaves="2"/>`, "numOctaves"},
	{`<feTurbulence id="t" baseFrequency="0.05" numOctaves="2" stitchTiles="stitch"/>`, "seed"},
	{`<feMorphology id="t" operator="dilate" radius="2"/>`, "radius"},
	{`<feMorphology id="t" operator="dilate" radius="2"/>`, "operator"},
	{`<feOffset id="t" dx="2" dy="3"/>`, "dx"},
	{`<feTurbulence result="n" baseFrequency=".1"/><feDisplacementMap id="t" in="SourceGraphic" in2="n" scale="5" xChannelSelector="R"/>`, "scale"},
	{`<feTurbulence result="n" baseFrequency=".1"/><feDisplacementMap id="t" in="SourceGraphic" in2="n" scale="5" xChannelSelector="R"/>`, "yChannelSelector"},
	{`<feFlood flood-color="blue" result="f"/><feComposite id="t" in="SourceGraphic" in2="f" operator="arithmetic" k1="1" k2=".5"/>`, "k2"},
	{`<feFlood flood-color="blue" result="f"/><feComposite id="t" in="SourceGraphic" in2="f" operator="in"/>`, "operator"},
	{`<feFlood id="t" flood-color="blue" flood-opacity=".5"/>`, "flood-color"},
	{`<feFlood id="t" flood-color="blue" flood-opacity=".5"/>`, "flood-opacity"},
	{`<feDropShadow id="t" dx="2" dy="2" stdDeviation="1"/>`, "stdDeviation"},
	{`<feFlood flood-color="blue" result="f"/><feBlend id="t" in="SourceGraphic" in2="f" mode="multiply"/>`, "mode"},
	{`<feDiffuseLighting id="t" surfaceScale="2" diffuseConstant="1"><feDistantLight azimuth="45" elevation="30"/></feDiffuseLighting>`, "surfaceScale"},
	{`<feDiffuseLighting id="t" surfaceScale="2" diffuseConstant="1"><feDistantLight azimuth="45" elevation="30"/></feDiffuseLighting>`, "kernelUnitLength"},
	{`<feDiffuseLighting id="t" lighting-color="red"><fePointLight x="10" y="10" z="20"/></feDiffuseLighting>`, "lighting-color"},
	{`<feSpecularLighting specularExponent="10"><feSpotLight id="t" x="0" y="0" z="30" pointsAtX="20" pointsAtY="20" limitingConeAngle="30"/></feSpecularLighting>`, "limitingConeAngle"},
	{`<feSpecularLighting specularExponent="10"><feSpotLight id="t" x="0" y="0" z="30" pointsAtX="20" pointsAtY="20" specularExponent="2"/></feSpecularLighting>`, "specularExponent"},
	{`<feSpecularLighting id="t" specularExponent="10" specularConstant="1"><fePointLight x="10" y="10" z="20"/></feSpecularLighting>`, "specularExponent"},
	{`<feOffset dx="1" result="a"/><feMerge><feMergeNode id="t" in="a"/><feMergeNode in="SourceGraphic"/></feMerge>`, "in"},
	{`<feOffset id="t" x="5" y="5" width="20" height="20" dx="1"/><feTile/>`, "width"},
	{`<feImage id="t" href="#u" x="2" y="2" width="10" height="10"/>`, "preserveAspectRatio"},
	{`<feGaussianBlur stdDeviation="2"/>`, "@f:filterRes"},
	{`<feGaussianBlur stdDeviation="2"/>`, "@f:x"},
	{`<feGaussianBlur stdDeviation="2"/>`, "@f:width"},
	{`<feGaussianBlur stdDeviation="2"/>`, "@f:primitiveUnits"},
	{`<feGaussianBlur stdDeviation="2"/>`, "@f:filterUnits"},
	{`<feGaussianBlur stdDeviation="2"/>`, "@f:color-interpolation-filters"},
}

const attrDefs = `<defs>
<linearGradient id="lg" x1="0" y1="0" x2="1" y2="1"><stop id="s1" offset="0" stop-color="red"/><stop offset="1" stop-color="blue"/></linearGradient>
<radialGradient id="rg" cx=".5" cy=".5" r=".5" fx=".3" fy=".3"><stop offset="0" stop-color="red"/><stop offset="1" stop-color="blue"/></radialGradient>
<pattern id="pt" width="8" height="8" patternUnits="userSpaceOnUse"><circle cx="4" cy="4" r="3" fill="red"/></pattern>
<marker id="m" markerWidth="6" markerHeight="6" refX="3" refY="3" orient="auto"><circle cx="3" cy="3" r="2"/></marker>
<clipPath id="cp"><rect id="cpr" x="5" y="5" width="20" height="20"/></clipPath>
<mask id="mk"><rect width="30" height="30" fill="white"/></mask>
<path id="tp" d="M2 30 Q 20 0 40 30"/>
<g id="u"><rect width="5" height="5" fill="purple"/></g>
</defs>`

func attrDoc(sel int) (src, attr string) {
	n := len(attrTemplates) + len(filterTemplates)
	sel %= n
	if sel < len(attrTemplates) {
		tp := attrTemplates[sel]
		root := `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="48" height="48">`
		if !strings.Contains(tp.body, `id="t"`) && !strings.HasPrefix(tp.attr, "@") {
			// The attribute goes on the root <svg>.
			root = `<svg id="t" xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="48" height="48" viewBox="0 0 40 40">`
		}
		return root + attrDefs + tp.body + `</svg>`, tp.attr
	}
	tp := filterTemplates[sel-len(attrTemplates)]
	return `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="48" height="48">` + attrDefs +
		`<filter id="f" x="-10%" y="-10%" width="120%" height="120%">` + tp.prims + `</filter>` +
		`<rect x="5" y="5" width="30" height="30" fill="red" stroke="blue" filter="url(#f)"/></svg>`, tp.attr
}

// FuzzAttrRender sets one attribute (chosen by sel from templates covering
// shapes, viewports, paint servers, markers, text, clipping/masking and all
// filter primitives and filter region attributes) to the fuzzed value and
// renders the document onto a small canvas.
func FuzzAttrRender(f *testing.F) {
	n := len(attrTemplates) + len(filterTemplates)
	for i := 0; i < n; i++ {
		f.Add(byte(i), attrSeeds[i%len(attrSeeds)])
	}
	f.Add(byte(len(attrTemplates)), "1e9")
	f.Add(byte(len(attrTemplates)+4), strings.Repeat("1 ", 81))
	f.Fuzz(func(t *testing.T, sel byte, val string) {
		if len(val) > 16<<10 {
			return
		}
		fuzzcheck.Run(t, func() {
			src, attr := attrDoc(int(sel))
			doc, err := xml.ParseString(src, xml.Options{ContentType: "image/svg+xml"})
			if err != nil {
				t.Fatalf("template %d does not parse: %v", sel, err)
			}
			id := "t"
			if strings.HasPrefix(attr, "@") {
				i := strings.IndexByte(attr, ':')
				id, attr = attr[1:i], attr[i+1:]
			}
			el := doc.GetElementByID(id)
			if el == nil {
				t.Fatalf("template %d: no element #%s", sel, id)
			}
			el.SetAttribute(attr, val)
			RenderDocument(doc, 48, 48, nil)
		}, sel, val)
	})
}
