package layout

import (
	"strconv"
	"strings"

	"browser/css"
	"browser/dom"
)

// hints is UNUSED: presentational hints now cascade properly via
// style.Hints + css.Engine.PresentationalHints. Kept for reference.
// (old doc:) hints applies HTML presentational hints
// bgcolor, cellpadding, ...) that the style system does not map. Author
// CSS normally overrides hints; since computed styles cannot tell an
// explicit "auto" from the initial value, a hint only applies while the
// property still has its initial value. The returned style is a clone when
// anything changed.
func (bd *builder) hints(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
	if n == nil || !n.IsHTML() || len(n.Attrs) == 0 && !n.IsHTMLElement("td") && !n.IsHTMLElement("th") {
		return cs
	}
	var out *css.ComputedStyle
	mut := func() *css.ComputedStyle {
		if out == nil {
			out = cs.Clone()
		}
		return out
	}
	dim := func(name string, pct bool) (css.Length, bool) {
		v, ok := n.GetAttribute(name)
		if !ok {
			return css.Length{}, false
		}
		return parseHTMLLength(v, pct)
	}
	widthHeight := func(pct bool) {
		if l, ok := dim("width", pct); ok && cs.Width.IsAuto() {
			mut().Width = l
		}
		if l, ok := dim("height", pct); ok && cs.Height.IsAuto() {
			mut().Height = l
		}
	}
	bg := func() {
		if v, ok := n.GetAttribute("bgcolor"); ok && cs.BackgroundColor.IsTransparent() {
			if c, ok := parseLegacyColor(v); ok {
				mut().BackgroundColor = c
			}
		}
	}
	// align attribute (text-align for blocks and cells; float/centering
	// for tables and images)
	if v, ok := n.GetAttribute("align"); ok {
		v = strings.ToLower(strings.TrimSpace(v))
		switch n.LocalName {
		case "td", "th", "tr", "tbody", "thead", "tfoot", "div", "p", "h1", "h2", "h3", "h4", "h5", "h6", "caption", "legend":
			if inheritedTextAlign(bd, n, cs) {
				ta := css.TextAlign(255)
				switch v {
				case "left":
					ta = css.TextAlignWebkitLeft
				case "right":
					ta = css.TextAlignWebkitRight
				case "center", "middle":
					ta = css.TextAlignWebkitCenter
				case "justify":
					ta = css.TextAlignJustify
				}
				if ta != 255 {
					mut().TextAlign = ta
				}
			}
		case "table":
			switch v {
			case "left":
				if cs.Float == css.FloatNone {
					mut().Float = css.FloatLeft
				}
			case "right":
				if cs.Float == css.FloatNone {
					mut().Float = css.FloatRight
				}
			case "center":
				if cs.MarginLeft.IsZero() && cs.MarginRight.IsZero() {
					o := mut()
					o.MarginLeft, o.MarginRight = css.LengthAuto, css.LengthAuto
				}
			}
		case "img", "object", "embed", "iframe", "video":
			switch v {
			case "left":
				if cs.Float == css.FloatNone {
					mut().Float = css.FloatLeft
				}
			case "right":
				if cs.Float == css.FloatNone {
					mut().Float = css.FloatRight
				}
			case "middle", "absmiddle", "center":
				mut().VerticalAlign = css.VerticalAlign{Keyword: css.VerticalAlignKeywordMiddle}
			case "top":
				mut().VerticalAlign = css.VerticalAlign{Keyword: css.VerticalAlignKeywordTop}
			case "bottom", "baseline":
				mut().VerticalAlign = css.VerticalAlign{Keyword: css.VerticalAlignKeywordBaseline}
			}
		}
	} else if n.LocalName == "th" && inheritedTextAlign(bd, n, cs) {
		// UA: th { text-align: -internal-center } (missing from css/ua.css)
		mut().TextAlign = css.TextAlignWebkitCenter
	}
	switch n.LocalName {
	case "img", "video", "iframe", "embed", "object":
		// (canvas width/height set the bitmap size, its natural size,
		// and are not dimension hints)
		widthHeight(true)
		if n.LocalName == "img" {
			if v := attrInt(n, "border", -1, 0, 1000); v >= 0 && cs.BorderTopStyle == css.BorderStyleNone {
				o := mut()
				w := float64(v)
				o.BorderTopWidth, o.BorderRightWidth, o.BorderBottomWidth, o.BorderLeftWidth = w, w, w, w
				o.BorderTopStyle, o.BorderRightStyle, o.BorderBottomStyle, o.BorderLeftStyle = css.BorderStyleSolid, css.BorderStyleSolid, css.BorderStyleSolid, css.BorderStyleSolid
			}
			if v := attrInt(n, "hspace", -1, 0, 10000); v >= 0 && cs.MarginLeft.IsZero() {
				o := mut()
				o.MarginLeft, o.MarginRight = css.Px(float64(v)), css.Px(float64(v))
			}
			if v := attrInt(n, "vspace", -1, 0, 10000); v >= 0 && cs.MarginTop.IsZero() {
				o := mut()
				o.MarginTop, o.MarginBottom = css.Px(float64(v)), css.Px(float64(v))
			}
		}
	case "svg":
		if n.Namespace == dom.NamespaceSVG {
			widthHeight(true)
		}
	case "input":
		if n.InputType() == "image" {
			widthHeight(true)
		}
	case "table":
		if l, ok := dim("width", true); ok && cs.Width.IsAuto() {
			mut().Width = l
		}
		if l, ok := dim("height", true); ok && cs.Height.IsAuto() {
			mut().Height = l
		}
		bg()
		if v, ok := n.GetAttribute("cellspacing"); ok {
			if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && i >= 0 && i < 10000 {
				mut().BorderSpacing = css.Spacing{H: float64(i), V: float64(i)}
			}
		}
		if v, ok := n.GetAttribute("border"); ok {
			w := 1
			if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				w = i
			}
			if w < 0 || w > 1000 {
				w = 1
			}
			o := mut()
			f := float64(w)
			if cs.BorderTopStyle != css.BorderStyleNone {
				o.BorderTopWidth, o.BorderRightWidth, o.BorderBottomWidth, o.BorderLeftWidth = f, f, f, f
			}
		}
	case "td", "th":
		widthHeight(true)
		bg()
		if t := tableOf(n); t != nil {
			if v, ok := t.GetAttribute("cellpadding"); ok {
				if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && i >= 0 && i < 10000 {
					p := css.Px(float64(i))
					if cs.PaddingTop == css.Px(1) || cs.PaddingTop.IsZero() {
						o := mut()
						o.PaddingTop, o.PaddingRight, o.PaddingBottom, o.PaddingLeft = p, p, p, p
					}
				}
			}
			if v, ok := t.GetAttribute("border"); ok && strings.TrimSpace(v) != "0" && cs.BorderTopStyle != css.BorderStyleNone {
				if cs.BorderTopWidth == 0 {
					o := mut()
					o.BorderTopWidth, o.BorderRightWidth, o.BorderBottomWidth, o.BorderLeftWidth = 1, 1, 1, 1
				}
				// browsers give such cells border-color: inherit (gray from
				// the table) unless the author set a color
				if sameRGBA(cs.BorderTopColor, cs.Color) && n.Parent != nil && bd.r != nil {
					if ps := bd.r.Style(n.Parent); ps != nil {
						o := mut()
						o.BorderTopColor, o.BorderRightColor, o.BorderBottomColor, o.BorderLeftColor = ps.BorderTopColor, ps.BorderRightColor, ps.BorderBottomColor, ps.BorderLeftColor
					}
				}
			}
		}
	case "tr", "thead", "tbody", "tfoot":
		bg()
		if n.LocalName == "tr" {
			if l, ok := dim("height", true); ok && cs.Height.IsAuto() {
				mut().Height = l
			}
		}
	case "col", "colgroup":
		if l, ok := dim("width", true); ok && cs.Width.IsAuto() {
			mut().Width = l
		}
	case "body":
		bg()
		if v, ok := n.GetAttribute("text"); ok {
			if c, ok := parseLegacyColor(v); ok {
				mut().Color = c
			}
		}
		if v, ok := n.GetAttribute("background"); ok && len(cs.BackgroundImage) == 0 || (ok && cs.BackgroundImage[0] == nil) {
			if u := n.ResolveURLAttr("background"); u != "" {
				mut().BackgroundImage = []css.Image{&css.URLImage{URL: u}}
			} else if v != "" {
				mut().BackgroundImage = []css.Image{&css.URLImage{URL: v}}
			}
		}
	case "font":
		if v, ok := n.GetAttribute("color"); ok {
			if c, ok := parseLegacyColor(v); ok {
				mut().Color = c
			}
		}
		if v, ok := n.GetAttribute("face"); ok && strings.TrimSpace(v) != "" {
			var fam []string
			for _, f := range strings.Split(v, ",") {
				if f = strings.TrimSpace(f); f != "" {
					fam = append(fam, f)
				}
			}
			mut().FontFamily = fam
		}
	case "hr":
		if l, ok := dim("width", true); ok && cs.Width.IsAuto() {
			mut().Width = l
		}
		if v, ok := n.GetAttribute("size"); ok {
			if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && i > 1 && i < 10000 {
				mut().Height = css.Px(float64(i - 2))
			}
		}
		if v, ok := n.GetAttribute("color"); ok {
			if c, ok := parseLegacyColor(v); ok {
				o := mut()
				o.BorderTopColor, o.BorderRightColor, o.BorderBottomColor, o.BorderLeftColor = c, c, c, c
				o.BackgroundColor = c
			}
		}
	case "textarea", "select":
		// sizes from cols/rows/size are natural sizes (see natural())
	}
	if out != nil {
		return out
	}
	return cs
}

func tableOf(n *dom.Node) *dom.Node {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.IsHTMLElement("table") {
			return p
		}
	}
	return nil
}

// parseHTMLLength parses an HTML dimension attribute ("100", "50%", "100px").
func parseHTMLLength(v string, pct bool) (css.Length, bool) {
	v = strings.TrimSpace(v)
	i := 0
	for i < len(v) && (v[i] >= '0' && v[i] <= '9' || v[i] == '.') {
		i++
	}
	if i == 0 {
		return css.Length{}, false
	}
	f, err := strconv.ParseFloat(v[:i], 64)
	if err != nil || f > 1e6 {
		return css.Length{}, false
	}
	if pct && i < len(v) && v[i] == '%' {
		return css.Pct(f), true
	}
	return css.Px(f), true
}

// parseLegacyColor parses an HTML legacy color value.
func parseLegacyColor(v string) (css.Color, bool) {
	v = strings.TrimSpace(v)
	if v == "" || strings.EqualFold(v, "transparent") {
		return css.Color{}, false
	}
	if c, ok := css.ParseColor(v); ok {
		return c, true
	}
	if c, ok := css.ParseColor("#" + v); ok {
		return c, true
	}
	return css.Color{}, false
}

func sameRGBA(a, b css.Color) bool { return a.R == b.R && a.G == b.G && a.B == b.B && a.A == b.A }

// inheritedTextAlign reports whether n's text-align equals its parent's
// (i.e. probably inherited rather than set by an author rule).
func inheritedTextAlign(bd *builder, n *dom.Node, cs *css.ComputedStyle) bool {
	if bd.r == nil || n.Parent == nil || n.Parent.Type != dom.ElementNode {
		return cs.TextAlign == css.TextAlignStart
	}
	ps := bd.r.Style(n.Parent)
	return ps == nil || ps.TextAlign == cs.TextAlign
}
