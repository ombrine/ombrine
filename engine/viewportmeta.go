package engine

import (
	"math"
	"strconv"
	"strings"

	"browser/dom"
)

// <meta name="viewport"> for the mobile viewport (viewport.go).
//
// The content attribute is parsed the way Blink does it
// (HTMLMetaElement::ParseViewportContentAttribute and the CSS Device
// Adaptation "viewport META to @viewport" translation): key=value pairs
// separated by commas, semicolons or white space, keys case-insensitive,
// numbers truncated to their numeric prefix ("600px" is 600). The text is
// untrusted: it is bounded and every value is clamped.

const (
	// maxViewportContent bounds the parsed part of the content attribute.
	maxViewportContent = 1024
	// maxViewportPairs bounds the key=value pairs looked at.
	maxViewportPairs = 32
	// defaultLayoutWidth is the layout viewport width of pages without a
	// meta viewport (Chrome on Android: 980 CSS px).
	defaultLayoutWidth = 980
	// minLayoutWidth and maxLayoutWidth clamp an explicit width (Blink:
	// 1..10000).
	minLayoutWidth = 1
	maxLayoutWidth = 10000
	// minPageScale and maxPageScale clamp scales (Blink: 0.1..10).
	minPageScale = 0.1
	maxPageScale = 10
	// defaultMaxScale is the maximum scale without maximum-scale (Chrome: 5).
	defaultMaxScale = 5
)

// Special widths of a viewportMeta.
const (
	vpAuto         = 0  // not given or invalid
	vpDeviceWidth  = -1 // width=device-width
	vpDeviceHeight = -2 // width=device-height
)

// interactiveWidget is the interactive-widget key: how the soft keyboard
// resizes the page.
type interactiveWidget uint8

const (
	widgetResizesVisual interactiveWidget = iota // the default
	widgetResizesContent
	widgetOverlaysContent
)

// viewportMeta is a parsed meta viewport content attribute. Scales are 0
// when not given (or invalid).
type viewportMeta struct {
	Width, Height float64 // CSS px, or vpAuto, vpDeviceWidth, vpDeviceHeight
	InitialScale  float64
	MinScale      float64
	MaxScale      float64
	// UserScalable is set when user-scalable was given; Scalable is
	// its value.
	UserScalable, Scalable bool
	Widget                 interactiveWidget
	ViewportFitCover       bool
}

// parseViewportMeta parses a meta viewport content attribute.
func parseViewportMeta(s string) viewportMeta {
	var m viewportMeta
	if len(s) > maxViewportContent {
		s = s[:maxViewportContent]
	}
	isSep := func(c byte) bool {
		return c == ',' || c == ';' || c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
	}
	isSpace := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }
	i, pairs := 0, 0
	for i < len(s) && pairs < maxViewportPairs {
		for i < len(s) && isSep(s[i]) {
			i++
		}
		if i >= len(s) {
			break
		}
		k0 := i
		for i < len(s) && !isSep(s[i]) && s[i] != '=' {
			i++
		}
		key := s[k0:i]
		for i < len(s) && isSpace(s[i]) {
			i++
		}
		val := ""
		if i < len(s) && s[i] == '=' {
			i++
			for i < len(s) && isSpace(s[i]) {
				i++
			}
			v0 := i
			for i < len(s) && !isSep(s[i]) && s[i] != '=' {
				i++
			}
			val = s[v0:i]
		}
		if i < len(s) && s[i] == '=' {
			i++ // "a==b": skip the stray '=' (no endless loop)
		}
		pairs++
		m.set(strings.ToLower(key), strings.ToLower(val))
	}
	return m
}

// set applies one key=value pair (both lower case).
func (m *viewportMeta) set(key, val string) {
	switch key {
	case "width", "height":
		v := float64(vpAuto)
		switch val {
		case "device-width":
			v = vpDeviceWidth
		case "device-height":
			v = vpDeviceHeight
		default:
			if f, ok := numPrefix(val); ok && f > 0 {
				v = math.Min(math.Max(f, minLayoutWidth), maxLayoutWidth)
			}
		}
		if key == "width" {
			m.Width = v
		} else {
			m.Height = v
		}
	case "initial-scale", "minimum-scale", "maximum-scale":
		v := scaleValue(val)
		switch key {
		case "initial-scale":
			m.InitialScale = v
		case "minimum-scale":
			m.MinScale = v
		default:
			m.MaxScale = v
		}
	case "user-scalable":
		m.UserScalable = true
		switch val {
		case "yes", "device-width", "device-height", "":
			m.Scalable = true
		case "no":
			m.Scalable = false
		default:
			f, ok := numPrefix(val)
			m.Scalable = !ok || math.Abs(f) >= 1
		}
	case "interactive-widget":
		switch val {
		case "resizes-visual":
			m.Widget = widgetResizesVisual
		case "resizes-content":
			m.Widget = widgetResizesContent
		case "overlays-content":
			m.Widget = widgetOverlaysContent
		}
	case "viewport-fit":
		m.ViewportFitCover = val == "cover"
	}
}

// scaleValue is a scale key's value: yes is 1, no 0.1 (the minimum),
// device-width and device-height 10, numbers clamped to 0.1..10; 0 when
// invalid.
func scaleValue(val string) float64 {
	switch val {
	case "yes":
		return 1
	case "no":
		return minPageScale
	case "device-width", "device-height":
		return maxPageScale
	}
	f, ok := numPrefix(val)
	if !ok || f < 0 {
		return 0
	}
	return math.Min(math.Max(f, minPageScale), maxPageScale)
}

// numPrefix parses the longest numeric prefix of s ("1.5px" is 1.5).
func numPrefix(s string) (float64, bool) {
	n := 0
	if n < len(s) && (s[n] == '-' || s[n] == '+') {
		n++
	}
	digits := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' && digits < 32 {
		n++
		digits++
	}
	if n < len(s) && s[n] == '.' {
		n++
		for n < len(s) && s[n] >= '0' && s[n] <= '9' && digits < 32 {
			n++
			digits++
		}
	}
	if digits == 0 {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSuffix(s[:n], "."), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// viewportSpec is a resolved layout viewport and its scale limits, for a
// device width and height in CSS px (at page scale 1).
type viewportSpec struct {
	LayoutW            float64 // layout viewport width, CSS px
	Initial, Min, Max  float64 // page scales (CSS px to device-independent px)
	Scalable           bool
	HasMeta            bool
	Widget             interactiveWidget
	initialFromContent bool // no explicit initial-scale: fit to the width
}

// resolveViewport turns a meta viewport (has false: none, or ignored as
// for a desktop site) into the layout viewport width and the scale
// limits for a device of devW x devH CSS px. The initial and minimum
// scales never leave the layout viewport narrower than the screen: the
// page always fills the width.
func resolveViewport(m viewportMeta, has bool, devW, devH float64) viewportSpec {
	if !(devW >= 1) || devW > 1e5 {
		devW = 1
	}
	if !(devH >= 1) || devH > 1e5 {
		devH = devW
	}
	sp := viewportSpec{Scalable: true, HasMeta: has, Widget: m.Widget}
	if !has {
		sp.LayoutW = defaultLayoutWidth
		sp.LayoutW = math.Max(sp.LayoutW, devW) // a screen wider than 980 px lays out at its width
		fit := devW / sp.LayoutW
		sp.Initial, sp.Min, sp.Max = fit, fit, math.Max(defaultMaxScale, fit)
		sp.initialFromContent = true
		return sp
	}
	devLen := func(v float64) float64 {
		switch v {
		case vpDeviceWidth:
			return devW
		case vpDeviceHeight:
			return devH
		}
		return v
	}
	w := devLen(m.Width)
	is := m.InitialScale
	if w == vpAuto {
		switch {
		case is > 0:
			w = devW / is
		case m.Height != vpAuto:
			// height alone: the width follows the screen's aspect ratio
			w = devLen(m.Height) * devW / devH
		default:
			w = defaultLayoutWidth
		}
	}
	if is > 0 {
		// the layout viewport grows to fill the screen at the initial scale
		w = math.Max(w, devW/is)
	}
	w = math.Min(math.Max(w, minLayoutWidth), maxLayoutWidth)
	sp.LayoutW = w
	fit := devW / w
	minS := fit
	if m.MinScale > 0 {
		minS = math.Max(m.MinScale, fit)
	}
	maxS := float64(defaultMaxScale)
	if m.MaxScale > 0 {
		maxS = m.MaxScale
	}
	maxS = math.Max(maxS, minS)
	if is <= 0 {
		is = fit
		sp.initialFromContent = true
	}
	is = math.Min(math.Max(is, minS), maxS)
	if m.UserScalable && !m.Scalable {
		minS, maxS = is, is
		sp.Scalable = false
	}
	if maxS-minS < 1e-6 {
		sp.Scalable = false
	}
	sp.Initial, sp.Min, sp.Max = is, minS, maxS
	return sp
}

// clampScale bounds s to the spec's limits.
func (sp viewportSpec) clampScale(s float64) float64 {
	if !(s > 0) {
		return sp.Initial
	}
	return math.Min(math.Max(s, sp.Min), sp.Max)
}

// findViewportMeta returns the content attribute of the document's last
// <meta name="viewport"> among the children of <head> and of the root
// element (a bounded scan; ok false when there is none).
func findViewportMeta(doc *dom.Document) (content string, ok bool) {
	root := doc.DocumentElement()
	if root == nil {
		return "", false
	}
	scan := func(parent *dom.Node, budget int) int {
		for c := parent.FirstChild; c != nil && budget > 0; c = c.NextSibling {
			budget--
			if c.Type != dom.ElementNode || !c.IsHTMLElement("meta") {
				continue
			}
			if name, _ := c.GetAttribute("name"); !strings.EqualFold(strings.TrimSpace(name), "viewport") {
				continue
			}
			content, _ = c.GetAttribute("content")
			ok = true
		}
		return budget
	}
	budget := 512
	for c := root.FirstChild; c != nil && budget > 0; c = c.NextSibling {
		if c.Type == dom.ElementNode && c.IsHTMLElement("head") {
			budget = scan(c, budget)
		}
		budget--
	}
	scan(root, 64)
	return content, ok
}
