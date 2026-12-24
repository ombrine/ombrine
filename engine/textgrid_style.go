package engine

import (
	"strings"
	"unicode"

	"browser/css"
	"browser/dom"
	"browser/textgrid"
)

// Helpers of the text-mode style override (textStyle).

// textClipText shows text painted with its background (background-clip:
// text and a transparent fill: gradient headings): text mode has no
// background behind glyphs, so the text gets the gradient's first colour
// and the background goes. It returns nil when cs is not such a style.
func textClipText(cs *css.ComputedStyle) *css.ComputedStyle {
	clip := false
	for _, a := range cs.BackgroundClip {
		if a == css.BoxAreaText {
			clip = true
			break
		}
	}
	if !clip {
		return nil
	}
	fill := cs.Color
	if !cs.WebkitTextFillColor.Current {
		fill = cs.WebkitTextFillColor
	}
	if fill.A >= 0x40 {
		return nil
	}
	col := css.Color{}
	for _, img := range cs.BackgroundImage {
		var stops []css.ColorStop
		switch g := img.(type) {
		case *css.LinearGradient:
			stops = g.Stops
		case *css.RadialGradient:
			stops = g.Stops
		case *css.ConicGradient:
			stops = g.Stops
		}
		for _, s := range stops {
			if !s.Hint && !s.Color.Current && s.Color.A >= 0x40 {
				col = s.Color
				break
			}
		}
		if col.A != 0 {
			break
		}
	}
	if col.A == 0 {
		if cs.Color.A >= 0x40 {
			col = cs.Color
		} else {
			col = css.Black // the terminal's colour unless page colours are shown
		}
	}
	col.A = 255
	c := cs.Clone()
	c.WebkitTextFillColor = col
	c.BackgroundImage, c.BackgroundClip = nil, nil
	return c
}

// maxSVGTextScan bounds svgHasText's walk.
const maxSVGTextScan = 512

// svgHasText reports an inline SVG drawing that carries words: a <text>
// element with letters (a chart's labels), as opposed to an icon.
func svgHasText(svg *dom.Node) bool {
	k, found := 0, false
	svg.Descendants(func(c *dom.Node) bool {
		if k++; k > maxSVGTextScan || found {
			return false
		}
		if c.Type == dom.ElementNode && c.Namespace == dom.NamespaceSVG && c.LocalName == "text" {
			found = hasLetters(c)
		}
		return !found
	})
	return found
}

// hasLetters reports a letter or digit in the first text of n.
func hasLetters(n *dom.Node) bool {
	k, found := 0, false
	n.Descendants(func(c *dom.Node) bool {
		if k++; k > 64 {
			return false
		}
		if c.Type == dom.TextNode {
			found = strings.IndexFunc(c.Data, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0
		}
		return !found
	})
	return found
}

// splitCents reports the cents of a price split over sibling elements
// with no separator ("$<span>19</span><span>40</span>": raised by flex
// alignment or a smaller font, never shown on the line as they are):
// exactly two digits in an element right after an element whose text
// ends in a digit, in an element whose text has a currency sign.
func splitCents(n *dom.Node) bool {
	if t := n.FirstChild; t == nil || t.Type != dom.TextNode || t.NextSibling != nil || !twoDigits(strings.TrimSpace(t.Data)) {
		return false
	}
	p := n.PrevSibling // right after it: a space would separate them on the line
	if p == nil || p.Type != dom.ElementNode {
		return false
	}
	t := p.FirstChild
	if t == nil || t.Type != dom.TextNode || t.NextSibling != nil {
		return false
	}
	v := strings.TrimSpace(t.Data)
	if v == "" || v[len(v)-1] < '0' || v[len(v)-1] > '9' {
		return false
	}
	return n.Parent != nil && textCurrency(n.Parent)
}

func twoDigits(s string) bool {
	return len(s) == 2 && s[0] >= '0' && s[0] <= '9' && s[1] >= '0' && s[1] <= '9'
}

// textCurrency reports a currency sign in the first text of n.
func textCurrency(n *dom.Node) bool {
	k, found := 0, false
	n.Descendants(func(c *dom.Node) bool {
		if k++; k > 32 {
			return false
		}
		if c.Type == dom.TextNode {
			found = strings.IndexFunc(c.Data, func(r rune) bool { return unicode.Is(unicode.Sc, r) }) >= 0
		}
		return !found
	})
	return found
}

// A box kept transparent until its picture loads (a script sets
// opacity: 1 on the image's load event) stays hidden with images off,
// where nothing loads. gateStyle reports the style of such a box,
// gateContent its content: an <img> with a source among its first
// descendants, and text. The content is looked at after a layout
// (textGateCheck), when the document has it, not when the box's style
// is computed (during parsing, before its children exist).
func gateStyle(cs *css.ComputedStyle) bool {
	return cs.Opacity < 0.05 && cs.Visibility == css.VisibilityVisible && cs.PointerEvents != css.PointerEventsNone
}

func gateContent(n *dom.Node) bool {
	k, img := 0, false
	n.Descendants(func(c *dom.Node) bool {
		k++
		img = c.IsHTMLElement("img") && (c.HasAttribute("src") || c.HasAttribute("srcset"))
		return !img && k < 24
	})
	return img && holdsText(n)
}

// textPictureBox shrinks the boxes that would leave screens of blank
// rows when images are off: an aspect-ratio box around a picture (one
// row for its alt text, two with a caption over it), a box of fixed
// height holding only a picture, and an empty box of fixed height (an
// ad slot, a hero with a CSS background).
func textPictureBox(n *dom.Node, cs *css.ComputedStyle, mod func() *css.ComputedStyle) {
	if n.IsHTMLElement("html") || n.IsHTMLElement("body") {
		return
	}
	tall := func(l css.Length) bool { return l.Unit == css.UnitPx && l.Value >= 3*textgrid.CellH }
	ratio := cs.AspectRatio.Ratio > 0
	sized := tall(cs.Height) || tall(cs.MinHeight)
	if !ratio && !sized {
		return
	}
	img := holdsImage(n)
	switch {
	case ratio && cs.Height.IsAuto() && img:
		c := mod()
		c.AspectRatio = css.AspectRatio{Auto: true}
		rows := 1.0
		if holdsText(n) {
			rows = 2
		}
		if !tall(cs.MinHeight) {
			c.MinHeight = css.Px(rows * textgrid.CellH)
		}
	case sized && img && !holdsText(n), (sized || ratio && cs.Height.IsAuto()) && emptyBox(n):
		c := mod()
		c.AspectRatio = css.AspectRatio{Auto: true}
		if tall(cs.Height) {
			c.Height = css.LengthAuto
		}
		if tall(cs.MinHeight) {
			c.MinHeight = css.Px(0)
		}
	}
}

// emptyBox reports an element with nothing to show among its first
// descendants: no text, picture, drawing, frame or control.
func emptyBox(n *dom.Node) bool {
	if n.ShadowRoot() != nil {
		return false
	}
	k, empty := 0, true
	n.Descendants(func(c *dom.Node) bool {
		if k++; k > 64 {
			empty = false
		}
		switch {
		case !empty:
		case c.Type == dom.TextNode:
			empty = strings.TrimSpace(c.Data) == ""
		case c.Type == dom.ElementNode && (c.Namespace != dom.NamespaceHTML || strings.Contains(c.LocalName, "-")):
			empty = false // svg, math, custom elements (their shadow trees)
		case c.Type == dom.ElementNode:
			switch c.LocalName {
			case "img", "picture", "video", "audio", "canvas", "iframe", "object", "embed", "input", "button",
				"select", "textarea", "progress", "meter":
				empty = false
			}
		}
		return empty
	})
	return empty
}
