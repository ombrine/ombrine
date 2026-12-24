package css

import "testing"

func TestWebkitScrollbarSelectors(t *testing.T) {
	cases := []struct {
		sel  string
		want PseudoElement
	}{
		{"::-webkit-scrollbar", PseudoScrollbar},
		{".thin::-webkit-scrollbar-thumb", PseudoScrollbarThumb},
		{".thin::-webkit-scrollbar-track", PseudoScrollbarTrack},
		{"div::-webkit-scrollbar-corner", PseudoScrollbarCorner},
		{".fade:hover::-webkit-scrollbar-thumb", PseudoScrollbarThumb},
		{"::-webkit-scrollbar:vertical", PseudoScrollbar},
		{"::-webkit-scrollbar-thumb:horizontal", PseudoScrollbarThumb},
		// state we do not track: valid, never matches
		{"::-webkit-scrollbar-thumb:hover", PseudoUnsupported},
		{"::-webkit-scrollbar-thumb:window-inactive", PseudoUnsupported},
		{"::-webkit-scrollbar-button:vertical:decrement", PseudoUnsupported},
		{"::-webkit-scrollbar-button", PseudoUnsupported},
		{"::-webkit-scrollbar-track-piece", PseudoUnsupported},
		{"::-webkit-resizer", PseudoUnsupported},
		{"::-webkit-inner-spin-button", PseudoUnsupported},
	}
	for _, c := range cases {
		l, err := ParseSelector(c.sel)
		if err != nil {
			t.Errorf("%s: %v", c.sel, err)
			continue
		}
		if l[0].PseudoElement != c.want {
			t.Errorf("%s: pseudo %v, want %v", c.sel, l[0].PseudoElement, c.want)
		}
	}
	for _, s := range []string{"::-webkit-scrollbar:nonsense", "::-webkit-scrollbar::-webkit-scrollbar-thumb", "::-webkit-scrollbar .a", "::-webkit-scrollbar-thumb:not(.a)"} {
		if _, err := ParseSelector(s); err == nil {
			t.Errorf("%s: parsed", s)
		}
	}
	if got := PseudoScrollbarThumb.String(); got != "::-webkit-scrollbar-thumb" {
		t.Errorf("String: %q", got)
	}
	if !IsScrollbarPart(PseudoScrollbarCorner) || IsScrollbarPart(PseudoUnsupported) || IsScrollbarPart(PseudoBefore) {
		t.Error("IsScrollbarPart")
	}
}

// TestWebkitScrollbarCascade: the parts are pseudo-elements with the
// usual cascade (specificity, order, !important, the originating
// element's pseudo-classes, inheritance from the element).
func TestWebkitScrollbarCascade(t *testing.T) {
	el := E("div", "class=scroller.thin.fade")
	root := E("html", "", E("body", "", el))
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{ParseStylesheet(`
		:root { --thumb: rgb(26, 27, 30); --track: rgb(43, 45, 49) }
		.thin::-webkit-scrollbar { height: 8px; width: 8px }
		.thin::-webkit-scrollbar-track { background-color: var(--track); border: 2px solid var(--track) }
		.thin::-webkit-scrollbar-thumb { background-clip: padding-box; background-color: var(--thumb); border: 2px solid transparent; border-radius: 4px; min-height: 40px }
		.fade::-webkit-scrollbar-thumb, .fade::-webkit-scrollbar-track { visibility: hidden }
		.fade:hover::-webkit-scrollbar-thumb, .fade:hover::-webkit-scrollbar-track { visibility: visible }
		.scroller::-webkit-scrollbar { width: 20px }
		.thin::-webkit-scrollbar-thumb:hover { background-color: red }
		.other::-webkit-scrollbar { display: none }
	`, "", OriginAuthor)})
	rs := eng.Compute(root, nil, nil, PseudoNone)
	bs := eng.Compute(root.kids[0], nil, rs, PseudoNone)
	cs := eng.Compute(el, nil, bs, PseudoNone)
	if !eng.HasPseudoRules(PseudoScrollbar) || !eng.HasMatchingRules(el, PseudoScrollbar) || eng.HasMatchingRules(root, PseudoScrollbar) {
		t.Fatal("::-webkit-scrollbar rules do not match")
	}
	bar := eng.Compute(el, nil, cs, PseudoScrollbar)
	if bar.Width != Px(20) || bar.Height != Px(8) {
		t.Errorf("bar %v x %v, want 20px x 8px (same specificity: the later rule wins)", bar.Width, bar.Height)
	}
	thumb := eng.Compute(el, nil, cs, PseudoScrollbarThumb)
	if thumb.Visibility != VisibilityHidden {
		t.Errorf("thumb visibility %v without hover", thumb.Visibility)
	}
	if want := (Color{R: 26, G: 27, B: 30, A: 255}); thumb.BackgroundColor != want {
		t.Errorf("thumb background %v, want %v (var() from the element; thumb:hover never matches)", thumb.BackgroundColor, want)
	}
	if thumb.BorderTopWidth != 2 || thumb.MinHeight != Px(40) {
		t.Errorf("thumb border %v min-height %v", thumb.BorderTopWidth, thumb.MinHeight)
	}
	el.states[StateHover] = true
	cs = eng.Compute(el, nil, bs, PseudoNone)
	if thumb := eng.Compute(el, nil, cs, PseudoScrollbarThumb); thumb.Visibility != VisibilityVisible {
		t.Errorf("thumb visibility %v on hover", thumb.Visibility)
	}
	if track := eng.Compute(el, nil, cs, PseudoScrollbarTrack); track.Visibility != VisibilityVisible || track.BackgroundColor.B != 49 {
		t.Errorf("track on hover: %v %v", track.Visibility, track.BackgroundColor)
	}
}

func TestScrollbarColor(t *testing.T) {
	el := E("div", "id=a", E("p", ""))
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{ParseStylesheet(`#a { scrollbar-color: red rgb(0, 0, 255) } p { color: green }`, "", OriginAuthor)})
	cs := eng.Compute(el, nil, nil, PseudoNone)
	want := ScrollbarColor{Thumb: Color{R: 255, A: 255}, Track: Color{B: 255, A: 255}, Set: true}
	if cs.ScrollbarColor != want {
		t.Errorf("scrollbar-color %+v, want %+v", cs.ScrollbarColor, want)
	}
	if got := cs.GetPropertyValue("scrollbar-color"); got != "rgb(255, 0, 0) rgb(0, 0, 255)" {
		t.Errorf("serialized %q", got)
	}
	if kid := eng.Compute(el.kids[0], nil, cs, PseudoNone); kid.ScrollbarColor != want {
		t.Errorf("not inherited: %+v", kid.ScrollbarColor)
	}
	if got := InitialStyle().GetPropertyValue("scrollbar-color"); got != "auto" {
		t.Errorf("initial %q", got)
	}
	for v, ok := range map[string]bool{"auto": true, "red blue": true, "red": false, "red blue green": false, "auto red": false, "1px red": false} {
		if got := SupportsDeclaration("scrollbar-color", mustTokens(v)); got != ok {
			t.Errorf("supports scrollbar-color: %s = %v, want %v", v, got, ok)
		}
	}
}

func mustTokens(s string) []ComponentValue { return ParseComponentValues(s) }
