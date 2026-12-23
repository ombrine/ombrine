package css

import "testing"

// anchor() / anchor-size() parsing and specified serialization (WPT
// css-anchor-position/anchor-parse-valid.html, anchor-size-parse-valid.html).
func TestAnchorFunctionParsing(t *testing.T) {
	cases := []struct{ prop, in, want string }{
		{"top", "anchor(--foo top)", "anchor(--foo top)"},
		{"top", "anchor(top --foo)", "anchor(--foo top)"},
		{"left", "anchor(50%)", "anchor(50%)"},
		{"left", "anchor(calc(50%))", "anchor(calc(50%))"},
		{"left", "anchor(min(50%, 100%))", "anchor(calc(50%))"},
		{"right", "anchor(--foo self-end, 1px)", "anchor(--foo self-end, 1px)"},
		{"bottom", "anchor(--foo outside, calc(50% + 1px))", "anchor(--foo outside, calc(50% + 1px))"},
		{"top", "anchor(--foo top, anchor(--bar left, anchor(--baz right)))", "anchor(--foo top, anchor(--bar left, anchor(--baz right)))"},
		{"inset-block-start", "anchor(center)", "anchor(center)"},
		{"top", "calc((anchor(--foo top) + anchor(--bar bottom)) / 2)", "calc(0.5 * (anchor(--foo top) + anchor(--bar bottom)))"},
		{"top", "calc(anchor(--foo left, 1px) + 10%)", "calc(10% + anchor(--foo left, 1px))"},
		{"top", "anchor(--foo left, 0)", "anchor(--foo left, 0px)"},
		{"top", "calc(anchor(--foo left, 0))", "anchor(--foo left, 0px)"},
		{"top", "min(100px, 10%, anchor(--foo top), anchor(--bar bottom))", "min(100px, 10%, anchor(--foo top), anchor(--bar bottom))"},
		{"width", "anchor-size()", "anchor-size()"},
		{"width", "anchor-size(--foo)", "anchor-size(--foo)"},
		{"width", "anchor-size(--foo, 10px)", "anchor-size(--foo, 10px)"},
		{"width", "anchor-size(10px)", "anchor-size(10px)"},
		{"max-height", "anchor-size(self-inline --foo, 50%)", "anchor-size(--foo self-inline, 50%)"},
		{"margin-left", "anchor-size(width)", "anchor-size(width)"},
		{"top", "anchor-size(height)", "anchor-size(height)"},
		{"width", "anchor-size(--foo width, 0)", "anchor-size(--foo width, 0px)"},
		// invalid
		{"margin-top", "anchor(--foo top)", ""},
		{"height", "anchor(--foo top)", ""},
		{"font-size", "anchor(--foo top)", ""},
		{"top", "anchor(--foo, top)", ""},
		{"top", "anchor(--foo top,)", ""},
		{"top", "anchor(--foo top bottom)", ""},
		{"top", "anchor(--foo top, 10px 20%)", ""},
		{"top", "anchor(--foo top, 10px, 20%)", ""},
		{"top", "anchor(2 * 20%)", ""},
		{"top", "anchor((2 * 20%))", ""},
		{"top", "anchor(foo top)", ""},
		{"top", "anchor(--foo height)", ""},
		{"top", "anchor(--foo 10em)", ""},
		{"top", "anchor(--foo top, 1)", ""},
		{"top", "anchor(--foo top, bottom)", ""},
		{"top", "anchor(--foo top, anchor(bar top))", ""},
		{"top", "calc(anchor(--foo top, 1) + 1px)", ""},
		{"flex-basis", "anchor-size(width)", ""},
		{"padding-left", "anchor-size(width)", ""},
		{"width", "anchor-size(, 10px)", ""},
	}
	for _, c := range cases {
		b := ParseDeclarationBlock(c.prop + ": " + c.in)
		if got := b.GetPropertyValue(c.prop); got != c.want {
			t.Errorf("%s: %q = %q, want %q", c.prop, c.in, got, c.want)
		}
	}
}

func TestAnchorFunctionComputeAndResolve(t *testing.T) {
	e := NewEngine(nil)
	sheet := ParseStylesheet(`
		#a { position: absolute; top: calc(anchor(--x bottom) + 4px); left: anchor(--x left, 7px); width: anchor-size(--x width); margin-left: anchor-size(height, 3px) }
		#s { position: static; top: anchor(--x bottom, 10px); left: anchor(--x left); width: anchor-size(width) }
	`, "", OriginAuthor)
	e.SetSheets([]*Stylesheet{sheet})
	a := e.Compute(E("div", "id=a"), nil, nil, PseudoNone)
	if !a.HasAnchorFunctions() {
		t.Fatalf("abspos style lost its anchor functions: top=%v", a.Top)
	}
	r := a.ResolveAnchorFunctions(func(p AnchorProp, q AnchorQuery) (float64, bool) {
		switch {
		case p == AnchorPropTop && q.Name == "--x" && q.Side == AnchorSideBottom:
			return 100, true
		case p == AnchorPropWidth && q.Size && q.SizeKind == AnchorSizeWidth:
			return 120, true
		}
		return 0, false
	})
	if r.Top != Px(104) || r.Left != Px(7) || r.Width != Px(120) || r.MarginLeft != Px(3) {
		t.Errorf("resolved: top %v left %v width %v margin-left %v", r.Top, r.Left, r.Width, r.MarginLeft)
	}
	if a.Top.Unit != UnitCalc {
		t.Errorf("ResolveAnchorFunctions modified its receiver")
	}
	s := e.Compute(E("div", "id=s"), nil, nil, PseudoNone)
	if s.Top != Px(10) || !s.Left.IsAuto() || !s.Width.IsAuto() {
		t.Errorf("static box: top %v left %v width %v, want 10px auto auto", s.Top, s.Left, s.Width)
	}
}

// Specified and computed serializations of the anchor positioning
// properties (WPT css-anchor-position/parsing, position-area-parsing.html,
// position-area-computed.html).
func TestAnchorPropertySerialization(t *testing.T) {
	cases := []struct{ prop, in, spec, comp string }{
		{"anchor-name", "--foo, --bar", "--foo, --bar", "--foo, --bar"},
		{"anchor-name", "none", "none", "none"},
		{"anchor-name", "foo", "", ""},
		{"anchor-name", "--foo --bar", "", ""},
		{"anchor-scope", "all", "all", "all"},
		{"position-anchor", "--a", "--a", "--a"},
		{"position-anchor", "match-parent", "match-parent", "match-parent"},
		{"position-anchor", "--a, --b", "", ""},
		{"position-area", "top left", "left top", "left top"},
		{"position-area", "left span-all", "left", "left"},
		{"position-area", "center top", "center top", "center top"},
		{"position-area", "top center", "center top", "center top"},
		{"position-area", "inline-start block-end", "block-end inline-start", "end start"},
		{"position-area", "block-start inline-start", "block-start inline-start", "start"},
		{"position-area", "block-start center", "block-start center", "start center"},
		{"position-area", "center inline-end", "center inline-end", "center end"},
		{"position-area", "start span-all", "start span-all", "block-start"},
		{"position-area", "span-all self-end", "span-all self-end", "self-inline-end"},
		{"position-area", "start start", "start", "start"},
		{"position-area", "end start", "end start", "end start"},
		{"position-area", "center center", "center", "center"},
		{"position-area", "span-all center", "span-all center", "span-all center"},
		{"position-area", "inline-start", "inline-start", "inline-start"},
		{"position-area", "left left", "", ""},
		{"position-area", "left start", "", ""},
		{"position-area", "top left top", "", ""},
		{"position-area", "none none", "", ""},
		{"position-try-fallbacks", "flip-inline --foo", "--foo flip-inline", "--foo flip-inline"},
		{"position-try-fallbacks", "top left, --a flip-x flip-start", "left top, --a flip-x flip-start", "left top, --a flip-x flip-start"},
		{"position-try-fallbacks", "start start", "start", "start"},
		{"position-try-fallbacks", "--bar flip-block --foo", "", ""},
		{"position-try-fallbacks", "flip-inline --bar flip-block", "", ""},
		{"position-try-fallbacks", "flip-y flip-y", "", ""},
		{"position-try-fallbacks", "left flip-start", "", ""},
		{"position-try-fallbacks", "none, flip-x", "", ""},
		{"position-try-order", "most-block-size", "most-block-size", "most-block-size"},
		{"position-visibility", "no-overflow anchor-valid", "anchors-valid no-overflow", "anchors-valid no-overflow"},
		{"position-visibility", "always anchor-valid", "", ""},
		{"position-try", "normal --foo", "--foo", "--foo"},
		{"position-try", "most-width none", "most-width none", "most-width none"},
		{"position-try", "normal --foo, most-width --bar", "", ""},
	}
	for _, c := range cases {
		b := ParseDeclarationBlock(c.prop + ": " + c.in)
		if got := b.GetPropertyValue(c.prop); got != c.spec {
			t.Errorf("%s: %q specified = %q, want %q", c.prop, c.in, got, c.spec)
		}
		if c.comp == "" {
			continue
		}
		e := NewEngine(nil)
		e.SetSheets([]*Stylesheet{ParseStylesheet("div { "+c.prop+": "+c.in+" }", "", OriginAuthor)})
		cs := e.Compute(E("div", ""), nil, nil, PseudoNone)
		if got := cs.GetPropertyValue(c.prop); got != c.comp {
			t.Errorf("%s: %q computed = %q, want %q", c.prop, c.in, got, c.comp)
		}
	}
	cs := InitialStyle()
	for prop, want := range map[string]string{"position-anchor": "normal", "position-visibility": "anchors-visible",
		"position-area": "none", "anchor-name": "none", "position-try-fallbacks": "none", "position-try-order": "normal"} {
		if got := cs.GetPropertyValue(prop); got != want {
			t.Errorf("initial %s = %q, want %q", prop, got, want)
		}
	}
}
