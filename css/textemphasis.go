package css

import "strings"

// text-emphasis-style, text-emphasis-position (CSS Text Decoration 3 §3,
// as Chromium implements them).

// TextEmphasisShape is the mark shape of text-emphasis-style.
type TextEmphasisShape uint8

const (
	TextEmphasisNone TextEmphasisShape = iota
	TextEmphasisDot
	TextEmphasisCircle
	TextEmphasisDoubleCircle
	TextEmphasisTriangle
	TextEmphasisSesame
	// TextEmphasisString: the mark is TextEmphasisStyle.Str.
	TextEmphasisString
	// TextEmphasisAuto: only filled or open was given (specified values
	// only; the computed shape depends on the writing mode).
	TextEmphasisAuto
)

var textEmphasisShapeNames = []string{"none", "dot", "circle", "double-circle", "triangle", "sesame"}

// TextEmphasisFill is the fill of a keyword emphasis mark.
type TextEmphasisFill uint8

const (
	// TextEmphasisFillUnset: no fill keyword (filled). Computed values
	// use it for filled marks.
	TextEmphasisFillUnset TextEmphasisFill = iota
	TextEmphasisFilled
	TextEmphasisOpen
)

// TextEmphasisStyle is a text-emphasis-style value. Computed values never
// hold TextEmphasisAuto or TextEmphasisFilled.
type TextEmphasisStyle struct {
	Shape TextEmphasisShape
	Fill  TextEmphasisFill
	Str   string // TextEmphasisString
}

// String serializes the value as Chromium does: a computed filled mark is
// its shape alone ("dot"), an open one "open dot"; specified values keep
// an explicit fill keyword ("filled dot", "filled").
func (s TextEmphasisStyle) String() string {
	switch s.Shape {
	case TextEmphasisNone:
		return "none"
	case TextEmphasisString:
		return SerializeString(s.Str)
	}
	var parts []string
	switch s.Fill {
	case TextEmphasisFilled:
		parts = append(parts, "filled")
	case TextEmphasisOpen:
		parts = append(parts, "open")
	}
	if int(s.Shape) < len(textEmphasisShapeNames) {
		parts = append(parts, textEmphasisShapeNames[s.Shape])
	}
	return strings.Join(parts, " ")
}

// computed resolves a specified value for an element in writing mode wm:
// a fill alone takes dot in horizontal writing modes and sesame in
// vertical ones (Chromium; the spec says circle for horizontal).
func (s TextEmphasisStyle) computed(wm WritingMode) TextEmphasisStyle {
	switch s.Shape {
	case TextEmphasisNone, TextEmphasisString:
		return TextEmphasisStyle{Shape: s.Shape, Str: s.Str}
	case TextEmphasisAuto:
		s.Shape = TextEmphasisDot
		if wm != WritingModeHorizontalTb {
			s.Shape = TextEmphasisSesame
		}
	}
	if s.Fill == TextEmphasisFilled {
		s.Fill = TextEmphasisFillUnset
	}
	s.Str = ""
	return s
}

// Mark returns the emphasis mark string ("" for none): the keyword marks'
// characters (as Chromium's TextEmphasisMarkString), or the string, of
// which only the first grapheme is drawn.
func (s TextEmphasisStyle) Mark() string {
	open := s.Fill == TextEmphasisOpen
	pick := func(filled, o string) string {
		if open {
			return o
		}
		return filled
	}
	switch s.Shape {
	case TextEmphasisDot, TextEmphasisAuto:
		return pick("\u2022", "\u25E6")
	case TextEmphasisCircle:
		return pick("\u25CF", "\u25CB")
	case TextEmphasisDoubleCircle:
		return pick("\u25C9", "\u25CE")
	case TextEmphasisTriangle:
		return pick("\u25B2", "\u25B3")
	case TextEmphasisSesame:
		return pick("\uFE45", "\uFE46")
	case TextEmphasisString:
		return s.Str
	}
	return ""
}

// textEmphasisStyleP parses none | [ filled | open ] || [ dot | circle |
// double-circle | triangle | sesame ] | <string>. It stops at the first
// token that does not fit, so the text-emphasis shorthand can use it.
func textEmphasisStyleP(p *vcur) (any, bool) {
	c := p.peek()
	if c == nil {
		return nil, false
	}
	if c.Type == StringToken {
		p.i++
		return TextEmphasisStyle{Shape: TextEmphasisString, Str: c.Value}, true
	}
	if _, ok := p.keyword("none"); ok {
		return TextEmphasisStyle{}, true
	}
	var s TextEmphasisStyle
	for n := 0; n < 2; n++ {
		if s.Fill == TextEmphasisFillUnset {
			if k, ok := p.keyword("filled", "open"); ok {
				s.Fill = TextEmphasisFilled
				if k == "open" {
					s.Fill = TextEmphasisOpen
				}
				continue
			}
		}
		if s.Shape == TextEmphasisNone {
			if k, ok := p.keyword(textEmphasisShapeNames[1:]...); ok {
				s.Shape = TextEmphasisShape(indexOf(textEmphasisShapeNames, k))
				continue
			}
		}
		break
	}
	if s.Fill == TextEmphasisFillUnset && s.Shape == TextEmphasisNone {
		return nil, false
	}
	if s.Shape == TextEmphasisNone {
		s.Shape = TextEmphasisAuto
	}
	return s, true
}

func computeTextEmphasisStyle(cx *computeCtx, v any) any {
	s, ok := v.(TextEmphasisStyle)
	if !ok {
		return TextEmphasisStyle{}
	}
	return s.computed(cx.cs.WritingMode)
}

// TextEmphasisPosition is a text-emphasis-position value: over or under
// (the side in horizontal writing modes) and right or left (in vertical
// ones).
type TextEmphasisPosition uint8

const (
	// TextEmphasisUnder: under (else over).
	TextEmphasisUnder TextEmphasisPosition = 1 << iota
	// TextEmphasisLeft: left (else right).
	TextEmphasisLeft
	// textEmphasisRightSet: right was written (specified values only,
	// which serialize it: "over right").
	textEmphasisRightSet
)

// String serializes the value; the computed value omits right, as
// Chromium ("over", "under left").
func (v TextEmphasisPosition) String() string {
	s := "over"
	if v&TextEmphasisUnder != 0 {
		s = "under"
	}
	if v&TextEmphasisLeft != 0 {
		return s + " left"
	}
	if v&textEmphasisRightSet != 0 {
		return s + " right"
	}
	return s
}

// textEmphasisPositionP parses [ over | under ] && [ right | left ]?
// (Chromium has no auto).
func textEmphasisPositionP(p *vcur) (any, bool) {
	var v TextEmphasisPosition
	vert, side := false, false
	for n := 0; n < 2; n++ {
		if !vert {
			if k, ok := p.keyword("over", "under"); ok {
				vert = true
				if k == "under" {
					v |= TextEmphasisUnder
				}
				continue
			}
		}
		if !side {
			if k, ok := p.keyword("left", "right"); ok {
				side = true
				if k == "left" {
					v |= TextEmphasisLeft
				} else {
					v |= textEmphasisRightSet
				}
				continue
			}
		}
		break
	}
	if !vert {
		return nil, false
	}
	return v, true
}

func computeTextEmphasisPosition(_ *computeCtx, v any) any {
	pos, _ := v.(TextEmphasisPosition)
	return pos &^ textEmphasisRightSet
}

// TextEmphasisOver reports whether the marks of text with this computed
// style go on the line's over side (CSS Text Decoration 3 §3.3; Chromium's
// GetTextEmphasisLineLogicalSide): over/under in horizontal writing
// modes, right/left in vertical ones (left for sideways-lr).
func (cs *ComputedStyle) TextEmphasisOver() bool {
	switch cs.WritingMode {
	case WritingModeHorizontalTb:
		return cs.TextEmphasisPosition&TextEmphasisUnder == 0
	case WritingModeSidewaysLr:
		return cs.TextEmphasisPosition&TextEmphasisLeft != 0
	}
	return cs.TextEmphasisPosition&TextEmphasisLeft == 0
}
