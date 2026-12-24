package engine

import (
	"strings"
	"sync"
	"unicode"

	"browser/css"
	"browser/dom"
)

// Text mode: text that is visually hidden for a reason text does not
// have.
//
// Shops print a price as a screen-reader text and a visual twin marked
// aria-hidden, whose fraction is raised and whose decimal separator is
// hidden ("8,74 €" read, "8⁷⁴€" seen). With the raise undone the twin
// reads "874€"; text mode shows the screen-reader text in its place.
// The text is revealed when its style is computed and its next sibling
// is a twin with the same letters and digits; the twin is hidden only
// when the text before it was revealed (a sibling inserted later does
// not restyle the text before it: the twin then stays, and a lone
// decimal separator hidden with opacity is shown so that it reads
// "8,74€").

// textReveal remembers the screen-reader texts a text-mode document
// shows (textModeInit).
type textReveal struct {
	mu    sync.Mutex
	shown map[*dom.Node]struct{}
}

// maxTextReveal bounds textReveal.shown (forgotten texts leave their
// twins visible).
const maxTextReveal = 1 << 14

// maxTwinText bounds the letters and digits compared (twinText).
const maxTwinText = 120

func (t *textReveal) set(n *dom.Node, on bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !on {
		delete(t.shown, n)
		return
	}
	if t.shown == nil || len(t.shown) >= maxTextReveal {
		t.shown = map[*dom.Node]struct{}{}
	}
	t.shown[n] = struct{}{}
}

func (t *textReveal) has(n *dom.Node) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.shown[n]
	return ok
}

// style is the override step after textStyle.
func (t *textReveal) style(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
	if n == nil || cs == nil || n.Type != dom.ElementNode || n.Namespace != dom.NamespaceHTML || cs.Display.IsNone() {
		return cs
	}
	if ariaHidden(n) {
		if p := n.PreviousElementSibling(); p != nil && t.has(p) && sameTwinText(p, n) {
			c := cs.Clone()
			c.Display = css.DisplayNone
			return c
		}
		return cs
	}
	if !visuallyHidden(cs) {
		return cs
	}
	if next := n.NextElementSibling(); next != nil && ariaHidden(next) && sameTwinText(n, next) {
		t.set(n, true)
		return revealText(cs)
	}
	t.set(n, false)
	if cs.Opacity < 0.05 && decimalSeparator(n) {
		return revealText(cs)
	}
	return cs
}

// ariaHidden reports aria-hidden="true".
func ariaHidden(n *dom.Node) bool {
	return strings.EqualFold(strings.TrimSpace(n.GetAttr("aria-hidden")), "true")
}

// visuallyHidden reports the styles that hide text from the eye only:
// transparent, clipped away (clip-path: circle(0), clip: rect(0 0 0 0))
// or squeezed into a pixel.
func visuallyHidden(cs *css.ComputedStyle) bool {
	if cs.Visibility != css.VisibilityVisible {
		return false
	}
	if cs.Opacity < 0.05 {
		return true
	}
	if k := cs.ClipPath.Kind; k != css.ShapeNone && k != css.ShapeURL {
		return true
	}
	if cs.Position != css.PositionAbsolute && cs.Position != css.PositionFixed {
		return false
	}
	tiny := func(l css.Length) bool { return l.Unit == css.UnitPx && l.Value <= 1 }
	if !cs.Clip.Auto && tiny(cs.Clip.Top) && tiny(cs.Clip.Right) && tiny(cs.Clip.Bottom) && tiny(cs.Clip.Left) {
		return true
	}
	return cs.OverflowX != css.OverflowVisible && tiny(cs.Width) && tiny(cs.Height)
}

// revealText returns cs shown in the flow.
func revealText(cs *css.ComputedStyle) *css.ComputedStyle {
	c := cs.Clone()
	if (cs.Position == css.PositionAbsolute || cs.Position == css.PositionFixed) && cs.Display == css.DisplayBlock {
		// blockified by its position: back in the line it belongs to
		c.Display = css.DisplayInline
	}
	c.Opacity = 1
	c.ClipPath = css.BasicShape{}
	c.Clip = css.ClipRect{Auto: true}
	c.Position = css.PositionStatic
	c.Top, c.Right, c.Bottom, c.Left = css.LengthAuto, css.LengthAuto, css.LengthAuto, css.LengthAuto
	c.Width, c.Height = css.LengthAuto, css.LengthAuto
	c.MinWidth, c.MinHeight = css.Px(0), css.Px(0)
	c.MaxWidth, c.MaxHeight = css.LengthNone, css.LengthNone
	c.MarginTop, c.MarginRight, c.MarginBottom, c.MarginLeft = css.Px(0), css.Px(0), css.Px(0), css.Px(0)
	c.OverflowX, c.OverflowY = css.OverflowVisible, css.OverflowVisible
	c.ZIndex = css.ZIndex{Auto: true}
	return c
}

// twinText returns the letters and digits of n's text, lower-cased; ok is
// false when there are more than maxTwinText.
func twinText(n *dom.Node) (s string, ok bool) {
	var b strings.Builder
	k := 0
	ok = true
	n.Descendants(func(c *dom.Node) bool {
		if k++; k > 64 {
			ok = false
			return false
		}
		if c.Type != dom.TextNode {
			return true
		}
		for _, r := range c.Data {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				if b.Len() >= maxTwinText*4 {
					ok = false
					return false
				}
				b.WriteRune(unicode.ToLower(r))
			}
		}
		return true
	})
	return b.String(), ok
}

// sameTwinText reports a and b with the same, non-empty letters and
// digits.
func sameTwinText(a, b *dom.Node) bool {
	sa, ok := twinText(a)
	if !ok || sa == "" {
		return false
	}
	sb, ok := twinText(b)
	return ok && sa == sb
}

// decimalSeparator reports an element holding just "," or "." after a
// digit (the hidden separator of a price with a raised fraction).
func decimalSeparator(n *dom.Node) bool {
	t := n.FirstChild
	if t == nil || t.Type != dom.TextNode || t.NextSibling != nil {
		return false
	}
	if v := strings.TrimSpace(t.Data); v != "," && v != "." {
		return false
	}
	p := n.PrevSibling
	if p == nil || p.Type != dom.TextNode {
		return false
	}
	v := strings.TrimSpace(p.Data)
	return v != "" && v[len(v)-1] >= '0' && v[len(v)-1] <= '9'
}
