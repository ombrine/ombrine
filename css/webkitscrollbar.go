package css

// Custom scrollbars: the ::-webkit-scrollbar pseudo-elements of Blink and
// WebKit. An element some ::-webkit-scrollbar rule matches gets custom
// scrollbars (layout/webkitscrollbar.go): each bar is as thick as the
// width (vertical bar) or height (horizontal bar) of its
// ::-webkit-scrollbar style (auto: the default thickness; display: none
// hides it), and paints only what the ::-webkit-scrollbar,
// ::-webkit-scrollbar-track, ::-webkit-scrollbar-thumb and
// ::-webkit-scrollbar-corner styles give it (no arrow buttons, no default
// track). As in Chromium 121 and later, a scrollbar-width or
// scrollbar-color other than auto on the element selects the standard
// scrollbars instead. The parts are ordinary pseudo-elements: they inherit
// from the element and match with its pseudo-classes
// (`.fade:hover::-webkit-scrollbar-thumb`).
//
// The other parts (-button, -track-piece, ::-webkit-resizer) parse and
// never match, as do parts followed by a scrollbar pseudo-class that
// depends on state we do not track (:hover on the thumb, :window-inactive,
// :decrement...); :horizontal and :vertical are ignored (the rules apply
// to both bars: the vertical bar only reads width, the horizontal one
// height, which is how those selectors are used).

// webkitScrollbarPseudo maps a prefixed pseudo-element name (lower case,
// without the colons) to its PseudoElement: a scrollbar part, else
// PseudoUnsupported.
func webkitScrollbarPseudo(name string) PseudoElement {
	switch name {
	case "-webkit-scrollbar":
		return PseudoScrollbar
	case "-webkit-scrollbar-thumb":
		return PseudoScrollbarThumb
	case "-webkit-scrollbar-track":
		return PseudoScrollbarTrack
	case "-webkit-scrollbar-corner":
		return PseudoScrollbarCorner
	}
	return PseudoUnsupported
}

// scrollbarPseudoName is the serialization of a scrollbar part ("" for
// other pseudo-elements).
func scrollbarPseudoName(p PseudoElement) string {
	switch p {
	case PseudoScrollbar:
		return "::-webkit-scrollbar"
	case PseudoScrollbarThumb:
		return "::-webkit-scrollbar-thumb"
	case PseudoScrollbarTrack:
		return "::-webkit-scrollbar-track"
	case PseudoScrollbarCorner:
		return "::-webkit-scrollbar-corner"
	}
	return ""
}

// scrollbarPseudoClass classifies a pseudo-class (lower case) following a
// scrollbar part: ok is false when it is not valid there; never reports
// that the selector then never matches (state we do not track).
func scrollbarPseudoClass(name string) (ok, never bool) {
	switch name {
	case "horizontal", "vertical":
		return true, false
	case "decrement", "increment", "start", "end", "double-button", "single-button",
		"no-button", "corner-present", "window-inactive", "hover", "active", "enabled", "disabled":
		return true, true
	}
	return false, false
}

// IsScrollbarPart reports whether p is a ::-webkit-scrollbar part.
func IsScrollbarPart(p PseudoElement) bool {
	return p >= PseudoScrollbar && p <= PseudoScrollbarCorner
}

// ScrollbarColor is the computed scrollbar-color: Set is false for auto
// (the zero value), else the thumb and track colours.
type ScrollbarColor struct {
	Thumb, Track Color
	Set          bool
}

func (s ScrollbarColor) String() string {
	if !s.Set {
		return "auto"
	}
	return s.Thumb.String() + " " + s.Track.String()
}

// specScrollbarColor is a specified scrollbar-color (nil colours: auto).
type specScrollbarColor struct{ thumb, track *specColor }

// scrollbarColorP parses scrollbar-color: auto | <color>{2}.
func scrollbarColorP(p *vcur) (any, bool) {
	if _, ok := p.keyword("auto"); ok {
		return specScrollbarColor{}, true
	}
	var s specScrollbarColor
	for i := 0; i < 2; i++ {
		cv := p.peek()
		if cv == nil {
			return nil, false
		}
		sc, ok := parseColorCV(cv)
		if !ok {
			return nil, false
		}
		p.i++
		if i == 0 {
			s.thumb = sc
		} else {
			s.track = sc
		}
	}
	return s, true
}

func computeScrollbarColor(cx *computeCtx, v any) any {
	s := v.(specScrollbarColor)
	if s.thumb == nil || s.track == nil {
		return ScrollbarColor{}
	}
	return ScrollbarColor{Thumb: cx.color(s.thumb), Track: cx.color(s.track), Set: true}
}
